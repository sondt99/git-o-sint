package collect

import (
	"context"
	"net/url"
	"strconv"
	"strings"

	"github.com/sondt99/gosint/internal/dedupe"
	"github.com/sondt99/gosint/internal/model"
)

// Emails aggregates every address attributable to the target and, when the
// scan asked for it, pivots from those addresses to alternate accounts.
//
// It runs late in the pipeline on purpose: it reads the keys and the commit
// corpus earlier collectors already paid for, so most of its work costs no
// quota at all. Only the identity pivot spends calls, and only the user
// search part of it spends the scarce 30 per minute search bucket.
type Emails struct{}

// Name identifies this collector in warnings and progress output.
func (Emails) Name() string { return "emails" }

const (
	// emailMaxPivotSearches caps user searches per scan. Search is 30 per
	// MINUTE, shared with the PR slicer, so the pivot is not allowed to drain
	// it on a target with dozens of addresses.
	emailMaxPivotSearches = 8
	emailSourceAggregate  = "aggregate"
	emailSourceSearch     = "search/users"
	emailSourceNoReply    = "users.noreply.github.com"
)

// emailUserSearch is the search/users envelope.
type emailUserSearch struct {
	TotalCount int `json:"total_count"`
	Items      []struct {
		Login     string `json:"login"`
		ID        int64  `json:"id"`
		AvatarURL string `json:"avatar_url"`
	} `json:"items"`
}

// Collect merges every known address and optionally pivots to other accounts.
func (e Emails) Collect(ctx context.Context, t *Task) error {
	prof := t.SnapshotProfile()
	set := dedupe.NewEmailSet()

	// own tracks which addresses the set already attributes to the target, so
	// the co-author pass can tell the target's own trailer from a third party.
	own := make(map[string]struct{})
	observe := func(addr, name string, src model.EmailSource, when *model.Commit) {
		norm := emailNormalise(addr)
		if norm == "" {
			return
		}
		set.Observe(norm, name, src, when)
		own[norm] = struct{}{}
	}

	profileName := ""
	if prof != nil {
		profileName = prof.Name
		// (a) The address the account itself publishes.
		if prof.Email != "" {
			observe(prof.Email, prof.Name, model.EmailSource{Kind: "profile"}, nil)
		}
	}

	// (b) GPG key user ids. Report() hands back a copy, so reading it here
	// cannot disturb what the keys collector wrote.
	keys := t.Report().Keys
	gpgAddrs := 0
	for _, k := range keys {
		if !strings.EqualFold(k.Kind, "gpg") {
			continue
		}
		for _, addr := range k.Emails {
			if emailNormalise(addr) == "" {
				continue
			}
			observe(addr, profileName, model.EmailSource{Kind: "gpg", Ref: k.Fingerprint}, nil)
			gpgAddrs++
		}
	}

	// (c) Commit author identities. The commit pointer is passed through so
	// first seen and last seen get populated from the authored timestamp.
	commits := t.SnapshotCommits()
	for i := range commits {
		c := &commits[i]
		if c.AuthorEmail == "" {
			continue
		}
		observe(c.AuthorEmail, c.AuthorName, model.EmailSource{Kind: "commit", Ref: c.Repo}, c)
	}

	// (d) Co-authored-by trailers. These are other people's addresses, and
	// publishing a third party's address in a report about someone else is not
	// this tool's business. Only a trailer carrying one of the target's OWN
	// addresses is recorded. The rest are counted, never named.
	thirdParty := make(map[string]struct{})
	for i := range commits {
		c := &commits[i]
		for _, trailer := range c.CoAuthors {
			name, addr, ok := emailParseTrailer(trailer)
			if !ok {
				continue
			}
			if _, mine := own[addr]; mine {
				set.Observe(addr, name, model.EmailSource{Kind: "co-author", Ref: c.Repo}, c)
				continue
			}
			thirdParty[addr] = struct{}{}
		}
	}
	if len(thirdParty) > 0 {
		// Worded to say exactly what was and was not done. It used to say
		// the addresses were "deliberately not recorded", while every one
		// of them sat in the commit messages and trailers of the same
		// report.
		t.Note(e.Name(), "%d distinct co-author address(es) belonging to other people were seen on the target's commits. They are not listed among the account's addresses and were not searched for. They do remain where they were written: in the commit messages and co-author trailers this report quotes", len(thirdParty))
	}

	merged := set.Emails()
	for i := range merged {
		merged[i].Prov = emailProv(merged[i])
	}
	t.SetEmails(merged)
	t.Say(e.Name(), "merged %d distinct address(es)", len(merged))

	identities := 0
	if !t.Opts.Pivot {
		// Rule 5 and rule 6: the pivot is off by configuration, so an empty
		// identity section here is a setting, not a finding.
		t.Warn(e.Name(), "other accounts were not looked for: that search was not part of this scan, so an empty list here is not evidence that none exist")
	} else {
		identities = e.pivot(ctx, t, prof, merged)
	}

	t.AddStats(
		model.Stat{Label: "Email addresses", Value: len(merged), Note: "distinct, merged across profile, GPG keys and commits"},
		model.Stat{Label: "Alternate identities", Value: identities, Note: "candidate accounts reached by pivoting"},
	)
	return nil
}

