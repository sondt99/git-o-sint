package diff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

var (
	older = time.Date(2026, 11, 1, 9, 30, 0, 0, time.UTC)
	newer = time.Date(2026, 12, 1, 14, 5, 0, 0, time.UTC)
)

func stated() model.Provenance  { return model.Provenance{Confidence: model.Verified} }
func guessed() model.Provenance { return model.Provenance{Confidence: model.Inferred} }

// fullScan is a report a complete scan could have produced: every section
// holds something and no collector warned. Each call builds a fresh one, so a
// test can bend one side without touching the other.
func fullScan(at time.Time) *model.Report {
	created := time.Date(2020, 3, 4, 12, 0, 0, 0, time.UTC)
	return &model.Report{
		Target:     "target",
		StartedAt:  at,
		FinishedAt: at.Add(3 * time.Minute),
		Tool:       "gosint",
		Profile:    &model.Profile{Login: "target", ID: 1001},
		Repos: []model.Repo{
			{FullName: "target/alpha", Relation: "owned", CreatedAt: created, Prov: stated()},
			{FullName: "target/beta", Relation: "owned", CreatedAt: created, Prov: stated()},
			{FullName: "acme-corp/platform", Relation: "org", CreatedAt: created, Prov: stated()},
		},
		Orgs: []model.Org{
			{Login: "acme-corp", Membership: "public", RepoCount: 1, Prov: stated()},
			{Login: "octo-labs", Membership: "inferred", RepoCount: 1, Prov: guessed()},
		},
		RepoContribs: []model.RepoContribution{{Repo: "octo-labs/engine", Year: 2026, Commits: 12}},
		Contribs: []model.ContribYear{
			{Year: 2025, Commits: 300, PRs: 20, Reviews: 5, PrivateContributions: 10},
			{Year: 2026, Commits: 120, PRs: 8, Reviews: 2, PrivateContributions: 4},
		},
		Commits:    []model.Commit{{SHA: "c0ffee", Repo: "target/alpha"}},
		PRs:        []model.PullRequest{{Repo: "octo-labs/engine", Number: 7}},
		Advisories: []model.Advisory{{GHSAID: "GHSA-aaaa-bbbb-cccc", Severity: "high", Summary: "example flaw", Prov: stated()}},
		Emails: []model.Email{{
			Address: "user@example.com", Count: 3,
			Sources: []model.EmailSource{{Kind: "commit", Ref: "target/alpha"}}, Prov: guessed(),
		}},
		Identities: []model.Identity{{Login: "target-alt", Pivot: "email", Via: "user@example.com", Prov: stated()}},
		Keys:       []model.Key{{Kind: "gpg", Fingerprint: "AAAABBBBCCCCDDDD", Prov: stated()}},
		Relations: []model.Relation{
			{Login: "a-friend", Rank: 1, Score: 22, Band: "moderate", Prov: stated()},
			{Login: "octocat", Rank: 2, Score: 10, Band: "weak", Prov: stated()},
		},
		Stats: []model.Stat{
			{Label: "Followers", Value: 10, Collector: "profile"},
			{Label: "Owned repos", Value: 2, Collector: "repos"},
			{Label: "Email addresses", Value: 1, Collector: "emails"},
			{Label: "Alternate identities", Value: 1, Collector: "emails"},
		},
	}
}

// pair is the same account scanned twice with nothing changed in between.
func pair() (from, to *model.Report) { return fullScan(older), fullScan(newer) }

