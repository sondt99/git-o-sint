package tui

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/sondt99/gosint/internal/model"
)

// ansiSeq matches one complete escape sequence. Whatever is left of an escape
// character after removing these is a sequence that was cut in half.
var ansiSeq = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

func plain(s string) string { return ansiSeq.ReplaceAllString(s, "") }

// reportModel is a model sitting on a finished report with enough in it that
// most sections carry a count, which is what makes the bar long.
func reportModel(width, height int) *uiModel {
	m := newModel(context.Background(), Config{})
	m.phase = phaseReport
	m.width, m.height = width, height
	m.report = model.Report{
		Target:     "octocat",
		Profile:    &model.Profile{Login: "octocat", Name: "The Octocat"},
		Repos:      make([]model.Repo, 101),
		Commits:    make([]model.Commit, 300),
		PRs:        make([]model.PullRequest, 100),
		Advisories: make([]model.Advisory, 87),
		Relations:  make([]model.Relation, 60),
		Starred:    make([]model.Star, 100),
		Activity:   make([]model.Activity, 51),
		Warnings:   make([]model.Warning, 25),
		// The sections read from outside GitHub's own record of the account.
		// Each adds a tab with a count, which is what the bar has to fit.
		Issues:      make([]model.Issue, 140),
		Presence:    make([]model.Presence, 12),
		Packages:    make([]model.Package, 23),
		Removed:     make([]model.RemovedCommit, 17),
		Snapshots:   make([]model.Snapshot, 5),
		WebMentions: make([]model.WebMention, 31),
		// What GitHub says in passing, on records that are about something
		// else. Each adds another tab with a count to the bar.
		Access:       make([]model.Access, 7),
		Unlinked:     make([]model.UnlinkedAuthor, 6),
		Signing:      make([]model.SigningKey, 3),
		Calendar:     calendarDays(400),
		Circle:       &model.Circle{FollowingTotal: 64, FollowingRead: 64, FollowingLocations: make([]model.Tally, 12)},
		Deployments:  make([]model.Deployment, 4),
		StarLists:    make([]model.StarList, 4),
		CodeMentions: make([]model.CodeMention, 5),
	}
	return m
}

// calendarDays is n consecutive days with a contribution on every other one,
// so the summary has a span, active days and a busiest day to report.
func calendarDays(n int) []model.CalendarDay {
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	out := make([]model.CalendarDay, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, model.CalendarDay{Date: start.AddDate(0, 0, i).Format("2006-01-02"), Count: i % 2})
	}
	return out
}

// paneText is one pane's lines as a reader with no colour sees them.
func paneText(m *uiModel, key string) []string {
	lines := m.paneLines(key)
	for i, l := range lines {
		lines[i] = plain(l)
	}
	return lines
}

// lineWith returns the index of the one line that contains want.
func lineWith(t *testing.T, lines []string, want string) int {
	t.Helper()
	at := -1
	for i, l := range lines {
		if strings.Contains(l, want) {
			if at >= 0 {
				t.Fatalf("more than one line contains %q:\n%s", want, strings.Join(lines, "\n"))
			}
			at = i
		}
	}
	if at < 0 {
		t.Fatalf("no line contains %q:\n%s", want, strings.Join(lines, "\n"))
	}
	return at
}

func on(m *uiModel, key string) *uiModel {
	for i, p := range panes {
		if p.key == key {
			m.active = i
			return m
		}
	}
	panic("no pane " + key)
}

// TestSectionBarShowsEverySection pins the defect that made the last sections
// unreachable by eye: the bar was one row, cut at the edge of the terminal.
// At 140 columns it ended at "St", and the sections after it, the list of
// gaps among them, were not on screen at any width a terminal usually has.
func TestSectionBarShowsEverySection(t *testing.T) {
	for _, width := range []int{40, 60, 80, 100, 140, 220} {
		m := reportModel(width, 40)
		view := plain(m.View())
		lines := strings.Split(view, "\n")

		for _, p := range panes {
			if !strings.Contains(view, p.title) {
				t.Errorf("width %d: section %q is not on screen", width, p.title)
			}
		}
		for i, l := range lines {
			if w := lipgloss.Width(l); w > width {
				t.Errorf("width %d: line %d is %d columns wide: %q", width, i, w, l)
			}
		}
		if len(lines) > m.height {
			t.Errorf("width %d: the view is %d lines on a %d line terminal", width, len(lines), m.height)
		}
	}
}

