package collect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// noCommit is the id a push carries as its start when it made a new branch.
const noCommit = "0000000000000000000000000000000000000000"

// commitID is a well formed commit id that is different for every n.
func commitID(n int) string { return fmt.Sprintf("%040x", n+1) }

// pushEvent is a PushEvent as the feed serves it today: where the branch
// was, where it is, and no commits.
func pushEvent(repo, branch, before, head, at string) map[string]any {
	ev := eventFixture("PushEvent", repo, at, map[string]any{
		"before": before, "head": head, "ref": "refs/heads/" + branch,
		"push_id": 1001, "repository_id": 2002,
	})
	ev["public"] = true
	return ev
}

// comparePath is the comparison that lists what a push removed: the new tip
// is the base, so the commits are the ones only the old tip reaches.
func comparePath(repo, before, head string) string {
	return "/repos/" + repo + "/compare/" + head + "..." + before
}

// goneCommit is one commit of a comparison. An empty login is a commit
// GitHub attributes to no account.
func goneCommit(id, login, name, email, message string) map[string]any {
	c := map[string]any{
		"sha":      id,
		"html_url": "https://github.com/acme-corp/platform/commit/" + id,
		"commit": map[string]any{
			"message":   message,
			"author":    map[string]any{"name": name, "email": email, "date": "2026-10-30T09:00:00Z"},
			"committer": map[string]any{"name": name, "email": email, "date": "2026-10-30T09:05:00Z"},
		},
		"author": nil,
	}
	if login != "" {
		c["author"] = map[string]any{"login": login}
	}
	return c
}

// compareBody is the answer to a comparison: nothing for an ordinary push,
// and the removed commits, oldest first, for one that rewrote the branch.
func compareBody(t *testing.T, total int, commits ...map[string]any) string {
	t.Helper()
	status := "diverged"
	if total == 0 {
		status = "behind"
	}
	list := make([]any, 0, len(commits))
	for _, c := range commits {
		list = append(list, c)
	}
	return toJSON(t, map[string]any{
		"status": status, "ahead_by": total, "behind_by": 1, "total_commits": total,
		"commits": list, "files": []any{},
	})
}

// anonymousRemoved is a task on the plan of a scan with no token, with the
// number of pushes it may check.
func anonymousRemoved(t *testing.T, gh *fakeGitHub, lookups int) *Task {
	t.Helper()
	opts := DefaultOptions().Anonymous()
	opts.RemovedLookups = lookups
	return NewTask(anonymousClient(t, gh), "target", opts)
}

func removedIDs(report model.Report) []string {
	out := make([]string, 0, len(report.Removed))
	for _, c := range report.Removed {
		out = append(out, c.SHA)
	}
	return out
}

func comparesAsked(gh *fakeGitHub) []string {
	var out []string
	for _, r := range gh.requests() {
		if strings.Contains(r.URL.Path, "/compare/") {
			out = append(out, r.URL.Path)
		}
	}
	return out
}

// TestRemovedFindsWhatAForcePushTookOut is the whole picture on the plan of a
// scan with no token: one request for the feed, one for each push that moved
// a branch, and nothing for the pushes that cannot have removed anything.
func TestRemovedFindsWhatAForcePushTookOut(t *testing.T) {
	oldTip, newTip := commitID(1), commitID(2)
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		pushEvent("target/app", "main", oldTip, newTip, "2026-11-05T10:00:00Z"),           // rewrote the branch
		pushEvent("target/app", "main", commitID(3), oldTip, "2026-11-04T10:00:00Z"),      // an ordinary push
		pushEvent("target/app", "feature", noCommit, commitID(4), "2026-11-03T10:00:00Z"), // a new branch
		pushEvent("target/app", "main", commitID(5), commitID(5), "2026-11-02T10:00:00Z"), // moved nothing
		eventFixture("CreateEvent", "target/app", "2026-11-03T09:59:00Z", map[string]any{"ref_type": "branch", "ref": "feature"}),
		eventFixture("PullRequestEvent", "acme-corp/platform", "2026-11-01T10:00:00Z", map[string]any{"action": "opened", "head": map[string]any{"sha": commitID(6)}}),
	}))
	gh.rest(comparePath("target/app", oldTip, newTip)).reply(http.StatusOK, compareBody(t, 2,
		goneCommit(commitID(10), "Target", "T. Arget", "user@example.com", "add the deploy key"),
		goneCommit(oldTip, "a-friend", "A Friend", "friend@example.org", "tidy up"),
	))
	gh.rest(comparePath("target/app", commitID(3), oldTip)).reply(http.StatusOK, compareBody(t, 0))

	task := anonymousRemoved(t, gh, 5)
	out := newFakeOutside(t)
	out.attach(task)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	// Three requests, none of them with a token, and nothing asked of any
	// service that is not GitHub.
	if n := len(gh.requests()); n != 3 || len(comparesAsked(gh)) != 2 || out.total() != 0 {
		t.Errorf("%d requests were made (%d comparisons, %d outside GitHub), want the feed and two comparisons", n, len(comparesAsked(gh)), out.total())
	}
	for _, r := range gh.requests() {
		if r.Header.Get("Authorization") != "" || r.URL.RawQuery != "" && r.URL.Path != eventsPath {
			t.Errorf("an anonymous scan made a request it should not: %s", r.URL)
		}
	}

	// Newest first: GitHub lists the old tip last.
	if got := removedIDs(report); len(got) != 2 || got[0] != oldTip || got[1] != commitID(10) {
		t.Fatalf("removed commits = %v, want the old tip and the commit under it", got)
	}
	theirs, mine := report.Removed[0], report.Removed[1]
	wantAt := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	wantAuthored := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	if mine.Repo != "target/app" || mine.Ref != "main" || mine.ReplacedBy != newTip || mine.Message != "add the deploy key" ||
		mine.AuthorName != "T. Arget" || mine.AuthorLogin != "Target" || !mine.AuthoredAt.Equal(wantAuthored) || !mine.RemovedAt.Equal(wantAt) ||
		mine.URL != "https://github.com/target/app/commit/"+commitID(10) {
		t.Errorf("the removed commit is recorded as %+v", mine)
	}
	// The address is the account's own only when GitHub says the commit is.
	if mine.AuthorEmail != "user@example.com" {
		t.Errorf("the address on the account's own commit = %q, want it kept", mine.AuthorEmail)
	}
	if theirs.AuthorLogin != "a-friend" || theirs.AuthorName != "A Friend" || theirs.AuthorEmail != "" {
		t.Errorf("somebody else's commit is recorded as %+v, want the login and no address", theirs)
	}
	if strings.Contains(reportText(t, report), "friend@example.org") {
		t.Error("somebody else's address reached the report")
	}
	if !hasWithheld(report, "removed", "the author address of 1 removed commit(s) was left out") {
		t.Errorf("the address left out is not on record: %v", report.Warnings)
	}

	// What the record claims, and what it must not.
	for _, c := range report.Removed {
		if c.Prov.Confidence != model.Verified {
			t.Errorf("%s is recorded as %q, want stated by GitHub", c.SHA, c.Prov.Confidence)
		}
		for _, want := range []string{"pushed again under another id", "still be on another branch"} {
			if !strings.Contains(c.Prov.Note, want) {
				t.Errorf("the note on a removed commit does not say it may be %q: %q", want, c.Prov.Note)
			}
		}
	}

	for label, want := range map[string]int{"Pushes checked": 2, "Pushes that removed commits": 1, "Removed commits": 2} {
		if s, ok := statOf(report, label); !ok || s.Value != want || s.Collector != "removed" {
			t.Errorf("%s = %+v (found %v), want %d", label, s, ok, want)
		}
	}
	if !hasNote(report, "removed", "about 90 days and 300 events at most") {
		t.Errorf("the reach of the feed is not stated: %v", report.Warnings)
	}
	if len(gapsOf(report, "removed")) != 0 {
		t.Errorf("every push was checked, but gaps were recorded: %v", gapsOf(report, "removed"))
	}
}