func warn(r *model.Report, collector, msg string) {
	r.Warnings = append(r.Warnings, model.Warning{Collector: collector, Message: msg})
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// caveatFor finds the first caveat about a section. An empty section asks for
// the first caveat about a scan as a whole.
func caveatFor(res Result, section string) *Caveat {
	for i := range res.Caveats {
		about := res.Caveats[i].About
		if (section == "" && len(about) == 0) || contains(about, section) {
			return &res.Caveats[i]
		}
	}
	return nil
}

func statusOf(res Result, section string) string {
	for _, s := range res.Sections {
		if s.ID == section {
			return s.Status
		}
	}
	return ""
}

func markdown(t *testing.T, res Result) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Markdown(&buf, res); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func repoNames(refs []RepoRef) []string {
	out := []string{}
	for _, r := range refs {
		out = append(out, r.FullName)
	}
	return out
}

func orgLogins(refs []OrgRef) []string {
	out := []string{}
	for _, r := range refs {
		out = append(out, r.Login)
	}
	return out
}

func lastLine(doc string) string {
	all := strings.Split(strings.TrimRight(doc, "\n"), "\n")
	return all[len(all)-1]
}

func TestIdenticalScansClaimNothing(t *testing.T) {
	from, to := pair()
	res := Compare(from, to)

	if res.Changed() {
		t.Errorf("two scans holding the same records were reported as changed: %+v", res.Sections)
	}
	if len(res.Caveats) != 0 {
		t.Errorf("two complete scans produced caveats: %+v", res.Caveats)
	}
	want := []string{
		"owned repositories", "organization repositories",
		"publicly listed organizations", "inferred organizations",
		"advisories", "email addresses", "other accounts", "published keys",
		"relationships", "contributions by year", "counters",
	}
	if got := res.Identical(); !reflect.DeepEqual(got, want) {
		t.Errorf("identical sections = %v, want %v", got, want)
	}

	out := markdown(t, res)
	// Silence about a section has to be backed by the closing line, or a
	// reader cannot tell "unchanged" from "never looked at".
	if got, want := lastLine(out), "Compared and found identical: "+strings.Join(want, ", ")+"."; got != want {
		t.Errorf("closing line = %q, want %q", got, want)
	}
	for _, heading := range []string{
		"## Read this first", "## Repositories", "## Organizations", "## Advisories", "## Email addresses",
		"## Other accounts", "## Published keys", "## Relationships", "## Contributions by year", "## Counters",
	} {
		if strings.Contains(out, heading) {
			t.Errorf("an unchanged comparison still printed %q", heading)
		}
	}
}

func TestRepositoriesAddedAndRemovedInKeyOrder(t *testing.T) {
	from, to := pair()
	from.Repos = append(from.Repos,
		model.Repo{FullName: "target/zeta", Relation: "owned"},
		model.Repo{FullName: "Target/Gamma", Relation: "owned"})
	to.Repos = append([]model.Repo{
		{FullName: "target/omega", Relation: "owned"},
		{FullName: "target/Delta", Relation: "owned", CreatedAt: time.Date(2026, 11, 20, 23, 59, 0, 0, time.UTC)},
	}, to.Repos...)
	// The same repository spelled with another case is still the same one.
	to.Repos[2].FullName = "Target/Alpha"

	res := Compare(from, to)
	if got, want := repoNames(res.Repos.Added), []string{"target/Delta", "target/omega"}; !reflect.DeepEqual(got, want) {
		t.Errorf("added = %v, want %v", got, want)
	}
	if got, want := repoNames(res.Repos.Removed), []string{"Target/Gamma", "target/zeta"}; !reflect.DeepEqual(got, want) {
		t.Errorf("removed = %v, want %v", got, want)
	}
	if got := statusOf(res, "repositories.owned"); got != StatusChanged {
		t.Errorf("owned repositories verdict = %q, want %q", got, StatusChanged)
	}

	// The order a scan happened to list its records in must not reach the output.
	for _, r := range []*model.Report{from, to} {
		for i, j := 0, len(r.Repos)-1; i < j; i, j = i+1, j-1 {
			r.Repos[i], r.Repos[j] = r.Repos[j], r.Repos[i]
		}
	}
	if again := Compare(from, to); !reflect.DeepEqual(res.Repos, again.Repos) {
		t.Errorf("the result followed the input order:\n first %v\nsecond %v", res.Repos, again.Repos)
	}

	out := markdown(t, res)
	if !strings.Contains(out, "**No longer visible: 2.** That can mean deleted, renamed, transferred or made private.") {
		t.Errorf("a repository that left the report has to be called no longer visible, with every cause it can have:\n%s", out)
	}
	if !strings.Contains(out, "- target/Delta (owned, created 2026-11-20)") {
		t.Errorf("an added repository should carry its creation date as YYYY-MM-DD:\n%s", out)
	}
}

func TestRepositoryNamedByContributionsIsNeitherNewNorGone(t *testing.T) {
	from, to := pair()
	// The newer inventory was cut short, but the newer scan still counted
	// commits in target/beta, so the repository plainly still exists.
	to.Repos = []model.Repo{to.Repos[0], to.Repos[2]}
	to.RepoContribs = append(to.RepoContribs, model.RepoContribution{Repo: "Target/Beta", Year: 2026, Commits: 3})
	// The older scan knew octo-labs/engine as a contribution row. The newer
	// one, run with no token, lists it as a repository found by commit search.
	to.Repos = append(to.Repos, model.Repo{FullName: "octo-labs/engine", Relation: "contributed", Partial: true})

	res := Compare(from, to)
	if n := len(res.Repos.Added) + len(res.Repos.Removed); n != 0 {
		t.Errorf("repositories both scans saw were reported as changed: added %v, removed %v",
			repoNames(res.Repos.Added), repoNames(res.Repos.Removed))
	}

	// The other way round: a scan with no token found two repositories by
	// commit search, and a full scan later names only one of them in its
	// contribution rows. A full scan never lists repositories that way, and
	// its commits collector nearly always has something to say, yet neither
	// makes it a scan that skipped them: it holds the rows, and the rows are
	// what decide.
	from, to = pair()
	from.Repos = append(from.Repos,
		model.Repo{FullName: "octo-labs/engine", Relation: "contributed", Partial: true},
		model.Repo{FullName: "octo-labs/retired", Relation: "contributed", Partial: true})
	warn(to, "commits", "walked the 25 most active repositories commit by commit, 12 others were not walked")
	res = Compare(from, to)
	if got, want := repoNames(res.Repos.Removed), []string{"octo-labs/retired"}; !reflect.DeepEqual(got, want) {
		t.Errorf("removed = %v, want %v", got, want)
	}
	if cav := caveatFor(res, "repositories.contributed"); cav != nil {
		t.Errorf("a scan holding contribution rows was treated as not having looked: %q", cav.Text)
	}

	// With no rows either, the newer scan has nothing to hold against the
	// older list, and nothing is claimed.
	to.RepoContribs = nil
	res = Compare(from, to)
	if len(res.Repos.Removed) != 0 || caveatFor(res, "repositories.contributed") == nil {
		t.Errorf("removed = %v with caveats %+v, want no claim and a caveat", repoNames(res.Repos.Removed), res.Caveats)
	}
}

func TestOrganizationMembershipChange(t *testing.T) {
	from, to := pair()
	to.Orgs[1].Membership = "public"

	res := Compare(from, to)
	want := []MembershipChange{{Login: "octo-labs", From: "inferred", To: "public"}}
	if !reflect.DeepEqual(res.Orgs.MembershipChanged, want) {
		t.Errorf("membership changes = %+v, want %+v", res.Orgs.MembershipChanged, want)
	}
	if n := len(res.Orgs.Added) + len(res.Orgs.Removed) + len(res.Orgs.NewlyInferred); n != 0 {
		t.Errorf("an organization both scans saw was also reported as added or removed: %+v", res.Orgs)
	}
	if out := markdown(t, res); !strings.Contains(out, "- octo-labs: inferred to public") {
		t.Errorf("the membership change is missing from the Markdown:\n%s", out)
	}
}

func TestNewlyInferredOrganizationIsFlaggedApart(t *testing.T) {
	from, to := pair()
	to.Orgs = append(to.Orgs,
		model.Org{Login: "open-club", Membership: "public", Prov: stated()},
		model.Org{Login: "new-employer", Membership: "inferred", RepoCount: 3, Prov: guessed()})
	to.RepoContribs = append(to.RepoContribs, model.RepoContribution{Repo: "new-employer/core", Year: 2026, Commits: 30})

	res := Compare(from, to)
	if got, want := orgLogins(res.Orgs.NewlyInferred), []string{"new-employer"}; !reflect.DeepEqual(got, want) {
		t.Errorf("newly inferred = %v, want %v", got, want)
	}
	if got, want := orgLogins(res.Orgs.Added), []string{"open-club"}; !reflect.DeepEqual(got, want) {
		t.Errorf("newly listed = %v, want %v", got, want)
	}
	out := markdown(t, res)
	inferredAt, listedAt := strings.Index(out, "**Newly inferred: 1.**"), strings.Index(out, "**Newly listed: 1.**")
	if inferredAt < 0 || listedAt < 0 || inferredAt > listedAt {
		t.Errorf("a newly inferred organization is the finding that matters and has to lead the section:\n%s", out)
	}
	if !strings.Contains(out, "- new-employer (commits into 3 repositories there)") {
		t.Errorf("the inferred organization should say what it was inferred from:\n%s", out)
	}
}

func TestInferredOrganizationsNeedAContributionTrail(t *testing.T) {
	from, to := pair()
	// A scan run with the contributions collector skipped leaves no warning
	// behind. All it leaves is the absence of the rows organizations are
	// inferred from.
	from.Orgs = from.Orgs[:1]
	from.RepoContribs = nil

	res := Compare(from, to)
	if len(res.Orgs.NewlyInferred) != 0 {
		t.Errorf("%v reported as newly inferred, although the older scan had nothing to infer an organization from",
			orgLogins(res.Orgs.NewlyInferred))
	}
	cav := caveatFor(res, "organizations.inferred")
	if cav == nil || !strings.Contains(cav.Text, "in the older scan (it holds no per repository contributions to infer them from)") {
		t.Errorf("the reader was not told why inferred organizations were left alone: %+v", res.Caveats)
	}
	if got := statusOf(res, "organizations.inferred"); got != StatusNotCompared {
		t.Errorf("inferred organizations verdict = %q, want %q", got, StatusNotCompared)
	}

	// With the rows there and still nothing inferred, the older scan did look,
	// and the same organization is now a finding.
	from.RepoContribs = []model.RepoContribution{{Repo: "target/alpha", Year: 2026, Commits: 40, Owned: true}}
	res = Compare(from, to)
	if got, want := orgLogins(res.Orgs.NewlyInferred), []string{"octo-labs"}; !reflect.DeepEqual(got, want) {
		t.Errorf("newly inferred = %v, want %v", got, want)
	}
}

func TestMembershipChangeNeedsThePublicListOnBothSides(t *testing.T) {
	from, to := pair()
	// When the public list cannot be read, every organization the commit
	// trail shows falls back to inferred. That is the scan failing, not the
	// account hiding its memberships.
	to.Orgs = []model.Org{
		{Login: "acme-corp", Membership: "inferred", Prov: guessed()},
		{Login: "octo-labs", Membership: "inferred", Prov: guessed()},
	}
	warn(to, "orgs", "collector failed: rate limit exceeded")

	res := Compare(from, to)
	if len(res.Orgs.MembershipChanged) != 0 {
		t.Errorf("a failed listing was reported as a membership going private: %+v", res.Orgs.MembershipChanged)
	}
	if caveatFor(res, "organizations.listed") == nil {
		t.Errorf("no caveat for the public list the newer scan could not read: %+v", res.Caveats)
	}
}

func TestRelationEntrantsDropoutsAndMoves(t *testing.T) {
	from, to := pair()
	// The older record predates the strength label being stored. Its score
	// still puts it in the weak band, which must not read as a band change.
	from.Relations[1].Band = ""
	to.Relations = []model.Relation{
		{Login: "OctoCat", Score: 45, Band: "strong", Prov: stated()},
		{Login: "newcomer", Score: 12, Band: "weak", Prov: guessed()},
	}

	res := Compare(from, to)
	wantMoves := []RelationMove{{Login: "OctoCat", FromScore: 10, ToScore: 45, Change: 35, FromBand: "weak", ToBand: "strong"}}
	if !reflect.DeepEqual(res.Relations.Moves, wantMoves) {
		t.Errorf("moves = %+v, want %+v", res.Relations.Moves, wantMoves)
	}
	wantIn := []RelationRef{{Login: "newcomer", Score: 12, Band: "weak", Inferred: true}}
	if !reflect.DeepEqual(res.Relations.Entered, wantIn) {
		t.Errorf("entered = %+v, want %+v", res.Relations.Entered, wantIn)
	}
	wantOut := []RelationRef{{Login: "a-friend", Score: 22, Band: "moderate"}}
	if !reflect.DeepEqual(res.Relations.Dropped, wantOut) {
		t.Errorf("dropped = %+v, want %+v", res.Relations.Dropped, wantOut)
	}

	out := markdown(t, res)
	for _, want := range []string{
		"| OctoCat | 10 to 45 | +35 | weak to strong |",
		"- newcomer: score 12, weak, inferred",
		"- a-friend: score 22, moderate",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Markdown is missing %q:\n%s", want, out)
		}
	}

	// A score that did not move and a label that was only missing is no move.
	from, to = pair()
	from.Relations[0].Band, from.Relations[1].Band = "", ""
	if res := Compare(from, to); len(res.Relations.Moves) != 0 || statusOf(res, "relations") != StatusIdentical {
		t.Errorf("records stored without a strength label were reported as moved: %+v", res.Relations.Moves)
	}
}