// TestSelectedSectionIsMarkedWithoutColour checks the selection can be seen
// on every section, including the ones that used to fall off the edge, and
// that it does not depend on colour: this test runs with none.
func TestSelectedSectionIsMarkedWithoutColour(t *testing.T) {
	m := reportModel(80, 40)
	for i, p := range panes {
		m.active = i
		view := plain(m.View())
		if !strings.Contains(view, "["+p.title) {
			t.Errorf("with %q selected, nothing on screen marks it", p.title)
		}
		if n := strings.Count(view, "["); n != 1 && p.key != "warnings" {
			// The warnings section prints collector names in brackets of its
			// own, so only the other sections can be counted this way.
			t.Errorf("with %q selected, %d sections look selected", p.title, n)
		}
	}
}

// TestSectionBarDoesNotReflow checks that moving the selection changes the
// marker and nothing else. A bar whose rows break in different places as the
// selection moves makes every other section jump.
func TestSectionBarDoesNotReflow(t *testing.T) {
	unmarked := func(m *uiModel) string {
		rows := plain(strings.Join(m.tabRows(), "\n"))
		return strings.NewReplacer("[", " ", "]", " ").Replace(rows)
	}
	m := reportModel(80, 40)
	want := unmarked(m)
	for i := range panes {
		m.active = i
		if got := unmarked(m); got != want {
			t.Fatalf("selecting section %d moved the bar:\n%s\n\nwas:\n%s", i, got, want)
		}
	}
}

// TestBodyGivesUpTheRowsTheBarTakes checks the section's own lines shrink as
// the bar grows, so the footer stays on screen.
func TestBodyGivesUpTheRowsTheBarTakes(t *testing.T) {
	wide, narrow := reportModel(220, 40), reportModel(60, 40)
	if len(narrow.tabRows()) <= len(wide.tabRows()) {
		t.Fatalf("a 60 column bar should need more rows than a 220 column one: %d and %d",
			len(narrow.tabRows()), len(wide.tabRows()))
	}
	extra := len(narrow.tabRows()) - len(wide.tabRows())
	if got := wide.reportBodyHeight() - narrow.reportBodyHeight(); got != extra {
		t.Errorf("the bar grew by %d rows and the body shrank by %d", extra, got)
	}
	if !strings.Contains(plain(narrow.View()), "q quit") {
		t.Errorf("the footer was pushed off a 60 column screen")
	}
}

// TestTruncateKeepsEscapeSequencesWhole pins the other half of the same
// defect. Lines are styled before they are cut, and the cut used to drop
// runes off the end until the line fitted, which can stop inside a colour
// code. A terminal handed half a sequence swallows the text after it.
func TestTruncateKeepsEscapeSequencesWhole(t *testing.T) {
	styled := "\x1b[1;38;2;9;105;218mSummary\x1b[0m \x1b[38;5;245mAdvisories 87\x1b[0m \x1b[4mRelations 60\x1b[0m"
	for w := 1; w <= lipgloss.Width(styled)+2; w++ {
		got := truncate(styled, w)
		if strings.ContainsRune(plain(got), '\x1b') {
			t.Fatalf("cut to %d columns leaves a broken escape sequence: %q", w, got)
		}
		if lipgloss.Width(got) > w {
			t.Fatalf("cut to %d columns is %d wide: %q", w, lipgloss.Width(got), got)
		}
	}
	if got := truncate("plain text", 0); got != "" {
		t.Errorf("no room should give nothing, got %q", got)
	}
	if got := truncate("fits", 10); got != "fits" {
		t.Errorf("a line that fits must come back untouched, got %q", got)
	}
}

// TestEveryPaneWithRecordsShowsThem checks no section is listed in the bar
// with a count and then shown as empty. A pane added to the list and
// forgotten in the switch falls through to "nothing collected", which tells
// the reader the scan found nothing when it found plenty.
func TestEveryPaneWithRecordsShowsThem(t *testing.T) {
	m := reportModel(120, 40)
	for _, p := range panes {
		if m.paneCount(p.key) == 0 {
			if p.key != "summary" && p.key != "orgs" && p.key != "contribs" && p.key != "releases" &&
				p.key != "emails" && p.key != "mentions" && p.key != "discussions" && p.key != "identities" && p.key != "keys" {
				t.Errorf("the fixture holds records for %q and the bar counts none", p.title)
			}
			continue
		}
		if text := strings.Join(paneText(m, p.key), "\n"); strings.Contains(text, "nothing collected") {
			t.Errorf("%q is counted in the bar and shown as empty", p.title)
		}
	}
	// And the other way: a section with nothing in it says so, and prints no
	// explanation of rows that are not there.
	empty := newModel(context.Background(), Config{})
	for _, key := range []string{"issues", "elsewhere", "packages", "removed", "snapshots", "web"} {
		if lines := paneText(empty, key); len(lines) != 1 || !strings.Contains(lines[0], "nothing collected") {
			t.Errorf("an empty %q pane reads: %q", key, lines)
		}
	}
}