// pivot turns addresses and the display name into candidate alternate
// accounts. It returns how many identities it recorded.
func (e Emails) pivot(ctx context.Context, t *Task, prof *model.Profile, emails []model.Email) int {
	var targetID int64
	if prof != nil {
		targetID = prof.ID
	}

	seen := make(map[string]struct{})
	added := 0
	record := func(id model.Identity) {
		key := strings.ToLower(id.Login) + "|" + id.Pivot + "|" + strings.ToLower(id.Via)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		t.AddIdentities(id)
		added++
	}

	searches := 0
	capWarned := false
	spend := func() bool {
		if searches >= emailMaxPivotSearches {
			if !capWarned {
				capWarned = true
				t.Warn(e.Name(), "identity pivot stopped at its budget of %d user searches to protect the 30 per minute search bucket, so some addresses were never pivoted", emailMaxPivotSearches)
			}
			return false
		}
		searches++
		return true
	}

	// Address pivot. A hit here is the API stating that the address belongs to
	// that account, which is as direct as this gets.
	for _, em := range emails {
		if em.NoReply {
			// A noreply address is handled below, by id, and searching for one
			// never matches anything anyway.
			continue
		}
		if !spend() {
			break
		}
		res, err := emailSearchUsers(ctx, t, em.Address+" in:email")
		if err != nil {
			t.Warn(e.Name(), "address pivot failed for one address (%v), so any account behind it is missing", err)
			continue
		}
		for _, it := range res.Items {
			if emailIsTarget(it.Login, it.ID, t.Target, targetID) {
				continue
			}
			record(model.Identity{
				Login:     it.Login,
				AvatarURL: it.AvatarURL,
				Pivot:     "email",
				Via:       em.Address,
				// Inferred, not verified. The address on a profile is whatever
				// its owner typed: one well known address was measured on the
				// profiles of seven different accounts. Publishing the same
				// address is a lead, and nothing more.
				Prov: Prov(emailSourceSearch, model.Inferred,
					"this account publishes the same address on its profile. A profile address is self declared and several accounts can publish the same one, so this is a lead and not proof of a shared owner"),
			})
		}
	}

	// Name pivot. A shared display name is a lead, never an identification,
	// so these are Inferred no matter how distinctive the name looks.
	if prof != nil && strings.TrimSpace(prof.Name) != "" && spend() {
		name := strings.TrimSpace(prof.Name)
		res, err := emailSearchUsers(ctx, t, `"`+name+`" in:fullname`)
		if err != nil {
			t.Warn(e.Name(), "name pivot failed (%v), so same name accounts were not checked", err)
		} else {
			for _, it := range res.Items {
				if emailIsTarget(it.Login, it.ID, t.Target, targetID) {
					continue
				}
				record(model.Identity{
					Login:     it.Login,
					Name:      name,
					AvatarURL: it.AvatarURL,
					Pivot:     "name",
					Via:       name,
					Prov:      Prov(emailSourceSearch, model.Inferred, "shares the target's display name, which is a collision and not an identification"),
				})
			}
		}
	}

	// Noreply id pivot. The numeric prefix of a users.noreply address is the
	// immutable account id, and it survives renames. If it is not the target's
	// id, then a DIFFERENT account authored commits inside this corpus, which
	// is the strongest alternate account signal the platform leaks. It costs
	// no search quota: the id is already in the address.
	for _, em := range emails {
		if !em.NoReply || em.UserID == 0 || em.UserID == targetID {
			continue
		}
		// With no profile in the report the target's id is unknown, and
		// every id then looks like somebody else's. The address also names
		// its account, so the target's own is recognised by that: without
		// this a scan of the emails alone listed the target as another
		// account of the target.
		if local, _, ok := strings.Cut(em.Address, "@"); ok {
			if _, name, found := strings.Cut(local, "+"); found && strings.EqualFold(name, t.Target) {
				continue
			}
		}
		login, name := emailResolveUserID(ctx, t, em.UserID)
		if login == "" {
			t.Warn(e.Name(), "noreply address carries account id %d, which is not the target's, but the login behind it could not be resolved", em.UserID)
		}
		record(model.Identity{
			Login:  login,
			Name:   name,
			UserID: em.UserID,
			Pivot:  "noreply-id",
			Via:    em.Address,
			Prov: Prov(emailSourceNoReply, model.Inferred,
				"commits in this corpus carry account id "+strconv.FormatInt(em.UserID, 10)+", which is not the target's account id"),
		})
	}

	return added
}

