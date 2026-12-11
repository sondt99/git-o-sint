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
	"mentions", "discussions", "issues", "removed", "declared", "elsewhere", "packages", "web", "relations",
}

var (
	captured = time.Date(2024, 5, 1, 6, 0, 0, 0, time.UTC)
	pushedAt = time.Date(2026, 11, 20, 18, 0, 0, 0, time.UTC)
)

func count(n int) *int { return &n }

// withSections fills the sections added to this package for issue 35, on top
// of the report every other test in this package starts from.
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
	for _, id := range []string{"elsewhere", "removed_commits", "snapshots", "packages", "issues", "mentions", "discussions", "extras"} {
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
	} {
		if !contains(res.Identical(), label) {
			t.Errorf("%q was not listed as compared and identical: %v", label, res.Identical())
		}
	}
}

func TestPresenceAddedGoneAndBasisMovingBothWays(t *testing.T) {
	from, to := fullPair()
	// The shared name on keybase is now a proof: the strongest thing two
	// scans of one account can show.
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

// blank empties every section this file is about, leaving the plan alone.
func blank(r *model.Report) {
	r.Presence, r.Removed, r.Snapshots, r.Packages = nil, nil, nil, nil
	r.Issues, r.Mentions, r.Discussions, r.Extras = nil, nil, nil, nil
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
	if len(res.Caveats) != 0 {
		t.Errorf("a clean scan produced caveats: %+v", res.Caveats)
	}
	for _, id := range []string{"elsewhere", "packages", "issues", "extras"} {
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

	out := markdown(t, Compare(from, to))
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