// TestElsewhereMarksALead is the rule the pane exists under: an account found
// by its name alone must not look like one the target is known to hold. The
// mark is a word at the start of the row, so it survives a terminal with no
// colour and a terminal too narrow for the rest of the row.
func TestElsewhereMarksALead(t *testing.T) {
	stated := model.Provenance{Confidence: model.Verified}
	m := newModel(context.Background(), Config{})
	m.phase = phaseReport
	m.report = model.Report{Target: "target", Presence: []model.Presence{
		{Platform: "gitlab", Handle: "same-name-account", URL: "https://gitlab.com/same-name-account", Basis: model.BasisSameName, Via: "gitlab", Prov: stated},
		{Platform: "docker", Handle: "odd-basis-account", Basis: "hunch", Prov: stated},
		{Platform: "website", URL: "https://target.example.com", Basis: model.BasisDeclared, Via: "profile readme", Prov: stated},
		{Platform: "npm", Handle: "packages-account", Basis: model.BasisPackages, Prov: model.Provenance{Confidence: model.Inferred}},
		{Platform: "keybase", Handle: "proved-account", Name: "Target Account", URL: "https://keybase.io/proved-account", Detail: "signed in 2020", Basis: model.BasisProof, Via: "keybase", Prov: stated},
	}}
	lines := paneText(m, "elsewhere")

	proof, site, npm := lineWith(t, lines, "proved-account"), lineWith(t, lines, "https://target.example.com"), lineWith(t, lines, "packages-account")
	lead, odd := lineWith(t, lines, "same-name-account"), lineWith(t, lines, "odd-basis-account")
	if !(proof < site && site < npm && npm < lead && lead < odd) {
		t.Errorf("rows are not strongest tie first with the leads last:\n%s", strings.Join(lines, "\n"))
	}

	// Marked although its provenance says verified: what was verified is
	// that an account of that name exists.
	for _, at := range []int{lead, odd} {
		if !strings.HasPrefix(strings.TrimSpace(lines[at]), "LEAD ") {
			t.Errorf("a row nothing ties to the account is not marked as a lead: %q", lines[at])
		}
	}
	for _, at := range []int{proof, site, npm} {
		if strings.Contains(lines[at], "LEAD") {
			t.Errorf("a row with a real tie is marked as a lead: %q", lines[at])
		}
	}
	if !strings.HasPrefix(strings.TrimSpace(lines[npm]), "inferred ") {
		t.Errorf("a tie the collector marked as inferred is not marked: %q", lines[npm])
	}

	// The basis in words under every row, with where it was read.
	for at, want := range map[int]string{
		proof: "proved on both sides. read from keybase. signed in 2020",
		site:  "the account links to it. read from profile readme",
		npm:   "publishes this account's packages",
		lead:  "same name only: a lead to check, nothing ties the two. read from gitlab",
		odd:   `unrecognised basis "hunch": a lead to check`,
	} {
		if got := strings.TrimSpace(lines[at+1]); got != want {
			t.Errorf("under %q the pane says %q, want %q", strings.TrimSpace(lines[at]), got, want)
		}
	}
	if !strings.Contains(lines[proof], "Target Account") || !strings.Contains(lines[proof], "https://keybase.io/proved-account") {
		t.Errorf("the proof row lost its name or address: %q", lines[proof])
	}

	// On a terminal too narrow for the whole row the mark is what is left.
	m.width, m.height = 40, 40
	view := plain(on(m, "elsewhere").View())
	for _, l := range strings.Split(view, "\n") {
		if strings.Contains(l, "same-name-acc") && !strings.Contains(l, "LEAD") {
			t.Errorf("at 40 columns the lead lost its mark: %q", l)
		}
	}
	if !strings.Contains(view, "LEAD      gitlab") {
		t.Errorf("at 40 columns the lead row is not on screen with its mark:\n%s", view)
	}
}