// emailSearchUsers runs one search/users query.
func emailSearchUsers(ctx context.Context, t *Task, q string) (*emailUserSearch, error) {
	v := url.Values{}
	v.Set("q", q)
	v.Set("per_page", "100")
	var res emailUserSearch
	if err := t.Client.GetJSON(ctx, "/search/users?"+v.Encode(), &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// emailResolveUserID turns an immutable account id into its current login.
// A failure is not fatal: the id alone already proves a second account.
func emailResolveUserID(ctx context.Context, t *Task, id int64) (string, string) {
	var u struct {
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := t.Client.GetJSON(ctx, "/user/"+strconv.FormatInt(id, 10), &u); err != nil {
		return "", ""
	}
	return u.Login, u.Name
}

// emailIsTarget reports whether a search hit is the target themselves.
func emailIsTarget(login string, id int64, target string, targetID int64) bool {
	if targetID != 0 && id == targetID {
		return true
	}
	return strings.EqualFold(login, target)
}

// emailNormalise lowercases and validates an address, matching what the
// dedupe set does internally so the two agree on what counts as known.
func emailNormalise(addr string) string {
	a := strings.TrimSpace(strings.ToLower(addr))
	a = strings.Trim(a, "<>")
	if a == "" || !strings.Contains(a, "@") {
		return ""
	}
	return a
}

// emailParseTrailer splits a "Name <addr>" co-author trailer. A trailer with
// no angle bracketed address carries nothing usable.
func emailParseTrailer(trailer string) (string, string, bool) {
	lt := strings.LastIndex(trailer, "<")
	gt := strings.LastIndex(trailer, ">")
	if lt < 0 || gt < lt {
		return "", "", false
	}
	addr := emailNormalise(trailer[lt+1 : gt])
	if addr == "" {
		return "", "", false
	}
	return strings.TrimSpace(trailer[:lt]), addr, true
}

// emailProv stamps an address with how strongly it is tied to the target.
// The account publishing an address (profile or GPG key) is a statement.
// A commit header is self asserted and can be set by anyone, so an address
// known only from commits is attribution by inference.
func emailProv(em model.Email) model.Provenance {
	kinds := make([]string, 0, len(em.Sources))
	stated := false
	for _, s := range em.Sources {
		if !emailHasKind(kinds, s.Kind) {
			kinds = append(kinds, s.Kind)
		}
		if s.Kind == "profile" || s.Kind == "gpg" {
			stated = true
		}
	}
	note := "observed in: " + strings.Join(kinds, ", ")
	if stated {
		return Prov(emailSourceAggregate, model.Verified, note+" (published by the account itself)")
	}
	return Prov(emailSourceAggregate, model.Inferred, note+" (commit metadata is self asserted)")
}

func emailHasKind(kinds []string, k string) bool {
	for _, x := range kinds {
		if x == k {
			return true
		}
	}
	return false
}