// TestRemovedAddressIsOnlyTheTargetsOwn: the address stays for a commit
// GitHub attributes to the target, in whatever case it writes the login, and
// for nobody else. A login that starts or ends like the target's is another
// account, and the name on a commit is free text anyone can write.
func TestRemovedAddressIsOnlyTheTargetsOwn(t *testing.T) {
	cases := []struct {
		login, name string
		own         bool
	}{
		{"target", "Somebody", true},
		{"TARGET", "Somebody", true},
		{"target-bot", "target", false},
		{"my-target", "target", false},
		{"targe", "target", false},
		{"targett", "target", false},
		{"", "target", false}, // attributed to no account: the name proves nothing
	}
	commits := make([]map[string]any, 0, len(cases)+1)
	for i, tc := range cases {
		commits = append(commits, goneCommit(commitID(100+i), tc.login, tc.name, fmt.Sprintf("address-%d@example.com", i), "wip"))
	}
	// An author record with nothing in it.
	hollow := goneCommit(commitID(200), "", "target", "address-hollow@example.com", "wip")
	hollow["author"] = map[string]any{}
	commits = append(commits, hollow)

	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		pushEvent("target/app", "main", commitID(1), commitID(2), "2026-11-05T10:00:00Z"),
	}))
	gh.rest(comparePath("target/app", commitID(1), commitID(2))).reply(http.StatusOK, compareBody(t, len(commits), commits...))

	task := anonymousRemoved(t, gh, 5)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Removed) != len(commits) {
		t.Fatalf("removed commits = %d, want all %d listed", len(report.Removed), len(commits))
	}
	byID := map[string]model.RemovedCommit{}
	for _, c := range report.Removed {
		byID[c.SHA] = c
	}
	text := reportText(t, report)
	for i, tc := range cases {
		got, address := byID[commitID(100+i)], fmt.Sprintf("address-%d@example.com", i)
		if tc.own && got.AuthorEmail != address {
			t.Errorf("login %q: the address was dropped from the target's own commit", tc.login)
		}
		if !tc.own && (got.AuthorEmail != "" || strings.Contains(text, address)) {
			t.Errorf("login %q, name %q: the address of somebody else was kept", tc.login, tc.name)
		}
	}
	if strings.Contains(text, "address-hollow@example.com") {
		t.Error("the address on a commit with an empty author record was kept")
	}
	if !hasWithheld(report, "removed", "the author address of 6 removed commit(s) was left out") {
		t.Errorf("the addresses left out are not counted: %v", report.Warnings)
	}
}

// TestRemovedPushThatCannotRemoveCostsNoRequest: a push that made a branch
// has nothing before it, and one that left the branch where it was moved
// nothing. Neither is worth one of sixty requests an hour.
func TestRemovedPushThatCannotRemoveCostsNoRequest(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		pushEvent("target/app", "feature", noCommit, commitID(1), "2026-11-05T10:00:00Z"),
		pushEvent("target/app", "other", strings.Repeat("0", 64), commitID(2), "2026-11-04T10:00:00Z"),
		pushEvent("target/app", "main", commitID(3), commitID(3), "2026-11-03T10:00:00Z"),
	}))

	task := anonymousRemoved(t, gh, 5)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(gh.requests()); n != 1 {
		t.Errorf("%d requests were made, want only the feed: %v", n, comparesAsked(gh))
	}
	// Nothing to check is an answer, and is published as one.
	for _, label := range []string{"Pushes checked", "Pushes that removed commits", "Removed commits"} {
		if s, ok := statOf(report, label); !ok || s.Value != 0 {
			t.Errorf("%s = %+v (found %v), want a measured 0", label, s, ok)
		}
	}
	if len(gapsOf(report, "removed")) != 0 || len(report.Removed) != 0 {
		t.Errorf("gaps = %v, removed = %v, want neither", gapsOf(report, "removed"), report.Removed)
	}
	if !hasNote(report, "removed", "about 90 days and 300 events at most") {
		t.Errorf("an empty result is given without the reach of the feed: %v", report.Warnings)
	}
}

// TestRemovedCapIsHonouredAndReported: the newest pushes are the ones
// checked, whatever order the feed gave them in, and the rest are counted.
func TestRemovedCapIsHonouredAndReported(t *testing.T) {
	gh := newFakeGitHub(t)
	events := make([]any, 0, 8)
	// Days 1 to 8, written oldest first to show the order is not trusted.
	for day := 1; day <= 8; day++ {
		before, head := commitID(day*10), commitID(day*10+1)
		events = append(events, pushEvent("target/app", "main", before, head, fmt.Sprintf("2026-11-%02dT10:00:00Z", day)))
		if day >= 4 {
			gh.rest(comparePath("target/app", before, head)).reply(http.StatusOK, compareBody(t, 0))
		}
	}
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, events))

	// Five is what the plan of a scan with no token sets.
	opts := DefaultOptions().Anonymous()
	if opts.RemovedLookups != 5 {
		t.Fatalf("the anonymous plan checks %d pushes, this test expects 5", opts.RemovedLookups)
	}
	task := NewTask(anonymousClient(t, gh), "target", opts)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	// A comparison for days 1 to 3 has no route, and would have failed the
	// test by being asked.
	asked := comparesAsked(gh)
	if len(asked) != 5 || asked[0] != comparePath("target/app", commitID(80), commitID(81)) {
		t.Errorf("comparisons asked = %v, want the five newest, newest first", asked)
	}
	if !hasGap(report, "removed", "3 push(es) were left unchecked: this scan checks the newest 5 of the 8") {
		t.Errorf("the cap is not recorded: %v", gapsOf(report, "removed"))
	}
	if s, _ := statOf(report, "Pushes checked"); s.Value != 5 || !strings.Contains(s.Note, "of 8 push(es)") {
		t.Errorf("pushes checked = %+v, want 5 of 8", s)
	}
}