func TestRemovedPaneSaysWhatARemovedCommitIs(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2024, 3, d, 10, 0, 0, 0, time.UTC) }
	m := newModel(context.Background(), Config{})
	m.report = model.Report{Target: "target", Removed: []model.RemovedCommit{
		{Repo: "target/widget", Ref: "main", SHA: "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567", Message: "Add the deploy key\n\nby mistake",
			AuthorName: "Target Account", AuthorLogin: "target", AuthorEmail: "user@example.com", AuthoredAt: day(1), RemovedAt: day(2)},
		{Repo: "acme-corp/app", Ref: "release", SHA: "ffff", AuthorLogin: "a-friend", AuthoredAt: day(8), RemovedAt: day(9)},
	}}
	lines := paneText(m, "removed")
	text := strings.Join(lines, "\n")
	// Said before the rows. A list headed "removed" otherwise reads as a list
	// of things somebody tried to hide.
	for _, want := range []string{"commits a later push took out of a branch", "may have been rewritten and pushed again under another id"} {
		if at := strings.Index(text, want); at < 0 || at > strings.Index(text, "acme-corp/app") {
			t.Errorf("the pane does not say %q above its rows:\n%s", want, text)
		}
	}
	if newer, older := lineWith(t, lines, "acme-corp/app"), lineWith(t, lines, "target/widget"); newer > older {
		t.Errorf("the commit removed last is not listed first:\n%s", text)
	}
	at := lineWith(t, lines, "target/widget")
	if got, want := strings.Join(strings.Fields(lines[at]), " "), "2024-03-02 2024-03-01 0a1b2c3d target/widget main"; got != want {
		t.Errorf("a removed commit reads %q, want %q", got, want)
	}
	// The first line of the message only, and who wrote it, under the row.
	if got, want := strings.Join(strings.Fields(lines[at+1]), " "), "Add the deploy key by Target Account (target) user@example.com"; got != want {
		t.Errorf("under a removed commit the pane says %q, want %q", got, want)
	}
	// Both lines of a row fit a terminal of ordinary width whole.
	for _, l := range lines[at : at+2] {
		if w := lipgloss.Width(l); w > 80 {
			t.Errorf("a removed commit needs %d columns: %q", w, l)
		}
	}
	if got, want := strings.Join(strings.Fields(lines[lineWith(t, lines, "acme-corp/app")+1]), " "), "by a-friend"; got != want {
		t.Errorf("a commit with no message and no name reads %q, want %q", got, want)
	}
}

func TestIssuesPaneSplitsByThePartTaken(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2024, 3, d, 10, 0, 0, 0, time.UTC) }
	m := newModel(context.Background(), Config{})
	m.report = model.Report{Target: "target", Issues: []model.Issue{
		{Role: "commented", Repo: "acme-corp/app", Number: 5, Title: "Crash on start", Author: "a-friend", State: "closed", UpdatedAt: day(3)},
		{Role: "opened", Repo: "acme-corp/app", Number: 7, Title: "Older report", State: "open", UpdatedAt: day(4)},
		{Role: "opened", Repo: "acme-corp/app", Number: 9, Title: "Newer report", State: "open", UpdatedAt: day(6)},
		{Role: "assigned", Repo: "acme-corp/app", Number: 2, Title: "Some other part", UpdatedAt: day(7)},
	}}
	lines := paneText(m, "issues")
	order := []int{
		lineWith(t, lines, "OPENED (2)"), lineWith(t, lines, "acme-corp/app#9"), lineWith(t, lines, "acme-corp/app#7"),
		lineWith(t, lines, "COMMENTED IN (1)"), lineWith(t, lines, "acme-corp/app#5"),
		lineWith(t, lines, "PART TAKEN NOT RECORDED (1)"), lineWith(t, lines, "acme-corp/app#2"),
	}
	for i := 1; i < len(order); i++ {
		if order[i] <= order[i-1] {
			t.Fatalf("issues are not split by role and newest first:\n%s", strings.Join(lines, "\n"))
		}
	}
	if row := lines[lineWith(t, lines, "acme-corp/app#5")]; !strings.Contains(row, "2024-03-03") || !strings.Contains(row, "closed") || !strings.Contains(row, "a-friend") || !strings.Contains(row, "Crash on start") {
		t.Errorf("an issue the account commented in reads %q", row)
	}
}

