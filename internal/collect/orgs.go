package collect

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// Orgs maps the target's organizational footprint.
//
// GET /users/{login}/orgs only ever lists memberships the member chose to make
// public, and the default on GitHub is private. The listing is therefore a
// floor, never a complete answer, which is why MergeInferredOrgs exists.
type Orgs struct{}

// Name identifies this collector in warnings and progress output.
func (Orgs) Name() string { return "orgs" }

// orgListPayload mirrors one entry of GET /users/{login}/orgs. The list form
// is deliberately thin: it carries no name, blog or location.
type orgListPayload struct {
	Login       string `json:"login"`
	Description string `json:"description"`
}

// orgDetailPayload mirrors GET /orgs/{org}, which is where the useful fields
// live. Email is frequently a real, monitored address and is one of the better
// pivots this tool produces.
type orgDetailPayload struct {
	Login       string `json:"login"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Blog        string `json:"blog"`
	Location    string `json:"location"`
	Email       string `json:"email"`
	PublicRepos int    `json:"public_repos"`
}

// orgRepoPayload mirrors one entry of GET /orgs/{org}/repos.
type orgRepoPayload struct {
	ID          int64    `json:"id"`
	FullName    string   `json:"full_name"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Homepage    string   `json:"homepage"`
	Private     bool     `json:"private"`
	Fork        bool     `json:"fork"`
	Archived    bool     `json:"archived"`
	Disabled    bool     `json:"disabled"`
	Stars       int      `json:"stargazers_count"`
	Watchers    int      `json:"watchers_count"`
	Forks       int      `json:"forks_count"`
	OpenIssues  int      `json:"open_issues_count"`
	SizeKB      int      `json:"size"`
	Language    string   `json:"language"`
	Topics      []string `json:"topics"`
	Owner       struct {
		Login string `json:"login"`
	} `json:"owner"`
	License       *licensePayload `json:"license"`
	DefaultBranch string          `json:"default_branch"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
	PushedAt      time.Time       `json:"pushed_at"`
}

// Collect lists public memberships, enriches each one, and optionally pulls
// every organization's repository inventory.
func (o Orgs) Collect(ctx context.Context, t *Task) error {
	login := url.PathEscape(t.Target)
	listPath := "/users/" + login + "/orgs"

	t.Say(o.Name(), "listing public organization memberships")
	listed, _, err := readList[orgListPayload](ctx, t, o.Name(), "the list of public organizations", listPath, 0)
	if err != nil {
		return fmt.Errorf("orgs: cannot list %s: %w", listPath, err)
	}
	if len(listed) == 0 {
		// An empty list is ambiguous: it means "none public", not "none".
		t.Note(o.Name(), "no public organization memberships: GitHub hides private memberships by default, so this is a floor and not a count")
		return nil
	}

	orgs := make([]model.Org, 0, len(listed))
	for _, entry := range listed {
		if entry.Login == "" {
			continue
		}
		org := model.Org{
			Login:       entry.Login,
			Description: entry.Description,
			Membership:  "public",
			Prov:        Prov("GET "+listPath, model.Verified, "membership is publicised by the target"),
		}
		o.enrich(ctx, t, &org)
		if t.Opts.OrgRepos {
			o.collectOrgRepos(ctx, t, &org)
		}
		orgs = append(orgs, org)
	}
	t.AddOrgs(orgs...)
	t.Say(o.Name(), "%d public organization(s)", len(orgs))

	if !t.Opts.OrgRepos {
		t.Warn(o.Name(), "org repository inventories skipped: OrgRepos is off, so org repo counts read 0")
	}
	return nil
}

// enrich upgrades a thin list entry with the full organization record. A
// failure here is cosmetic, so the thin record survives.
func (o Orgs) enrich(ctx context.Context, t *Task, org *model.Org) {
	path := "/orgs/" + url.PathEscape(org.Login)
	var d orgDetailPayload
	if err := t.Client.GetJSON(ctx, path, &d); err != nil {
		t.Warn(o.Name(), "org detail unavailable for %s (%s): %v", org.Login, path, err)
		return
	}
	org.Name = d.Name
	if d.Description != "" {
		org.Description = d.Description
	}
	org.Blog = d.Blog
	org.Location = d.Location
	org.Email = d.Email
	org.PublicRepos = d.PublicRepos
	org.Prov = Prov("GET "+path, model.Verified, "membership is publicised by the target, record enriched from the organization endpoint")
}

// collectOrgRepos pulls the organization's full repository inventory and files
// it under the "org" relation.
//
// type=public is deliberate, and it is a correctness decision rather than a
// performance one.
//
// This endpoint answers relative to the CALLER. Measured on 2026-12-11 with a
// token holding repo and read:org: /orgs/{org}/repos?type=all returned 27 of
// 27 repositories as private, because the token holder is a member of that
// organization. Those repositories would have landed in the report looking
// exactly like public findings.
//
// That is backwards. This tool measures a target's PUBLIC exposure, so the
// answer must not change depending on who happens to be running the scan. A
// private repository is also not the target's exposure to report on, it is
// somebody else's confidential data.
func (o Orgs) collectOrgRepos(ctx context.Context, t *Task, org *model.Org) {
	path := "/orgs/" + url.PathEscape(org.Login) + "/repos?type=public"
	raw, _, err := readList[orgRepoPayload](ctx, t, o.Name(), "repositories of "+org.Login, path, 0)
	if err != nil {
		t.Warn(o.Name(), "org repo listing incomplete for %s (%s): %v", org.Login, path, err)
		return
	}
	if len(raw) == 0 {
		return
	}
	repos := make([]model.Repo, 0, len(raw))
	var dropped int
	for _, r := range raw {
		// Belt and braces behind type=public: if GitHub ever hands back a
		// private repository, drop it rather than publish it.
		if r.Private {
			dropped++
			continue
		}
		repos = append(repos, model.Repo{
			ID:            r.ID,
			FullName:      r.FullName,
			Owner:         r.Owner.Login,
			Name:          r.Name,
			Description:   r.Description,
			Homepage:      r.Homepage,
			Private:       r.Private,
			Fork:          r.Fork,
			Archived:      r.Archived,
			Disabled:      r.Disabled,
			Stars:         r.Stars,
			Watchers:      intPtr(r.Watchers),
			Forks:         r.Forks,
			OpenIssues:    intPtr(r.OpenIssues),
			SizeKB:        r.SizeKB,
			Language:      r.Language,
			Topics:        r.Topics,
			License:       spdxOf(r.License),
			DefaultBranch: r.DefaultBranch,
			CreatedAt:     r.CreatedAt,
			UpdatedAt:     r.UpdatedAt,
			PushedAt:      r.PushedAt,
			Relation:      "org",
			Prov:          Prov("GET /orgs/"+org.Login+"/repos", model.Verified, "repository of an organization the target publicly belongs to"),
		})
	}
	if dropped > 0 {
		t.Withheld(o.Name(), "dropped %d private repository/repositories from %s: they are visible only because the scanning token is a member of that organization, and they are not the target's public exposure", dropped, org.Login)
	}
	org.RepoCount = len(repos)
	t.AddRepos(repos...)
	t.Say(o.Name(), "%s: %d public repositories", org.Login, len(repos))
}

// spdxOf flattens the nullable license object into its SPDX identifier.
func spdxOf(lic *licensePayload) string {
	if lic == nil {
		return ""
	}
	return lic.SPDXID
}

// MergeInferredOrgs is the highest value inference in this tool.
//
// GitHub makes organization membership private by default, so an account can
// commit into an org every working day for years while GET /users/{u}/orgs
// returns nothing. The commit trail is the leak: the owner half of every
// repository the target contributed to is an account they had write access to
// or at least an accepted pull request in, and any owner that never appears in
// the public membership list is a relationship the target did not choose to
// publish.
//
// The runner calls this after the contributions collector has filled
// RepoContribs, because that data does not exist while Orgs.Collect runs.
// It makes no API calls: it only joins two things already in the report.
func MergeInferredOrgs(t *Task) {
	const collector = "orgs"

	contribs := t.SnapshotRepoContribs()
	if len(contribs) == 0 {
		return
	}

	known := make(map[string]struct{})
	for _, o := range t.SnapshotOrgs() {
		known[strings.ToLower(o.Login)] = struct{}{}
	}
	target := strings.ToLower(t.Target)

	// repos per candidate owner, kept as a set so a multi year contribution
	// history does not count the same repository once per year.
	seen := make(map[string]map[string]struct{})
	// order preserves first sighting so the output is not map ordered.
	var order []string
	forksSkipped := 0
	people := make(map[string]struct{})

	for _, rc := range contribs {
		owner, _, ok := splitRepo(rc.Repo)
		if !ok {
			continue
		}
		lower := strings.ToLower(owner)
		if lower == target {
			continue
		}
		if _, dup := known[lower]; dup {
			continue
		}
		// Fork pollution is the reason the dedupe package exists. A commit
		// reachable through somebody else's fork says nothing about who the
		// target works with, and treating fork owners as colleagues would bury
		// the real finding under noise.
		if rc.IsFork {
			forksSkipped++
			continue
		}
		if rc.Owned {
			continue
		}
		// An owner GitHub types as a User is a person, not an organization.
		// Committing into somebody's personal repository is a relationship
		// with that person, and listing them under organizations the target
		// "quietly works inside" would be a false statement about both of
		// them. Only an owner typed Organization, or one whose type the
		// source did not report, is a candidate here.
		if strings.EqualFold(rc.OwnerType, "User") {
			people[lower] = struct{}{}
			continue
		}
		if seen[lower] == nil {
			seen[lower] = make(map[string]struct{})
			order = append(order, owner)
		}
		seen[lower][strings.ToLower(rc.Repo)] = struct{}{}
	}

	if len(people) > 0 {
		t.Say(collector, "%d repository owner(s) are personal accounts, so they are not treated as organizations", len(people))
	}
	if forksSkipped > 0 {
		t.Say(collector, "ignored %d fork contribution(s) while inferring hidden memberships", forksSkipped)
	}
	if len(order) == 0 {
		return
	}

	sort.Slice(order, func(i, j int) bool {
		li, lj := strings.ToLower(order[i]), strings.ToLower(order[j])
		if len(seen[li]) != len(seen[lj]) {
			return len(seen[li]) > len(seen[lj])
		}
		return li < lj
	})

	out := make([]model.Org, 0, len(order))
	for _, owner := range order {
		n := len(seen[strings.ToLower(owner)])
		out = append(out, model.Org{
			Login:      owner,
			Membership: "inferred",
			RepoCount:  n,
			Prov: Prov(
				"derived from repository contributions",
				model.Inferred,
				fmt.Sprintf(
					"the target commits into %d non fork repository(ies) under %s but %s is absent from their public organization list: "+
						"the membership is most likely private, and the alternative is that they contribute from outside the organization. "+
						"%s may also be an individual account rather than an organization, which this join cannot distinguish",
					n, owner, owner, owner,
				),
			),
		})
	}
	t.AddOrgs(out...)
	t.Say(collector, "inferred %d undeclared organization relationship(s)", len(out))
	t.Note(collector, "%d organization(s) were inferred from the commit trail rather than listed by GitHub: treat them as leads, not as confirmed memberships", len(out))
}

// splitRepo splits an "owner/name" identifier. Anything else is skipped rather
// than guessed at.
func splitRepo(full string) (owner, name string, ok bool) {
	i := strings.IndexByte(full, '/')
	if i <= 0 || i == len(full)-1 {
		return "", "", false
	}
	return full[:i], full[i+1:], true
}
