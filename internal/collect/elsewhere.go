package collect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/outside"
)

// Elsewhere looks for the account on services that are not GitHub, and says
// for each one found why it is tied to the account.
//
// The reason is the point. Six services are asked, and what their answers are
// worth differs by more than the answers do:
//
//   - Keybase holds proofs: a statement signed by the Keybase user and posted
//     from the other account. A proof that names this GitHub account ties the
//     two from both sides, and every other proof of that user is tied with it.
//   - crates.io signs its users in with GitHub, so its account of this name is
//     this account, as long as the GitHub id behind it is the same one.
//   - Gravatar serves a profile for the hash of an address. Asked with an
//     address the account commits under, a profile is registered to it.
//   - GitLab, Docker Hub and Hacker News only say that somebody has the name.
//     That is a lead and is recorded as one.
//
// Each service is asked on its own. One that fails is a gap under its name
// and the others are still asked. One that has nothing by the name has
// answered, and that is not a gap.
//
// Measured on 2026-12-11, without a key, which none of them needed:
//
//   - Keybase answers 200 with "them": [] when nobody proved the name, and
//     with two entries when two Keybase users did. Its own failures are also
//     a 200, told apart by status.code.
//   - Docker Hub and Hacker News compare names by case, GitLab and crates.io
//     do not. Docker Hub redirects an organization to another path, where the
//     name is in "orgname".
//   - Hacker News answers 500, not 404, for a name it does not have. See
//     hackerNews for how that is told from a real failure.
//   - Gravatar answers 404 for a hash it has no profile for.
type Elsewhere struct{}

// Name implements Collector.
func (Elsewhere) Name() string { return "elsewhere" }

const (
	elsewhereKeybaseSource  = "GET https://keybase.io/_/api/1.0/user/lookup.json?github={login}"
	elsewhereCratesSource   = "GET https://crates.io/api/v1/users/{login}"
	elsewhereGitLabSource   = "GET https://gitlab.com/api/v4/users?username={login}"
	elsewhereDockerSource   = "GET https://hub.docker.com/v2/users/{login}"
	elsewhereHNSource       = "GET https://hn.algolia.com/api/v1/users/{login}"
	elsewhereGravatarSource = "GET https://gravatar.com/{sha256 of the address}.json"

	// keybaseProofOK is the state of a proof Keybase checked and found where
	// it was posted. Every proof seen in a live answer carried it. Any other
	// number is a proof Keybase does not vouch for.
	keybaseProofOK = 1
	// elsewhereBioMax cuts what a profile says about itself: enough to
	// recognise the person, and no room for a page of somebody's text.
	elsewhereBioMax = 160
	// gravatarMaxAddresses caps how many addresses are looked up. Each one
	// is a request that tells Gravatar a hash it can match to an address it
	// already knows, so only the few that matter most are sent.
	gravatarMaxAddresses = 5

	// elsewhereSameNameNote is the provenance of a row found by name alone.
	// It has to read as a lead wherever the row is shown.
	elsewhereSameNameNote = "an account of the same name exists there. Nothing ties the two but the name, so this is a lead to check and not a finding"
	// elsewhereOneSidedNote is the same row when its own profile points back
	// at the GitHub account, which is still only that side saying so.
	elsewhereOneSidedNote = "an account of the same name exists there, and its profile links the GitHub account. Only that side says so, and anyone can write a link into a profile, so this is a lead to check and not a finding"
)

// elsewhereAnswer is what one service said.
type elsewhereAnswer struct {
	rows []model.Presence
	// notAsked says why the service was not asked at all. Empty when it was.
	notAsked string
	// setAside is set when the service has something by the name that was
	// not kept, for a reason the service's own notice gives. It is then
	// neither a finding nor "nothing by that name".
	setAside bool
	// asked adds to the service's name in the closing note, such as how many
	// addresses were looked up.
	asked string
}

