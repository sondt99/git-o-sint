package diff

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// The collectors a full scan runs, as a plan records them. A report that
// records no plan is older than every section this file is about, which is a
// case of its own below, so the fixtures here say what ran.
var ranEverything = []string{
	"profile", "orgs", "repos", "contribs", "commits", "prs", "advisories", "emails",
	"mentions", "discussions", "issues", "access", "removed", "declared", "elsewhere", "packages", "web", "relations",
}

var (
	captured = time.Date(2024, 5, 1, 6, 0, 0, 0, time.UTC)
	pushedAt = time.Date(2026, 11, 20, 18, 0, 0, 0, time.UTC)
	// When the threads that carry a standing were written, and when the
	// signed commits were. Both lie before the older scan.
	markedAt = time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	signedAt = time.Date(2026, 9, 14, 8, 0, 0, 0, time.UTC)
)

// A fingerprint and a key id made up for these tests. Neither is a key.
const (
	laptopKey = "SHA256:ExampleOnlyNotARealFingerprint0123456789abcd"
	webKey    = "0123456789ABCDEF"
)

func count(n int) *int { return &n }

// answer is a yes or no that was measured, as opposed to nil, which is one
// that was not.
func answer(v bool) *bool { return &v }

// withSections fills the sections added to this package for issue 35, and the
// two added for issue 48, on top of the report every other test in this
// package starts from.
func withSections(r *model.Report) *model.Report {
	r.Plan = &model.Plan{Collectors: ranEverything}
	r.Presence = []model.Presence{
		{Platform: "keybase", Handle: "target", URL: "https://keybase.io/target", Basis: model.BasisSameName, Via: "keybase", Prov: guessed()},
		{Platform: "npm", Handle: "target", URL: "https://npmjs.com/~target", Basis: model.BasisPackages, Via: "npm registry", Prov: stated()},
	}
	r.Removed = []model.RemovedCommit{{
		Repo: "target/alpha", Ref: "refs/heads/main", SHA: "aaaa1111bbbb2222cccc3333dddd4444eeee5555",
		AuthorLogin: "target", AuthoredAt: pushedAt.Add(-time.Hour), RemovedAt: pushedAt, Prov: stated(),
	}}
	r.Snapshots = []model.Snapshot{
		{At: captured, URL: "https://web.archive.org/web/1/target", Name: "Target Name", Prov: stated()},
	}
	r.Packages = []model.Package{
		{Registry: "npm", Name: "target-cli", Version: "1.2.0", Repo: "target/alpha", URL: "https://npmjs.com/package/target-cli", Prov: stated()},
	}
	r.Issues = []model.Issue{
		{Repo: "acme-corp/platform", Number: 12, Title: "a bug", Role: "opened", State: "open", Prov: stated()},
	}
	r.Mentions = []model.Mention{
		{Kind: "issue", Repo: "octo-labs/engine", Number: 5, Title: "thanks", Author: "octocat", Prov: stated()},
	}
	r.Discussions = []model.Discussion{
		{Role: "commented", Repo: "octo-labs/engine", Number: 9, Title: "roadmap", Author: "octocat", Prov: stated()},
	}
	r.Extras = &model.Extras{
		Pronouns: "they/them", Status: "on holiday",
		Flags: []string{"GitHub Star"}, Pinned: []string{"target/alpha", "target/beta"},
		Sponsors: count(3), Sponsoring: []string{"a-friend"}, SponsoringTotal: 1, Watching: 12,
		Prov: stated(),
	}
	// One row that is the finding, access to a repository of an organization
	// that does not list the account, and one that is a public membership.
	// They follow the organizations the report already holds: octo-labs is
	// the one the account commits into without listing it.
	r.Access = []model.Access{
		{Repo: "octo-labs/engine", Owner: "octo-labs", Standing: model.StandingCollaborator, Threads: 3,
			FirstSeen: markedAt, LastSeen: markedAt.Add(48 * time.Hour), OrgPublic: answer(false), Prov: stated()},
		{Repo: "acme-corp/platform", Owner: "acme-corp", Standing: model.StandingMember, Threads: 1,
			FirstSeen: markedAt, LastSeen: markedAt, OrgPublic: answer(true), Prov: stated()},
	}
	r.Signing = []model.SigningKey{
		{Kind: "ssh", Key: laptopKey, Commits: 4, FirstUsed: signedAt, LastUsed: signedAt.Add(72 * time.Hour), Listed: answer(true), Prov: stated()},
		{Kind: "pgp", Key: "AAAABBBBCCCCDDDD", Commits: 2, FirstUsed: signedAt, LastUsed: signedAt, Listed: answer(true), Prov: stated()},
	}
	// A scan that read signatures leaves its trace on the commits, and that
	// trace is how the comparison knows an empty list of keys was measured.
	r.Commits[0].SigKind, r.Commits[0].SigKey, r.Commits[0].SigReason = "ssh", laptopKey, "valid"
	return r
}

// fullPair is the same account scanned twice, with every section this file is
// about filled and nothing changed in between.
func fullPair() (from, to *model.Report) {
	return withSections(fullScan(older)), withSections(fullScan(newer))
}

func sectionIDs(res Result) []string {
	out := []string{}
	for _, s := range res.Sections {
		out = append(out, s.ID)
	}
	return out
}

func TestEveryNewSectionIsSilentWhenNeitherScanHasIt(t *testing.T) {
	// The reports every other test uses hold none of these sections, and most
	// accounts hold none of several of them. A line per empty section would
	// be in every comparison and would say nothing.
	res := Compare(pair())
	for _, id := range []string{"elsewhere", "removed_commits", "snapshots", "packages", "issues", "mentions", "discussions", "extras", "access", "signing_keys"} {
		if contains(sectionIDs(res), id) {
			t.Errorf("%s got a verdict although neither scan holds any", id)
		}
		if cav := caveatFor(res, id); cav != nil {
			t.Errorf("%s produced a caveat although neither scan holds any: %q", id, cav.Text)
		}
	}
}

func TestIdenticalScansWithEverySectionClaimNothing(t *testing.T) {
	res := Compare(fullPair())
	if res.Changed() {
		t.Errorf("two scans holding the same records were reported as changed: %+v", res.Sections)
	}
	if len(res.Caveats) != 0 {
		t.Errorf("two complete scans produced caveats: %+v", res.Caveats)
	}
	for _, label := range []string{
		"accounts elsewhere", "commits a push removed", "archived copies of the profile page",
		"published packages", "issue threads", "threads naming the account",
		"discussions taken part in", "the account's own profile extras",
		"repository access marks", "signing keys",
	} {
		if !contains(res.Identical(), label) {
			t.Errorf("%q was not listed as compared and identical: %v", label, res.Identical())
		}
	}
}

func TestPresenceAddedGoneAndBasisMovingBothWays(t *testing.T) {
	from, to := fullPair()
	// The shared name on keybase is now a proof: the strongest thing two
	// scans of one account can show about an account elsewhere.
	to.Presence[0].Basis = model.BasisProof
	to.Presence[0].Prov = stated()
	to.Presence = append(to.Presence[:1], model.Presence{
		Platform: "gitlab", Handle: "target", URL: "https://gitlab.com/target",
		Basis: model.BasisSameName, Via: "gitlab", Prov: guessed(),
	})

	res := Compare(from, to)
	wantMoved := []PresenceBasisChange{{
		Platform: "keybase", Handle: "target", URL: "https://keybase.io/target",
		From: model.BasisSameName, To: model.BasisProof, Stronger: true,
	}}
	if !reflect.DeepEqual(res.Presence.BasisChanged, wantMoved) {
		t.Errorf("basis changes = %+v, want %+v", res.Presence.BasisChanged, wantMoved)
	}
	if len(res.Presence.Added) != 1 || res.Presence.Added[0].Platform != "gitlab" {
		t.Errorf("added = %+v, want the gitlab account", res.Presence.Added)
	}
	if len(res.Presence.Removed) != 1 || res.Presence.Removed[0].Platform != "npm" {
		t.Errorf("removed = %+v, want the npm account", res.Presence.Removed)
	}
	out := markdown(t, res)
	for _, want := range []string{
		"**Tied to the account more strongly than before: 1.**",
		"- keybase target: was the same name and nothing else, now a proof both sides can be checked against",
		"- gitlab target (the same name and nothing else, read from gitlab, inferred)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Markdown is missing %q:\n%s", want, out)
		}
	}

	// The other way round, which means the opposite and must never be worded
	// as the same thing.
	from, to = fullPair()
	from.Presence[0].Basis = model.BasisProof
	res = Compare(from, to)
	wantBack := []PresenceBasisChange{{
		Platform: "keybase", Handle: "target", URL: "https://keybase.io/target",
		From: model.BasisProof, To: model.BasisSameName, Stronger: false,
	}}
	if !reflect.DeepEqual(res.Presence.BasisChanged, wantBack) {
		t.Errorf("basis changes = %+v, want %+v", res.Presence.BasisChanged, wantBack)
	}
	out = markdown(t, res)
	if !strings.Contains(out, "**Tied less strongly than before: 1.**") ||
		!strings.Contains(out, "- keybase target: was a proof both sides can be checked against, now the same name and nothing else") {
		t.Errorf("a proof that stopped verifying is not told apart from a proof gained:\n%s", out)
	}
}

// TestPresenceKeyedTheWayTheCollectorKeysIt: internal/collect merges presence
// rows on a key of its own. A key derived differently here would match
// nothing between two scans, and every row would read as added and gone at
// once.
func TestPresenceKeyedTheWayTheCollectorKeysIt(t *testing.T) {
	from, to := fullPair()
	to.Presence[0].Handle = "TARGET"
	to.Presence[1].Handle = ""
	from.Presence[1].Handle = ""
	// A row with no handle is known by its address, with a trailing slash or
	// without: the registry serves both.
	to.Presence[1].URL = "https://npmjs.com/~target/"
	if res := Compare(from, to); res.Changed() {
		t.Errorf("the same two accounts, spelled differently, read as a change: %+v", res.Presence)
	}

	// A row with neither a handle nor an address cannot be matched to
	// anything, so it is dropped rather than counted twice.
	if got := presenceKey(model.Presence{Platform: "npm"}); got != "" {
		t.Errorf("presenceKey of a row with nothing to identify it = %q, want empty", got)
	}
}