// TestRemovedNotServedIsCountedOnce: a comparison GitHub will not serve is a
// gap. It is said once, with the number and a few of the pushes named, not
// once a push.
func TestRemovedNotServedIsCountedOnce(t *testing.T) {
	gh := newFakeGitHub(t)
	events := make([]any, 0, 8)
	for day := 1; day <= 7; day++ {
		before, head := commitID(day*10), commitID(day*10+1)
		events = append(events, pushEvent("acme-corp/platform", "main", before, head, fmt.Sprintf("2026-11-%02dT10:00:00Z", day)))
		gh.rest(comparePath("acme-corp/platform", before, head)).reply(http.StatusNotFound,
			`{"message":"Not Found","status":"404"}`)
	}
	events = append(events, pushEvent("target/app", "main", commitID(1), commitID(2), "2026-11-08T10:00:00Z"))
	gh.rest(comparePath("target/app", commitID(1), commitID(2))).reply(http.StatusOK, compareBody(t, 1,
		goneCommit(commitID(1), "target", "T. Arget", "user@example.com", "first try")))
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, events))

	task := anonymousRemoved(t, gh, 30)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	said := 0
	for _, w := range gapsOf(report, "removed") {
		if strings.Contains(w, "could not be compared") {
			said++
		}
	}
	if said != 1 || len(gapsOf(report, "removed")) != 1 {
		t.Fatalf("gaps = %v, want one that covers all seven", gapsOf(report, "removed"))
	}
	gap := gapsOf(report, "removed")[0]
	for _, want := range []string{
		"7 push(es) could not be compared", "GitHub answered 404",
		"acme-corp/platform main on 2026-11-07", "acme-corp/platform main on 2026-11-03", "and 2 more",
		// What the answer can mean is said in full: it does not say which.
		"gone or private now", "no longer keeps",
	} {
		if !strings.Contains(gap, want) {
			t.Errorf("the gap does not say %q: %s", want, gap)
		}
	}
	if strings.Contains(gap, "2026-11-02") {
		t.Errorf("more pushes are named than the gap has room for: %s", gap)
	}
	// A 404 is an answer about that push, not a reason to retry or to stop.
	if n := len(comparesAsked(gh)); n != 8 {
		t.Errorf("%d comparisons were asked, want one for each of the 8 pushes", n)
	}
	if s, _ := statOf(report, "Pushes checked"); s.Value != 1 {
		t.Errorf("pushes checked = %d, want the 1 GitHub compared", s.Value)
	}
	if len(report.Removed) != 1 {
		t.Errorf("removed = %v, want the commit of the push that was compared", removedIDs(report))
	}
}

// TestRemovedMoreThanAComparisonReturns: GitHub counts every removed commit
// and lists the first 250. The count is the truth and the list is short.
func TestRemovedMoreThanAComparisonReturns(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		pushEvent("target/app", "main", commitID(1), commitID(2), "2026-11-05T10:00:00Z"),
	}))
	commits := make([]map[string]any, 0, 250)
	for i := 0; i < 250; i++ {
		commits = append(commits, goneCommit(commitID(1000+i), "target", "T. Arget", "user@example.com", "wip"))
	}
	gh.rest(comparePath("target/app", commitID(1), commitID(2))).reply(http.StatusOK, compareBody(t, 400, commits...))

	task := anonymousRemoved(t, gh, 5)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Removed) != 250 {
		t.Errorf("removed commits listed = %d, want the 250 returned", len(report.Removed))
	}
	if !hasGap(report, "removed", "1 push(es) removed more commits than one comparison returns (250): 150 removed commit(s) are counted and not listed") {
		t.Errorf("the commits not listed are not recorded: %v", gapsOf(report, "removed"))
	}
	if s, _ := statOf(report, "Removed commits"); s.Value != 400 || !strings.Contains(s.Note, "250 of them listed") {
		t.Errorf("removed commits = %+v, want GitHub's 400 with 250 listed", s)
	}
}