func TestPackagesSnapshotsAndWebPanes(t *testing.T) {
	day := func(y int) time.Time { return time.Date(y, 5, 1, 0, 0, 0, 0, time.UTC) }
	m := newModel(context.Background(), Config{})
	m.report = model.Report{
		Target: "target",
		Packages: []model.Package{
			{Registry: "npm", Name: "widget", Version: "2.1.0", Repo: "target/widget", Maintainers: []string{"target-npm", "a-friend"}, UpdatedAt: day(2024)},
			{Registry: "crates.io", Name: "gadget", Publisher: "target-crates", Prov: model.Provenance{Confidence: model.Inferred}},
		},
		Snapshots: []model.Snapshot{
			{At: day(2012), URL: "https://web.archive.org/web/2012/https://github.com/target", Name: "Somebody Before", Prov: model.Provenance{Confidence: model.Inferred}},
			{At: day(2021), URL: "https://web.archive.org/web/2021/https://github.com/target", Name: "Target Account", Prov: model.Provenance{Confidence: model.Verified}},
		},
		WebMentions: []model.WebMention{
			{Site: "hackernews", Title: "An older post", URL: "https://news.example.com/item?id=1", Link: "https://github.com/target", CreatedAt: day(2020)},
			{Site: "hackernews", Title: "Show: a widget", URL: "https://news.example.com/item?id=2", Link: "https://github.com/target/widget", Points: 1200, Comments: 45, CreatedAt: day(2023)},
		},
	}

	packages := paneText(m, "packages")
	crate, npm := lineWith(t, packages, "gadget"), lineWith(t, packages, "widget ")
	if crate > npm {
		t.Errorf("packages are not listed by registry:\n%s", strings.Join(packages, "\n"))
	}
	if got := strings.Join(strings.Fields(packages[npm]), " "); got != "npm widget 2.1.0 target/widget 2024-05-01 target-npm, a-friend" {
		t.Errorf("a package reads %q", got)
	}
	// No repository behind it: the row says what the tie is, and that the
	// collector was not sure of it.
	if got := packages[crate]; !strings.Contains(got, "by its publisher target-crates") || !strings.HasSuffix(strings.TrimSpace(got), "inferred") {
		t.Errorf("a package tied by its publisher reads %q", got)
	}

	copies := paneText(m, "snapshots")
	recent, old := lineWith(t, copies, "Target Account"), lineWith(t, copies, "Somebody Before")
	if recent > old {
		t.Errorf("the newest copy is not first:\n%s", strings.Join(copies, "\n"))
	}
	// The name on a copy older than the account is somebody else's.
	if !strings.Contains(copies[old], "EARLIER") || strings.Contains(copies[recent], "EARLIER") {
		t.Errorf("only the copy from before the account existed should be marked:\n%s", strings.Join(copies, "\n"))
	}
	if !strings.Contains(strings.Join(copies[:old], "\n"), "taken before this account existed") {
		t.Errorf("the pane does not say what the mark means:\n%s", strings.Join(copies, "\n"))
	}

	web := paneText(m, "web")
	newer, older := lineWith(t, web, "Show: a widget"), lineWith(t, web, "An older post")
	if newer > older {
		t.Errorf("the newest page is not first:\n%s", strings.Join(web, "\n"))
	}
	if got := strings.Join(strings.Fields(web[newer]), " "); got != "2023-05-01 hackernews 1,200 45 target/widget Show: a widget https://news.example.com/item?id=2" {
		t.Errorf("a page reads %q", got)
	}
	// No count was read, so none is shown: a zero would be a number.
	if got := strings.Join(strings.Fields(web[older]), " "); got != "2020-05-01 hackernews target An older post https://news.example.com/item?id=1" {
		t.Errorf("a page with no counts reads %q", got)
	}
}

// TestSummaryShowsWhatTheAccountSaysAboutItself checks the extras sit with
// the profile, and are still shown when the profile is not there: the two are
// read by different collectors.
func TestSummaryShowsWhatTheAccountSaysAboutItself(t *testing.T) {
	zero := 0
	extras := &model.Extras{Pronouns: "they/them", Status: "On leave", Flags: []string{"GitHub Star"}, Pinned: []string{"target/widget", "notes.md"},
		Sponsors: &zero, Sponsoring: []string{"a-friend"}, SponsoringTotal: 4}
	want := []string{"pronouns they/them", "status On leave", "in github programmes GitHub Star", "pinned target/widget, notes.md",
		"public sponsors 0", "sponsoring a-friend (1 of 4 listed)"}

	for name, rep := range map[string]model.Report{
		"with a profile":    {Target: "target", Profile: &model.Profile{Login: "target", Name: "Target Account"}, Extras: extras},
		"with no profile":   {Target: "target", Extras: extras},
		"with stats beside": {Target: "target", Extras: extras, Stats: []model.Stat{{Label: "Public repositories", Value: 3}}},
	} {
		m := newModel(context.Background(), Config{})
		m.report = rep
		var got []string
		for _, l := range paneText(m, "summary") {
			got = append(got, strings.Join(strings.Fields(l), " "))
		}
		text := strings.Join(got, "\n")
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: the summary lacks %q:\n%s", name, w, text)
			}
		}
	}

	// A sponsor count nobody read is not a count of zero.
	m := newModel(context.Background(), Config{})
	m.report = model.Report{Target: "target", Extras: &model.Extras{Pronouns: "she/her"}}
	if text := strings.Join(paneText(m, "summary"), "\n"); strings.Contains(text, "sponsors") {
		t.Errorf("a sponsor count that was not read is shown:\n%s", text)
	}
}