// Collect implements Collector.
func (e Elsewhere) Collect(ctx context.Context, t *Task) error {
	if t.outsideOff(e.Name(), "whether the account exists on other services") {
		return nil
	}
	services := []struct {
		label string
		ask   func(context.Context, *Task) (elsewhereAnswer, error)
	}{
		{"Keybase", e.keybase},
		{"crates.io", e.crates},
		{"GitLab", e.gitlab},
		{"Docker Hub", e.docker},
		{"Hacker News", e.hackerNews},
		{"Gravatar", e.gravatar},
	}

	var found []model.Presence
	var asked, nothing, failed, skipped []string
	for _, s := range services {
		if err := ctx.Err(); err != nil {
			return err
		}
		t.Say(e.Name(), "asking %s", s.label)
		ans, err := s.ask(ctx, t)
		// Rows read before a failure are kept, and before a cancellation
		// too: they were stated by the service whatever happened next.
		t.AddPresence(ans.rows...)
		found = append(found, ans.rows...)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case ans.notAsked != "":
			skipped = append(skipped, s.label+" ("+ans.notAsked+")")
			continue
		case err != nil:
			t.Warn(e.Name(), "%s could not be read (%v), so an account there may be missing from this report", s.label, err)
			failed = append(failed, s.label)
		case len(ans.rows) == 0 && !ans.setAside:
			nothing = append(nothing, s.label)
		}
		label := s.label
		if ans.asked != "" {
			label += " (" + ans.asked + ")"
		}
		asked = append(asked, label)
	}

	// Counted after merging, so one account reached twice is one account.
	found = mergePresence(nil, found)
	byName := 0
	for _, p := range found {
		if p.Basis == model.BasisSameName {
			byName++
		}
	}
	t.AddStats(
		model.Stat{Label: "Accounts elsewhere", Value: len(found), Note: "accounts and pages on other services tied to this one, each with the reason it is"},
		model.Stat{Label: "Accounts elsewhere by name only", Value: byName, Note: "a shared name and nothing more: leads to check, not findings"},
	)

	// Without this an empty section reads the same whether six services
	// answered "nobody" or none was asked.
	note := "services asked about this account: " + strings.Join(asked, ", ")
	if len(asked) == 0 {
		note = "no service was asked about this account"
	}
	if len(nothing) > 0 {
		note += ". Nothing by this name on: " + strings.Join(nothing, ", ")
	}
	if len(failed) > 0 {
		note += ". Gave no usable answer: " + strings.Join(failed, ", ")
	}
	if len(skipped) > 0 {
		note += ". Not asked: " + strings.Join(skipped, ", ")
	}
	t.Note(e.Name(), "%s. A service that is not named here was not asked", note)
	return nil
}

// keybaseLookup is the envelope. Status is a pointer because Keybase reports
// its own failures inside a 200, and an answer with no status at all is not
// an answer from Keybase.
type keybaseLookup struct {
	Status *struct {
		Code int    `json:"code"`
		Name string `json:"name"`
	} `json:"status"`
	Them []json.RawMessage `json:"them"`
}

type keybaseUser struct {
	Basics struct {
		Username string `json:"username"`
	} `json:"basics"`
	Profile struct {
		FullName string `json:"full_name"`
		Location string `json:"location"`
		Bio      string `json:"bio"`
	} `json:"profile"`
	Proofs struct {
		All []keybaseProof `json:"all"`
	} `json:"proofs_summary"`
}

type keybaseProof struct {
	Type       string `json:"proof_type"`
	Nametag    string `json:"nametag"`
	State      int    `json:"state"`
	ServiceURL string `json:"service_url"`
	HumanURL   string `json:"human_url"`
	Group      string `json:"presentation_group"`
}

// keybaseName is what a Keybase username looks like. A name read from the
// answer goes into an address in the report, so it is checked first.
var keybaseName = regexp.MustCompile(`^[A-Za-z0-9_]{1,32}$`)

// keybase asks Keybase who proved ownership of this GitHub account.
//
// The lookup already matches on the GitHub name, but the answer is not taken
// on that alone: the user's own GitHub proof has to be in the verified state
// and name the account. A proof Keybase could no longer find where it was
// posted stays in the list in another state, and a user carrying one is the
// claim of one side.
func (e Elsewhere) keybase(ctx context.Context, t *Task) (elsewhereAnswer, error) {
	v := url.Values{}
	v.Set("github", t.Target)
	v.Set("fields", "basics,profile,proofs_summary")
	var res keybaseLookup
	err := t.Outside.GetJSON(ctx, "https://keybase.io/_/api/1.0/user/lookup.json?"+v.Encode(), &res)
	if errors.Is(err, outside.ErrNotFound) {
		return elsewhereAnswer{}, nil
	}
	if err != nil {
		return elsewhereAnswer{}, err
	}
	if res.Status == nil {
		return elsewhereAnswer{}, errors.New("keybase.io answered without a status, which is not its answer")
	}
	if res.Status.Code != 0 {
		return elsewhereAnswer{}, fmt.Errorf("keybase.io answered with its own error %d %q", res.Status.Code, elsewhereClip(res.Status.Name, 40))
	}

	var ans elsewhereAnswer
	unreadable, unverified := 0, 0
	for _, raw := range res.Them {
		// A lookup by Keybase name answers null for a name it does not
		// have. Not seen for a lookup by GitHub name, and harmless if it is.
		if string(raw) == "null" {
			continue
		}
		var u keybaseUser
		if err := json.Unmarshal(raw, &u); err != nil || !keybaseName.MatchString(u.Basics.Username) {
			unreadable++
			continue
		}
		proved := false
		for _, p := range u.Proofs.All {
			if strings.EqualFold(p.Type, "github") && p.State == keybaseProofOK && strings.EqualFold(p.Nametag, t.Target) {
				proved = true
			}
		}
		if !proved {
			unverified++
			continue
		}
		found, unmeasured := keybaseRows(u, t.Target)
		ans.rows = append(ans.rows, found...)
		if unmeasured > 0 {
			t.Note(e.Name(), "%d Keybase proof(s) are of a type this tool has never measured. Keybase checked them, so they are proofs, but the service each one is filed under is read from the answer and may be wrong", unmeasured)
		}
	}
	if unverified > 0 {
		ans.setAside = true
		t.Withheld(e.Name(), "Keybase lists %d user(s) for this GitHub name whose proof of it is not in the verified state. They were left out: without the proof it is one side's claim", unverified)
	}
	if unreadable > 0 {
		return ans, fmt.Errorf("%d of the %d user(s) keybase.io listed could not be read", unreadable, len(res.Them))
	}
	return ans, nil
}