func TestRemovedCommitsAreAFindingOnlyWhenTheyArrive(t *testing.T) {
	const fresh = "ffff0000ffff0000ffff0000ffff0000ffff0000"
	from, to := fullPair()
	to.Removed = append(to.Removed, model.RemovedCommit{
		Repo: "target/beta", Ref: "refs/heads/main", SHA: fresh,
		AuthorLogin: "target", AuthoredAt: pushedAt, RemovedAt: pushedAt.Add(time.Hour), Prov: stated(),
	})
	// The row both scans held in the fixture ages out of the newer scan's
	// window. That is the window moving, not the commit coming back.
	to.Removed = to.Removed[1:]

	res := Compare(from, to)
	if len(res.Removed.Added) != 1 || res.Removed.Added[0].SHA != fresh {
		t.Fatalf("added = %+v, want the one commit the newer scan found", res.Removed.Added)
	}
	if res.Removed.Gone != 1 {
		t.Errorf("rows only the older scan held = %d, want 1", res.Removed.Gone)
	}
	out := markdown(t, res)
	if !strings.Contains(out, "**Newly listed: 1.** A commit is listed here when a later push took it out of a branch") {
		t.Errorf("an arriving removed commit is the finding and has to lead the section:\n%s", out)
	}
	if !strings.Contains(out, "- target/beta "+fresh+" (refs/heads/main, removed 2026-11-20, authored 2026-11-20, by target)") {
		t.Errorf("the removed commit is not listed with what the scan measured about it:\n%s", out)
	}
	if !strings.Contains(out, "1 commit the older scan listed is not in the newer one.") ||
		!strings.Contains(out, "That is the window moving on, not a commit coming back.") {
		t.Errorf("a row that aged out of the feed was not explained as such:\n%s", out)
	}
	if strings.Contains(out, "aaaa1111") {
		t.Errorf("a row that left the window was listed as though it were a change:\n%s", out)
	}

	// The same commit removed in a repository and in a fork of it is two
	// pushes by two people, and keying on the commit id alone would drop one.
	from, to = fullPair()
	to.Removed = append(to.Removed, model.RemovedCommit{
		Repo: "octo-labs/alpha", Ref: "refs/heads/main", SHA: to.Removed[0].SHA, RemovedAt: pushedAt, Prov: stated(),
	})
	if res := Compare(from, to); len(res.Removed.Added) != 1 || res.Removed.Added[0].Repo != "octo-labs/alpha" {
		t.Errorf("added = %+v, want the push in the fork", res.Removed.Added)
	}
}

func TestSnapshotsReportARenameAndNotACrawl(t *testing.T) {
	from, to := fullPair()
	to.Snapshots = append(to.Snapshots, model.Snapshot{
		At:  time.Date(2026, 11, 2, 7, 0, 0, 0, time.UTC),
		URL: "https://web.archive.org/web/2/target", Name: "New Name", Prov: stated(),
	})

	res := Compare(from, to)
	want := &SnapshotNameChange{
		From: "Target Name", FromAt: captured,
		To: "New Name", ToAt: time.Date(2026, 11, 2, 7, 0, 0, 0, time.UTC),
	}
	if !reflect.DeepEqual(res.Snapshots.NameChange, want) {
		t.Fatalf("name change = %+v, want %+v", res.Snapshots.NameChange, want)
	}
	if res.Snapshots.Added != 1 || res.Snapshots.Gone != 0 {
		t.Errorf("captures only one scan read = %d new and %d gone, want 1 and 0", res.Snapshots.Added, res.Snapshots.Gone)
	}
	out := markdown(t, res)
	for _, line := range []string{
		"**The display name changed.**",
		"- Target Name (copy taken 2024-05-01), in the older scan",
		"- New Name (copy taken 2026-11-02), in the newer scan",
		"1 copy only the newer scan read.",
	} {
		if !strings.Contains(out, line) {
			t.Errorf("Markdown is missing %q:\n%s", line, out)
		}
	}

	// A copy archived before the account was created shows whoever held the
	// name then. The web collector marks those inferred, and a name read off
	// one of them is not this account's old name.
	from, to = fullPair()
	to.Snapshots = append(to.Snapshots, model.Snapshot{
		At:  time.Date(2026, 11, 2, 7, 0, 0, 0, time.UTC),
		URL: "https://web.archive.org/web/2/target", Name: "Somebody Else", Prov: guessed(),
	})
	if res := Compare(from, to); res.Snapshots.NameChange != nil {
		t.Errorf("a rename was claimed from a copy of somebody else's page: %+v", res.Snapshots.NameChange)
	}

	// A fresh crawl of a page that still shows the same name is not a change
	// worth a word beyond the count.
	from, to = fullPair()
	to.Snapshots = append(to.Snapshots, model.Snapshot{
		At:  time.Date(2026, 11, 2, 7, 0, 0, 0, time.UTC),
		URL: "https://web.archive.org/web/2/target", Name: "Target Name", Prov: stated(),
	})
	res = Compare(from, to)
	if res.Snapshots.NameChange != nil {
		t.Errorf("a second copy of the same name was reported as a rename: %+v", res.Snapshots.NameChange)
	}
	if out := markdown(t, res); strings.Contains(out, "The display name changed") {
		t.Errorf("a crawl was written up as a rename:\n%s", out)
	}
}

func TestPackagesAddedGoneAndRepublished(t *testing.T) {
	from, to := fullPair()
	to.Packages[0].Version = "1.3.0"
	to.Packages = append(to.Packages, model.Package{
		Registry: "crates.io", Name: "target-core", Version: "0.1.0", Repo: "target/beta", Prov: stated(),
	})
	from.Packages = append(from.Packages, model.Package{
		Registry: "pypi", Name: "target-tools", Version: "2.0.0", Prov: stated(),
	})

	res := Compare(from, to)
	wantVersion := []PackageVersionChange{{Registry: "npm", Name: "target-cli", From: "1.2.0", To: "1.3.0"}}
	if !reflect.DeepEqual(res.Packages.VersionChanged, wantVersion) {
		t.Errorf("version changes = %+v, want %+v", res.Packages.VersionChanged, wantVersion)
	}
	if len(res.Packages.Added) != 1 || res.Packages.Added[0].Name != "target-core" {
		t.Errorf("added = %+v, want target-core", res.Packages.Added)
	}
	if len(res.Packages.Removed) != 1 || res.Packages.Removed[0].Name != "target-tools" {
		t.Errorf("removed = %+v, want target-tools", res.Packages.Removed)
	}
	out := markdown(t, res)
	for _, want := range []string{
		"- npm target-cli: 1.2.0 to 1.3.0",
		"- crates.io target-core (version 0.1.0, built from target/beta)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Markdown is missing %q:\n%s", want, out)
		}
	}

	// A version one of the two scans never read is not a version that stayed
	// where it was.
	from, to = fullPair()
	to.Packages[0].Version = ""
	if res := Compare(from, to); len(res.Packages.VersionChanged) != 0 {
		t.Errorf("a version that was not read was reported as a change: %+v", res.Packages.VersionChanged)
	}
}

func TestIssuesAddedGoneAndClosed(t *testing.T) {
	from, to := fullPair()
	to.Issues[0].State = "closed"
	to.Issues = append(to.Issues, model.Issue{
		Repo: "octo-labs/engine", Number: 31, Title: "a question", Role: "commented", State: "open", Prov: stated(),
	})
	from.Issues = append(from.Issues, model.Issue{
		Repo: "octo-labs/engine", Number: 2, Title: "an old one", Role: "opened", State: "closed", Prov: stated(),
	})

	res := Compare(from, to)
	wantState := []IssueStateChange{{Repo: "acme-corp/platform", Number: 12, Title: "a bug", From: "open", To: "closed"}}
	if !reflect.DeepEqual(res.Issues.StateChanged, wantState) {
		t.Errorf("state changes = %+v, want %+v", res.Issues.StateChanged, wantState)
	}
	if len(res.Issues.Added) != 1 || res.Issues.Added[0].Number != 31 {
		t.Errorf("added = %+v, want issue 31", res.Issues.Added)
	}
	if len(res.Issues.Removed) != 1 || res.Issues.Removed[0].Number != 2 {
		t.Errorf("removed = %+v, want issue 2", res.Issues.Removed)
	}
	out := markdown(t, res)
	for _, want := range []string{
		`- acme-corp/platform \#12 (open to closed): a bug`,
		`- octo-labs/engine \#31 (commented, open): a question`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Markdown is missing %q:\n%s", want, out)
		}
	}
}

func TestThreadsListWhatArrivedAndCountWhatLeft(t *testing.T) {
	from, to := fullPair()
	to.Mentions = []model.Mention{{Kind: "pull_request", Repo: "acme-corp/platform", Number: 44, Title: "review please", Author: "a-friend", Prov: stated()}}
	to.Discussions = append(to.Discussions, model.Discussion{
		Role: "opened", Repo: "target/alpha", Number: 3, Title: "a plan", Author: "target", Prov: stated(),
	})

	res := Compare(from, to)
	if len(res.Mentions.Added) != 1 || res.Mentions.Added[0].Number != 44 || res.Mentions.Gone != 1 {
		t.Errorf("mentions = %+v, want one new thread and one counted as gone", res.Mentions)
	}
	if len(res.Discussions.Added) != 1 || res.Discussions.Added[0].Number != 3 || res.Discussions.Gone != 0 {
		t.Errorf("discussions = %+v, want one new discussion", res.Discussions)
	}
	out := markdown(t, res)
	for _, want := range []string{
		"## Threads naming the account",
		`- acme-corp/platform \#44 (pull request, opened by a-friend): review please`,
		"1 thread the older scan listed is not in the newer one.",
		"## Discussions",
		`- target/alpha \#3 (opened, opened by target): a plan`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Markdown is missing %q:\n%s", want, out)
		}
	}
	// A thread that left a capped search is not a thread that went away, so
	// none is listed as gone.
	if strings.Contains(out, "octo-labs/engine \\#5") {
		t.Errorf("a thread the newer search did not reach was listed as a removal:\n%s", out)
	}
}