func TestRelationMovesAreCappedAtTwenty(t *testing.T) {
	from, to := pair()
	from.Relations, to.Relations = nil, nil
	for i := 1; i <= 25; i++ {
		login := fmt.Sprintf("peer-%02d", i)
		from.Relations = append(from.Relations, model.Relation{Login: login, Score: 10})
		to.Relations = append(to.Relations, model.Relation{Login: login, Score: 10 + float64(i)})
	}
	// The largest move is a fall, to prove the cut is made on the size of a
	// change and not on its sign.
	from.Relations[0].Score = 60

	res := Compare(from, to)
	moves := res.Relations.Moves
	if len(moves) != MaxRelationMoves || res.Relations.MoreMoves != 5 {
		t.Fatalf("got %d moves and %d more, want %d and 5", len(moves), res.Relations.MoreMoves, MaxRelationMoves)
	}
	if moves[0].Login != "peer-01" || moves[0].Change != -49 {
		t.Errorf("first move = %s %+v, want peer-01 falling by 49", moves[0].Login, moves[0].Change)
	}
	if moves[1].Login != "peer-25" || moves[19].Login != "peer-07" {
		t.Errorf("moves run from %s to %s after the first, want peer-25 down to peer-07", moves[1].Login, moves[19].Login)
	}
	if out := markdown(t, res); !strings.Contains(out, "5 more accounts moved by less and are not listed.") {
		t.Errorf("the Markdown does not say how many moves were left out:\n%s", out)
	}
}

// TestEmptySectionIsOnlyARemovalWhenTheScanSaysNothing is the reason this
// package exists. A section that held records and now holds none looks the
// same in a stored report whether the account changed or the scan did. The
// only thing that tells them apart is whether the collector behind the
// section said it fell short.
func TestEmptySectionIsOnlyARemovalWhenTheScanSaysNothing(t *testing.T) {
	without := func(repos []model.Repo, relation string) []model.Repo {
		var out []model.Repo
		for _, r := range repos {
			if r.Relation != relation {
				out = append(out, r)
			}
		}
		return out
	}
	cases := []struct {
		section   string
		collector string
		empty     func(r *model.Report)
		removed   func(Result) int
	}{
		{"repositories.owned", "repos",
			func(r *model.Report) { r.Repos = without(r.Repos, "owned") },
			func(res Result) int { return len(res.Repos.Removed) }},
		{"repositories.org", "orgs",
			func(r *model.Report) { r.Repos = without(r.Repos, "org") },
			func(res Result) int { return len(res.Repos.Removed) }},
		{"organizations.listed", "orgs",
			func(r *model.Report) { r.Orgs = r.Orgs[1:] },
			func(res Result) int { return len(res.Orgs.Removed) }},
		{"organizations.inferred", "contribs",
			func(r *model.Report) { r.Orgs = r.Orgs[:1] },
			func(res Result) int { return len(res.Orgs.Removed) }},
		{"advisories", "advisories",
			func(r *model.Report) { r.Advisories = nil },
			func(res Result) int { return len(res.Advisories.Removed) }},
		{"emails", "emails",
			func(r *model.Report) { r.Emails = nil },
			func(res Result) int { return len(res.Emails.Removed) }},
		{"identities", "emails",
			func(r *model.Report) { r.Identities = nil },
			func(res Result) int { return len(res.Identities.Removed) }},
		{"keys", "profile",
			func(r *model.Report) { r.Keys = nil },
			func(res Result) int { return len(res.Keys.Removed) }},
		{"relations", "relations",
			func(r *model.Report) { r.Relations = nil },
			func(res Result) int { return len(res.Relations.Dropped) }},
	}
	for _, c := range cases {
		t.Run(c.section+" with a warning from "+c.collector, func(t *testing.T) {
			from, to := pair()
			c.empty(to)
			warn(to, c.collector, "collector failed: rate limit exceeded")

			res := Compare(from, to)
			if n := c.removed(res); n != 0 {
				t.Errorf("%d record(s) reported as gone, although the %s collector said it fell short", n, c.collector)
			}
			cav := caveatFor(res, c.section)
			if cav == nil {
				t.Fatalf("no caveat for a section the newer scan did not collect: %+v", res.Caveats)
			}
			if !strings.Contains(cav.Text, "were not collected in the newer scan (the "+c.collector+" collector reported a gap)") {
				t.Errorf("caveat does not say which scan fell short and why: %q", cav.Text)
			}
			if want := []string{"newer scan, " + c.collector + ": collector failed: rate limit exceeded"}; !reflect.DeepEqual(cav.Evidence, want) {
				t.Errorf("caveat evidence = %q, want %q", cav.Evidence, want)
			}
			if got := statusOf(res, c.section); got != StatusNotCompared {
				t.Errorf("verdict = %q, want %q", got, StatusNotCompared)
			}
			for _, other := range res.Caveats {
				if strings.HasPrefix(other.Text, "The two scans did not report the same gaps") {
					t.Errorf("the warning already quoted under its section was reported a second time: %+v", other)
				}
			}
		})
		t.Run(c.section+" with no warning", func(t *testing.T) {
			from, to := pair()
			c.empty(to)

			res := Compare(from, to)
			if c.removed(res) == 0 {
				t.Errorf("nothing reported as gone, although the newer scan ran clean and found the section empty")
			}
			if cav := caveatFor(res, c.section); cav != nil {
				t.Errorf("a clean scan produced a caveat: %q", cav.Text)
			}
			if got := statusOf(res, c.section); got != StatusChanged {
				t.Errorf("verdict = %q, want %q", got, StatusChanged)
			}
		})
	}
}