// keybaseRows turns one Keybase user, already known to have proved the GitHub
// account, into the Keybase account itself and one row for each of its other
// verified proofs.
// keybaseRows turns one Keybase user into presence rows. unmeasured counts
// the proofs whose type this tool has never seen, so the collector can say
// so once rather than leaving the caveat only in each row's provenance.
func keybaseRows(u keybaseUser, target string) (rows []model.Presence, unmeasured int) {
	name := u.Basics.Username
	detail := elsewhereJoin(elsewhereLabel("location", u.Profile.Location), elsewhereLabel("bio", elsewhereClip(u.Profile.Bio, elsewhereBioMax)))
	rows = []model.Presence{{
		Platform: "keybase", Handle: name, URL: "https://keybase.io/" + name,
		Name: strings.TrimSpace(u.Profile.FullName), Detail: detail,
		Basis: model.BasisProof, Via: "keybase",
		Prov: Prov(elsewhereKeybaseSource, model.Verified,
			"Keybase holds a verified proof that this Keybase user and the GitHub account belong together: a statement the user signed, posted from the GitHub account"),
	}}

	// A site is often proved twice, by a file on it and by a DNS record.
	// That is one site, so the two are folded here and the row says how it
	// was checked.
	at := make(map[string]int)
	for _, p := range u.Proofs.All {
		if p.State != keybaseProofOK {
			continue
		}
		platform, measured := keybasePlatform(p)
		handle := strings.TrimSpace(p.Nametag)
		if platform == "" || handle == "" {
			continue
		}
		// The proof that tied the user to the account is not a second find.
		if platform == "github" && strings.EqualFold(handle, target) {
			continue
		}
		how := ""
		switch strings.ToLower(p.Type) {
		case "dns":
			how = "a DNS record"
		case "generic_web_site":
			how = "a file on the site"
		}
		key := platform + "\x00" + strings.ToLower(handle)
		if i, seen := at[key]; seen {
			if how != "" && !strings.Contains(rows[i].Detail, how) {
				rows[i].Detail += " and " + how
			}
			// The DNS proof carries a plain http address for the same site.
			if strings.HasPrefix(p.ServiceURL, "https://") && !strings.HasPrefix(rows[i].URL, "https://") {
				rows[i].URL = elsewhereWebURL(p.ServiceURL)
			}
			continue
		}
		detail := elsewhereLabel("proof", elsewhereWebURL(p.HumanURL))
		if how != "" {
			detail = "checked by Keybase through " + how
		}
		note := "proved to Keybase by the user " + name + ", whose proof of the GitHub account is verified. Keybase checked this proof, this tool did not"
		if !measured {
			// The proof is still a proof: Keybase checked it and says so.
			// What is uncertain is only the name this row is filed under,
			// read from a proof shape this tool has never seen.
			note += ". Keybase calls this proof type " + strconv.Quote(strings.TrimSpace(p.Type)) +
				", which is not one of the types this tool has measured, so the service it is filed under is read from the answer and may be wrong"
			unmeasured++
		}
		at[key] = len(rows)
		rows = append(rows, model.Presence{
			Platform: platform, Handle: handle, URL: elsewhereWebURL(p.ServiceURL), Detail: detail,
			Basis: model.BasisProof, Via: "keybase",
			Prov: Prov(elsewhereKeybaseSource, model.Verified, note),
		})
	}
	return rows, unmeasured
}