func truth() *bool   { v := true; return &v }
func untruth() *bool { v := false; return &v }

// TestAccessPaneNeverCallsACollaboratorAMember is the rule the pane exists
// under. The same collaborator mark is shown for an outside collaborator and
// for a member of the owning organization who does not show the membership,
// so nothing in the pane may turn it into a membership. The mark that says
// which rows are the finding is a word at the start of the row, so it
// survives a terminal with no colour.
func TestAccessPaneNeverCallsACollaboratorAMember(t *testing.T) {
	m := newModel(context.Background(), Config{})
	m.phase, m.width = phaseReport, 160
	when := time.Date(2024, 3, 1, 10, 0, 0, 0, time.UTC)
	m.report = model.Report{Target: "octocat", Access: []model.Access{
		{Repo: "octocat/one", Owner: "octocat", Standing: model.StandingOwner, Threads: 2, FirstSeen: when, LastSeen: when},
		{Repo: "acme-corp/app", Owner: "acme-corp", Standing: model.StandingCollaborator, OrgPublic: untruth(), Threads: 39, FirstSeen: when, LastSeen: when},
		{Repo: "a-friend/tool", Owner: "a-friend", Standing: model.StandingCollaborator, Threads: 1, FirstSeen: when, LastSeen: when},
		{Repo: "acme-corp/site", Owner: "acme-corp", Standing: model.StandingMember, OrgPublic: truth(), Threads: 4, FirstSeen: when, LastSeen: when},
	}}
	lines := paneText(m, "access")
	text := strings.Join(lines, "\n")

	finding := lines[lineWith(t, lines, "acme-corp/app")]
	if !strings.HasPrefix(strings.TrimSpace(finding), "LEAD") {
		t.Errorf("the finding is not marked at the start of its row: %q", finding)
	}
	if strings.Contains(strings.ToLower(finding), "member of") {
		t.Errorf("a collaborator row calls the account a member: %q", finding)
	}
	if !strings.Contains(finding, "given access") {
		t.Errorf("the collaborator row does not say what the mark means: %q", finding)
	}
	// The three answers of the owner's member list stay apart.
	if got := lines[lineWith(t, lines, "a-friend/tool")]; !strings.Contains(got, "not checked") {
		t.Errorf("an unchecked member list reads as a checked one: %q", got)
	}
	if got := lines[lineWith(t, lines, "acme-corp/site")]; strings.Contains(got, "LEAD") {
		t.Errorf("a public member row is marked as the finding: %q", got)
	}
	// And the sentences that say how far the mark goes are on screen whole,
	// not cut off at the right edge.
	for _, sentence := range []string{"GitHub does not say which", "GitHub stamps today's standing on old threads too"} {
		if !strings.Contains(text, sentence) {
			t.Errorf("the pane does not carry %q:\n%s", sentence, text)
		}
	}
	for _, line := range lines {
		if lipgloss.Width(line) > m.width {
			t.Errorf("a line is wider than the terminal and will be cut: %q", line)
		}
	}
}