func TestSectionMissingFromEitherScanIsWorded(t *testing.T) {
	const gap = "collector failed: rate limit exceeded"

	from, to := pair()
	to.Emails = nil
	warn(to, "emails", gap)
	res := Compare(from, to)
	if got, want := caveatFor(res, "emails").Text,
		"Email addresses were not collected in the newer scan (the emails collector reported a gap), so no additions or removals are claimed for them."; got != want {
		t.Errorf("caveat = %q\n  want %q", got, want)
	}

	// The same holds the other way round: records the older scan never
	// collected are not new just because the newer scan has them.
	from, to = pair()
	from.Emails = nil
	warn(from, "emails", gap)
	res = Compare(from, to)
	if len(res.Emails.Added) != 0 {
		t.Errorf("addresses the older scan never collected were reported as new: %+v", res.Emails.Added)
	}
	if got, want := caveatFor(res, "emails").Text,
		"Email addresses were not collected in the older scan (the emails collector reported a gap), so no additions or removals are claimed for them."; got != want {
		t.Errorf("caveat = %q\n  want %q", got, want)
	}

	from, to = pair()
	from.Emails, to.Emails = nil, nil
	warn(from, "emails", gap)
	warn(to, "emails", gap)
	res = Compare(from, to)
	if got, want := caveatFor(res, "emails").Text,
		"Email addresses were not collected in either scan (older: the emails collector reported a gap; newer: the emails collector reported a gap), so they were not compared."; got != want {
		t.Errorf("caveat = %q\n  want %q", got, want)
	}
	if contains(res.Identical(), "email addresses") {
		t.Errorf("a section neither scan collected was listed as compared and identical")
	}
}

func TestReducedScan(t *testing.T) {
	const noToken = "scanned with no GitHub token, on a reduced plan"

	for _, source := range []string{"runner", "hosted"} {
		from, to := pair()
		to.Identities, to.Keys = nil, nil
		to.Stats[0].Value = 12
		warn(to, source, noToken)

		res := Compare(from, to)
		if len(res.Identities.Removed)+len(res.Keys.Removed) != 0 {
			t.Errorf("%s: records a reduced scan never looked for were reported as gone", source)
		}
		// One reason, one caveat, however many sections it emptied.
		cav := caveatFor(res, "identities")
		if cav == nil || !reflect.DeepEqual(cav.About, []string{"identities", "keys"}) ||
			cav.Text != "Other accounts and published keys were not collected in the newer scan (it was a reduced scan), so nothing is claimed about them." {
			t.Errorf("%s: caveat for the sections the reduced scan left empty = %+v", source, cav)
		}
		// The profile collector did not say it fell short, so its counters
		// are as good as ever.
		if want := []CounterChange{{Collector: "profile", Label: "Followers", From: 10, To: 12, Change: 2}}; !reflect.DeepEqual(res.Counters, want) {
			t.Errorf("%s: counters = %+v, want %+v", source, res.Counters, want)
		}
		lead := res.Caveats[0]
		if !strings.HasPrefix(lead.Text, "The newer scan was a reduced one (1 warning from its runner or its hosted wrapper) and the older scan was not.") {
			t.Errorf("%s: the first thing said should be that one scan was reduced and the other was not: %+v", source, res.Caveats)
		}
		if want := []string{"newer scan, runner or hosted: " + noToken}; !reflect.DeepEqual(lead.Evidence, want) {
			t.Errorf("%s: evidence = %q, want %q", source, lead.Evidence, want)
		}
		if res.From.ReducedWarnings != 0 || res.To.ReducedWarnings != 1 {
			t.Errorf("%s: reduced warnings = %d and %d, want 0 and 1", source, res.From.ReducedWarnings, res.To.ReducedWarnings)
		}
	}

	from, to := pair()
	warn(from, "runner", noToken)
	warn(to, "runner", noToken)
	if cav := caveatFor(Compare(from, to), ""); cav == nil || !strings.HasPrefix(cav.Text, "Both scans were reduced ones") {
		t.Errorf("two scans reduced alike should still say they are samples: %+v", cav)
	}

	warn(to, "runner", "scan cancelled after 4 of 10 collectors")
	if cav := caveatFor(Compare(from, to), ""); cav == nil || !strings.Contains(cav.Text, "not in the same way (runner or hosted warnings: 1 in the older scan, 2 in the newer)") {
		t.Errorf("two scans reduced differently were not told apart: %+v", cav)
	}
}

func TestRoutineNotesAreNotGaps(t *testing.T) {
	// These are the warnings a scan files when it went exactly as planned.
	// The wording is copied from the collectors and the runner.
	const (
		noOrgs      = "no public organization memberships: GitHub hides private memberships by default, so this is a floor and not a count"
		inferredOrg = "1 organization(s) were inferred from the commit trail rather than listed by GitHub: treat them as leads, not as confirmed memberships"
		noCredits   = "no advisory credits found for target (parser verified against the unfiltered advisory index, which returned 25 ids)"
		privateKept = "3 private repository/repositories were kept out of this report. The token running the scan could see them"
		resumed     = "resumed a scan started at 2026-12-01 14:00 UTC: 4 of 10 collectors were reused from it"
		notResumed  = "a saved partial scan was not reused because it is more than a day old. Everything in this report was collected by this run"
	)

	// The account left its only public organization. The orgs collector says
	// the list is empty, which is the measurement, not a failure to measure.
	from, to := pair()
	to.Orgs = to.Orgs[1:]
	warn(to, "orgs", noOrgs)
	warn(to, "orgs", inferredOrg)
	res := Compare(from, to)
	if got, want := orgLogins(res.Orgs.Removed), []string{"acme-corp"}; !reflect.DeepEqual(got, want) {
		t.Errorf("removed organizations = %v, want %v: an empty public list is a finding", got, want)
	}
	if cav := caveatFor(res, "organizations.listed"); cav != nil {
		t.Errorf("a routine note was read as a gap: %q", cav.Text)
	}

	// Most accounts have no advisory credit, and the collector says so every
	// time. That must come out as compared and identical, and the first
	// credit must come out as a finding.
	from, to = pair()
	from.Advisories, to.Advisories = nil, nil
	warn(from, "advisories", noCredits)
	warn(to, "advisories", noCredits)
	res = Compare(from, to)
	if got := statusOf(res, "advisories"); got != StatusIdentical || len(res.Caveats) != 0 {
		t.Errorf("advisories verdict = %q with caveats %+v, want identical and none", got, res.Caveats)
	}
	to.Advisories = fullScan(newer).Advisories
	to.Warnings = nil
	if res = Compare(from, to); len(res.Advisories.Added) != 1 {
		t.Errorf("the first advisory credit was not reported: %+v, caveats %+v", res.Advisories, res.Caveats)
	}

	// A scan that kept private repositories out, or that was resumed, read
	// everything a full scan reads.
	from, to = pair()
	for _, msg := range []string{privateKept, resumed, notResumed} {
		warn(to, "runner", msg)
	}
	res = Compare(from, to)
	if res.To.ReducedWarnings != 0 || len(res.Caveats) != 0 {
		t.Errorf("a full scan was treated as reduced: %d reduced warnings, caveats %+v", res.To.ReducedWarnings, res.Caveats)
	}
}

// TestKindDecidesNotWording is what replaced a list of phrases. A warning
// says what kind it is, and that is what the comparison reads: a note keeps
// its section comparable however it is worded, and a gap suppresses the
// claim even when its text is the text of a well known note.
func TestKindDecidesNotWording(t *testing.T) {
	// The account lost its only advisory credit. The newer scan says so with
	// a note in words no version has used before.
	from, to := pair()
	to.Advisories = nil
	to.Warnings = append(to.Warnings, model.Warning{
		Collector: "advisories", Kind: model.KindNote,
		Message: "looked for credits, checked the parser, and there are none",
	})
	if res := Compare(from, to); len(res.Advisories.Removed) != 1 {
		t.Errorf("a note in new wording hid a real removal: removed %+v, caveats %+v", res.Advisories.Removed, res.Caveats)
	}

	// The same scan, but the collector says it fell short, in the exact
	// words of the old note. The kind wins and nothing is claimed.
	from, to = pair()
	to.Advisories = nil
	to.Warnings = append(to.Warnings, model.Warning{
		Collector: "advisories", Kind: model.KindGap,
		Message: "no advisory credits found for target (parser verified against the unfiltered advisory index, which returned 25 ids)",
	})
	if res := Compare(from, to); len(res.Advisories.Removed) != 0 {
		t.Errorf("a gap was read as a note because of its wording: removed %+v", res.Advisories.Removed)
	}

	// A withholding is not a gap either: private repositories kept out do
	// not make the repository list incomplete as a public record.
	from, to = pair()
	to.Repos = to.Repos[:2]
	to.Warnings = append(to.Warnings, model.Warning{
		Collector: "repos", Kind: model.KindWithheld, Message: "something was left out on purpose",
	})
	if res := Compare(from, to); len(res.Repos.Removed) != 1 {
		t.Errorf("a withholding hid a real removal: removed %+v", res.Repos.Removed)
	}
}