func TestExtrasFieldByField(t *testing.T) {
	from, to := fullPair()
	to.Extras.Status = "head down"
	to.Extras.Pronouns = ""
	to.Extras.Flags = []string{"GitHub Star", "Campus Expert"}
	to.Extras.Pinned = []string{"target/alpha", "target/zeta"}
	to.Extras.Sponsors = count(5)
	to.Extras.Sponsoring = []string{"a-friend", "octocat"}
	to.Extras.SponsoringTotal = 2
	to.Extras.Watching = 14

	res := Compare(from, to)
	wantText := []TextChange{
		{Field: "pronouns", From: "they/them", To: ""},
		{Field: "status", From: "on holiday", To: "head down"},
	}
	if !reflect.DeepEqual(res.Extras.Text, wantText) {
		t.Errorf("text changes = %+v, want %+v", res.Extras.Text, wantText)
	}
	wantLists := []ListChange{
		{Field: "programmes GitHub lists", Added: []string{"Campus Expert"}},
		{Field: "pinned", Added: []string{"target/zeta"}, Removed: []string{"target/beta"}},
		{Field: "sponsoring", Added: []string{"octocat"}},
	}
	if !reflect.DeepEqual(res.Extras.Lists, wantLists) {
		t.Errorf("list changes = %+v, want %+v", res.Extras.Lists, wantLists)
	}
	wantCounts := []CountChange{
		{Field: "sponsors", From: 3, To: 5, Change: 2},
		{Field: "accounts sponsored", From: 1, To: 2, Change: 1},
		{Field: "repositories watched", From: 12, To: 14, Change: 2},
	}
	if !reflect.DeepEqual(res.Extras.Counts, wantCounts) {
		t.Errorf("count changes = %+v, want %+v", res.Extras.Counts, wantCounts)
	}
	out := markdown(t, res)
	for _, want := range []string{
		"## What the account says about itself",
		"so what follows is a list of changes and not a list of findings.",
		`- status: "on holiday" to "head down"`,
		"- pronouns: \"they/them\" to nothing",
		"- pinned: added target/zeta; no longer there: target/beta",
		"- sponsors: 3 to 5 (+2)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Markdown is missing %q:\n%s", want, out)
		}
	}

	// Sponsors is the one number in the section that can say it was not read.
	// Nil against a number is not a count that moved.
	from, to = fullPair()
	from.Extras.Sponsors = nil
	if res := Compare(from, to); len(res.Extras.Counts) != 0 {
		t.Errorf("a sponsor count that was never read was compared: %+v", res.Extras.Counts)
	}
}

// TestOlderReportPredatesTheSection is the case these sections have and the
// older ones do not: a stored scan from before the section existed. Its
// emptiness is not a measurement, and everything the newer scan holds would
// otherwise read as having arrived.
func TestOlderReportPredatesTheSection(t *testing.T) {
	cases := []struct {
		section   string
		subject   string
		collector string
		claimed   func(Result) int
	}{
		{"elsewhere", "Accounts elsewhere", "elsewhere, declared and packages",
			func(res Result) int { return len(res.Presence.Added) }},
		{"removed_commits", "Commits a push removed", "removed",
			func(res Result) int { return len(res.Removed.Added) }},
		{"snapshots", "Archived copies of the profile page", "web",
			func(res Result) int { return res.Snapshots.Added }},
		{"packages", "Published packages", "packages",
			func(res Result) int { return len(res.Packages.Added) }},
		{"issues", "Issue threads", "issues",
			func(res Result) int { return len(res.Issues.Added) }},
		{"mentions", "Threads naming the account", "mentions",
			func(res Result) int { return len(res.Mentions.Added) }},
		{"discussions", "Discussions taken part in", "discussions",
			func(res Result) int { return len(res.Discussions.Added) }},
		{"extras", "The account's own profile extras", "declared",
			func(res Result) int { return len(res.Extras.Text) + len(res.Extras.Lists) + len(res.Extras.Counts) }},
		{"access", "Repository access marks", "access",
			func(res Result) int { return len(res.Access.NewUnlisted) + len(res.Access.Added) }},
		// The keys are summarised by the commits collector, so that is the one
		// a plan can say was left out. A plan that names it settles nothing
		// for this section: TestScanThatNeverReadSignaturesClaimsNoNewKey.
		{"signing_keys", "Signing keys", "commits",
			func(res Result) int { return len(res.Signing.Added) + len(res.Signing.Web) }},
	}
	for _, c := range cases {
		t.Run(c.section+", stored before the section existed", func(t *testing.T) {
			// A report written before reports recorded their plan. Every
			// collector behind these sections came after plans did.
			from, to := fullScan(older), withSections(fullScan(newer))
			res := Compare(from, to)
			if n := c.claimed(res); n != 0 {
				t.Errorf("%d record(s) claimed as new, from a scan stored before the section existed", n)
			}
			want := c.subject + " were not collected in the older scan (it records no plan, so it was stored before this section existed)"
			cav := caveatFor(res, c.section)
			if cav == nil || !strings.HasPrefix(cav.Text, want) {
				t.Fatalf("caveat = %+v\n  want one starting %q", cav, want)
			}
			if got := statusOf(res, c.section); got != StatusNotCompared {
				t.Errorf("verdict = %q, want %q", got, StatusNotCompared)
			}
		})
		t.Run(c.section+", with its collectors skipped", func(t *testing.T) {
			// The scan is new enough to hold the section and was told not to
			// collect it, which it records in its plan and nowhere else.
			from, to := withSections(fullScan(older)), withSections(fullScan(newer))
			skipped := strings.Split(strings.ReplaceAll(c.collector, " and ", ", "), ", ")
			from.Plan = &model.Plan{Collectors: without(ranEverything, skipped), Skipped: skipped}
			blank(from)
			res := Compare(from, to)
			if n := c.claimed(res); n != 0 {
				t.Errorf("%d record(s) claimed as new, from a scan that was told not to look", n)
			}
			verb := "collector was skipped"
			if len(skipped) > 1 {
				verb = "collectors were skipped"
			}
			want := c.subject + " were not collected in the older scan (the " + c.collector + " " + verb + ")"
			if cav := caveatFor(res, c.section); cav == nil || !strings.HasPrefix(cav.Text, want) {
				t.Errorf("caveat = %+v\n  want one starting %q", cav, want)
			}
		})
	}
}

// blank empties every section this file is about, leaving the plan alone. The
// commits are left alone too, with the trace on them that says their
// signatures were read: a scan that looked and found no key.
func blank(r *model.Report) {
	r.Presence, r.Removed, r.Snapshots, r.Packages = nil, nil, nil, nil
	r.Issues, r.Mentions, r.Discussions, r.Extras = nil, nil, nil, nil
	r.Access, r.Signing = nil, nil
}

func without(all, drop []string) []string {
	var out []string
	for _, name := range all {
		if !contains(drop, name) {
			out = append(out, name)
		}
	}
	return out
}

// TestOneScanEmptyAndTheOtherNotIsAFinding is the other half of the rule: a
// scan that ran the collector and found nothing measured something, and what
// the other scan holds is then news.
func TestOneScanEmptyAndTheOtherNotIsAFinding(t *testing.T) {
	from, to := fullPair()
	blank(from)
	res := Compare(from, to)
	if len(res.Presence.Added) != 2 || len(res.Packages.Added) != 1 || len(res.Issues.Added) != 1 {
		t.Errorf("a clean scan that found nothing was treated as one that did not look: %+v", res)
	}
	if len(res.Access.NewUnlisted) != 1 || len(res.Access.Added) != 1 || len(res.Signing.Added) != 2 {
		t.Errorf("a scan that ran the access collector and read signatures, and found nothing, was treated as one that did not look: %+v %+v", res.Access, res.Signing)
	}
	if len(res.Caveats) != 0 {
		t.Errorf("a clean scan produced caveats: %+v", res.Caveats)
	}
	for _, id := range []string{"elsewhere", "packages", "issues", "extras", "access", "signing_keys"} {
		if got := statusOf(res, id); got != StatusChanged {
			t.Errorf("%s verdict = %q, want %q", id, got, StatusChanged)
		}
	}

	// And the same the other way round: the newer scan ran everything and
	// found nothing, which is a section emptied.
	from, to = fullPair()
	blank(to)
	res = Compare(from, to)
	if len(res.Presence.Removed) != 2 || len(res.Packages.Removed) != 1 || len(res.Issues.Removed) != 1 {
		t.Errorf("records that went away were not reported: %+v", res)
	}
	if res.Removed.Gone != 1 || res.Mentions.Gone != 1 || res.Discussions.Gone != 1 {
		t.Errorf("rows that left the capped sections were not counted: %+v %+v %+v", res.Removed, res.Mentions, res.Discussions)
	}
	if len(res.Access.Gone) != 2 || res.Signing.Gone != 2 {
		t.Errorf("rows that left the two sections read off a sample were not accounted for: %+v %+v", res.Access, res.Signing)
	}
}

// TestSectionEmptiedWithTheCollectorSayingWhy covers the gap path for the new
// sections: a collector that reported a gap cannot have its empty section
// read as a removal.
func TestSectionEmptiedWithTheCollectorSayingWhy(t *testing.T) {
	cases := []struct {
		section   string
		collector string
		gone      func(Result) int
	}{
		{"elsewhere", "elsewhere", func(res Result) int { return len(res.Presence.Removed) }},
		{"removed_commits", "removed", func(res Result) int { return res.Removed.Gone }},
		{"snapshots", "web", func(res Result) int { return res.Snapshots.Gone }},
		{"packages", "packages", func(res Result) int { return len(res.Packages.Removed) }},
		{"issues", "issues", func(res Result) int { return len(res.Issues.Removed) }},
		{"mentions", "mentions", func(res Result) int { return res.Mentions.Gone }},
		{"discussions", "discussions", func(res Result) int { return res.Discussions.Gone }},
		{"extras", "declared", func(res Result) int { return len(res.Extras.Text) }},
		// The signing keys are not in this table on purpose. Whether their
		// section was collected is read off the commits, and what the commits
		// collector warns about is shown another way:
		// TestSigningKeysGoneAreCountedAndTheCommitsWarningIsShown.
		{"access", "access", func(res Result) int { return len(res.Access.Gone) + len(res.Access.Unmarked) }},
	}
	for _, c := range cases {
		t.Run(c.section, func(t *testing.T) {
			from, to := fullPair()
			blank(to)
			warn(to, c.collector, "collector failed: rate limit exceeded")

			res := Compare(from, to)
			if n := c.gone(res); n != 0 {
				t.Errorf("%d record(s) reported as gone, although the %s collector said it fell short", n, c.collector)
			}
			cav := caveatFor(res, c.section)
			if cav == nil || !strings.Contains(cav.Text, "were not collected in the newer scan (the "+c.collector+" collector reported a gap)") {
				t.Fatalf("caveat = %+v, want one naming the collector that fell short", cav)
			}
			if want := []string{"newer scan, " + c.collector + ": collector failed: rate limit exceeded"}; !reflect.DeepEqual(cav.Evidence, want) {
				t.Errorf("caveat evidence = %q, want %q", cav.Evidence, want)
			}
			if got := statusOf(res, c.section); got != StatusNotCompared {
				t.Errorf("verdict = %q, want %q", got, StatusNotCompared)
			}
		})
	}
}