// TestUnlinkedPaneShowsNoStrangersAddress: a row that nothing ties to the
// account is somebody else, and their address is not put on the screen,
// whatever the record carries.
func TestUnlinkedPaneShowsNoStrangersAddress(t *testing.T) {
	m := newModel(context.Background(), Config{})
	m.phase, m.width = phaseReport, 160
	m.report = model.Report{Target: "octocat", Unlinked: []model.UnlinkedAuthor{
		{Repo: "octocat/one", Name: "The Octocat", Email: "octo@example.com", Commits: 12, Match: "address"},
		{Repo: "octocat/one", Name: "A Friend", Email: "a-friend@example.com", Commits: 3},
	}}
	text := strings.Join(paneText(m, "unlinked"), "\n")
	if strings.Contains(text, "a-friend@example.com") {
		t.Errorf("a stranger's address is on screen:\n%s", text)
	}
	if !strings.Contains(text, "octo@example.com") {
		t.Errorf("the address of a row taken for the account is the finding and is missing:\n%s", text)
	}
	if !strings.Contains(text, "free text that anyone can write") {
		t.Errorf("nothing says a name on a commit is free text:\n%s", text)
	}
	if at, friend := lineWith(t, paneText(m, "unlinked"), "octo@example.com"), lineWith(t, paneText(m, "unlinked"), "A Friend"); at > friend {
		t.Error("the rows taken for the account should come first")
	}
}

// TestSigningPaneKeepsTheThreeAnswersApart: listed, not listed and could not
// be checked are three different facts, and GitHub's own key is none of them.
func TestSigningPaneKeepsTheThreeAnswersApart(t *testing.T) {
	m := newModel(context.Background(), Config{})
	m.phase, m.width = phaseReport, 200
	m.report = model.Report{Target: "octocat", Signing: []model.SigningKey{
		{Kind: "pgp", Key: "AAAABBBBCCCCDDDD", Commits: 40, Listed: truth()},
		{Kind: "web", Key: "4AEE18F83AFDEB23", Commits: 89},
		{Kind: "ssh", Key: "SHA256:" + strings.Repeat("a", 43), Commits: 5},
		{Kind: "pgp", Key: "EEEEFFFF00001111", Commits: 7, Listed: untruth()},
	}}
	lines := paneText(m, "signing")
	if at, listed := lineWith(t, lines, "EEEEFFFF00001111"), lineWith(t, lines, "AAAABBBBCCCCDDDD"); at > listed {
		t.Error("the key the profile no longer lists should lead")
	}
	if got := lines[lineWith(t, lines, "EEEEFFFF00001111")]; !strings.Contains(got, "LEAD") || !strings.Contains(got, "not listed") {
		t.Errorf("the key that leads is not marked: %q", got)
	}
	if got := lines[lineWith(t, lines, "SHA256:")]; !strings.Contains(got, "could not be checked") {
		t.Errorf("a listing nobody checked reads as one that was: %q", got)
	}
	if got := lines[lineWith(t, lines, "4AEE18F83AFDEB23")]; !strings.Contains(got, "GitHub's own key") {
		t.Errorf("GitHub's own key reads as one of the account's: %q", got)
	}
}

// TestCalendarPaneDoesNotPrintEveryDay: four hundred rows is not a summary,
// and the day by day numbers have a table of their own.
func TestCalendarPaneDoesNotPrintEveryDay(t *testing.T) {
	m := reportModel(160, 40)
	lines := paneText(m, "calendar")
	if len(lines) > 60 {
		t.Errorf("the pane printed %d lines for %d days", len(lines), len(m.report.Calendar))
	}
	text := strings.Join(lines, "\n")
	for _, want := range []string{"400 day(s) observed", "2025-01-01 to 2026-02-04", "activity and not a number of public commits", "Monday", "Sunday", "2025-01"} {
		if !strings.Contains(text, want) {
			t.Errorf("the pane is missing %q:\n%s", want, text)
		}
	}
}

// TestCirclePaneSaysWhenAListWasReadInPart: the most common location of a
// list read in part is not the most common location of the list.
func TestCirclePaneSaysWhenAListWasReadInPart(t *testing.T) {
	m := newModel(context.Background(), Config{})
	m.phase, m.width = phaseReport, 160
	m.report = model.Report{Target: "octocat", Circle: &model.Circle{
		FollowingTotal: 64, FollowingRead: 64,
		FollowersTotal: 400, FollowersRead: 100,
		FollowingLocations: []model.Tally{{Value: "Hanoi", Count: 12}, {Value: "Ha Noi", Count: 3}},
		FollowerLocations:  []model.Tally{{Value: "Berlin", Count: 20}},
	}}
	lines := paneText(m, "circle")
	text := strings.Join(lines, "\n")
	if !strings.Contains(text, "100 of 400 read, so the counts cover that part of the list") {
		t.Errorf("a list read in part does not say so:\n%s", text)
	}
	if !strings.Contains(text, "near spellings are counted apart") {
		t.Errorf("nothing says the values are counted as written:\n%s", text)
	}
	// The followed accounts lead, and near spellings stay apart.
	if follows, followers := lineWith(t, lines, "ACCOUNTS IT FOLLOWS"), lineWith(t, lines, "ACCOUNTS THAT FOLLOW IT"); follows > followers {
		t.Error("who the account chose to follow should come first")
	}
	if lineWith(t, lines, "Hanoi ") == lineWith(t, lines, "Ha Noi") {
		t.Error("two near spellings were merged")
	}
}