// keybaseKnownTypes are the proof types this tool has measured, each with
// the platform name it is recorded under.
//
// Measured on 2026-12-11. Six were seen on live accounts: twitter, github,
// reddit, hackernews, dns and generic_web_site. Two more were established a
// different way: Keybase's own user lookup accepts "facebook" and "coinbase"
// as proof fields and answers OK, which is Keybase saying it has such
// proofs, while "mastodon", "gitlab" and "generic_social" are refused with
// MISSING_PARAMETER. So Keybase's web API deals in a small closed set of
// services, and a Mastodon proof is not one of them at this level, whatever
// the desktop client offers.
//
// A type outside this table is handled, but the platform it is filed under
// is then a reading of a shape nobody has seen, and says so: see
// keybasePlatform.
var keybaseKnownTypes = map[string]string{
	"twitter":          "twitter",
	"github":           "github",
	"reddit":           "reddit",
	"hackernews":       "hackernews",
	"facebook":         "facebook",
	"coinbase":         "coinbase",
	"dns":              "website",
	"generic_web_site": "website",
}

// keybasePlatform names the service a proof is about, and says whether the
// name rests on a measured shape. For a type never seen, the group Keybase
// shows the proof under is the nearest thing to a service name the answer
// has, and it is a guess.
func keybasePlatform(p keybaseProof) (platform string, measured bool) {
	kind := strings.ToLower(strings.TrimSpace(p.Type))
	if name, ok := keybaseKnownTypes[kind]; ok {
		return name, true
	}
	// A generic proof names its service in the group, as "web:example.com"
	// for a site or the service's own name otherwise.
	if strings.HasPrefix(kind, "generic_") {
		group := strings.ToLower(strings.TrimSpace(p.Group))
		switch {
		case strings.HasPrefix(group, "web:"):
			return "website", false
		case group != "":
			return group, false
		}
	}
	return kind, false
}

// cratesVerdict is what the crates.io account of the target's name turned
// out to be.
type cratesVerdict int

const (
	// cratesNobody: crates.io has no account by the name.
	cratesNobody cratesVerdict = iota
	// cratesSomeoneElse: it has one, and it is not this GitHub account.
	cratesSomeoneElse
	// cratesOwn: it has one and it is this GitHub account.
	cratesOwn
)

// cratesAccount is the crates.io account by the target's name.
type cratesAccount struct {
	Verdict cratesVerdict
	// ID is the account's number on crates.io, which its crates are listed
	// by. Zero when the answer did not carry one.
	ID    int64
	Login string
	Name  string
	// IDChecked is set when the GitHub id behind the crates.io account was
	// compared with the profile's and found equal. It is false when either
	// side of the comparison was missing.
	IDChecked bool
	// Why says what made the account somebody else's.
	Why string
}

type cratesUserJSON struct {
	User *struct {
		ID     int64  `json:"id"`
		Login  string `json:"login"`
		Name   string `json:"name"`
		Avatar string `json:"avatar"`
		URL    string `json:"url"`
	} `json:"user"`
}

// cratesName is a GitHub login, which is what a crates.io login is.
var cratesName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

// lookupCratesAccount asks crates.io for the account of the target's name and
// decides whether it is the target's. Both collectors that read crates.io go
// through it, so the decision is made in one place.
//
// crates.io has no accounts of its own: a user signs in with GitHub, and the
// record keeps the GitHub address and, in the avatar, the GitHub account id.
// The name alone is not enough. GitHub lets a name be taken again once its
// holder gives it up, so a record crates.io made for an earlier holder can
// still answer to the name. The id does not change hands, so when the profile
// was read the two ids are compared and a different one is an earlier holder.
// cratesAnswer is what one lookup of the crates.io user endpoint said. Both
// collectors that need it share the first one: see Task.Asked.
type cratesAnswer struct {
	acct cratesAccount
	err  error
}

// cratesAnswerKey names the question, not the collector.
const cratesAnswerKey = "crates.io/users"

func lookupCratesAccount(ctx context.Context, t *Task) (cratesAccount, error) {
	if v, ok := t.Asked(cratesAnswerKey); ok {
		if a, ok := v.(cratesAnswer); ok {
			return a.acct, a.err
		}
	}
	acct, err := askCratesAccount(ctx, t)
	// Not recorded on a cancellation: nothing was learned, and the next
	// scan must be free to ask.
	if ctx.Err() == nil {
		t.Answered(cratesAnswerKey, cratesAnswer{acct: acct, err: err})
	}
	return acct, err
}