// TestCappedSectionIsShownToTheReader: a cap leaves the section populated, so
// nothing above catches it and the rows past the cap read as gone. The scans
// record the cap in a warning, and the comparison has to put that warning in
// front of the reader.
func TestCappedSectionIsShownToTheReader(t *testing.T) {
	const capped = "issue search stopped at 200 results: the list is a sample and not the whole of it"

	from, to := fullPair()
	to.Issues = nil
	to.Issues = append(to.Issues, model.Issue{Repo: "octo-labs/engine", Number: 77, Role: "commented", State: "open", Prov: stated()})
	warn(to, "issues", capped)

	res := Compare(from, to)
	if len(res.Issues.Removed) != 1 {
		t.Fatalf("removed = %+v, want the issue the capped scan did not reach", res.Issues.Removed)
	}
	cav := caveatFor(res, "")
	if cav == nil || !strings.Contains(cav.Text, "Collectors that warned in one scan and not in the other: issues.") {
		t.Fatalf("the cap the newer scan reported was not put in front of the reader: %+v", res.Caveats)
	}
	if want := []string{"newer scan only, issues: " + capped}; !reflect.DeepEqual(cav.Evidence, want) {
		t.Errorf("caveat evidence = %q, want %q", cav.Evidence, want)
	}
	if out := markdown(t, res); strings.Index(out, "## Read this first") > strings.Index(out, "## Issues") {
		t.Errorf("the cap has to be read before the list it explains:\n%s", out)
	}

	// Both scans capped in the same way stand on the same footing, and the
	// reader is not told twice about a limit that applies to both.
	warn(from, "issues", capped)
	if res := Compare(from, to); len(res.Caveats) != 0 {
		t.Errorf("two scans capped alike produced caveats: %+v", res.Caveats)
	}
}

// TestNewSectionsSurviveTheJSONOutput: the JSON output is the result and
// nothing else, so anything a consumer reads there has to come back the same.
func TestNewSectionsSurviveTheJSONOutput(t *testing.T) {
	from, to := fullPair()
	to.Presence[0].Basis = model.BasisProof
	to.Snapshots = append(to.Snapshots, model.Snapshot{
		At: time.Date(2026, 11, 2, 7, 0, 0, 0, time.UTC), Name: "New Name", Prov: stated(),
	})
	to.Packages[0].Version = "1.3.0"
	to.Issues[0].State = "closed"
	to.Extras.Status = "head down"
	// A new row that is the finding, a public membership no longer shown, a
	// key the profile stopped listing and GitHub's own key arriving.
	to.Access = append(to.Access, model.Access{
		Repo: "octo-labs/billing", Owner: "octo-labs", Standing: model.StandingCollaborator, Threads: 2,
		FirstSeen: pushedAt, LastSeen: pushedAt, OrgPublic: answer(false), Prov: stated(),
	})
	to.Access[1].Standing, to.Access[1].OrgPublic = model.StandingCollaborator, answer(false)
	to.Signing[0].Listed = answer(false)
	to.Signing = append(to.Signing, model.SigningKey{Kind: "web", Key: webKey, Commits: 1, FirstUsed: pushedAt, LastUsed: pushedAt, Prov: stated()})
	res := Compare(from, to)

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
		"\"elsewhere\": {",
		"\"basis_changed\": [",
		"\"stronger\": true",
		"\"name_change\": {",
		"\"version_changed\": [",
		"\"state_changed\": [",
		"\"extras\": {",
		"\"access\": {",
		"\"new_without_public_membership\": [",
		// The answer of the member list goes out as an answer. Left out, a
		// consumer could not tell "not listed" from "not checked".
		"\"org_public\": false",
		"\"standing_changed\": [",
		"\"from_org_public\": true",
		"\"to_org_public\": false",
		"\"signing_keys\": {",
		"\"listing_dropped\": [",
		"\"listed\": false",
		"\"github_own_key\": [",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("JSON output is missing %s:\n%s", want, buf.String())
		}
	}
}

// TestNewSectionsNeutraliseHostileText: every string in these sections was
// picked by somebody else. A handle on another service, a package name, an
// issue title and a status line are all text the account writes, and the
// status line is as free as a field gets.
func TestNewSectionsNeutraliseHostileText(t *testing.T) {
	const hostile = "![x](https://evil.example/t.png)"
	const html = "<img src=x onerror=alert(1)>"

	from, to := fullPair()
	to.Presence = append(to.Presence, model.Presence{
		Platform: hostile, Handle: html, URL: "https://evil.example/" + hostile,
		Name: hostile, Basis: html, Via: hostile, Prov: guessed(),
	})
	to.Presence[0].Basis = hostile
	to.Removed = append(to.Removed, model.RemovedCommit{
		Repo: hostile, Ref: html, SHA: "0000" + hostile, AuthorLogin: html, RemovedAt: pushedAt, Prov: stated(),
	})
	to.Snapshots = append(to.Snapshots, model.Snapshot{
		At: time.Date(2026, 11, 2, 7, 0, 0, 0, time.UTC), URL: html, Name: hostile, Prov: stated(),
	})
	to.Packages = append(to.Packages, model.Package{Registry: html, Name: hostile, Version: html, Repo: hostile, Prov: stated()})
	to.Issues = append(to.Issues, model.Issue{Repo: hostile, Number: 9, Title: html, Role: hostile, State: html, Prov: stated()})
	to.Mentions = append(to.Mentions, model.Mention{Kind: hostile, Repo: html, Number: 8, Title: hostile, Author: html, Prov: stated()})
	to.Discussions = append(to.Discussions, model.Discussion{Role: html, Repo: hostile, Number: 7, Title: html, Author: hostile, Prov: stated()})
	to.Extras.Status = hostile + "\n# a heading"
	to.Extras.Pronouns = html
	to.Extras.Pinned = append(to.Extras.Pinned, hostile)
	to.Extras.Sponsoring = append(to.Extras.Sponsoring, html)
	// A repository's name and its owner's are chosen by whoever owns it, and
	// a report loaded from a file can hold any standing, kind or key at all.
	// Every list of the two sections gets a row: new with no public
	// membership, new, changed, and gone.
	to.Access = append(to.Access,
		model.Access{Repo: html, Owner: hostile, Standing: model.StandingCollaborator, OrgPublic: answer(false), Threads: 1, Prov: stated()},
		model.Access{Repo: hostile, Owner: html, Standing: hostile, Threads: 1, Prov: stated()})
	to.Access[1].Standing = html
	from.Access = append(from.Access, model.Access{Repo: "gone " + hostile, Owner: hostile, Standing: html, OrgPublic: answer(false), Prov: stated()})
	to.Signing = append(to.Signing,
		model.SigningKey{Kind: hostile, Key: html, Commits: 1, Prov: stated()},
		model.SigningKey{Kind: "web", Key: hostile, Prov: stated()},
		model.SigningKey{Kind: html, Key: hostile, Listed: answer(false), Prov: stated()})
	from.Signing = append(from.Signing, model.SigningKey{Kind: html, Key: hostile, Listed: answer(true), Prov: stated()})

	res := Compare(from, to)
	if len(res.Access.NewUnlisted) != 1 || len(res.Access.Added) != 1 || len(res.Access.StandingChanged) != 1 || len(res.Access.Gone) != 1 ||
		len(res.Signing.Added) != 1 || len(res.Signing.Web) != 1 || len(res.Signing.Unlisted) != 1 {
		t.Fatalf("a list of the two sections holds no hostile row, so it was not tested: %+v %+v", res.Access, res.Signing)
	}
	out := markdown(t, res)
	for _, live := range []string{"![", "](", "<", ">"} {
		if strings.Contains(out, live) {
			t.Errorf("live Markdown or HTML %q survived:\n%s", live, out)
		}
	}
	for _, c := range "[]`" {
		if i := bare(out, c); i >= 0 {
			t.Errorf("unescaped %q at byte %d: %q", c, i, around(out, i))
		}
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "# Changes for ") && !strings.HasPrefix(l, "## ") {
			t.Errorf("a heading this package did not write: %q", l)
		}
	}
}

// TestStarredAndRecentActivityAreNotCompared pins a decision, not a
// behaviour. Both sections turn over on their own, and comparing them would
// bury every finding above in movement that means nothing.
func TestStarredAndRecentActivityAreNotCompared(t *testing.T) {
	from, to := fullPair()
	from.Starred = []model.Star{
		{Repo: "acme-corp/platform", Owner: "acme-corp", StarredAt: older, Prov: stated()},
		{Repo: "octo-labs/engine", Owner: "octo-labs", StarredAt: older, Prov: stated()},
	}
	to.Starred = []model.Star{{Repo: "a-friend/toolkit", Owner: "a-friend", StarredAt: newer, Prov: stated()}}
	from.Activity = []model.Activity{{Kind: "PushEvent", Repo: "target/alpha", At: older, Prov: stated()}}
	to.Activity = []model.Activity{{Kind: "WatchEvent", Repo: "a-friend/toolkit", At: newer, Prov: stated()}}

	res := Compare(from, to)
	if res.Changed() {
		t.Errorf("stars and events were compared after all: %+v", res.Sections)
	}
	if len(res.Caveats) != 0 {
		t.Errorf("stars and events produced caveats: %+v", res.Caveats)
	}
	for _, id := range []string{"starred", "stars", "recent_activity", "activity"} {
		if contains(sectionIDs(res), id) {
			t.Errorf("%s got a verdict, and both sections are meant to be left out", id)
		}
	}
	out := markdown(t, res)
	for _, name := range []string{"acme-corp/platform", "a-friend/toolkit", "PushEvent", "WatchEvent"} {
		if strings.Contains(out, name) {
			t.Errorf("%q reached the output, so a star or an event was compared:\n%s", name, out)
		}
	}
	// A reader who sees no section for them has to be told why, where they
	// would look for it.
	if !strings.Contains(out, "Starred repositories and recent activity are left out deliberately") {
		t.Errorf("the closing note does not say the two sections were left out on purpose:\n%s", out)
	}
}

/* -------------------------------------------- what GitHub says in passing --- */

// inOrder checks the pieces appear in out one after another.
func inOrder(t *testing.T, out string, pieces ...string) {
	t.Helper()
	from := 0
	for _, piece := range pieces {
		at := strings.Index(out[from:], piece)
		if at < 0 {
			t.Fatalf("%q is missing, or comes before the piece it should follow:\n%s", piece, out)
		}
		from += at + len(piece)
	}
}

// saysNoMoreThanTheMark checks the words the access section must never use.
// Each of them claims something GitHub's mark does not say: the collaborator
// mark is shown for an outside collaborator and for a member who does not
// show the membership alike, and a row leaving the list is not access ending.
func saysNoMoreThanTheMark(t *testing.T, out string) {
	t.Helper()
	for _, banned := range []string{"is a member of", "joined", "hidden membership", "lost access", "access removed", "access was removed"} {
		if strings.Contains(out, banned) {
			t.Errorf("the output says %q, which the mark does not:\n%s", banned, out)
		}
	}
}