// TestRemovedTurnedOffSaysSo: an empty section by choice is not an empty
// section by evidence, and it costs no request. With the feed turned off
// there is nothing to find the pushes in, and that is a choice too.
func TestRemovedTurnedOffSaysSo(t *testing.T) {
	cases := map[string]struct {
		lookups, pages int
		want           string
	}{
		"no lookups":         {0, 3, "were not looked for in this scan"},
		"a negative number":  {-2, 3, "were not looked for in this scan"},
		"no pages of events": {30, 0, "this scan was told to read none of it"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			opts := DefaultOptions()
			opts.RemovedLookups, opts.ActivityPages = tc.lookups, tc.pages
			task := NewTask(tokenClient(t, gh), "target", opts)
			if err := runCollector(task, Removed{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if !hasGap(report, "removed", tc.want) {
				t.Errorf("warnings = %v", report.Warnings)
			}
			if len(gh.requests()) != 0 || len(report.Stats) != 0 || hasNote(report, "removed", "") {
				t.Errorf("%d request(s), %d counter(s), notes %v with the collector turned off", len(gh.requests()), len(report.Stats), report.Warnings)
			}
		})
	}
}

// TestRemovedFeedFailureIsNeverAnEmptyAnswer: a feed that could not be read
// has to come out as that. No counter of zero, and no note that would make
// the empty section read as the result of a search.
func TestRemovedFeedFailureIsNeverAnEmptyAnswer(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
	}{
		"the server failing":        {http.StatusInternalServerError, `oops`},
		"a page of HTML":            {http.StatusOK, `<!DOCTYPE html><html><body>Sign in</body></html>`},
		"nothing at all":            {http.StatusOK, ``},
		"an object and not a list":  {http.StatusOK, `{"message":"Moved"}`},
		"events that are not ones":  {http.StatusOK, `["PushEvent", 7]`},
		"a date that is not a date": {http.StatusOK, `[{"type":"PushEvent","created_at":"yesterday","repo":{"name":"target/app"},"payload":{}}]`},
		"no such account":           {http.StatusNotFound, `{"message":"Not Found"}`},
		"a refusal":                 {http.StatusForbidden, `{"message":"Repository access blocked"}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(eventsPath).reply(tc.status, tc.body)

			task := anonymousRemoved(t, gh, 5)
			if err := runCollector(task, Removed{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if !hasGap(report, "removed", "the public events feed could not be read in full") {
				t.Errorf("no gap says the feed was not read: %v", report.Warnings)
			}
			if len(report.Stats) != 0 || len(report.Removed) != 0 || hasNote(report, "removed", "") {
				t.Errorf("stats = %v, notes = %v, want nothing published from a feed that was not read", report.Stats, report.Warnings)
			}
		})
	}
}

// TestRemovedReadsTheFeedTheWayActivityDoes: both collectors read the same
// feed, and the client's cache is keyed on the address. Page for page the
// two have to ask for exactly the same thing, or the feed is paid for twice.
// That includes where they stop: the feed serves three pages, and the fake
// has no fourth to give.
func TestRemovedReadsTheFeedTheWayActivityDoes(t *testing.T) {
	again := pushEvent("target/app", "main", commitID(1), commitID(2), "2026-11-05T10:00:00Z")
	next := func(page int) http.Header {
		return linkNext(fmt.Sprintf("https://api.github.com/users/target/events/public?per_page=100&page=%d", page))
	}
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).replyWith(http.StatusOK, next(2),
		toJSON(t, []any{again, eventFixture("WatchEvent", "octo-labs/engine", "2026-11-05T09:00:00Z", map[string]any{"action": "started"})}))
	gh.rest(eventsPath).where("page", "2").replyWith(http.StatusOK, next(3),
		// The last push of page 1, pushed onto page 2 by a newer event.
		toJSON(t, []any{again, pushEvent("target/app", "main", commitID(3), commitID(1), "2026-11-04T10:00:00Z")}))
	gh.rest(eventsPath).where("page", "3").replyWith(http.StatusOK, next(4),
		toJSON(t, []any{pushEvent("target/app", "main", commitID(4), commitID(3), "2026-11-03T10:00:00Z")}))
	for _, move := range [][2]int{{1, 2}, {3, 1}, {4, 3}} {
		gh.rest(comparePath("target/app", commitID(move[0]), commitID(move[1]))).reply(http.StatusOK, compareBody(t, 0))
	}

	opts := DefaultOptions().Anonymous()
	opts.ActivityPages = 7 // more than the feed serves
	task := NewTask(anonymousClient(t, gh), "target", opts)
	if err := runCollector(task, Activity{}); err != nil {
		t.Fatalf("Activity: %v", err)
	}
	feedOf := func() []string {
		var out []string
		for _, r := range gh.requestsTo(eventsPath) {
			out = append(out, r.URL.String())
		}
		return out
	}
	activity := feedOf()
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	removed := feedOf()[len(activity):]
	if strings.Join(activity, "\n") != strings.Join(removed, "\n") || len(removed) != 3 {
		t.Errorf("the feed was asked for differently:\nactivity: %v\nremoved:  %v", activity, removed)
	}

	report := task.Report()
	// Three pushes, although four push events were read: one came twice.
	if n := len(comparesAsked(gh)); n != 3 {
		t.Errorf("%d comparisons were asked, want 3: %v", n, comparesAsked(gh))
	}
	if s, ok := statOf(report, "Pushes checked"); !ok || s.Value != 3 {
		t.Errorf("pushes checked = %+v (found %v), want 3", s, ok)
	}
}

// TestRemovedFeedFailingPartWayKeepsTheRest: the pushes of the pages read
// before a failure are still checked, and the failure is still a gap.
func TestRemovedFeedFailingPartWayKeepsTheRest(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).replyWith(http.StatusOK,
		linkNext("https://api.github.com/users/target/events/public?per_page=100&page=2"),
		toJSON(t, []any{pushEvent("target/app", "main", commitID(1), commitID(2), "2026-11-05T10:00:00Z")}))
	gh.rest(eventsPath).where("page", "2").reply(http.StatusBadGateway, `bad gateway`)
	gh.rest(comparePath("target/app", commitID(1), commitID(2))).reply(http.StatusOK, compareBody(t, 1,
		goneCommit(commitID(1), "target", "T. Arget", "user@example.com", "wip")))

	opts := DefaultOptions().Anonymous()
	opts.ActivityPages = 3
	task := NewTask(anonymousClient(t, gh), "target", opts)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if !hasGap(report, "removed", "the public events feed could not be read in full") {
		t.Errorf("the page that failed is not recorded: %v", gapsOf(report, "removed"))
	}
	if s, ok := statOf(report, "Pushes checked"); !ok || s.Value != 1 || len(report.Removed) != 1 {
		t.Errorf("pushes checked = %+v (found %v), removed = %v, want what the first page held", s, ok, removedIDs(report))
	}
}

// TestRemovedPageCapIsSaid: stopping at the scan's own page cap while the
// feed holds more leaves pushes unread, and that is a gap of its own.
func TestRemovedPageCapIsSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).replyWith(http.StatusOK,
		linkNext("https://api.github.com/users/target/events/public?per_page=100&page=2"),
		toJSON(t, []any{eventFixture("WatchEvent", "octo-labs/engine", "2026-11-05T09:00:00Z", nil)}))

	task := anonymousRemoved(t, gh, 5) // one page of events on this plan
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(gh.requests()); n != 1 {
		t.Errorf("%d requests were made, want the one page the plan allows", n)
	}
	if !hasGap(report, "removed", "read the newest 1 events and stopped at the scan's own page cap") {
		t.Errorf("the pages left unread are not recorded: %v", gapsOf(report, "removed"))
	}
}

// TestRemovedPushesThatSayTooLittleAreCounted: everything in a push ends up
// in a request path, so a push that is not what it should be is never asked
// about. It is counted, because a push that could not be checked is a gap.
// Events of other kinds may carry anything and must not cost the page.
func TestRemovedPushesThatSayTooLittleAreCounted(t *testing.T) {
	at := "2026-11-05T10:00:00Z"
	wrongTypes := pushEvent("target/app", "main", commitID(1), commitID(2), at)
	wrongTypes["payload"] = map[string]any{"before": 12, "head": []any{}, "ref": map[string]any{}}
	noPayload := pushEvent("target/app", "main", commitID(1), commitID(2), at)
	delete(noPayload, "payload")
	nullPayload := pushEvent("target/app", "main", commitID(1), commitID(2), at)
	nullPayload["payload"] = nil
	hidden := pushEvent("target/app", "main", commitID(7), commitID(8), at)
	hidden["public"] = false

	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		wrongTypes,
		noPayload,
		nullPayload,
		pushEvent("target/app", "main", "", commitID(2), at),                                    // no start
		pushEvent("target/app", "main", commitID(1), "", at),                                    // no end
		pushEvent("target/app", "main", commitID(1), noCommit, at),                              // an end that is no commit
		pushEvent("target/app", "main", "main", commitID(2), at),                                // a branch name where an id belongs
		pushEvent("target/app", "main", commitID(1)[:39], commitID(2), at),                      // an id cut short
		pushEvent("target/app", "main", strings.ToUpper(commitID(0xabc)), commitID(2), at),      // not as GitHub writes one
		pushEvent("target/app", "main", commitID(1), "../../../users/a-friend/keys?x=aaaa", at), // a path where an id belongs
		pushEvent("target/app/../../users/a-friend", "main", commitID(1), commitID(2), at),
		pushEvent("target", "main", commitID(1), commitID(2), at),
		pushEvent("", "main", commitID(1), commitID(2), at),
		pushEvent("target/app?page=2", "main", commitID(1), commitID(2), at),
		hidden,
		// Not pushes: whatever they carry is none of this collector's business.
		eventFixture("IssuesEvent", "target/app", at, map[string]any{"before": map[string]any{"a": 1}, "head": 7}),
		map[string]any{"type": "GollumEvent", "created_at": at, "repo": map[string]any{"name": "target/app"}, "payload": "text"},
		map[string]any{"type": "ForkEvent", "created_at": at, "repo": nil, "payload": nil},
	}))

	task := anonymousRemoved(t, gh, 30)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(gh.requests()); n != 1 {
		t.Errorf("%d requests were made, want only the feed: %v", n, comparesAsked(gh))
	}
	if !hasGap(report, "removed", "14 push(es) in the feed did not say which repository they moved, or from where to where") {
		t.Errorf("the pushes that could not be checked are not counted: %v", gapsOf(report, "removed"))
	}
	if !hasWithheld(report, "removed", "1 push(es) the feed marks as not public were left out") {
		t.Errorf("the push marked as not public is not on record: %v", report.Warnings)
	}
	if s, ok := statOf(report, "Pushes checked"); !ok || s.Value != 0 {
		t.Errorf("pushes checked = %+v (found %v), want 0", s, ok)
	}
}

// TestRemovedBrokenComparisonIsAGap: a comparison that came back as
// something else is a push that was not checked, never a push that removed
// nothing.
func TestRemovedBrokenComparisonIsAGap(t *testing.T) {
	good := toJSON(t, goneCommit(commitID(9), "target", "T. Arget", "user@example.com", "wip"))
	cases := map[string]struct {
		status int
		body   string
	}{
		"a page of HTML":               {http.StatusOK, `<!DOCTYPE html><html><body>Sign in</body></html>`},
		"nothing at all":               {http.StatusOK, ``},
		"a count that is not a number": {http.StatusOK, `{"status":"diverged","total_commits":"two","commits":[]}`},
		"commits that are not a list":  {http.StatusOK, `{"status":"diverged","total_commits":1,"commits":{"sha":"x"}}`},
		"a date that is not a date":    {http.StatusOK, `{"total_commits":1,"commits":[` + strings.Replace(good, "2026-10-30T09:00:00Z", "last week", 1) + `]}`},
		"a refusal":                    {http.StatusForbidden, `{"message":"Repository access blocked"}`},
		"the server failing":           {http.StatusBadGateway, `bad gateway`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
				pushEvent("target/app", "main", commitID(1), commitID(2), "2026-11-05T10:00:00Z"),
				pushEvent("target/app", "main", commitID(3), commitID(1), "2026-11-04T10:00:00Z"),
			}))
			gh.rest(comparePath("target/app", commitID(1), commitID(2))).reply(tc.status, tc.body)
			gh.rest(comparePath("target/app", commitID(3), commitID(1))).reply(http.StatusOK, compareBody(t, 1, goneCommit(commitID(3), "target", "T. Arget", "user@example.com", "wip")))

			task := anonymousRemoved(t, gh, 5)
			if err := runCollector(task, Removed{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if !hasGap(report, "removed", "1 push(es) could not be checked because a request failed") {
				t.Errorf("no gap says the push was not checked: %v", report.Warnings)
			}
			// The push after it is still checked, and only it is counted.
			if s, _ := statOf(report, "Pushes checked"); s.Value != 1 {
				t.Errorf("pushes checked = %d, want the 1 that answered", s.Value)
			}
			if got := removedIDs(report); len(got) != 1 || got[0] != commitID(3) {
				t.Errorf("removed = %v, want the commit of the push that answered", got)
			}
		})
	}
}

// TestRemovedCommitsThatAreNotOnesAreCounted: a commit without a usable id
// cannot be recorded, and is still one GitHub counted as removed.
func TestRemovedCommitsThatAreNotOnesAreCounted(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		pushEvent("target/app", "main", commitID(1), commitID(2), "2026-11-05T10:00:00Z"),
	}))
	hostile := goneCommit(commitID(5), "target", "T. Arget", "user@example.com", "wip")
	hostile["html_url"] = "javascript:alert(1)"
	gh.rest(comparePath("target/app", commitID(1), commitID(2))).reply(http.StatusOK, compareBody(t, 4,
		goneCommit("", "target", "T. Arget", "user@example.com", "wip"),
		goneCommit("main", "target", "T. Arget", "user@example.com", "wip"),
		goneCommit(commitID(4)+"/../../x", "target", "T. Arget", "user@example.com", "wip"),
		hostile,
	))

	task := anonymousRemoved(t, gh, 5)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if got := removedIDs(report); len(got) != 1 || got[0] != commitID(5) {
		t.Errorf("removed = %v, want the one commit with an id", got)
	}
	if !hasGap(report, "removed", "3 removed commit(s) came back without a usable id") {
		t.Errorf("the commits that could not be recorded are not counted: %v", gapsOf(report, "removed"))
	}
	if s, _ := statOf(report, "Removed commits"); s.Value != 4 || !strings.Contains(s.Note, "1 of them listed") {
		t.Errorf("removed commits = %+v, want GitHub's 4 with 1 listed", s)
	}
	// The address of a commit is built from the repository and the id, both
	// checked. What the answer offers as a link is not used.
	if text := reportText(t, report); strings.Contains(text, "javascript:") || report.Removed[0].URL != "https://github.com/target/app/commit/"+commitID(5) {
		t.Errorf("the address of a commit was taken from the answer: %q", report.Removed[0].URL)
	}
}

// TestRemovedLongMessagesAndHugeCounts: a message is cut at 2000 characters,
// counted as characters and not bytes, and the cut shows. A count past
// anything that can be listed is reported and changes nothing else.
func TestRemovedLongMessagesAndHugeCounts(t *testing.T) {
	const huge = 4_000_000_000_000
	exact := strings.Repeat("字", 2000)
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		pushEvent("target/app", "main", commitID(1), commitID(2), "2026-11-05T10:00:00Z"),
	}))
	gh.rest(comparePath("target/app", commitID(1), commitID(2))).reply(http.StatusOK, compareBody(t, huge,
		goneCommit(commitID(5), "target", "T. Arget", "user@example.com", strings.Repeat("字", 5000)),
		goneCommit(commitID(6), "target", "T. Arget", "user@example.com", exact),
		goneCommit(commitID(7), "target", "", "", ""),
	))

	task := anonymousRemoved(t, gh, 5)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Removed) != 3 {
		t.Fatalf("removed = %v, want all three", removedIDs(report))
	}
	// Newest first, so the order is the reverse of the answer.
	blank, whole, long := report.Removed[0], report.Removed[1], report.Removed[2]
	if n := len([]rune(long.Message)); n != 2000 || !strings.HasSuffix(long.Message, "字...") {
		t.Errorf("a message of 5000 characters was kept as %d, want 2000 ending in an ellipsis", n)
	}
	if whole.Message != exact {
		t.Errorf("a message of exactly 2000 characters was changed (now %d)", len([]rune(whole.Message)))
	}
	if blank.Message != "" || blank.AuthorName != "" || blank.AuthorEmail != "" || blank.SHA != commitID(7) {
		t.Errorf("a commit with empty fields is recorded as %+v", blank)
	}
	if s, _ := statOf(report, "Removed commits"); s.Value != huge {
		t.Errorf("removed commits = %d, want GitHub's count as given", s.Value)
	}
	if !hasGap(report, "removed", fmt.Sprintf("%d removed commit(s) are counted and not listed", huge-3)) {
		t.Errorf("the distance between the count and the list is not recorded: %v", gapsOf(report, "removed"))
	}
}

// TestRemovedPrivateNowIsWithheld: a push in the public feed was public when
// it was made. With a token, a comparison is answered for whatever the token
// can see, so a repository made private since has to be caught before it is
// read. Its name does not reach the report either.
func TestRemovedPrivateNowIsWithheld(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		pushEvent("acme-corp/unreleased-product", "main", commitID(1), commitID(2), "2026-11-08T10:00:00Z"),
		pushEvent("acme-corp/unreleased-product", "dev", commitID(3), commitID(4), "2026-11-07T10:00:00Z"),
		pushEvent("octo-labs/engine", "main", commitID(5), commitID(6), "2026-11-06T10:00:00Z"),
		pushEvent("octo-labs/engine", "dev", commitID(7), commitID(8), "2026-11-05T10:00:00Z"),
		pushEvent("Target/App", "main", commitID(9), commitID(10), "2026-11-04T10:00:00Z"),
		pushEvent("a-friend/deleted-since", "main", commitID(11), commitID(12), "2026-11-03T10:00:00Z"),
		pushEvent("a-friend/says-nothing", "main", commitID(13), commitID(14), "2026-11-02T10:00:00Z"),
	}))
	// No comparison is routed for the private repository, the deleted one
	// or the one that would not say: asking for one fails the test.
	gh.rest("/repos/acme-corp/unreleased-product").reply(http.StatusOK, `{"full_name":"acme-corp/unreleased-product","private":true}`)
	gh.rest("/repos/octo-labs/engine").reply(http.StatusOK, `{"full_name":"octo-labs/engine","private":false}`)
	gh.rest("/repos/a-friend/deleted-since").reply(http.StatusNotFound, `{"message":"Not Found"}`)
	gh.rest("/repos/a-friend/says-nothing").reply(http.StatusOK, `{"full_name":"a-friend/says-nothing"}`)
	gh.rest(comparePath("octo-labs/engine", commitID(5), commitID(6))).reply(http.StatusOK, compareBody(t, 0))
	gh.rest(comparePath("octo-labs/engine", commitID(7), commitID(8))).reply(http.StatusOK, compareBody(t, 0))
	gh.rest(comparePath("Target/App", commitID(9), commitID(10))).reply(http.StatusOK, compareBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	// Already in the report, so already known to be public: not asked again.
	task.AddRepos(model.Repo{FullName: "target/app"})
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if !hasWithheld(report, "removed", "2 push(es) to repositories that are private now were not compared") {
		t.Errorf("the private repository is not on record as left out: %v", report.Warnings)
	}
	if strings.Contains(reportText(t, report), "unreleased-product") {
		t.Error("the name of a private repository reached the report")
	}
	for path, want := range map[string]int{
		"/repos/acme-corp/unreleased-product": 1, // two pushes, asked once
		"/repos/octo-labs/engine":             1,
		"/repos/target/app":                   0,
		"/repos/Target/App":                   0,
	} {
		if n := len(gh.requestsTo(path)); n != want {
			t.Errorf("%s was asked %d time(s), want %d", path, n, want)
		}
	}
	if !hasGap(report, "removed", "1 push(es) could not be compared") || !hasGap(report, "removed", "a-friend/deleted-since main on 2026-11-03") {
		t.Errorf("the repository that is gone is not recorded: %v", gapsOf(report, "removed"))
	}
	// Silence about whether a repository is private is not "public".
	if !hasGap(report, "removed", "GitHub did not say whether a-friend/says-nothing is private") {
		t.Errorf("a repository of unknown visibility was not reported as unchecked: %v", gapsOf(report, "removed"))
	}
	if s, _ := statOf(report, "Pushes checked"); s.Value != 3 {
		t.Errorf("pushes checked = %d, want the 3 in repositories known to be public", s.Value)
	}
}

// TestRemovedSpentAllowanceStopsAndCounts: with the allowance gone every
// later request would be refused too. The scan stops asking, and says how
// many pushes that left.
func TestRemovedSpentAllowanceStopsAndCounts(t *testing.T) {
	gh := newFakeGitHub(t)
	events := make([]any, 0, 4)
	for day := 4; day >= 1; day-- {
		events = append(events, pushEvent("target/app", "main", commitID(day*10), commitID(day*10+1), fmt.Sprintf("2026-11-%02dT10:00:00Z", day)))
	}
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, events))
	gh.rest(comparePath("target/app", commitID(40), commitID(41))).reply(http.StatusOK, compareBody(t, 1,
		goneCommit(commitID(40), "target", "T. Arget", "user@example.com", "wip")))
	gh.rest(comparePath("target/app", commitID(30), commitID(31))).replyWith(http.StatusForbidden, spentAllowance(), `{"message":"API rate limit exceeded"}`)

	task := anonymousRemoved(t, gh, 5)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(comparesAsked(gh)); n != 2 {
		t.Errorf("%d comparisons were asked, want 2: a spent allowance is not hammered", n)
	}
	if !hasGap(report, "removed", "the request allowance ran out with 3 push(es) still to check") {
		t.Errorf("the pushes left are not counted: %v", gapsOf(report, "removed"))
	}
	if s, _ := statOf(report, "Pushes checked"); s.Value != 1 || len(report.Removed) != 1 {
		t.Errorf("pushes checked = %d, removed = %v, want what was read before the allowance ran out", s.Value, removedIDs(report))
	}
}

// TestRemovedCancelledMidWayKeepsWhatWasRead: a scan stopped between two
// comparisons keeps the first, asks nothing more, and does not file the
// cancellation as a failed request.
func TestRemovedCancelledMidWayKeepsWhatWasRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		pushEvent("target/app", "main", commitID(1), commitID(2), "2026-11-05T10:00:00Z"),
		pushEvent("target/app", "main", commitID(3), commitID(1), "2026-11-04T10:00:00Z"),
		pushEvent("target/app", "main", commitID(4), commitID(3), "2026-11-03T10:00:00Z"),
	}))
	gh.rest(comparePath("target/app", commitID(1), commitID(2))).replyFunc(func(fakeRequest) fakeReply {
		cancel()
		return fakeReply{Status: http.StatusOK, Body: compareBody(t, 1, goneCommit(commitID(1), "target", "T. Arget", "user@example.com", "wip"))}
	})

	task := anonymousRemoved(t, gh, 5)
	task.Begin(Removed{}.Name())
	err := Removed{}.Collect(ctx, task)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect returned %v, want the cancellation", err)
	}
	report := task.Report()
	if got := removedIDs(report); len(got) != 1 || got[0] != commitID(1) {
		t.Errorf("removed = %v, want the commit read before the scan was stopped", got)
	}
	if n := len(comparesAsked(gh)); n != 1 {
		t.Errorf("%d comparisons were asked, want 1: nothing is sent once the scan is stopped", n)
	}
	if len(gapsOf(report, "removed")) != 0 {
		t.Errorf("the cancellation was filed as something else: %v", gapsOf(report, "removed"))
	}
	// The counter says how far it got, which the runner's own word on the
	// cancellation then explains.
	if s, ok := statOf(report, "Pushes checked"); !ok || s.Value != 1 || !strings.Contains(s.Note, "of 3 push(es)") {
		t.Errorf("pushes checked = %+v (found %v), want 1 of 3", s, ok)
	}
}

// TestRemovedRequestDyingWithTheScanIsNotAFailure: a comparison that fails
// because the scan was stopped under it says nothing about the push. Filed
// as a failed request, it would blame GitHub for the user's own stop.
func TestRemovedRequestDyingWithTheScanIsNotAFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		pushEvent("target/app", "main", commitID(1), commitID(2), "2026-11-05T10:00:00Z"),
		pushEvent("target/app", "main", commitID(3), commitID(1), "2026-11-04T10:00:00Z"),
		pushEvent("target/app", "main", commitID(4), commitID(3), "2026-11-03T10:00:00Z"),
	}))
	gh.rest(comparePath("target/app", commitID(1), commitID(2))).reply(http.StatusOK, compareBody(t, 1,
		goneCommit(commitID(1), "target", "T. Arget", "user@example.com", "wip")))
	gh.rest(comparePath("target/app", commitID(3), commitID(1))).replyFunc(func(fakeRequest) fakeReply {
		cancel()
		return fakeReply{Status: http.StatusBadGateway, Body: `bad gateway`}
	})

	task := anonymousRemoved(t, gh, 5)
	task.Begin(Removed{}.Name())
	if err := (Removed{}).Collect(ctx, task); !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect returned %v, want the cancellation", err)
	}
	report := task.Report()
	if len(gapsOf(report, "removed")) != 0 {
		t.Errorf("the cancellation was filed as something else: %v", gapsOf(report, "removed"))
	}
	if got := removedIDs(report); len(got) != 1 || got[0] != commitID(1) {
		t.Errorf("removed = %v, want the commit read before the scan was stopped", got)
	}
	if n := len(comparesAsked(gh)); n != 2 {
		t.Errorf("%d comparisons were asked, want 2: the third is never sent", n)
	}
}

// TestRemovedCancelledBeforeTheFeedPublishesNothing: stopped before the feed
// was read, there is nothing to say and nothing is said.
func TestRemovedCancelledBeforeTheFeedPublishesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	gh := newFakeGitHub(t)

	task := anonymousRemoved(t, gh, 5)
	task.Begin(Removed{}.Name())
	if err := (Removed{}).Collect(ctx, task); !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect returned %v, want the cancellation", err)
	}
	report := task.Report()
	if len(gh.requests()) != 0 || len(report.Stats) != 0 || len(warningsOf(report, "removed")) != 0 {
		t.Errorf("requests = %d, stats = %v, warnings = %v, want nothing", len(gh.requests()), report.Stats, report.Warnings)
	}
}

// TestRemovedBranchReplacedOutright: the heaviest rewrite there is. A push
// whose two sides share no commit removed everything the branch held, and
// GitHub answers the comparison with a 404 that reads exactly like a missing
// repository. Only its message tells them apart, and what was removed is then
// read from the old tip of the branch instead.
func TestRemovedBranchReplacedOutright(t *testing.T) {
	gh := newFakeGitHub(t)
	before, head := commitID(10), commitID(11)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		pushEvent("target/app", "main", before, head, "2026-11-07T10:00:00Z"),
	}))
	gh.rest(comparePath("target/app", before, head)).reply(http.StatusNotFound,
		`{"message":"No common ancestor between `+head+` and `+before+`.","status":"404"}`)
	gh.rest("/repos/target/app/commits").whereContains("sha", before).reply(http.StatusOK, toJSON(t, []any{
		goneCommit(commitID(90), "target", "T. Arget", "user@example.com", "the second thing\n\nwith a body"),
		goneCommit(commitID(91), "a-friend", "A Friend", "friend@example.com", "the first thing"),
	}))

	task := anonymousRemoved(t, gh, 30)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if got := removedIDs(report); !reflect.DeepEqual(got, []string{commitID(90), commitID(91)}) {
		t.Fatalf("removed = %v, want the two commits the branch held", got)
	}
	rec := report.Removed[0]
	if rec.Repo != "target/app" || rec.Ref != "main" || rec.ReplacedBy != head {
		t.Errorf("the record does not say where it was removed from: %+v", rec)
	}
	// The address rule is the comparison's rule: the target's own only.
	if rec.AuthorEmail != "user@example.com" || report.Removed[1].AuthorEmail != "" {
		t.Errorf("addresses = %q and %q, want only the target's own", rec.AuthorEmail, report.Removed[1].AuthorEmail)
	}
	// Its provenance must not name the comparison endpoint, which refused
	// to answer at all.
	if strings.Contains(rec.Prov.Source, "/compare/") {
		t.Errorf("provenance claims a comparison that was never served: %q", rec.Prov.Source)
	}
	if !strings.Contains(rec.Prov.Source, "/commits?sha=") {
		t.Errorf("provenance does not say where the commit was read: %q", rec.Prov.Source)
	}
	if !strings.Contains(rec.Prov.Note, "sharing no commit") {
		t.Errorf("provenance does not say what happened: %q", rec.Prov.Note)
	}
	// It is a note and not a gap: nothing is missing, it was read another
	// way.
	if !hasNote(report, "removed", "replaced a branch with a history sharing no commit") {
		t.Errorf("the report does not say how these were read: %v", report.Warnings)
	}
	for _, gap := range gapsOf(report, "removed") {
		if strings.Contains(gap, "could not be compared") {
			t.Errorf("a wiped branch is still counted as a comparison that failed: %s", gap)
		}
	}
	if s, _ := statOf(report, "Removed commits"); s.Value != 2 {
		t.Errorf("removed commits = %d, want 2", s.Value)
	}
	if s, _ := statOf(report, "Pushes that removed commits"); s.Value != 1 {
		t.Errorf("pushes that removed commits = %d, want 1", s.Value)
	}
}

// TestRemovedWipedBranchDeeperThanOnePage: GitHub never says how deep a
// branch was, so a full page is the only sign that there was more, and the
// report must not let the hundred it listed pass for all of it.
func TestRemovedWipedBranchDeeperThanOnePage(t *testing.T) {
	gh := newFakeGitHub(t)
	before, head := commitID(10), commitID(11)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		pushEvent("target/app", "main", before, head, "2026-11-07T10:00:00Z"),
	}))
	gh.rest(comparePath("target/app", before, head)).reply(http.StatusNotFound,
		`{"message":"No common ancestor between a and b."}`)
	full := make([]any, 0, 100)
	for i := 0; i < 100; i++ {
		full = append(full, goneCommit(commitID(1000+i), "target", "T. Arget", "user@example.com", "one of many"))
	}
	gh.rest("/repos/target/app/commits").whereContains("sha", before).reply(http.StatusOK, toJSON(t, full))

	task := anonymousRemoved(t, gh, 30)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Removed) != 100 {
		t.Fatalf("%d commits listed, want the full page", len(report.Removed))
	}
	if !hasGap(report, "removed", "held more than the newest 100 commits listed here") {
		t.Errorf("the report lets one page pass for the whole branch: %v", gapsOf(report, "removed"))
	}
	// One request each: the comparison, then the listing. A branch whose
	// depth is unknown must not be paged through.
	if n := len(gh.requestsTo("/repos/target/app/commits")); n != 1 {
		t.Errorf("%d listings, want 1", n)
	}
}

// TestRemovedWipedBranchThatCannotBeRead: the comparison said what happened,
// the listing then failed. That is a gap of its own, and it must not be
// silently folded into the pushes GitHub would not compare.
func TestRemovedWipedBranchThatCannotBeRead(t *testing.T) {
	gh := newFakeGitHub(t)
	before, head := commitID(10), commitID(11)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		pushEvent("target/app", "main", before, head, "2026-11-07T10:00:00Z"),
	}))
	gh.rest(comparePath("target/app", before, head)).reply(http.StatusNotFound,
		`{"message":"No common ancestor between a and b."}`)
	gh.rest("/repos/target/app/commits").whereContains("sha", before).reply(http.StatusInternalServerError, `{"message":"boom"}`)

	task := anonymousRemoved(t, gh, 30)
	if err := runCollector(task, Removed{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Removed) != 0 {
		t.Errorf("commits were recorded from a listing that failed: %v", removedIDs(report))
	}
	if !hasGap(report, "removed", "replaced a branch outright, but the commits it held could not be read") {
		t.Errorf("the failure is not recorded: %v", gapsOf(report, "removed"))
	}
	if s, _ := statOf(report, "Pushes checked"); s.Value != 0 {
		t.Errorf("pushes checked = %d, want 0: nothing was read", s.Value)
	}
}

// TestRemoved404WithoutAMessageIsNotTakenForAWipe: a 404 whose body says
// nothing usable must stay a push that could not be compared. Reading it as a
// wipe would invent a rewrite that was never measured, and spend a request
// per push proving it.
func TestRemoved404WithoutAMessageIsNotTakenForAWipe(t *testing.T) {
	for _, body := range []string{``, `<html>404</html>`, `{"message":"Not Found"}`, `{}`, `{"message":"Repository access blocked"}`} {
		gh := newFakeGitHub(t)
		before, head := commitID(10), commitID(11)
		gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
			pushEvent("target/app", "main", before, head, "2026-11-07T10:00:00Z"),
		}))
		gh.rest(comparePath("target/app", before, head)).reply(http.StatusNotFound, body)

		task := anonymousRemoved(t, gh, 30)
		if err := runCollector(task, Removed{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if !hasGap(report, "removed", "could not be compared") {
			t.Errorf("body %q: the push is not counted as one that could not be compared: %v", body, gapsOf(report, "removed"))
		}
		// No listing was asked for: that is the point of the distinction.
		if n := len(gh.requestsTo("/repos/target/app/commits")); n != 0 {
			t.Errorf("body %q: %d listings were asked for a 404 that said nothing", body, n)
		}
	}
}