func askCratesAccount(ctx context.Context, t *Task) (cratesAccount, error) {
	var res cratesUserJSON
	err := t.Outside.GetJSON(ctx, "https://crates.io/api/v1/users/"+url.PathEscape(t.Target), &res)
	if errors.Is(err, outside.ErrNotFound) {
		return cratesAccount{Verdict: cratesNobody}, nil
	}
	if err != nil {
		return cratesAccount{}, err
	}
	if res.User == nil || !cratesName.MatchString(res.User.Login) {
		return cratesAccount{}, errors.New("crates.io answered without a user, which is not its answer")
	}
	if !strings.EqualFold(res.User.Login, t.Target) {
		return cratesAccount{}, errors.New("crates.io answered about another name than the one asked")
	}
	acct := cratesAccount{ID: res.User.ID, Login: res.User.Login, Name: strings.TrimSpace(res.User.Name)}

	parts, ok := githubLinkPath(res.User.URL)
	if !ok || len(parts) != 1 || !strings.EqualFold(parts[0], t.Target) {
		acct.Verdict, acct.Why = cratesSomeoneElse, "the GitHub address it gives is not this account's"
		return acct, nil
	}
	if prof := t.SnapshotProfile(); prof != nil && prof.ID != 0 {
		if id := githubAvatarAccountID(res.User.Avatar); id != 0 {
			if id != prof.ID {
				acct.Verdict = cratesSomeoneElse
				acct.Why = fmt.Sprintf("it was opened by GitHub account id %d and this account is id %d: an earlier holder of the name", id, prof.ID)
				return acct, nil
			}
			acct.IDChecked = true
		}
	}
	acct.Verdict = cratesOwn
	return acct, nil
}

// githubAvatarAccountID reads the account id out of a GitHub avatar address,
// which has the form https://avatars.githubusercontent.com/u/{id}?v=4. Zero
// when the address is anything else.
func githubAvatarAccountID(raw string) int64 {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "avatars.githubusercontent.com") {
		return 0
	}
	digits, found := strings.CutPrefix(u.Path, "/u/")
	if !found {
		return 0
	}
	id, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// crates records the crates.io account when it is this GitHub account.
func (e Elsewhere) crates(ctx context.Context, t *Task) (elsewhereAnswer, error) {
	acct, err := lookupCratesAccount(ctx, t)
	if err != nil {
		return elsewhereAnswer{}, err
	}
	switch acct.Verdict {
	case cratesNobody:
		return elsewhereAnswer{}, nil
	case cratesSomeoneElse:
		t.Note(e.Name(), "crates.io has an account named %s, but %s. It is not listed", acct.Login, acct.Why)
		return elsewhereAnswer{setAside: true}, nil
	}
	conf, note := model.Verified, "crates.io signs its users in with GitHub. It reports this account for the name, and the GitHub id behind it is the account's own"
	if !acct.IDChecked {
		// Without the id this is the name again: true when crates.io last
		// saw the account sign in, and not known to be true now.
		conf, note = model.Inferred, "crates.io signs its users in with GitHub and reports an account for this name. The GitHub id behind it could not be compared in this scan, so it may be an earlier holder of the name"
	}
	return elsewhereAnswer{rows: []model.Presence{{
		Platform: "crates.io", Handle: acct.Login, URL: "https://crates.io/users/" + acct.Login, Name: acct.Name,
		Basis: model.BasisLogin, Prov: Prov(elsewhereCratesSource, conf, note),
	}}}, nil
}

type elsewhereGitLabUser struct {
	Username string `json:"username"`
	Name     string `json:"name"`
	State    string `json:"state"`
}

// gitlab asks GitLab whether somebody has the name. The answer is a list of
// at most one, matched without case, and empty when nobody does.
func (e Elsewhere) gitlab(ctx context.Context, t *Task) (elsewhereAnswer, error) {
	v := url.Values{}
	v.Set("username", t.Target)
	var list []json.RawMessage
	err := t.Outside.GetJSON(ctx, "https://gitlab.com/api/v4/users?"+v.Encode(), &list)
	if errors.Is(err, outside.ErrNotFound) {
		return elsewhereAnswer{}, nil
	}
	if err != nil {
		return elsewhereAnswer{}, err
	}
	var ans elsewhereAnswer
	unreadable := 0
	for _, raw := range list {
		var u elsewhereGitLabUser
		if err := json.Unmarshal(raw, &u); err != nil {
			unreadable++
			continue
		}
		// The filter is GitLab's. It is checked again because a row that
		// is not this name would be a claim about somebody else entirely.
		if !strings.EqualFold(u.Username, t.Target) {
			continue
		}
		ans.rows = append(ans.rows, model.Presence{
			Platform: "gitlab", Handle: u.Username, URL: "https://gitlab.com/" + url.PathEscape(u.Username),
			Name: strings.TrimSpace(u.Name), Detail: elsewhereLabel("account state", elsewhereClip(u.State, 20)),
			Basis: model.BasisSameName, Prov: Prov(elsewhereGitLabSource, model.Inferred, elsewhereSameNameNote),
		})
	}
	if unreadable > 0 {
		return ans, fmt.Errorf("%d of the %d user(s) gitlab.com listed could not be read", unreadable, len(list))
	}
	return ans, nil
}

type elsewhereDockerUser struct {
	Username   string `json:"username"`
	Orgname    string `json:"orgname"`
	FullName   string `json:"full_name"`
	Location   string `json:"location"`
	Company    string `json:"company"`
	ProfileURL string `json:"profile_url"`
	DateJoined string `json:"date_joined"`
}