// billing is a repository of the organization that does not list the account,
// as a scan finds it once the account has been let in.
func billing(change func(*model.Access)) model.Access {
	seen := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	v := model.Access{
		Repo: "octo-labs/billing", Owner: "octo-labs", Standing: model.StandingCollaborator, Threads: 2,
		FirstSeen: seen, LastSeen: seen.Add(48 * time.Hour), OrgPublic: answer(false), Prov: stated(),
	}
	if change != nil {
		change(&v)
	}
	return v
}

// TestNewAccessWithNoPublicMembershipLeadsTheComparison is what the access
// section is for. An organization's repository the account is newly marked as
// a collaborator in, while the organization does not list it, is how one
// notices that somebody has been let in somewhere that does not show them.
func TestNewAccessWithNoPublicMembershipLeadsTheComparison(t *testing.T) {
	seen := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	from, to := fullPair()
	to.Access = append(to.Access, billing(nil))
	// A new address as well, to see where the section sits among the others.
	to.Emails = append(to.Emails, model.Email{Address: "second@example.com", Prov: stated()})

	res := Compare(from, to)
	want := []AccessRef{{
		Repo: "octo-labs/billing", Owner: "octo-labs", Standing: model.StandingCollaborator, OrgPublic: answer(false),
		Threads: 2, FirstSeen: seen, LastSeen: seen.Add(48 * time.Hour),
	}}
	if !reflect.DeepEqual(res.Access.NewUnlisted, want) {
		t.Errorf("new access with no public membership = %+v, want %+v", res.Access.NewUnlisted, want)
	}
	if len(res.Access.Added) != 0 {
		t.Errorf("the finding was also filed with the other new rows: %+v", res.Access.Added)
	}
	if got := statusOf(res, "access"); got != StatusChanged {
		t.Errorf("verdict = %q, want %q", got, StatusChanged)
	}
	out := markdown(t, res)
	inOrder(t, out,
		"## Access to repositories",
		"The collaborator mark means the account has been given access: that is true of an outside collaborator and of a member of the owning organization who does not show the membership, and GitHub does not say which.",
		"**Given access to an organization's repositories, with no public membership: 1.** This is the strongest finding a comparison of two scans can carry.",
		// The older scan held no thread of the account's there, and the row
		// says no more than that.
		"the older scan held nothing in that repository to read the mark from, so the access may be older than that scan.",
		"- octo-labs/billing (has been given access, not in the public member list of octo-labs, marked on 2 threads or comments, first seen 2026-11-20, last seen 2026-11-22)\n",
		// Ahead of the lists of addresses and keys.
		"## Email addresses")
	saysNoMoreThanTheMark(t, out)

	// The same row is not the finding when the member list was not checked,
	// when it holds the account, or when the mark is another one. Each of
	// those is listed, and none of them under the words above.
	for name, c := range map[string]struct {
		change func(*model.Access)
		line   string
	}{
		"the member list was not checked": {func(v *model.Access) { v.OrgPublic = nil },
			"- octo-labs/billing (has been given access, no public member list was checked for its owner, marked on 2 threads or comments, first seen 2026-11-20, last seen 2026-11-22)\n"},
		"the member list holds the account": {func(v *model.Access) { v.OrgPublic = answer(true) },
			"- octo-labs/billing (has been given access, in the public member list of octo-labs, marked on 2 threads or comments, first seen 2026-11-20, last seen 2026-11-22)\n"},
		"a public member": {func(v *model.Access) { v.Standing, v.OrgPublic = model.StandingMember, answer(true) },
			"- octo-labs/billing (public member of the organization that owns it, marked on 2 threads or comments, first seen 2026-11-20, last seen 2026-11-22)\n"},
		"its own repository": {func(v *model.Access) { v.Standing, v.OrgPublic = model.StandingOwner, nil },
			"- octo-labs/billing (owns the repository, marked on 2 threads or comments, first seen 2026-11-20, last seen 2026-11-22)\n"},
		"a standing this version does not know": {func(v *model.Access) { v.Standing = "triage" },
			"- octo-labs/billing (marked \"triage\", marked on 2 threads or comments, first seen 2026-11-20, last seen 2026-11-22)\n"},
	} {
		from, to := fullPair()
		to.Access = append(to.Access, billing(c.change))
		res := Compare(from, to)
		if len(res.Access.NewUnlisted) != 0 || len(res.Access.Added) != 1 {
			t.Errorf("%s: filed as %+v, want one row among the other new ones", name, res.Access)
		}
		out := markdown(t, res)
		if strings.Contains(out, "strongest finding") || strings.Contains(out, "with no public membership:") {
			t.Errorf("%s: worded as access with no public membership:\n%s", name, out)
		}
		inOrder(t, out, "**Newly listed: 1.**", c.line)
		saysNoMoreThanTheMark(t, out)
	}

	// With both kinds of new row, the finding comes first and apart.
	from, to = fullPair()
	to.Access = append(to.Access, billing(nil), billing(func(v *model.Access) { v.Repo, v.Owner, v.OrgPublic = "a-friend/dotfiles", "a-friend", nil }))
	inOrder(t, markdown(t, Compare(from, to)),
		"**Given access to an organization's repositories, with no public membership: 1.**", "- octo-labs/billing (",
		"**Newly listed: 1.**", "- a-friend/dotfiles (")
}

// TestNewAccessRowIsReadAgainstTheOlderScansOwnThreads: a row is new to the
// scan before it is new to the world. Measured, the mark on a thread is its
// author's standing when it is read, so a thread the account opened in the
// same repository, held by the older scan, says where the account stood then.
func TestNewAccessRowIsReadAgainstTheOlderScansOwnThreads(t *testing.T) {
	compare := func(bend func(from *model.Report)) Result {
		from, to := fullPair()
		to.Access = append(to.Access, billing(nil))
		bend(from)
		return Compare(from, to)
	}

	// The older scan read a pull request of the account's there and GitHub
	// marked it a contributor then: the standing rose between the scans.
	res := compare(func(from *model.Report) {
		from.PRs = append(from.PRs, model.PullRequest{Repo: "Octo-Labs/Billing", Number: 3, Association: "CONTRIBUTOR"})
	})
	if len(res.Access.NewUnlisted) != 1 || !res.Access.NewUnlisted[0].WasLower {
		t.Fatalf("a standing read on both sides was not marked as one that rose: %+v", res.Access)
	}
	if out := markdown(t, res); !strings.Contains(out, "- octo-labs/billing (has been given access, not in the public member list of octo-labs, "+
		"marked on 2 threads or comments, first seen 2026-11-20, last seen 2026-11-22, the older scan read a thread there with no such mark)\n") {
		t.Errorf("the row does not say the older scan read a thread there:\n%s", out)
	}

	// An issue the account opened says the same. One it only commented in
	// carries the standing of whoever opened it, which says nothing.
	res = compare(func(from *model.Report) {
		from.Issues = append(from.Issues, model.Issue{Repo: "octo-labs/billing", Number: 4, Role: "commented", Association: "NONE"})
	})
	if len(res.Access.NewUnlisted) != 1 || res.Access.NewUnlisted[0].WasLower {
		t.Errorf("somebody else's standing was read as the account's: %+v", res.Access)
	}
	res = compare(func(from *model.Report) {
		from.Issues = append(from.Issues, model.Issue{Repo: "octo-labs/billing", Number: 5, Role: "opened", Association: "NONE"})
	})
	if len(res.Access.NewUnlisted) != 1 || !res.Access.NewUnlisted[0].WasLower {
		t.Errorf("an issue the account opened was not read for its standing: %+v", res.Access)
	}

	// A thread in a repository with a name like it, or of the same name under
	// another owner, is about another repository, whatever it is marked.
	res = compare(func(from *model.Report) {
		from.PRs = append(from.PRs,
			model.PullRequest{Repo: "octo-labs/billing-old", Number: 3, Association: "CONTRIBUTOR"},
			model.PullRequest{Repo: "octo-labs/bill", Number: 4, Association: "MEMBER"},
			model.PullRequest{Repo: "acme-corp/billing", Number: 5, Association: "COLLABORATOR"})
	})
	if len(res.Access.NewUnlisted) != 1 || res.Access.NewUnlisted[0].WasLower {
		t.Errorf("a thread in a look-alike repository was read as one in this repository: %+v", res.Access)
	}

	// A thread with no mark on it, or with a word GitHub does not use,
	// settles nothing either way.
	for _, word := range []string{"", "ADMIN", "MANNEQUIN"} {
		res = compare(func(from *model.Report) {
			from.PRs = append(from.PRs, model.PullRequest{Repo: "octo-labs/billing", Number: 3, Association: word})
		})
		if len(res.Access.NewUnlisted) != 1 || res.Access.NewUnlisted[0].WasLower {
			t.Errorf("a thread marked %q was taken for a measurement: %+v", word, res.Access)
		}
	}

	// The older scan read the mark itself on a thread there and listed no
	// row. Whatever kept the row out, the standing is not new, and one mark
	// above a contributor outweighs a lower one read beside it.
	for _, word := range []string{"COLLABORATOR", "MEMBER", "OWNER", "collaborator"} {
		res = compare(func(from *model.Report) {
			from.PRs = append(from.PRs,
				model.PullRequest{Repo: "octo-labs/billing", Number: 3, Association: "CONTRIBUTOR"},
				model.PullRequest{Repo: "octo-labs/billing", Number: 6, Association: word})
		})
		if len(res.Access.NewUnlisted)+len(res.Access.Added) != 0 {
			t.Errorf("a standing the older scan read as %s was announced as new: %+v", word, res.Access)
		}
		if got := statusOf(res, "access"); got != StatusIdentical {
			t.Errorf("older scan read %s: verdict = %q, want %q", word, got, StatusIdentical)
		}
	}
}