// TestStoredWarningsWithNoKindAreStillUnderstood covers reports written
// before a warning carried its kind. Those are judged by their wording, from
// a list that is frozen with the text it describes.
func TestStoredWarningsWithNoKindAreStillUnderstood(t *testing.T) {
	from, to := pair()
	to.Advisories = nil
	warn(to, "advisories", "no advisory credits found for target (parser verified against the unfiltered advisory index, which returned 25 ids)")
	if res := Compare(from, to); len(res.Advisories.Removed) != 1 {
		t.Errorf("an old note was read as a gap: removed %+v, caveats %+v", res.Advisories.Removed, res.Caveats)
	}

	from, to = pair()
	to.Advisories = nil
	warn(to, "advisories", "advisory search page 1 failed (HTTP 502), so the credit list may be short")
	if res := Compare(from, to); len(res.Advisories.Removed) != 0 {
		t.Errorf("an old gap was read as a note: removed %+v", res.Advisories.Removed)
	}
}

// TestDifferentOptionsAreACaveat checks the reader is told when the two
// scans were not run the same way, and is told nothing when they were or
// when it cannot be known.
func TestDifferentOptionsAreACaveat(t *testing.T) {
	plan := func(options string) *model.Plan {
		return &model.Plan{Collectors: []string{"profile"}, Options: json.RawMessage(options)}
	}
	about := func(res Result) string {
		for _, c := range res.Caveats {
			if strings.Contains(c.Text, "different options") {
				return c.Text
			}
		}
		return ""
	}

	from, to := pair()
	from.Plan, to.Plan = plan(`{"commit_repos":25,"deep":true,"star_pages":5}`), plan(`{"commit_repos":3,"deep":false,"star_pages":5}`)
	text := about(Compare(from, to))
	for _, want := range []string{"commit_repos was 25 and is 3", "deep was true and is false"} {
		if !strings.Contains(text, want) {
			t.Errorf("the caveat does not say %q: %q", want, text)
		}
	}
	if strings.Contains(text, "star_pages") {
		t.Errorf("an option that did not change is listed: %q", text)
	}

	from, to = pair()
	from.Plan, to.Plan = plan(`{"commit_repos":25}`), plan(`{"commit_repos":25}`)
	if text := about(Compare(from, to)); text != "" {
		t.Errorf("identical options raised a caveat: %q", text)
	}

	// An option one version has and the other does not is a difference.
	from, to = pair()
	from.Plan, to.Plan = plan(`{"commit_repos":25}`), plan(`{"commit_repos":25,"comment_pages":2}`)
	if text := about(Compare(from, to)); !strings.Contains(text, "comment_pages was unset and is 2") {
		t.Errorf("an option only one scan has was not reported: %q", text)
	}

	// A scan from before plans were recorded: nothing can be said either way.
	from, to = pair()
	to.Plan = plan(`{"commit_repos":3}`)
	if text := about(Compare(from, to)); text != "" {
		t.Errorf("a caveat was raised with only one plan to go on: %q", text)
	}

	// The caveat text is printed unescaped, so nothing from a stored report
	// may be repeated in it: not an odd name, and not a value that is text.
	from, to = pair()
	from.Plan = plan(`{"commit_repos":25}`)
	to.Plan = plan("{\"commit_repos\":\"<script>alert(1)</script>\",\"<img src=x>\":1}")
	text = about(Compare(from, to))
	if text == "" || strings.ContainsAny(text, "<>") {
		t.Errorf("text from a stored report reached the caveat: %q", text)
	}
}

func TestScanWithNoProfileClaimsNothing(t *testing.T) {
	from := fullScan(older)
	// What the runner stores when the profile collector fails: a finished
	// run, with a target and nothing else, and no warning to explain it.
	to := &model.Report{Target: "target", StartedAt: newer, FinishedAt: newer, Tool: "gosint"}

	res := Compare(from, to)
	if res.Changed() {
		t.Errorf("a scan that never read the account was used as evidence of change: %+v", res.Sections)
	}
	for _, s := range res.Sections {
		if s.Status != StatusNotCompared {
			t.Errorf("%s verdict = %q, want %q", s.ID, s.Status, StatusNotCompared)
		}
	}
	if cav := caveatFor(res, ""); cav == nil || !strings.HasPrefix(cav.Text, "The newer scan holds no profile record.") {
		t.Errorf("the reader was not told the newer scan never got going: %+v", res.Caveats)
	}
	wantText := "Owned repositories, organization repositories, publicly listed organizations, inferred organizations, advisories, " +
		"email addresses, other accounts, published keys, relationships and contributions by year were not collected in the newer scan " +
		"(it never read the account's profile), so nothing is claimed about them."
	if cav := caveatFor(res, "repositories.owned"); cav == nil || cav.Text != wantText {
		t.Errorf("caveat = %+v\n  want %q", cav, wantText)
	}
	if out := markdown(t, res); lastLine(out) != "Compared and found identical: nothing." {
		t.Errorf("closing line = %q", lastLine(out))
	}
}

func TestAccountIDChange(t *testing.T) {
	from, to := pair()
	to.Profile.ID = 2002

	res := Compare(from, to)
	if len(res.Caveats) == 0 || !strings.HasPrefix(res.Caveats[0].Text, "The account id behind this username changed between the scans (older: 1001, newer: 2002).") {
		t.Errorf("a username that changed hands has to be the first thing the reader is told: %+v", res.Caveats)
	}
}

func TestContributionYears(t *testing.T) {
	from, to := pair()
	to.Contribs[1] = model.ContribYear{Year: 2026, Commits: 150, PRs: 8, Reviews: 3, PrivateContributions: 9}
	to.Contribs = append(to.Contribs, model.ContribYear{Year: 2027, Commits: 12, PRs: 1})

	res := Compare(from, to)
	wantYears := []YearChange{{
		Year:    2026,
		Commits: Delta{From: 120, To: 150, Change: 30},
		PRs:     Delta{From: 8, To: 8},
		Reviews: Delta{From: 2, To: 3, Change: 1},
		Private: Delta{From: 4, To: 9, Change: 5},
	}}
	if !reflect.DeepEqual(res.Contribs.Years, wantYears) {
		t.Errorf("changed years = %+v, want %+v", res.Contribs.Years, wantYears)
	}
	if want := []YearTotals{{Year: 2027, Commits: 12, PRs: 1}}; !reflect.DeepEqual(res.Contribs.NewYears, want) {
		t.Errorf("new years = %+v, want %+v", res.Contribs.NewYears, want)
	}
	out := markdown(t, res)
	for _, want := range []string{
		"| 2026 | 120 to 150 (+30) | 8 | 2 to 3 (+1) | 4 to 9 (+5) |",
		"2027 began after the older scan: 12 commits, 1 pull request, 0 reviews, 0 private contributions.",
		"Private contributions are a count GitHub publishes.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Markdown is missing %q:\n%s", want, out)
		}
	}

	// A year only one scan walked is a difference between the scans. A
	// calendar year does not come and go.
	from, to = pair()
	from.Contribs = append([]model.ContribYear{{Year: 2019, Commits: 5}, {Year: 2020, Commits: 6}}, from.Contribs...)
	to.Contribs = append(to.Contribs[1:], model.ContribYear{Year: 2021, Commits: 9})
	res = Compare(from, to)
	if len(res.Contribs.Years)+len(res.Contribs.NewYears) != 0 {
		t.Errorf("years only one scan walked were reported as changes: %+v", res.Contribs)
	}
	cav := caveatFor(res, "contributions")
	if cav == nil || !strings.Contains(cav.Text, "2019 to 2020, 2025 (older scan only); 2021 (newer scan only)") {
		t.Errorf("the years that were not compared are not named: %+v", res.Caveats)
	}
	if got, want := res.Identical(), "contributions by year (1 of 5 years compared)"; !contains(got, want) {
		t.Errorf("identical sections = %v, want them to include %q", got, want)
	}

	// The whole section missing, with the collector saying why.
	from, to = pair()
	to.Contribs = nil
	warn(to, "contribs", "collector failed: timeout")
	res = Compare(from, to)
	cav = caveatFor(res, "contributions")
	if cav == nil || !strings.HasSuffix(cav.Text, "so no changes are claimed for them.") || statusOf(res, "contributions") != StatusNotCompared {
		t.Errorf("contributions the newer scan did not collect: caveat %+v, verdict %q", cav, statusOf(res, "contributions"))
	}
}