// docker asks Docker Hub whether somebody has the name. Docker Hub compares
// names by case and keeps them in lower case: the same name with a capital in
// it answered 404, so the name is sent in lower case. An organization answers
// from another path with its name in another field, and is reached by a
// redirect the client follows because it stays on the same host.
func (e Elsewhere) docker(ctx context.Context, t *Task) (elsewhereAnswer, error) {
	var u elsewhereDockerUser
	err := t.Outside.GetJSON(ctx, "https://hub.docker.com/v2/users/"+url.PathEscape(strings.ToLower(t.Target)), &u)
	if errors.Is(err, outside.ErrNotFound) {
		return elsewhereAnswer{}, nil
	}
	if err != nil {
		return elsewhereAnswer{}, err
	}
	name, kind := u.Username, ""
	if name == "" {
		name, kind = u.Orgname, "an organization on Docker Hub"
	}
	if !strings.EqualFold(name, t.Target) {
		return elsewhereAnswer{}, errors.New("hub.docker.com answered about another name than the one asked")
	}
	joined := ""
	if at := serviceTime(u.DateJoined); !at.IsZero() {
		joined = at.Format("2006-01-02")
	}
	note, linked := elsewhereSameNameNote, ""
	if parts, ok := githubLinkPath(u.ProfileURL); ok && strings.EqualFold(parts[0], t.Target) {
		note, linked = elsewhereOneSidedNote, "its profile links github.com/"+t.Target
	}
	return elsewhereAnswer{rows: []model.Presence{{
		Platform: "docker", Handle: name, URL: "https://hub.docker.com/u/" + url.PathEscape(name),
		Name: strings.TrimSpace(u.FullName),
		Detail: elsewhereJoin(kind, linked, elsewhereLabel("location", elsewhereClip(u.Location, 80)),
			elsewhereLabel("company", elsewhereClip(u.Company, 80)), elsewhereLabel("joined", joined)),
		Basis: model.BasisSameName, Prov: Prov(elsewhereDockerSource, model.Inferred, note),
	}}}, nil
}

type elsewhereHNUser struct {
	Username string       `json:"username"`
	About    string       `json:"about"`
	Karma    serviceCount `json:"karma"`
}

// hackerNews asks the Hacker News index whether somebody has the name.
//
// Hacker News compares names by case, so the name is asked as the account
// writes it and again in lower case.
//
// The index answers 500 for a name it does not have: measured on 2026-12-11
// for several names that cannot exist, every time. Taken as a failure, that
// would put a gap in the report of nearly every account. Taken as "nobody",
// it would hide the day the service is really down. So a 500 is checked
// against the search of the same index, which answers 200 with a count for
// any author: when that answers and holds nothing by the name, the service is
// up and the name is not there.
func (e Elsewhere) hackerNews(ctx context.Context, t *Task) (elsewhereAnswer, error) {
	names := []string{t.Target}
	if prof := t.SnapshotProfile(); prof != nil && strings.EqualFold(prof.Login, t.Target) {
		names[0] = prof.Login
	}
	if lower := strings.ToLower(names[0]); lower != names[0] {
		names = append(names, lower)
	}

	for _, name := range names {
		var u elsewhereHNUser
		err := t.Outside.GetJSON(ctx, "https://hn.algolia.com/api/v1/users/"+url.PathEscape(name), &u)
		if errors.Is(err, outside.ErrNotFound) {
			continue
		}
		var status *outside.StatusError
		if errors.As(err, &status) && status.Code == 500 {
			absent, probeErr := e.hackerNewsHasNothingBy(ctx, t, name)
			if probeErr != nil {
				return elsewhereAnswer{}, probeErr
			}
			if absent {
				continue
			}
			// The index holds posts by the name, so the account exists
			// and the 500 was a failure after all.
			return elsewhereAnswer{}, err
		}
		if err != nil {
			return elsewhereAnswer{}, err
		}
		if u.Username != name {
			return elsewhereAnswer{}, errors.New("hn.algolia.com answered about another name than the one asked")
		}
		note, linked := elsewhereSameNameNote, ""
		if textLinksGitHubAccount(html.UnescapeString(u.About), t.Target) {
			note, linked = elsewhereOneSidedNote, "its profile text links github.com/"+t.Target
		}
		return elsewhereAnswer{rows: []model.Presence{{
			Platform: "hackernews", Handle: u.Username, URL: "https://news.ycombinator.com/user?id=" + url.QueryEscape(u.Username),
			Detail: elsewhereJoin(linked, fmt.Sprintf("karma %d", int64(u.Karma))),
			Basis:  model.BasisSameName, Prov: Prov(elsewhereHNSource, model.Inferred, note),
		}}}, nil
	}
	return elsewhereAnswer{}, nil
}