// TestAccessRowThatLeftIsNotAccessThatEnded: the rows are read off capped
// lists of threads and comments, so one that left has most likely only fallen
// outside what the newer scan read. The comparison says that, and says more
// only when the newer scan itself read the account's standing there.
func TestAccessRowThatLeftIsNotAccessThatEnded(t *testing.T) {
	left := []AccessRef{{
		Repo: "octo-labs/engine", Owner: "octo-labs", Standing: model.StandingCollaborator, OrgPublic: answer(false),
		Threads: 3, FirstSeen: markedAt, LastSeen: markedAt.Add(48 * time.Hour),
	}}
	const line = "- octo-labs/engine (in the older scan: has been given access, not in the public member list of octo-labs, " +
		"marked on 3 threads or comments, first seen 2026-10-02, last seen 2026-10-04)\n"

	from, to := fullPair()
	to.Access = to.Access[1:]
	res := Compare(from, to)
	if !reflect.DeepEqual(res.Access.Gone, left) || len(res.Access.Unmarked) != 0 {
		t.Errorf("gone = %+v and no longer marked = %+v, want the one row as gone", res.Access.Gone, res.Access.Unmarked)
	}
	out := markdown(t, res)
	inOrder(t, out, "**No longer listed: 1.** The mark is read off the threads and comments a scan holds, and those are capped lists",
		"so this is most likely the sample moving, and it says nothing about the access itself.", line)
	if strings.Contains(out, "No longer marked above a contributor") {
		t.Errorf("a row the newer scan had nothing to read against was written up as a standing that changed:\n%s", out)
	}
	saysNoMoreThanTheMark(t, out)

	// The newer scan read a pull request of the account's in that repository
	// and it carries no mark above a contributor. That is not the sample.
	to.PRs[0].Association = "CONTRIBUTOR"
	res = Compare(from, to)
	if !reflect.DeepEqual(res.Access.Unmarked, left) || len(res.Access.Gone) != 0 {
		t.Errorf("no longer marked = %+v and gone = %+v, want the one row as no longer marked", res.Access.Unmarked, res.Access.Gone)
	}
	out = markdown(t, res)
	inOrder(t, out, "**No longer marked above a contributor: 1.** The older scan listed these repositories. "+
		"The newer scan read a thread the account opened in each of them, and it carries no mark above a contributor.",
		"so this is the standing that changed and not the sample.", line)
	if strings.Contains(out, "No longer listed") || strings.Contains(out, "sample moving") {
		t.Errorf("a standing the newer scan read as lower was written up as the sample moving:\n%s", out)
	}
	saysNoMoreThanTheMark(t, out)

	// The newer scan still reads the mark on a thread of its own, so the
	// standing is still there and nothing is said about the missing row.
	to.PRs[0].Association = "COLLABORATOR"
	res = Compare(from, to)
	if len(res.Access.Gone)+len(res.Access.Unmarked) != 0 || statusOf(res, "access") != StatusIdentical {
		t.Errorf("a standing the newer scan still reads was reported as gone: %+v", res.Access)
	}
}

// TestStandingChangesAreToldApartByDirection: between member and collaborator
// the two directions mean opposite things, and neither says as much as it
// seems to. Each gets its own list and the sentence that says what GitHub
// leaves open.
func TestStandingChangesAreToldApartByDirection(t *testing.T) {
	const (
		shown   = "- octo-labs/engine: was given access and not in the public member list of octo-labs, now a public member of the owning organization\n"
		unshown = "- acme-corp/platform: was a public member of the owning organization, now given access and not in the public member list of acme-corp\n"
	)

	// The account is now shown as a public member where it was marked as a
	// collaborator.
	from, to := fullPair()
	to.Access[0].Standing, to.Access[0].OrgPublic = model.StandingMember, answer(true)
	res := Compare(from, to)
	want := []AccessStandingChange{{
		Repo: "octo-labs/engine", Owner: "octo-labs", From: model.StandingCollaborator, To: model.StandingMember,
		FromOrgPublic: answer(false), ToOrgPublic: answer(true),
	}}
	if !reflect.DeepEqual(res.Access.StandingChanged, want) {
		t.Errorf("standing changes = %+v, want %+v", res.Access.StandingChanged, want)
	}
	out := markdown(t, res)
	inOrder(t, out, "**Now shown as a public member: 1.**",
		"A membership that was there all along and has now been made public reads this way, and so does a new one: GitHub does not say which.", shown)
	if strings.Contains(out, "No longer shown as a public member") {
		t.Errorf("a membership now shown was worded as one no longer shown:\n%s", out)
	}
	saysNoMoreThanTheMark(t, out)

	// The other way round: no longer shown as a public member, and still
	// marked as having access.
	from, to = fullPair()
	to.Access[1].Standing, to.Access[1].OrgPublic = model.StandingCollaborator, answer(false)
	res = Compare(from, to)
	want = []AccessStandingChange{{
		Repo: "acme-corp/platform", Owner: "acme-corp", From: model.StandingMember, To: model.StandingCollaborator,
		FromOrgPublic: answer(true), ToOrgPublic: answer(false),
	}}
	if !reflect.DeepEqual(res.Access.StandingChanged, want) {
		t.Errorf("standing changes = %+v, want %+v", res.Access.StandingChanged, want)
	}
	out = markdown(t, res)
	inOrder(t, out, "**No longer shown as a public member, still marked as having access: 1.**",
		"A membership made private reads this way, and so does a member who left and was kept on with access: GitHub does not say which.", unshown)
	if strings.Contains(out, "Now shown as a public member") {
		t.Errorf("a membership no longer shown was worded as one now shown:\n%s", out)
	}
	saysNoMoreThanTheMark(t, out)

	// Both at once are two lists, and a change that is neither is a third.
	from, to = fullPair()
	to.Access[0].Standing, to.Access[0].OrgPublic = model.StandingMember, answer(true)
	to.Access[1].Standing, to.Access[1].OrgPublic = model.StandingCollaborator, answer(false)
	from.Access = append(from.Access, model.Access{Repo: "target/alpha", Owner: "target", Standing: model.StandingCollaborator, Prov: stated()})
	to.Access = append(to.Access, model.Access{Repo: "target/alpha", Owner: "target", Standing: model.StandingOwner, Prov: stated()})
	out = markdown(t, Compare(from, to))
	inOrder(t, out, "**No longer shown as a public member, still marked as having access: 1.**", unshown,
		"**Now shown as a public member: 1.**", shown,
		"**Standing changed in another way: 1**", "- target/alpha: was given access, now the owner of the repository\n")

	// The same standing spelled in another case did not move, and a standing
	// one scan did not record is not a standing that moved.
	from, to = fullPair()
	to.Access[0].Standing = "Collaborator"
	to.Access[1].Standing = ""
	if res := Compare(from, to); len(res.Access.StandingChanged) != 0 || statusOf(res, "access") != StatusIdentical {
		t.Errorf("a standing that did not move was reported as changed: %+v", res.Access.StandingChanged)
	}

	// The collaborator mark both times, and the owner's member list answering
	// differently: the row has stopped being access with no public
	// membership, which the reports of the two scans say, so the comparison
	// cannot call them identical.
	from, to = fullPair()
	to.Access[0].OrgPublic = answer(true)
	res = Compare(from, to)
	want = []AccessStandingChange{{
		Repo: "octo-labs/engine", Owner: "octo-labs", From: model.StandingCollaborator, To: model.StandingCollaborator,
		FromOrgPublic: answer(false), ToOrgPublic: answer(true),
	}}
	if !reflect.DeepEqual(res.Access.StandingChanged, want) {
		t.Errorf("standing changes = %+v, want %+v", res.Access.StandingChanged, want)
	}
	inOrder(t, markdown(t, res), "**Standing changed: 1**",
		"- octo-labs/engine: was given access and not in the public member list of octo-labs, now given access and in the public member list of octo-labs\n")
	// A list one scan did not check is not a list that changed its answer.
	to.Access[0].OrgPublic = nil
	if res := Compare(from, to); len(res.Access.StandingChanged) != 0 {
		t.Errorf("a member list that was not checked was read as one that changed its answer: %+v", res.Access.StandingChanged)
	}
	// A collaborator row whose owner still lists the account contradicts "no
	// longer shown as a public member", so it is listed without those words.
	from, to = fullPair()
	to.Access[1].Standing = model.StandingCollaborator
	out = markdown(t, Compare(from, to))
	if strings.Contains(out, "No longer shown as a public member") {
		t.Errorf("a row the owner still lists was worded as no longer shown:\n%s", out)
	}
	inOrder(t, out, "**Standing changed: 1**",
		"- acme-corp/platform: was a public member of the owning organization, now given access and in the public member list of acme-corp\n")
}

// TestAccessAndSigningKeysAreMatchedWithoutCase: a repository's name is not
// case sensitive on GitHub and a key id is hex, so the same row spelled in
// another case is the same row. Matched with case, every such row would read
// as one gone and one arrived.
func TestAccessAndSigningKeysAreMatchedWithoutCase(t *testing.T) {
	from, to := fullPair()
	to.Access[0].Repo = "Octo-Labs/Engine"
	to.Signing[0].Kind = "SSH"
	to.Signing[1].Key = "aaaabbbbccccdddd"
	if res := Compare(from, to); res.Changed() {
		t.Errorf("the same rows in another case read as a change: %+v %+v", res.Access, res.Signing)
	}
	// A key with no id cannot be matched to anything, so it is dropped and
	// not counted twice.
	if got := signingKey(model.SigningKey{Kind: "pgp"}); got != "" {
		t.Errorf("signingKey of a key with no id = %q, want empty", got)
	}
}

// TestCappedAccessReadIsShownToTheReader: the access collector reads a capped
// number of the account's comments. A cap leaves the section populated, so
// the warning is the only trace of it, and the reader has to see it before a
// list of rows that left.
func TestCappedAccessReadIsShownToTheReader(t *testing.T) {
	const capped = "the account's comments were read 200 deep: standing in a repository it only commented in before that was not read"

	from, to := fullPair()
	to.Access = to.Access[:1]
	warn(to, "access", capped)
	res := Compare(from, to)
	if len(res.Access.Gone) != 1 || res.Access.Gone[0].Repo != "acme-corp/platform" {
		t.Fatalf("gone = %+v, want the row the capped scan did not reach", res.Access.Gone)
	}
	cav := caveatFor(res, "")
	if cav == nil || !strings.Contains(cav.Text, "Collectors that warned in one scan and not in the other: access.") {
		t.Fatalf("the cap the newer scan reported was not put in front of the reader: %+v", res.Caveats)
	}
	if want := []string{"newer scan only, access: " + capped}; !reflect.DeepEqual(cav.Evidence, want) {
		t.Errorf("caveat evidence = %q, want %q", cav.Evidence, want)
	}
	if out := markdown(t, res); strings.Index(out, "## Read this first") > strings.Index(out, "## Access to repositories") {
		t.Errorf("the cap has to be read before the list it explains:\n%s", out)
	}
	// Both scans capped alike stand on the same footing.
	warn(from, "access", capped)
	if res := Compare(from, to); len(res.Caveats) != 0 {
		t.Errorf("two scans capped alike produced caveats: %+v", res.Caveats)
	}
}