func TestCounters(t *testing.T) {
	from, to := pair()
	to.Stats[0].Value = 14
	from.Stats = append(from.Stats, model.Stat{Label: "lifetime PRs", Value: 90, Collector: "contribs"})
	to.Stats = append(to.Stats, model.Stat{Label: "Top language", Text: "Go", Value: 3, Collector: "repos"})

	res := Compare(from, to)
	want := []CounterChange{{Collector: "profile", Label: "Followers", From: 10, To: 14, Change: 4}}
	if !reflect.DeepEqual(res.Counters, want) {
		t.Errorf("counter changes = %+v, want %+v", res.Counters, want)
	}
	// A counter one scan never produced has no value to compare against, and
	// reading the absence as zero would invent a fall of 90.
	cav := caveatFor(res, "counters")
	if cav == nil || !strings.HasPrefix(cav.Text, "Counters left out of the comparison: 2 of 6 (2 found in only one scan, 0 counted by a collector that fell short in one scan).") {
		t.Fatalf("counters held by one scan only: caveat %+v", cav)
	}
	wantEvidence := []string{"only the older scan has it: lifetime PRs, counted by contribs", "only the newer scan has it: Top language, counted by repos"}
	if !reflect.DeepEqual(cav.Evidence, wantEvidence) {
		t.Errorf("caveat evidence = %q, want %q", cav.Evidence, wantEvidence)
	}

	// The emails collector prints "Alternate identities: 0" when the pivot
	// was switched off. One falling to zero is then a setting, not a finding.
	from, to = pair()
	to.Identities = nil
	to.Stats[3].Value = 0
	warn(to, "emails", "other accounts were not looked for: that search was not part of this scan, so an empty list here is not evidence that none exist")
	res = Compare(from, to)
	if len(res.Counters) != 0 {
		t.Errorf("a counter from a collector that fell short was compared: %+v", res.Counters)
	}
	if got, want := res.Identical(), "counters (2 of 4 compared)"; !contains(got, want) {
		t.Errorf("identical sections = %v, want them to include %q", got, want)
	}

	// A counter can carry a name next to its number.
	from, to = pair()
	from.Stats = append(from.Stats, model.Stat{Label: "Top language", Text: "Go", Value: 3, Collector: "repos"})
	to.Stats = append(to.Stats, model.Stat{Label: "Top language", Text: "Rust", Value: 5, Collector: "repos"})
	res = Compare(from, to)
	want = []CounterChange{{Collector: "repos", Label: "Top language", From: 3, To: 5, Change: 2, FromText: "Go", ToText: "Rust"}}
	if !reflect.DeepEqual(res.Counters, want) {
		t.Errorf("counter changes = %+v, want %+v", res.Counters, want)
	}
	if out := markdown(t, res); !strings.Contains(out, "| Top language | repos | Go (3) | Rust (5) |  |") {
		t.Errorf("a counter whose name changed should show both names and no difference:\n%s", out)
	}
}

func TestWarningDrift(t *testing.T) {
	from, to := pair()
	// The same gap, reported with another count, is still the same gap.
	warn(from, "commits", "walked the 25 most active repositories commit by commit, 31 others were not walked")
	warn(to, "commits", "walked the 25 most active repositories commit by commit, 34 others were not walked")
	if res := Compare(from, to); len(res.Caveats) != 0 {
		t.Errorf("two scans with the same gap produced caveats: %+v", res.Caveats)
	}

	// A capped inventory still holds repositories, so nothing marks the
	// section as not collected. The warning is the only trace, and the reader
	// has to be shown it before reading a list of repositories that went away.
	const capped = "owned repository list truncated to 50 by MaxRepos: the inventory is incomplete"
	warn(to, "repos", capped)
	res := Compare(from, to)
	if len(res.Caveats) != 1 {
		t.Fatalf("caveats = %+v, want one about the scans disagreeing", res.Caveats)
	}
	cav := res.Caveats[0]
	if !strings.Contains(cav.Text, "Collectors that warned in one scan and not in the other: repos.") {
		t.Errorf("the caveat should name repos and nothing else: %q", cav.Text)
	}
	if want := []string{"newer scan only, repos: " + capped}; !reflect.DeepEqual(cav.Evidence, want) {
		t.Errorf("caveat evidence = %q, want %q", cav.Evidence, want)
	}
}

func TestFeederCaveat(t *testing.T) {
	const skipped = "commit detail was not collected in this scan, so commits, co-authors and the addresses found in them are absent"

	from, to := pair()
	to.Commits = nil
	warn(to, "commits", skipped)
	res := Compare(from, to)
	cav := caveatFor(res, "commits")
	if cav == nil || !strings.HasPrefix(cav.Text, "Commits were not collected in the newer scan (the commits collector reported a gap). Email addresses, relationships and inferred organizations are partly read from commits") {
		t.Errorf("sections read from commits were compared without a word about the commits being absent: %+v", res.Caveats)
	}
	if got := statusOf(res, "commits"); got != "" {
		t.Errorf("commits are never itemised, so they get no verdict, got %q", got)
	}

	// Two scans that both went without commits stand on the same footing.
	from.Commits = nil
	warn(from, "commits", skipped)
	if cav := caveatFor(Compare(from, to), "commits"); cav != nil {
		t.Errorf("two scans alike in having no commits produced a caveat: %q", cav.Text)
	}
}

func TestKeyIdentity(t *testing.T) {
	// A throwaway key, generated for this test and never used anywhere.
	const line = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJCTxMUgHRATkjW0LgQXyR70bBczmOJBSk0wU5bMcZGl"
	const fingerprint = "SHA256:HQNJ6j08+iDVXZvHJ+09vLSN+xsK2QJXRoBj1CCZf1Q"

	if got := sshFingerprint(line); got != fingerprint {
		t.Errorf("fingerprint = %q, want %q, which is what ssh-keygen -lf prints for this key", got, fingerprint)
	}

	from, to := pair()
	// The API and the .keys page may disagree about the trailing comment, and
	// GitHub may change the case it prints a key id in. Neither is a new key.
	from.Keys = append(from.Keys, model.Key{Kind: "ssh", Material: line + " laptop"})
	to.Keys = append(to.Keys, model.Key{Kind: "ssh", Material: line})
	to.Keys[0].Fingerprint = "aaaabbbbccccdddd"
	if res := Compare(from, to); len(res.Keys.Added)+len(res.Keys.Removed) != 0 {
		t.Errorf("the same keys were reported as changed: %+v", res.Keys)
	}

	created := time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC)
	to.Keys = []model.Key{
		{Kind: "ssh", Algorithm: "ssh-ed25519", BitLength: 256, Material: line},
		{Kind: "gpg", Fingerprint: "EEEEFFFF00001111", CreatedAt: &created},
	}
	res := Compare(from, to)
	wantAdded := []KeyRef{{Kind: "gpg", Fingerprint: "EEEEFFFF00001111", CreatedAt: created}}
	wantRemoved := []KeyRef{{Kind: "gpg", Fingerprint: "AAAABBBBCCCCDDDD"}}
	if !reflect.DeepEqual(res.Keys.Added, wantAdded) || !reflect.DeepEqual(res.Keys.Removed, wantRemoved) {
		t.Errorf("keys added %+v removed %+v, want %+v and %+v", res.Keys.Added, res.Keys.Removed, wantAdded, wantRemoved)
	}

	// An SSH key is listed by its fingerprint, never by its text.
	from.Keys = from.Keys[:1]
	res = Compare(from, to)
	out := markdown(t, res)
	if !strings.Contains(out, "- ssh ssh-ed25519 "+fingerprint+" (256 bit)") || strings.Contains(out, "AAAAC3Nza") {
		t.Errorf("an added SSH key should be shown by fingerprint:\n%s", out)
	}
	if !strings.Contains(out, "- gpg EEEEFFFF00001111 (created 2026-11-15)") {
		t.Errorf("an added GPG key should be shown by key id and creation date:\n%s", out)
	}
}