// hackerNewsHasNothingBy asks the search of the index how much it holds by an
// author. An error means the question could not be settled.
func (e Elsewhere) hackerNewsHasNothingBy(ctx context.Context, t *Task, name string) (bool, error) {
	v := url.Values{}
	v.Set("tags", "author_"+name)
	v.Set("hitsPerPage", "0")
	var res struct {
		Hits *int `json:"nbHits"`
	}
	if err := t.Outside.GetJSON(ctx, "https://hn.algolia.com/api/v1/search?"+v.Encode(), &res); err != nil {
		return false, err
	}
	if res.Hits == nil {
		return false, errors.New("hn.algolia.com answered a search without a count, which is not its answer")
	}
	return *res.Hits == 0, nil
}

// gravatarProfile is the part of a Gravatar profile that is read. The answer
// also carries an address the profile chose to show and the hash of its main
// address. Neither has a field here, so neither can reach the report.
type gravatarProfile struct {
	Entry []struct {
		Username    string `json:"preferredUsername"`
		DisplayName string `json:"displayName"`
		Location    string `json:"currentLocation"`
		Accounts    []struct {
			Domain    string      `json:"domain"`
			URL       string      `json:"url"`
			Username  string      `json:"username"`
			Shortname string      `json:"shortname"`
			Verified  serviceFlag `json:"verified"`
			Hidden    serviceFlag `json:"is_hidden"`
		} `json:"accounts"`
	} `json:"entry"`
}

// gravatarName is what a Gravatar profile name looks like.
var gravatarName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// gravatar looks up the Gravatar profile of the account's own addresses.
//
// Only the hash of an address is sent, and only for addresses the report
// already attributes to the account. Gravatar can turn a hash back into an
// address only when that address is registered with it, so what it learns is
// that somebody asked. Nobody else's address is asked about.
func (e Elsewhere) gravatar(ctx context.Context, t *Task) (elsewhereAnswer, error) {
	emails := t.SnapshotEmails()
	addresses := gravatarAddresses(emails)
	if len(addresses) == 0 {
		if len(emails) == 0 && !planHasCollector(t, Emails{}.Name()) {
			t.Warn(e.Name(), "Gravatar was not asked: the account's addresses were not gathered in this scan, and a profile there is found by address")
		}
		return elsewhereAnswer{notAsked: "the scan holds no address of the account's own to look up"}, nil
	}
	if len(addresses) > gravatarMaxAddresses {
		t.Warn(e.Name(), "Gravatar was asked about %d of the account's %d addresses, the ones the account publishes itself and the most used first. A profile registered to one of the others is missing", gravatarMaxAddresses, len(addresses))
		addresses = addresses[:gravatarMaxAddresses]
	}

	var ans elsewhereAnswer
	hidden, unreadable := 0, 0
	// done closes the lookup however it ends, so that what was left out of
	// the profiles read before a failure is still on record.
	done := func(asked int, err error) (elsewhereAnswer, error) {
		if hidden > 0 {
			t.Withheld(e.Name(), "%d account(s) a Gravatar profile marks as hidden were left out", hidden)
		}
		ans.asked = fmt.Sprintf("%d address(es), by hash", asked)
		return ans, err
	}
	for i, address := range addresses {
		sum := sha256.Sum256([]byte(address))
		var res gravatarProfile
		err := t.Outside.GetJSON(ctx, "https://gravatar.com/"+hex.EncodeToString(sum[:])+".json", &res)
		if errors.Is(err, outside.ErrNotFound) {
			continue
		}
		if err != nil {
			// The first failure ends it: a service that refuses one hash
			// is not asked about four more.
			return done(i+1, fmt.Errorf("%w, on address %d of %d, and none after it was asked about", err, i+1, len(addresses)))
		}
		for _, entry := range res.Entry {
			if !gravatarName.MatchString(entry.Username) {
				unreadable++
				continue
			}
			corroborated := ""
			var accounts []model.Presence
			for _, a := range entry.Accounts {
				if !a.Verified {
					continue
				}
				if a.Hidden {
					hidden++
					continue
				}
				platform := strings.ToLower(strings.TrimSpace(a.Shortname))
				if platform == "" {
					platform = strings.ToLower(strings.TrimSpace(a.Domain))
				}
				handle := strings.TrimSpace(a.Username)
				if platform == "github" && strings.EqualFold(handle, t.Target) {
					corroborated = "lists this GitHub account among its verified accounts"
					continue
				}
				accounts = append(accounts, model.Presence{
					Platform: platform, Handle: handle, URL: elsewhereWebURL(a.URL),
					Basis: model.BasisAddress, Via: "gravatar",
					Prov: Prov(elsewhereGravatarSource, model.Verified,
						"listed as a verified account on the Gravatar profile "+entry.Username+", which is registered to an address of this account. Gravatar checked that the profile's owner controls it, this tool did not"),
				})
			}
			ans.rows = append(ans.rows, model.Presence{
				Platform: "gravatar", Handle: entry.Username, URL: "https://gravatar.com/" + entry.Username,
				Name:   strings.TrimSpace(entry.DisplayName),
				Detail: elsewhereJoin("registered to "+address, corroborated, elsewhereLabel("location", elsewhereClip(entry.Location, 80))),
				Basis:  model.BasisAddress,
				Prov: Prov(elsewhereGravatarSource, model.Verified,
					"Gravatar serves this profile for the hash of an address the report attributes to the account"),
			})
			ans.rows = append(ans.rows, accounts...)
		}
	}
	if unreadable > 0 {
		return done(len(addresses), fmt.Errorf("gravatar.com answered with %d profile(s) that could not be read", unreadable))
	}
	return done(len(addresses), nil)
}