// TestScanFromBeforeTheAccessCollectorClaimsNoNewAccess is the comparison
// every stored scan meets first: one written by a version that had no access
// collector against one that has. The older scan records its plan, the plan
// does not name the collector, and every row of the newer scan would
// otherwise read as access given since.
func TestScanFromBeforeTheAccessCollectorClaimsNoNewAccess(t *testing.T) {
	from, to := fullPair()
	from.Access = nil
	from.Plan = &model.Plan{Collectors: without(ranEverything, []string{"access"})}

	res := Compare(from, to)
	if n := len(res.Access.NewUnlisted) + len(res.Access.Added); n != 0 {
		t.Errorf("%d row(s) claimed as new, from a scan that had no access collector", n)
	}
	cav := caveatFor(res, "access")
	if want := "Repository access marks were not collected in the older scan (the access collector did not run), " +
		"so no arrival, departure or change of standing is claimed for them."; cav == nil || cav.Text != want {
		t.Fatalf("caveat = %+v\n  want %q", cav, want)
	}
	if got := statusOf(res, "access"); got != StatusNotCompared {
		t.Errorf("verdict = %q, want %q", got, StatusNotCompared)
	}
	if out := markdown(t, res); strings.Contains(out, "## Access to repositories") || strings.Contains(out, "strongest finding") {
		t.Errorf("a section that was not compared still got a heading:\n%s", out)
	}
}

// TestScanWithNoProfileClaimsNothingAboutAccessOrKeys: a scan that never read
// the account holds no row and no key, and says nothing about either. Both
// sections join the one caveat that scan gets, and are not given two of
// their own.
func TestScanWithNoProfileClaimsNothingAboutAccessOrKeys(t *testing.T) {
	from := withSections(fullScan(older))
	to := &model.Report{Target: "target", StartedAt: newer, FinishedAt: newer, Tool: "gosint"}

	res := Compare(from, to)
	if n := len(res.Access.Gone) + len(res.Access.Unmarked) + res.Signing.Gone; n != 0 {
		t.Errorf("%d row(s) reported as gone, from a scan that never read the account", n)
	}
	for _, id := range []string{"access", "signing_keys"} {
		if got := statusOf(res, id); got != StatusNotCompared {
			t.Errorf("%s verdict = %q, want %q", id, got, StatusNotCompared)
		}
		cav := caveatFor(res, id)
		if cav == nil || !strings.Contains(cav.Text, "were not collected in the newer scan (it never read the account's profile), so nothing is claimed about them.") ||
			!contains(cav.About, "access") || !contains(cav.About, "signing_keys") {
			t.Errorf("%s: caveat = %+v, want the one shared by every section that scan left empty", id, cav)
		}
	}
}

// TestKeyNoLongerListedOnTheProfileIsTheFinding: what the profile says about
// a key both scans read is the one change in this section that does not
// depend on which commits a scan happened to read.
func TestKeyNoLongerListedOnTheProfileIsTheFinding(t *testing.T) {
	const (
		ssh = "- SSH " + laptopKey + " (4 commits, first used 2026-09-14, last used 2026-09-17)\n"
		pgp = "- PGP AAAABBBBCCCCDDDD (2 commits, used 2026-09-14)\n"
	)

	from, to := fullPair()
	to.Signing[0].Listed = answer(false)
	// A key the profile newly lists and an account elsewhere now proven, to
	// see where the section sits.
	to.Keys = append(to.Keys, model.Key{Kind: "gpg", Fingerprint: "EEEEFFFF00001111", Prov: stated()})
	to.Presence[0].Basis = model.BasisProof
	res := Compare(from, to)
	want := []SigningKeyRef{{
		Kind: "ssh", Key: laptopKey, Commits: 4, FirstUsed: signedAt, LastUsed: signedAt.Add(72 * time.Hour), Listed: answer(false),
	}}
	if !reflect.DeepEqual(res.Signing.Unlisted, want) {
		t.Errorf("keys no longer listed = %+v, want %+v", res.Signing.Unlisted, want)
	}
	if len(res.Signing.Listed)+len(res.Signing.Added)+len(res.Signing.Web)+res.Signing.Gone != 0 {
		t.Errorf("one listing changed and more than that was reported: %+v", res.Signing)
	}
	out := markdown(t, res)
	inOrder(t, out, "## Published keys", "## Signing keys",
		"**No longer listed on the profile: 1.** Both scans read commits signed with these keys.",
		"the account has stopped listing a key its commits are signed with.", ssh,
		"## Accounts elsewhere")
	if strings.Contains(out, "Now listed on the profile") {
		t.Errorf("a key no longer listed was worded as one now listed:\n%s", out)
	}

	// The other way round means the opposite: a key the account already
	// signed with has been put on its profile.
	from, to = fullPair()
	from.Signing[0].Listed = answer(false)
	res = Compare(from, to)
	if len(res.Signing.Listed) != 1 || res.Signing.Listed[0].Key != laptopKey || len(res.Signing.Unlisted) != 0 {
		t.Errorf("a key newly listed was not reported as that: %+v", res.Signing)
	}
	out = markdown(t, res)
	inOrder(t, out, "**Now listed on the profile: 1.**", "a key the account already signed with has been put on its profile.", ssh)
	if strings.Contains(out, "No longer listed on the profile") {
		t.Errorf("a key now listed was worded as one no longer listed:\n%s", out)
	}

	// Both in one comparison are two lists.
	from, to = fullPair()
	to.Signing[0].Listed = answer(false)
	from.Signing[1].Listed = answer(false)
	inOrder(t, markdown(t, Compare(from, to)), "**No longer listed on the profile: 1.**", ssh, "**Now listed on the profile: 1.**", pgp)

	// A listing either scan could not check is neither answer, so nothing
	// about it changed.
	for name, bend := range map[string]func(from, to *model.Report){
		"the older scan could not check": func(from, to *model.Report) { from.Signing[0].Listed, to.Signing[0].Listed = nil, answer(false) },
		"the newer scan could not check": func(from, to *model.Report) { to.Signing[0].Listed = nil },
		"neither scan could check":       func(from, to *model.Report) { from.Signing[0].Listed, to.Signing[0].Listed = nil, nil },
	} {
		from, to := fullPair()
		bend(from, to)
		res := Compare(from, to)
		if len(res.Signing.Unlisted)+len(res.Signing.Listed) != 0 || statusOf(res, "signing_keys") != StatusIdentical {
			t.Errorf("%s: a change of listing was claimed: %+v", name, res.Signing)
		}
	}
}

// TestNewSigningKeyAndKeyThatLeftTheSample: the keys follow the commits a
// scan read. A new one is listed with the dates that say whether it is new to
// the account or only to the scan, and one that left is counted and never
// listed as a key given up.
func TestNewSigningKeyAndKeyThatLeftTheSample(t *testing.T) {
	used := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	from, to := fullPair()
	to.Signing = append(to.Signing,
		model.SigningKey{Kind: "x509", Key: "5555666677778888", Commits: 1, FirstUsed: used, LastUsed: used, Prov: stated()},
		model.SigningKey{Kind: "pgp", Key: "1111222233334444", Commits: 5, FirstUsed: used, LastUsed: used.Add(24 * time.Hour), Listed: answer(false), Prov: stated()},
		model.SigningKey{Kind: "pgp", Key: "CCCCDDDDEEEEFFFF", Commits: 3, FirstUsed: signedAt, LastUsed: used, Listed: answer(true), Prov: stated()})
	from.Signing = append(from.Signing,
		model.SigningKey{Kind: "pgp", Key: "9999AAAA0000BBBB", Commits: 7, FirstUsed: signedAt, LastUsed: signedAt, Listed: answer(true), Prov: stated()})

	res := Compare(from, to)
	want := []SigningKeyRef{
		{Kind: "pgp", Key: "1111222233334444", Commits: 5, FirstUsed: used, LastUsed: used.Add(24 * time.Hour), Listed: answer(false)},
		{Kind: "pgp", Key: "CCCCDDDDEEEEFFFF", Commits: 3, FirstUsed: signedAt, LastUsed: used, Listed: answer(true)},
		{Kind: "x509", Key: "5555666677778888", Commits: 1, FirstUsed: used, LastUsed: used},
	}
	if !reflect.DeepEqual(res.Signing.Added, want) {
		t.Errorf("new keys = %+v, want %+v", res.Signing.Added, want)
	}
	if res.Signing.Gone != 1 {
		t.Errorf("keys only the older scan read = %d, want 1", res.Signing.Gone)
	}
	out := markdown(t, res)
	inOrder(t, out, "**New: 3.** Keys the newer scan read out of signatures and the older scan did not.",
		"A first use dated before the older scan is a key that was already in use then, in commits that scan did not read.",
		// The three answers about the profile are three different things.
		"- PGP 1111222233334444 (5 commits, first used 2026-11-25, last used 2026-11-26, not listed on the profile)\n",
		"- PGP CCCCDDDDEEEEFFFF (3 commits, first used 2026-09-14, last used 2026-11-25, listed on the profile)\n",
		"- X.509 5555666677778888 (1 commit, used 2026-11-25, whether the profile lists it could not be checked)\n",
		"1 key the older scan read out of signatures is not in the newer one.",
		"which is the sample moving and not a key given up.")
	if strings.Contains(out, "9999AAAA0000BBBB") {
		t.Errorf("a key that left the sample was listed as though it were a change:\n%s", out)
	}
}

// TestGitHubsOwnKeyIsNotAnnouncedAsTheAccounts: GitHub signs with its own key
// what is committed in the browser on its website. Measured, that includes a
// pull request somebody else merged there by squashing it, which keeps its
// author. So the key arriving is neither a key of the account's nor proof the
// account was at the browser.
func TestGitHubsOwnKeyIsNotAnnouncedAsTheAccounts(t *testing.T) {
	used := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	from, to := fullPair()
	to.Signing = append(to.Signing, model.SigningKey{Kind: "web", Key: webKey, Commits: 6, FirstUsed: used, LastUsed: used.Add(24 * time.Hour), Prov: stated()})

	res := Compare(from, to)
	want := []SigningKeyRef{{Kind: "web", Key: webKey, Commits: 6, FirstUsed: used, LastUsed: used.Add(24 * time.Hour)}}
	if !reflect.DeepEqual(res.Signing.Web, want) || len(res.Signing.Added) != 0 {
		t.Errorf("GitHub's own key = %+v and new keys = %+v, want it apart from the account's keys", res.Signing.Web, res.Signing.Added)
	}
	out := markdown(t, res)
	inOrder(t, out, "**Signed with GitHub's own key: 1.** New to the newer scan, and no key of the account's.",
		"so it does not show the account itself at the browser.",
		"- GitHub's own key 0123456789ABCDEF (6 commits, first used 2026-11-25, last used 2026-11-26)\n")
	if strings.Contains(out, "**New: ") {
		t.Errorf("GitHub's own key was announced as a new key of the account's:\n%s", out)
	}

	// It is on nobody's profile, so there is no listing of it to change.
	from, to = fullPair()
	from.Signing = append(from.Signing, model.SigningKey{Kind: "web", Key: webKey, Listed: answer(true), Prov: stated()})
	to.Signing = append(to.Signing, model.SigningKey{Kind: "web", Key: webKey, Listed: answer(false), Prov: stated()})
	if res := Compare(from, to); res.Changed() {
		t.Errorf("a listing of GitHub's own key was compared: %+v", res.Signing)
	}
}