func TestIdentityWithNoLogin(t *testing.T) {
	from, to := pair()
	// Two accounts proven by noreply addresses, neither login resolved. They
	// share an empty login and must still count as two. The id is what tells
	// them apart: the first one shows up under two addresses, because the
	// name in a noreply address follows a rename and the number does not.
	to.Identities = append(to.Identities,
		model.Identity{Pivot: "noreply-id", UserID: 501, Via: "501+one@users.noreply.github.com", Prov: guessed()},
		model.Identity{Pivot: "noreply-id", UserID: 501, Via: "501+renamed@users.noreply.github.com", Prov: guessed()},
		model.Identity{Pivot: "noreply-id", UserID: 502, Via: "502+two@users.noreply.github.com", Prov: guessed()},
		// The same login reached by another pivot is a second lead.
		model.Identity{Login: "Target-Alt", Pivot: "name", Via: "Target Name", Prov: guessed()})

	res := Compare(from, to)
	if len(res.Identities.Added) != 3 {
		t.Fatalf("added = %+v, want account 501 once, account 502 and the name match", res.Identities.Added)
	}
	out := markdown(t, res)
	for _, want := range []string{
		"- account id 501, login not resolved (noreply-id pivot, via 501+one@users.noreply.github.com, inferred)",
		"- Target-Alt (name pivot, via Target Name, inferred)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Markdown is missing %q:\n%s", want, out)
		}
	}
}

func TestCompareIsPureAndRepeatable(t *testing.T) {
	from, to := pair()
	to.Repos = append(to.Repos, model.Repo{FullName: "target/new", Relation: "owned"})
	to.Relations[0].Score = 50
	to.Emails = nil
	warn(to, "emails", "collector failed: timeout")
	snapshot := func() string {
		a, _ := json.Marshal(from)
		b, _ := json.Marshal(to)
		return string(a) + string(b)
	}

	before := snapshot()
	first, second := Compare(from, to), Compare(from, to)
	if !reflect.DeepEqual(first, second) {
		t.Errorf("the same two reports gave two different results")
	}
	if snapshot() != before {
		t.Errorf("Compare changed a report it was given")
	}
	if nilSafe := Compare(nil, nil); nilSafe.Changed() {
		t.Errorf("two missing reports were reported as changed")
	}
}

func TestMarkdownPutsCaveatsBeforeAnyChange(t *testing.T) {
	from, to := pair()
	to.Emails = nil
	warn(to, "emails", "collector failed: timeout")
	to.Repos = append(to.Repos, model.Repo{FullName: "target/new", Relation: "owned"})

	res := Compare(from, to)
	res.From.ID, res.To.ID = 3, 7
	out := markdown(t, res)
	heading := strings.Index(out, "## Read this first")
	caveat := strings.Index(out, "Email addresses were not collected in the newer scan")
	change := strings.Index(out, "## Repositories")
	if heading < 0 || caveat < heading || change < caveat {
		t.Errorf("the caveats have to come before the first change:\n%s", out)
	}
	if !strings.Contains(out, "  - newer scan, emails: collector failed: timeout") {
		t.Errorf("the caveat should quote the warning it rests on:\n%s", out)
	}
	if !strings.Contains(out, "`gosint show 3` and `gosint show 7`") {
		t.Errorf("the reader is not pointed at the scans themselves:\n%s", out)
	}
	if strings.Contains(out, "## Email addresses") {
		t.Errorf("a section that was not compared still got a heading:\n%s", out)
	}
}

func TestMarkdownHeadingNamesBothRuns(t *testing.T) {
	from, to := pair()
	res := Compare(from, to)
	if got, want := strings.SplitN(markdown(t, res), "\n", 2)[0],
		"# Changes for target: older scan (2026-11-01 09:30 UTC) to newer scan (2026-12-01 14:05 UTC)"; got != want {
		t.Errorf("heading = %q\n   want %q", got, want)
	}
	res.From.ID, res.To.ID = 3, 7
	if got, want := strings.SplitN(markdown(t, res), "\n", 2)[0],
		"# Changes for target: run 3 (2026-11-01 09:30 UTC) to run 7 (2026-12-01 14:05 UTC)"; got != want {
		t.Errorf("heading = %q\n   want %q", got, want)
	}
}

func TestMarkdownNeutralisesHostileText(t *testing.T) {
	// The scanned account picks nearly every string in a report. This one
	// would make a Markdown previewer fetch a URL the moment the report is
	// opened, which tells the account somebody is looking at it.
	const hostile = "![x](https://evil.example/t.png)"
	const html = "<img src=x onerror=alert(1)>"

	from, to := pair()
	to.Target = hostile
	to.Repos = append(to.Repos,
		model.Repo{FullName: hostile, Relation: "owned"},
		model.Repo{FullName: html, Relation: "<script>alert(1)</script>"})
	to.Orgs = append(to.Orgs,
		model.Org{Login: hostile, Name: "[click](https://evil.example)", Membership: "inferred", RepoCount: 2},
		model.Org{Login: html, Name: hostile, Membership: "public"})
	to.Orgs[0].Membership = hostile
	to.Advisories = append(to.Advisories, model.Advisory{
		GHSAID: hostile, CVEID: html, Severity: hostile, Summary: "<script>alert(1)</script> `code`", Repository: "https://github.com/" + hostile})
	to.Emails = append(to.Emails, model.Email{
		Address: "a`b](https://evil.example)@example.com", Sources: []model.EmailSource{{Kind: hostile}}})
	to.Identities = append(to.Identities, model.Identity{Login: hostile, Pivot: html, Via: hostile})
	to.Keys = append(to.Keys, model.Key{Kind: hostile, Fingerprint: html, Algorithm: "*bold*"})
	to.Relations = append(to.Relations, model.Relation{Login: hostile + " | x", Name: html, Score: 5, Band: hostile})
	to.Relations[0].Score, to.Relations[0].Band = 90, html
	to.Stats = append(to.Stats, model.Stat{Label: hostile, Collector: "x|y", Text: html, Value: 1})
	from.Stats = append(from.Stats, model.Stat{Label: hostile, Collector: "x|y", Text: "_plain_", Value: 2})
	warn(to, "repos", "commits for "+hostile+" failed: <b>boom</b>\n# a heading\n\n- a list")

	out := markdown(t, Compare(from, to))
	for _, live := range []string{"![", "](", "<", ">"} {
		if strings.Contains(out, live) {
			t.Errorf("live Markdown or HTML %q survived:\n%s", live, out)
		}
	}
	// Every piece of syntax an account could use has to arrive escaped. This
	// package writes none of these characters itself in this output, so any
	// bare one came from the report.
	for _, c := range "[]`" {
		if i := bare(out, c); i >= 0 {
			t.Errorf("unescaped %q at byte %d: %q", c, i, around(out, i))
		}
	}
	// The planted line breaks must not have opened a heading or a list of
	// their own: every heading in the output is one this package wrote.
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "# Changes for ") && !strings.HasPrefix(l, "## ") {
			t.Errorf("a heading this package did not write: %q", l)
		}
		if l == "- a list" {
			t.Errorf("a planted line break started a list item of its own")
		}
	}
	if !strings.Contains(out, `\!\[x\]\(https://evil.example/t.png\)`) {
		t.Errorf("the hostile name should still be readable, escaped:\n%s", out)
	}
}