// TestReportTextCannotDriveTheTerminal checks text from the report reaches the
// screen as text. These sections carry strings chosen far from GitHub: a
// package description, a page title on another site, a name on a registry. A
// terminal obeys an escape sequence wherever it comes from, so one of those
// could clear the screen or draw a row that is not in the report.
func TestReportTextCannotDriveTheTerminal(t *testing.T) {
	const payload = "\x1b[2J\x1b]52;c;ZXZpbA==\x07\rvisible\x9b31m\tend"
	build := func(text string) *uiModel {
		m := newModel(context.Background(), Config{})
		m.phase = phaseReport
		m.width, m.height = 200, 60
		when := time.Date(2024, 3, 1, 10, 0, 0, 0, time.UTC)
		m.report = model.Report{
			Target:      "target",
			Extras:      &model.Extras{Pronouns: text, Status: text, Flags: []string{text}, Pinned: []string{text}, Sponsoring: []string{text}},
			Issues:      []model.Issue{{Role: "opened", Repo: text, Title: text, Author: text, State: text, URL: text, UpdatedAt: when}},
			Presence:    []model.Presence{{Platform: text, Handle: text, Name: text, Detail: text, Basis: text, Via: text, URL: text}},
			Packages:    []model.Package{{Registry: text, Name: text, Version: text, Description: text, Repo: text, Publisher: text, Maintainers: []string{text}, URL: text}},
			Removed:     []model.RemovedCommit{{Repo: text, Ref: text, SHA: text, Message: text, AuthorName: text, AuthorLogin: text, AuthorEmail: text, URL: text, RemovedAt: when}},
			Snapshots:   []model.Snapshot{{At: when, Name: text, URL: text}},
			WebMentions: []model.WebMention{{Site: text, Title: text, Author: text, Link: text, URL: text, CreatedAt: when}},
			// The sections read off records that are about something else
			// carry text from further away again: a passage of a file in a
			// stranger's repository, a location somebody typed into their
			// own profile, the name on a commit.
			Access:       []model.Access{{Repo: text, Owner: text, Standing: text, FirstSeen: when, LastSeen: when}},
			Unlinked:     []model.UnlinkedAuthor{{Repo: text, Name: text, Email: text, Match: "name", Commits: 1}},
			Signing:      []model.SigningKey{{Kind: text, Key: text, Commits: 1, FirstUsed: when, LastUsed: when}},
			Calendar:     []model.CalendarDay{{Date: text, Count: 1}},
			Circle:       &model.Circle{FollowingTotal: 1, FollowingRead: 1, FollowingLocations: []model.Tally{{Value: text, Count: 1}}},
			Deployments:  []model.Deployment{{Repo: text, Environment: text, Host: text, By: text, Count: 1, LastAt: when}},
			StarLists:    []model.StarList{{Name: text, Slug: text, Description: text, URL: text, Repos: 1}},
			CodeMentions: []model.CodeMention{{Kind: "codeowners", Repo: text, Owner: text, Path: text, Excerpt: text, URL: text}},
		}
		return m
	}
	hostile, harmless := build(payload), build("visible end")
	for _, key := range []string{"summary", "issues", "elsewhere", "packages", "removed", "snapshots", "web",
		"access", "unlinked", "signing", "calendar", "circle", "deployments", "starlists", "code"} {
		view := on(hostile, key).View()
		if !strings.Contains(view, "visible") {
			t.Fatalf("%s: the text is not on screen, so nothing was tested:\n%q", key, view)
		}
		for _, control := range []string{"\x07", "\r", "\t", "\u009b"} {
			if strings.Contains(view, control) {
				t.Errorf("%s: control character %q reached the terminal", key, control)
			}
		}
		// The page writes escape sequences of its own for colour. The text
		// must not add one to them.
		if got, want := strings.Count(view, "\x1b"), strings.Count(on(harmless, key).View(), "\x1b"); got != want {
			t.Errorf("%s: %d escape characters on screen, %d with harmless text in the same fields", key, got, want)
		}
	}
}