// TestScanThatNeverReadSignaturesClaimsNoNewKey is the trap in this section.
// The keys are summarised by the commits collector, which is far older than
// the reading of signatures. A report stored before that names the collector
// in its plan and holds no key because nobody looked, and its plan cannot say
// so: the commits can.
func TestScanThatNeverReadSignaturesClaimsNoNewKey(t *testing.T) {
	const unread = "none of its commits records a signature or GitHub's verdict on one: it predates their reading, or its commits come from search, which returns neither"
	verified := true
	// What an older version stored for a walked commit: GitHub's yes or no,
	// and nothing about how the commit was signed.
	walked := []model.Commit{{SHA: "c0ffee", Repo: "target/alpha", Verified: &verified}}

	from, to := fullPair()
	from.Signing, from.Commits = nil, walked
	// The cap the commits collector reports for most accounts, in both
	// scans. It is not why the older scan holds no key, and it must not cost
	// the comparison what the collector counted.
	warn(from, "commits", "walked the 25 most active repositories commit by commit, 31 others were not walked")
	warn(to, "commits", "walked the 25 most active repositories commit by commit, 34 others were not walked")
	from.Stats = append(from.Stats, model.Stat{Label: "Commits read", Value: 300, Collector: "commits"})
	to.Stats = append(to.Stats, model.Stat{Label: "Commits read", Value: 320, Collector: "commits"})

	res := Compare(from, to)
	if n := len(res.Signing.Added) + len(res.Signing.Web); n != 0 {
		t.Errorf("%d key(s) claimed as new, from a scan that never read a signature", n)
	}
	cav := caveatFor(res, "signing_keys")
	if want := "Signing keys were not collected in the older scan (" + unread + "), so no new key and no change in what the profile lists is claimed for them."; cav == nil || cav.Text != want {
		t.Fatalf("caveat = %+v\n  want %q", cav, want)
	}
	if len(cav.Evidence) != 0 || len(res.Caveats) != 1 {
		t.Errorf("the routine cap of the commits collector was blamed, or said twice: %+v", res.Caveats)
	}
	if got := statusOf(res, "signing_keys"); got != StatusNotCompared {
		t.Errorf("verdict = %q, want %q", got, StatusNotCompared)
	}
	if want := []CounterChange{{Collector: "commits", Label: "Commits read", From: 300, To: 320, Change: 20}}; !reflect.DeepEqual(res.Counters, want) {
		t.Errorf("counters = %+v, want %+v: the commits collector did not fall short of what it counts", res.Counters, want)
	}

	// The same on the newer side. A scan that sampled commits by search, as
	// one with no token does, was handed neither a signature nor a verdict:
	// it holds no key, and the keys of the older scan did not go anywhere.
	from, to = fullPair()
	to.Signing, to.Commits = nil, []model.Commit{{SHA: "c0ffee", Repo: "target/alpha"}}
	res = Compare(from, to)
	if cav := caveatFor(res, "signing_keys"); res.Signing.Gone != 0 || cav == nil ||
		!strings.HasPrefix(cav.Text, "Signing keys were not collected in the newer scan ("+unread+")") {
		t.Errorf("keys counted as gone = %d, caveat = %+v", res.Signing.Gone, cav)
	}

	// A scan with no commits had nothing to read a signature out of.
	from, to = fullPair()
	from.Signing, from.Commits = nil, nil
	res = Compare(from, to)
	if cav := caveatFor(res, "signing_keys"); len(res.Signing.Added) != 0 || cav == nil ||
		!strings.HasPrefix(cav.Text, "Signing keys were not collected in the older scan (it holds no commits to read signatures out of)") {
		t.Errorf("new keys = %+v, caveat = %+v", res.Signing.Added, cav)
	}

	// And the other half of the rule. GitHub's verdict on a commit is written
	// for an unsigned one too, so a scan whose commits all say "unsigned" did
	// look, and found no key: what the newer scan holds is then new.
	from, to = fullPair()
	from.Signing = nil
	from.Commits = []model.Commit{{SHA: "c0ffee", Repo: "target/alpha", SigReason: "unsigned"}}
	res = Compare(from, to)
	if len(res.Signing.Added) != 2 || len(res.Caveats) != 0 {
		t.Errorf("a scan that read signatures and found none was treated as one that did not look: %+v, caveats %+v", res.Signing, res.Caveats)
	}
	if got := statusOf(res, "signing_keys"); got != StatusChanged {
		t.Errorf("verdict = %q, want %q", got, StatusChanged)
	}
}

// TestSigningKeysGoneAreCountedAndTheCommitsWarningIsShown: the signing keys
// are not judged by what the commits collector warns about, because a warning
// there bends the list whether it is empty or not. The keys that left are
// counted as the sample moving, and the warning that explains the sample is
// put in front of the reader the way any cap is.
func TestSigningKeysGoneAreCountedAndTheCommitsWarningIsShown(t *testing.T) {
	const failed = "commits for target/alpha failed: HTTP 502"

	from, to := fullPair()
	to.Signing = nil
	warn(to, "commits", failed)
	res := Compare(from, to)
	if res.Signing.Gone != 2 || len(res.Signing.Unlisted) != 0 {
		t.Errorf("signing keys = %+v, want two counted as no longer seen and nothing else", res.Signing)
	}
	if cav := caveatFor(res, "signing_keys"); cav != nil {
		t.Errorf("a scan whose commits say their signatures were read was called one that did not collect the keys: %q", cav.Text)
	}
	cav := caveatFor(res, "")
	if cav == nil || !strings.Contains(cav.Text, "Collectors that warned in one scan and not in the other: commits.") {
		t.Fatalf("the failure the newer scan reported was not put in front of the reader: %+v", res.Caveats)
	}
	if want := []string{"newer scan only, commits: " + failed}; !reflect.DeepEqual(cav.Evidence, want) {
		t.Errorf("caveat evidence = %q, want %q", cav.Evidence, want)
	}
	out := markdown(t, res)
	inOrder(t, out, "## Read this first", "## Signing keys", "2 keys the older scan read out of signatures are not in the newer one.",
		"which is the sample moving and not a key given up.")
	if strings.Contains(out, laptopKey) || strings.Contains(out, "AAAABBBBCCCCDDDD") {
		t.Errorf("a key that left the sample was listed:\n%s", out)
	}

	// A scan that lost its commits altogether had nothing to read a
	// signature out of, and then nothing is counted either.
	to.Commits = nil
	res = Compare(from, to)
	if cav := caveatFor(res, "signing_keys"); res.Signing.Gone != 0 || cav == nil ||
		!strings.HasPrefix(cav.Text, "Signing keys were not collected in the newer scan (it holds no commits to read signatures out of)") {
		t.Errorf("keys counted as gone = %d, caveat = %+v", res.Signing.Gone, cav)
	}
	if got := statusOf(res, "signing_keys"); got != StatusNotCompared {
		t.Errorf("verdict = %q, want %q", got, StatusNotCompared)
	}
}

// TestResultsDoNotPointIntoTheReports: an answer that may be "not checked" is
// a pointer, and a result that shared the report's own would let whoever
// edits the result edit the scan it was read from.
func TestResultsDoNotPointIntoTheReports(t *testing.T) {
	from, to := fullPair()
	to.Access = append(to.Access, billing(nil))
	to.Access[1].Standing, to.Access[1].OrgPublic = model.StandingCollaborator, answer(false)
	to.Signing[0].Listed = answer(false)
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
	*first.Access.NewUnlisted[0].OrgPublic = true
	*first.Access.StandingChanged[0].FromOrgPublic = false
	*first.Access.StandingChanged[0].ToOrgPublic = true
	*first.Signing.Unlisted[0].Listed = true
	if snapshot() != before {
		t.Errorf("changing a result changed a report it was read from")
	}
}

// TestSectionsNotComparedAreNamedWithTheReason pins a decision, as the test
// for stars and events does. The calendar and the circle turn over by
// themselves, and nothing was asked of the other four yet. A reader who sees
// no section for them has to find out why where they would look for it.
func TestSectionsNotComparedAreNamedWithTheReason(t *testing.T) {
	from, to := fullPair()
	from.Calendar = []model.CalendarDay{{Date: "2026-10-31", Count: 2}}
	to.Calendar = []model.CalendarDay{{Date: "2026-10-31", Count: 2}, {Date: "2026-11-30", Count: 4}}
	from.Circle = &model.Circle{FollowingTotal: 8, FollowingRead: 8, Prov: stated()}
	to.Circle = &model.Circle{FollowingTotal: 9, FollowingRead: 9, FollowingLocations: []model.Tally{{Value: "Springfield", Count: 3}}, Prov: stated()}
	to.Unlinked = []model.UnlinkedAuthor{{Repo: "target/alpha", Name: "Somebody Unlinked", Commits: 2, Prov: stated()}}
	to.Deployments = []model.Deployment{{Repo: "target/alpha", Environment: "production", Host: "target.example.com", Count: 3, Prov: stated()}}
	to.StarLists = []model.StarList{{Name: "bookshelf", Slug: "bookshelf", URL: "https://github.com/stars/target/lists/bookshelf", Prov: stated()}}
	to.CodeMentions = []model.CodeMention{{Repo: "acme-corp/tools", Owner: "acme-corp", Path: "docs/CODEOWNERS", Kind: "codeowners", Prov: stated()}}

	res := Compare(from, to)
	if res.Changed() || len(res.Caveats) != 0 {
		t.Errorf("a section that is not compared was compared: %+v, caveats %+v", res.Sections, res.Caveats)
	}
	for _, id := range []string{"calendar", "circle", "unlinked_authors", "deployments", "star_lists", "code_mentions"} {
		if contains(sectionIDs(res), id) {
			t.Errorf("%s got a verdict, and the section is meant to be left out", id)
		}
	}
	out := markdown(t, res)
	for _, value := range []string{"2026-11-30", "Springfield", "Somebody Unlinked", "target.example.com", "bookshelf", "docs/CODEOWNERS"} {
		if strings.Contains(out, value) {
			t.Errorf("%q reached the output, so a section that is not compared was:\n%s", value, out)
		}
	}
	inOrder(t, out, "Not covered by this comparison:",
		"Neither are the commit authors GitHub ties to no account, deployments, star lists and the files in other people's repositories that name the account: nothing was asked of those yet.",
		"Starred repositories and recent activity are left out deliberately",
		"The daily contribution calendar and the tallies of what the accounts around this one say about themselves are left out for the same reason: "+
			"the calendar gains a day every day, and a tally moves whenever one of those accounts edits its own profile.",
		"All of these are in each scan in full.")
}