// bare returns the index of the first c that no backslash escapes, or -1.
func bare(s string, c rune) int {
	escaped := false
	for i, r := range s {
		switch {
		case escaped:
			escaped = false
		case r == '\\':
			escaped = true
		case r == c:
			return i
		}
	}
	return -1
}

func around(s string, i int) string {
	lo, hi := i-30, i+30
	if lo < 0 {
		lo = 0
	}
	if hi > len(s) {
		hi = len(s)
	}
	return s[lo:hi]
}

func TestEscape(t *testing.T) {
	for in, want := range map[string]string{
		"plain-name.go":      "plain-name.go",
		"a\\b":               `a\\b`,
		"`code`":             "\\`code\\`",
		"*bold* _it_":        `\*bold\* \_it\_`,
		"[t](u)":             `\[t\]\(u\)`,
		"!img #head a|b":     `\!img \#head a\|b`,
		"<b>x</b>":           "&lt;b&gt;x&lt;/b&gt;",
		"line\r\nbreak\ttab": "line  break tab",
		// A terminal would act on this, and it is a terminal the report is
		// most often read in.
		"\x1b[2Jwiped": " \\[2Jwiped",
		// Right to left override: makes "gpj.exe" display as "exe.jpg".
		"safe\u202egpj.exe":   "safe gpj.exe",
		"one\u2028two\u2029x": "one two x",
		"ünïcödé 日本":          "ünïcödé 日本",
	} {
		if got := escape(in); got != want {
			t.Errorf("escape(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMarkdownCapsLongLists(t *testing.T) {
	from, to := pair()
	for i := 0; i < 55; i++ {
		to.Repos = append(to.Repos, model.Repo{FullName: fmt.Sprintf("target/extra-%02d", i), Relation: "owned"})
	}
	res := Compare(from, to)
	if len(res.Repos.Added) != 55 {
		t.Fatalf("the result holds %d added repositories, want all 55: only the Markdown is cut", len(res.Repos.Added))
	}
	out := markdown(t, res)
	if got := strings.Count(out, "- target/extra-"); got != listCap {
		t.Errorf("Markdown lists %d repositories, want %d", got, listCap)
	}
	if !strings.Contains(out, "- and 15 more, all of them in the JSON output (--format json)") {
		t.Errorf("the Markdown does not say how many repositories it left out:\n%s", out)
	}
}

func TestJSONIsTheResult(t *testing.T) {
	from, to := pair()
	to.Repos = append(to.Repos, model.Repo{FullName: "target/new", Relation: "owned", CreatedAt: newer})
	to.Emails = nil
	warn(to, "emails", "collector failed: timeout")
	res := Compare(from, to)
	res.From.ID, res.To.ID = 3, 7

	var buf bytes.Buffer
	if err := JSON(&buf, res); err != nil {
		t.Fatal(err)
	}
	var back Result
	if err := json.Unmarshal(buf.Bytes(), &back); err != nil {
		t.Fatalf("the JSON output does not parse: %v\n%s", err, buf.String())
	}
	if !reflect.DeepEqual(res, back) {
		t.Errorf("the JSON output is not the result:\n got %+v\nwant %+v", back, res)
	}
	for _, want := range []string{
		"\n  \"target\": \"target\"",
		"\"run_id\": 3",
		"\"about\": [",
		"\"status\": \"not_compared\"",
		"\"full_name\": \"target/new\"",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("JSON output is missing %s:\n%s", want, buf.String())
		}
	}

	// A consumer should be able to range over these without a null check.
	buf.Reset()
	if err := JSON(&buf, Compare(pair())); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "\"caveats\": []") {
		t.Errorf("an empty caveat list should be [] and not null:\n%s", buf.String())
	}
}

// TestRenamedRepositoryIsOneRepository pins what a real comparison got
// wrong: a repository transferred from an organization to the account showed
// as one repository gone and an unrelated one arrived, with the reader told
// the first "can mean deleted, renamed, transferred or made private". The
// scans hold what it takes to say which.
func TestRenamedRepositoryIsOneRepository(t *testing.T) {
	created := time.Date(2025, 6, 27, 0, 0, 0, 0, time.UTC)
	from, to := pair()
	from.Repos = append(from.Repos, model.Repo{ID: 77, FullName: "acme-corp/scanner", Relation: "owned", CreatedAt: created, Prov: stated()})
	to.Repos = append(to.Repos, model.Repo{ID: 77, FullName: "target/scanner", Relation: "owned", CreatedAt: created, Prov: stated()})

	res := Compare(from, to)
	if len(res.Repos.Renamed) != 1 || res.Repos.Renamed[0].From.FullName != "acme-corp/scanner" || res.Repos.Renamed[0].To.FullName != "target/scanner" {
		t.Fatalf("renamed = %+v, want the one repository under its two names", res.Repos.Renamed)
	}
	if len(res.Repos.Added) != 0 || len(res.Repos.Removed) != 0 {
		t.Errorf("a rename is also listed as added %+v and removed %+v", res.Repos.Added, res.Repos.Removed)
	}
	if !res.Changed() {
		t.Error("a rename is a change and the comparison says nothing changed")
	}
	var buf bytes.Buffer
	if err := Markdown(&buf, res); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "Renamed or transferred: 1") || !strings.Contains(buf.String(), "acme-corp/scanner is now target/scanner") {
		t.Errorf("the written account does not say it:\n%s", buf.String())
	}
}

// TestSameNameIsNotEnoughToCallItARename: the claim rests on the id and on
// nothing else. Reports stored before ids were kept have none, and for them
// a matching name and date stay what they are, a coincidence the reader can
// see for themselves.
func TestSameNameIsNotEnoughToCallItARename(t *testing.T) {
	created := time.Date(2025, 6, 27, 0, 0, 0, 0, time.UTC)
	cases := map[string][2]int64{
		"neither scan has an id":   {0, 0},
		"only the older scan has":  {77, 0},
		"only the newer scan has":  {0, 77},
		"the ids are not the same": {77, 78},
	}
	for name, ids := range cases {
		t.Run(name, func(t *testing.T) {
			from, to := pair()
			from.Repos = append(from.Repos, model.Repo{ID: ids[0], FullName: "acme-corp/scanner", Relation: "owned", CreatedAt: created, Prov: stated()})
			to.Repos = append(to.Repos, model.Repo{ID: ids[1], FullName: "target/scanner", Relation: "owned", CreatedAt: created, Prov: stated()})
			res := Compare(from, to)
			if len(res.Repos.Renamed) != 0 {
				t.Errorf("a rename was claimed without a shared id: %+v", res.Repos.Renamed)
			}
			if len(res.Repos.Added) != 1 || len(res.Repos.Removed) != 1 {
				t.Errorf("added %+v, removed %+v, want one of each", res.Repos.Added, res.Repos.Removed)
			}
		})
	}
	// The same id under the same name is no change at all.
	from, to := pair()
	from.Repos[0].ID, to.Repos[0].ID = 5, 5
	if res := Compare(from, to); res.Changed() {
		t.Errorf("an unchanged repository with an id reads as a change: %+v", res.Repos)
	}
}