// gravatarAddresses picks the addresses worth a lookup, the ones the account
// publishes itself first and then the most used.
//
// Every address in the report is one GitHub attributes to the account: its
// profile, its keys, and commits GitHub linked to it. Addresses of co-authors
// never enter that list. What is left out here is what cannot have a profile
// of the account's own: GitHub's privacy addresses, no-reply addresses that
// many people commit under, and the name of a machine.
func gravatarAddresses(emails []model.Email) []string {
	type candidate struct {
		address   string
		published bool
	}
	var picked []candidate
	seen := make(map[string]bool)
	for _, em := range emails {
		address := emailNormalise(em.Address)
		if address == "" || em.NoReply || seen[address] || !gravatarCouldHold(address) {
			continue
		}
		seen[address] = true
		picked = append(picked, candidate{address, em.Prov.Confidence == model.Verified})
	}
	// Stable, so the order the report holds them in, most used first,
	// decides among equals.
	sort.SliceStable(picked, func(i, j int) bool { return picked[i].published && !picked[j].published })
	out := make([]string, 0, len(picked))
	for _, c := range picked {
		out = append(out, c.address)
	}
	return out
}

// gravatarCouldHold reports whether an address could be one a person
// registered a profile with.
func gravatarCouldHold(address string) bool {
	local, domain, ok := strings.Cut(address, "@")
	if !ok || local == "" || !strings.Contains(domain, ".") || strings.ContainsAny(address, " \t\r\n<>") {
		return false
	}
	for _, marker := range []string{"noreply", "no-reply", "donotreply", "do-not-reply"} {
		if strings.Contains(local, marker) || strings.Contains(domain, marker) {
			return false
		}
	}
	// A machine's own name, as git fills it in when nobody configured one.
	return !strings.HasSuffix(domain, ".local") && !strings.HasSuffix(domain, ".localdomain")
}

// planHasCollector reports whether a collector is part of this scan, run now
// or carried over from a saved one. It is how "found nothing" is told from
// "was never looked for" when a collector reads what another one gathered.
func planHasCollector(t *Task, name string) bool {
	plan := t.Report().Plan
	if plan == nil {
		return false
	}
	for _, c := range plan.Collectors {
		if c == name {
			return true
		}
	}
	return false
}

// textLinksGitHubAccount reports whether free text links the GitHub page of
// an account or something under it. The name has to end where the account's
// does and the host has to be GitHub's own, so that github.com/target-other,
// gist.github.com/target and notgithub.com/target are all somebody else.
func textLinksGitHubAccount(text, login string) bool {
	lower, want := strings.ToLower(text), strings.ToLower(login)
	const host = "github.com/"
	isName := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-'
	}
	for from := 0; ; {
		i := strings.Index(lower[from:], host)
		if i < 0 {
			return false
		}
		at := from + i
		from = at + len(host)

		// What stands before the host decides whether it is the host: a
		// letter or a dot makes it part of a longer name, and a single
		// slash puts it in the path of some other site.
		before := strings.TrimSuffix(lower[:at], "www.")
		if n := len(before); n > 0 {
			last := before[n-1]
			if isName(last) || last == '.' || last == '@' || (last == '/' && !strings.HasSuffix(before, "//")) {
				continue
			}
		}
		end := from
		for end < len(lower) && isName(lower[end]) {
			end++
		}
		if lower[from:end] == want && want != "" {
			return true
		}
	}
}

// elsewhereWebURL keeps an address read from a service only when it is a
// plain web address. It is recorded for the reader and never fetched.
func elsewhereWebURL(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || len(raw) > 500 {
		return ""
	}
	return raw
}

// elsewhereClip folds free text onto one line and cuts it to n characters.
func elsewhereClip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// elsewhereLabel is "label: value", or nothing when there is no value.
func elsewhereLabel(label, value string) string {
	if value = strings.TrimSpace(value); value == "" {
		return ""
	}
	return label + ": " + value
}

// elsewhereJoin joins the parts that have something in them.
func elsewhereJoin(parts ...string) string {
	kept := parts[:0:0]
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "; ")
}
