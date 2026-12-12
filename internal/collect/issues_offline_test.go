package collect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

const (
	issueSearchPath = "/search/issues"
	// The two queries, to the letter. Every route below matches on one of
	// them, so a query that loses is:public or type:issue finds no route and
	// fails the test that sent it.
	issueOpenedQ    = "author:target type:issue is:public"
	issueCommentedQ = "commenter:target type:issue is:public -author:target"
)

// issueRoutes returns the routes of the two searches.
func issueRoutes(gh *fakeGitHub) (opened, commented *fakeRoute) {
	return gh.rest(issueSearchPath).where("q", issueOpenedQ), gh.rest(issueSearchPath).where("q", issueCommentedQ)
}

// issueHit is one row of the issue search: the row the mention search
// returns, never a pull request.
func issueHit(repo string, number int, author string) map[string]any {
	return mentionHit(repo, number, author, false)
}

// issueHits is n issues of one repository, numbered from first.
func issueHits(repo string, first, n int, author string) []map[string]any {
	out := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, issueHit(repo, first+i, author))
	}
	return out
}

func issueSearchBody(t *testing.T, total int, hits ...map[string]any) string {
	t.Helper()
	items := make([]any, 0, len(hits))
	for _, h := range hits {
		items = append(items, h)
	}
	return toJSON(t, map[string]any{"total_count": total, "incomplete_results": false, "items": items})
}

// issuesByRole lists what the report holds as "role repo#number".
func issuesByRole(report model.Report) map[string]model.Issue {
	out := make(map[string]model.Issue, len(report.Issues))
	for _, is := range report.Issues {
		out[fmt.Sprintf("%s %s#%d", is.Role, is.Repo, is.Number)] = is
	}
	return out
}

func issueRoleCount(report model.Report, role string) int {
	n := 0
	for _, is := range report.Issues {
		if is.Role == role {
			n++
		}
	}
	return n
}

// TestIssuesReadsOpenedAndCommented is the whole picture, read with no token:
// two requests, which is all the anonymous plan has to give.
func TestIssuesReadsOpenedAndCommented(t *testing.T) {
	gh := newFakeGitHub(t)
	opened, commented := issueRoutes(gh)
	opened.reply(http.StatusOK, issueSearchBody(t, 3,
		issueHit("acme-corp/platform", 7, "target"),
		issueHit("acme-corp/platform", 9, "target"),
		issueHit("octo-labs/engine", 31, "target"),
	))
	commented.reply(http.StatusOK, issueSearchBody(t, 1, issueHit("octo-labs/engine", 40, "a-friend")))

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Issues{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	got := issuesByRole(report)
	if len(got) != 4 {
		t.Fatalf("issues = %v, want three opened and one commented in", got)
	}

	reqs := gh.requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests were made, want the 2 a scan with no token can afford", len(reqs))
	}
	wantSort := map[string]string{issueOpenedQ: "created", issueCommentedQ: "updated"}
	for _, r := range reqs {
		if r.URL.Path != issueSearchPath || r.Header.Get("Authorization") != "" {
			t.Errorf("an anonymous scan made a request it should not: %s", r.URL)
		}
		if r.param("sort") != wantSort[r.param("q")] || r.param("order") != "desc" || r.param("per_page") != "100" || r.param("page") != "1" {
			t.Errorf("the search %q was sent as %s", r.param("q"), r.URL.RawQuery)
		}
	}

	mine := got["opened acme-corp/platform#7"]
	if mine.Author != "target" || mine.Prov.Confidence != model.Verified || mine.State != "open" || mine.Comments != 3 ||
		mine.Title != "thread 7" || mine.URL != "https://github.com/acme-corp/platform/issues/7" || mine.CreatedAt.IsZero() || mine.UpdatedAt.IsZero() {
		t.Errorf("the opened issue is recorded as %+v", mine)
	}
	theirs := got["commented octo-labs/engine#40"]
	if theirs.Author != "a-friend" || theirs.Prov.Confidence != model.Verified {
		t.Errorf("the issue commented in is recorded as %+v, want it opened by a-friend and stated by GitHub", theirs)
	}
	// The record says what was and was not read: the search names the
	// account as a commenter, and no comment was fetched.
	if !strings.Contains(theirs.Prov.Note, "The comment itself was not read") {
		t.Errorf("the note on an issue commented in claims more than the search says: %q", theirs.Prov.Note)
	}
	if !strings.Contains(mine.Prov.Source, "is:public") || !strings.Contains(theirs.Prov.Source, "is:public") {
		t.Errorf("the sources do not show the public qualifier: %q, %q", mine.Prov.Source, theirs.Prov.Source)
	}

	for label, want := range map[string]int{"Issues opened": 3, "Issues commented in": 1, "Repositories with issues opened": 2} {
		if s, ok := statOf(report, label); !ok || s.Value != want || s.Collector != "issues" {
			t.Errorf("%s = %+v (found %v), want %d", label, s, ok, want)
		}
	}
	if len(warningsOf(report, "issues")) != 0 {
		t.Errorf("everything was read, but something was said about it: %v", warningsOf(report, "issues"))
	}
}

// TestIssuesNoneIsAnAnswer: an account that never opened an issue is a
// measured zero, not a gap, and is published as one.
func TestIssuesNoneIsAnAnswer(t *testing.T) {
	gh := newFakeGitHub(t)
	opened, commented := issueRoutes(gh)
	opened.reply(http.StatusOK, issueSearchBody(t, 0))
	commented.reply(http.StatusOK, issueSearchBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Issues{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Issues) != 0 || len(warningsOf(report, "issues")) != 0 {
		t.Errorf("issues = %v, warnings = %v, want neither", report.Issues, warningsOf(report, "issues"))
	}
	for _, label := range []string{"Issues opened", "Issues commented in", "Repositories with issues opened"} {
		if s, ok := statOf(report, label); !ok || s.Value != 0 {
			t.Errorf("%s = %+v (found %v), want a measured 0", label, s, ok)
		}
	}
	if n := len(gh.requests()); n != 2 {
		t.Errorf("%d requests were made, want 2", n)
	}
}

// TestIssuesSampleIsAGap: more issues than were read is said, with both
// numbers, and the total stays GitHub's.
func TestIssuesSampleIsAGap(t *testing.T) {
	gh := newFakeGitHub(t)
	opened, commented := issueRoutes(gh)
	opened.reply(http.StatusOK, issueSearchBody(t, 480, issueHits("acme-corp/platform", 1, 100, "target")...))
	commented.reply(http.StatusOK, issueSearchBody(t, 250, issueHits("octo-labs/engine", 1, 100, "a-friend")...))

	// One page of each, as a scan with no token reads.
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Issues{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(gh.requests()); n != 2 {
		t.Errorf("%d search pages were requested, want the 2 the plan allows", n)
	}
	if len(report.Issues) != 200 {
		t.Errorf("issues = %d, want the 200 that were read", len(report.Issues))
	}
	if !hasGap(report, "issues", "read the newest 100 of 480 issues the account opened") {
		t.Errorf("the sample of opened issues is not recorded as one: %v", gapsOf(report, "issues"))
	}
	if !hasGap(report, "issues", "read the most recently active 100 of 250 issues the account commented in") {
		t.Errorf("the sample of issues commented in is not recorded as one: %v", gapsOf(report, "issues"))
	}
	if s, _ := statOf(report, "Issues opened"); s.Value != 480 {
		t.Errorf("opened = %d, want the exact 480", s.Value)
	}
	if s, _ := statOf(report, "Issues commented in"); s.Value != 250 {
		t.Errorf("commented in = %d, want the exact 250", s.Value)
	}
	// One repository among the hundred read says nothing about the other
	// 380 issues, and the counter has to say which it counted.
	s, _ := statOf(report, "Repositories with issues opened")
	if s.Value != 1 || !strings.Contains(s.Note, "among the 100 issues read, of 480 opened") {
		t.Errorf("repositories = %+v, want 1 and a note that it covers the 100 read", s)
	}
}

// TestIssuesReadsThePagesItIsAllowed: every page up to the cap, no request
// past the end of the list, and an issue that slid from one page onto the
// next while the two were being read is listed once.
func TestIssuesReadsThePagesItIsAllowed(t *testing.T) {
	gh := newFakeGitHub(t)
	opened, commented := issueRoutes(gh)
	opened.replyFunc(func(r fakeRequest) fakeReply {
		switch r.param("page") {
		case "1":
			return fakeReply{Status: http.StatusOK, Body: issueSearchBody(t, 150, issueHits("acme-corp/platform", 1, 100, "target")...)}
		case "2":
			// Numbers 100 to 149: number 100 was already on page 1.
			return fakeReply{Status: http.StatusOK, Body: issueSearchBody(t, 150, issueHits("acme-corp/platform", 100, 50, "target")...)}
		}
		return fakeReply{Status: http.StatusUnprocessableEntity, Body: `{"message":"a page nobody should ask for"}`}
	})
	// Exactly one full page: the total says there is no second one.
	commented.reply(http.StatusOK, issueSearchBody(t, 100, issueHits("octo-labs/engine", 1, 100, "a-friend")...))

	opts := DefaultOptions()
	opts.IssuePages = 5
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Issues{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	pages := map[string][]string{}
	for _, r := range gh.requests() {
		pages[r.param("q")] = append(pages[r.param("q")], r.param("page"))
	}
	if got := strings.Join(pages[issueOpenedQ], ","); got != "1,2" {
		t.Errorf("pages of opened issues requested = %s, want 1,2", got)
	}
	if got := strings.Join(pages[issueCommentedQ], ","); got != "1" {
		t.Errorf("pages of issues commented in requested = %s, want 1: the total was reached", got)
	}
	if n := issueRoleCount(report, issueRoleOpened); n != 149 {
		t.Errorf("opened issues listed = %d, want 149: one row came twice", n)
	}
	if n := issueRoleCount(report, issueRoleCommented); n != 100 {
		t.Errorf("issues commented in listed = %d, want 100", n)
	}
	if len(gapsOf(report, "issues")) != 0 {
		t.Errorf("every row was read, but gaps were recorded: %v", gapsOf(report, "issues"))
	}
}

// TestIssuesPageCapIsSaid: the scan's own cap stops the read, and the report
// says how far it got.
func TestIssuesPageCapIsSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	opened, commented := issueRoutes(gh)
	opened.replyFunc(func(r fakeRequest) fakeReply {
		first := 1
		if r.param("page") == "2" {
			first = 101
		}
		return fakeReply{Status: http.StatusOK, Body: issueSearchBody(t, 480, issueHits("acme-corp/platform", first, 100, "target")...)}
	})
	commented.reply(http.StatusOK, issueSearchBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions()) // IssuePages is 2
	if err := runCollector(task, Issues{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(gh.requests()); n != 3 {
		t.Errorf("%d requests were made, want two pages of one search and one of the other", n)
	}
	if !hasGap(report, "issues", "read the newest 200 of 480 issues the account opened") {
		t.Errorf("the cap is not recorded: %v", gapsOf(report, "issues"))
	}
	if len(report.Issues) != 200 {
		t.Errorf("issues = %d, want 200", len(report.Issues))
	}
}

// TestIssuesOneSearchFailingKeepsTheOther: the two searches are two
// questions. A failure of one is a gap in one, never an empty answer, and
// never the loss of the other.
func TestIssuesOneSearchFailingKeepsTheOther(t *testing.T) {
	cases := map[string]struct {
		failing, what, failedLabel, keptLabel, keptRole string
	}{
		"the opened search fails":    {issueOpenedQ, "issues the account opened", "Issues opened", "Issues commented in", issueRoleCommented},
		"the commented search fails": {issueCommentedQ, "issues the account commented in", "Issues commented in", "Issues opened", issueRoleOpened},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			opened, commented := issueRoutes(gh)
			opened.reply(http.StatusOK, issueSearchBody(t, 1, issueHit("acme-corp/platform", 7, "target")))
			commented.reply(http.StatusOK, issueSearchBody(t, 1, issueHit("octo-labs/engine", 40, "a-friend")))
			gh.rest(issueSearchPath).where("q", tc.failing).where("page", "1").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			if err := runCollector(task, Issues{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if !hasGap(report, "issues", "the search for the "+tc.what+" failed on page 1") {
				t.Errorf("the failure is not recorded as a gap: %v", report.Warnings)
			}
			if _, ok := statOf(report, tc.failedLabel); ok {
				t.Errorf("%q was published from a search that failed", tc.failedLabel)
			}
			if s, ok := statOf(report, tc.keptLabel); !ok || s.Value != 1 {
				t.Errorf("%q = %+v (found %v), want the 1 the other search found", tc.keptLabel, s, ok)
			}
			if len(report.Issues) != 1 || report.Issues[0].Role != tc.keptRole {
				t.Errorf("issues = %+v, want the one the other search found", report.Issues)
			}
			// A count of repositories is a count over the opened issues. With
			// those unread there is nothing to count.
			if _, ok := statOf(report, "Repositories with issues opened"); ok != (tc.failing != issueOpenedQ) {
				t.Errorf("the count of repositories is published = %v", ok)
			}
		})
	}
}

// TestIssuesFailureOnALaterPageKeepsTheFirst: the hundred already read are
// worth more than the failure, and the total from the first page still
// stands.
func TestIssuesFailureOnALaterPageKeepsTheFirst(t *testing.T) {
	gh := newFakeGitHub(t)
	opened, commented := issueRoutes(gh)
	opened.reply(http.StatusOK, issueSearchBody(t, 150, issueHits("acme-corp/platform", 1, 100, "target")...))
	gh.rest(issueSearchPath).where("q", issueOpenedQ).where("page", "2").reply(http.StatusBadGateway, `<html>bad gateway</html>`)
	commented.reply(http.StatusOK, issueSearchBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Issues{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Issues) != 100 {
		t.Errorf("issues = %d, want the 100 read before the failure", len(report.Issues))
	}
	if !hasGap(report, "issues", "the search for the issues the account opened failed on page 2") ||
		!hasGap(report, "issues", "read the newest 100 of 150 issues the account opened") {
		t.Errorf("the gaps do not say what happened and how much is missing: %v", gapsOf(report, "issues"))
	}
	if s, _ := statOf(report, "Issues opened"); s.Value != 150 {
		t.Errorf("opened = %d, want 150", s.Value)
	}
}

// TestIssuesMalformedAnswerIsNeverAnEmptyAnswer: whatever the search sends
// back that is not its answer has to come out as "could not be read", never
// as "this account opened no issues".
func TestIssuesMalformedAnswerIsNeverAnEmptyAnswer(t *testing.T) {
	row := toJSON(t, issueHit("acme-corp/platform", 7, "target"))
	cases := map[string]struct {
		status int
		body   string
	}{
		"a page of HTML":                 {http.StatusOK, `<!DOCTYPE html><html><body>Sign in to GitHub</body></html>`},
		"nothing at all":                 {http.StatusOK, ``},
		"a count that is not a number":   {http.StatusOK, `{"total_count":"many","items":[]}`},
		"rows that are not a list":       {http.StatusOK, `{"total_count":1,"items":"none"}`},
		"a row whose number is a string": {http.StatusOK, `{"total_count":1,"items":[` + strings.Replace(row, `"number":7`, `"number":"seven"`, 1) + `]}`},
		"a row whose date is not a date": {http.StatusOK, `{"total_count":1,"items":[` + strings.Replace(row, `2026-11-01T10:00:00Z`, `last week`, 1) + `]}`},
		"an account that is not searchable": {http.StatusUnprocessableEntity,
			`{"message":"Validation Failed","errors":[{"message":"The listed users cannot be searched","resource":"Search","field":"q","code":"invalid"}]}`},
		"the server failing": {http.StatusServiceUnavailable, `no server is available`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			opened, commented := issueRoutes(gh)
			opened.reply(tc.status, tc.body)
			commented.reply(http.StatusOK, issueSearchBody(t, 1, issueHit("octo-labs/engine", 40, "a-friend")))

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			if err := runCollector(task, Issues{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if !hasGap(report, "issues", "the search for the issues the account opened failed on page 1") {
				t.Errorf("no gap says the opened issues were not read: %v", report.Warnings)
			}
			if _, ok := statOf(report, "Issues opened"); ok {
				t.Error("a count of opened issues was published from an answer that could not be read")
			}
			if issueRoleCount(report, issueRoleOpened) != 0 || issueRoleCount(report, issueRoleCommented) != 1 {
				t.Errorf("issues = %+v, want only the one the other search found", report.Issues)
			}
		})
	}
}

// TestIssuesSpentAllowanceIsSaidForBoth: search has an allowance of its own
// and both questions draw on it. With it gone, both are gaps, and neither a
// zero.
func TestIssuesSpentAllowanceIsSaidForBoth(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(issueSearchPath).replyWith(http.StatusForbidden, spentAllowance(), `{"message":"API rate limit exceeded"}`)

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Issues{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	for _, what := range []string{"issues the account opened", "issues the account commented in"} {
		if !hasGap(report, "issues", "the search allowance ran out after 0 page(s) of the "+what) {
			t.Errorf("no gap says the %s were not read: %v", what, report.Warnings)
		}
	}
	if len(report.Stats) != 0 || len(report.Issues) != 0 {
		t.Errorf("stats = %v, issues = %v, want nothing published", report.Stats, report.Issues)
	}
	// The refusal closes the allowance. It is not hammered.
	if n := len(gh.requests()); n != 1 {
		t.Errorf("%d requests were made into a spent allowance, want 1", n)
	}
}

// TestIssuesIncompleteSearchIsAGap: GitHub's own flag for a search it cut
// short. The count is then a floor, and may not be called exact anywhere.
func TestIssuesIncompleteSearchIsAGap(t *testing.T) {
	gh := newFakeGitHub(t)
	opened, commented := issueRoutes(gh)
	body := strings.Replace(issueSearchBody(t, 130, issueHits("acme-corp/platform", 1, 100, "target")...),
		`"incomplete_results":false`, `"incomplete_results":true`, 1)
	opened.reply(http.StatusOK, body)
	commented.reply(http.StatusOK, issueSearchBody(t, 1, issueHit("octo-labs/engine", 40, "a-friend")))

	opts := DefaultOptions()
	opts.IssuePages = 1
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Issues{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if !hasGap(report, "issues", "GitHub flagged the search for the issues the account opened as incomplete") {
		t.Errorf("the flag is not recorded as a gap: %v", report.Warnings)
	}
	if !hasGap(report, "issues", "read the newest 100 of 130 issues the account opened") {
		t.Errorf("the sample is not recorded: %v", gapsOf(report, "issues"))
	}
	s, _ := statOf(report, "Issues opened")
	if s.Value != 130 || !strings.Contains(s.Note, "At least this many") || strings.Contains(strings.ToLower(s.Note), "exact") {
		t.Errorf("opened = %+v, want 130 given as a floor", s)
	}
	for _, w := range warningsOf(report, "issues") {
		if strings.Contains(w, "opened") && strings.Contains(w, "exact") {
			t.Errorf("a total GitHub flagged as incomplete is called exact: %q", w)
		}
	}
	// The flag belongs to one search. The other is still exact.
	if s, _ := statOf(report, "Issues commented in"); !strings.Contains(s.Note, "Exact total") {
		t.Errorf("commented in = %+v, want it still given as exact", s)
	}
}

// TestIssuesTurnedOffSaysSo: an empty section by choice is not an empty
// section by evidence, and it costs no request.
func TestIssuesTurnedOffSaysSo(t *testing.T) {
	for _, pages := range []int{0, -1} {
		gh := newFakeGitHub(t)
		opts := DefaultOptions()
		opts.IssuePages = pages
		task := NewTask(tokenClient(t, gh), "target", opts)
		if err := runCollector(task, Issues{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if !hasGap(report, "issues", "were not read in this scan") {
			t.Errorf("IssuePages %d: warnings = %v", pages, report.Warnings)
		}
		if len(gh.requests()) != 0 || len(report.Stats) != 0 {
			t.Errorf("IssuePages %d: %d request(s) made and %d counter(s) published with the collector turned off", pages, len(gh.requests()), len(report.Stats))
		}
	}
}

// TestIssuesRowsThatAreNotTheAccountsAreDropped feeds both searches the rows
// a broken qualifier would let through. A pull request is not an issue, a
// login that only looks like the target's is somebody else, and an issue the
// account opened is not one it merely commented in.
func TestIssuesRowsThatAreNotTheAccountsAreDropped(t *testing.T) {
	pull := mentionHit("acme-corp/platform", 3, "target", true)
	elsewhere := issueHit("acme-corp/platform", 8, "target")
	elsewhere["repository_url"] = "https://example.com/somewhere/else"
	tooDeep := issueHit("acme-corp/platform", 9, "target")
	tooDeep["repository_url"] = "https://api.github.com/repos/acme-corp/platform/../../users/a-friend"
	hostileLink := issueHit("acme-corp/platform", 11, "target")
	hostileLink["html_url"] = "javascript:alert(1)"
	deleted := issueHit("octo-labs/engine", 23, "")
	deleted["user"] = nil

	gh := newFakeGitHub(t)
	opened, commented := issueRoutes(gh)
	opened.reply(http.StatusOK, issueSearchBody(t, 11,
		issueHit("acme-corp/platform", 1, "target"),
		issueHit("acme-corp/platform", 2, "TARGET"), // the same account: a login has no case
		pull,
		issueHit("acme-corp/platform", 4, "target-bot"),
		issueHit("acme-corp/platform", 5, "my-target"),
		issueHit("acme-corp/platform", 6, "targe"),
		issueHit("acme-corp/platform", 7, "targett"),
		elsewhere,
		tooDeep,
		issueHit("acme-corp/platform", 0, "target"),
		hostileLink,
	))
	commented.reply(http.StatusOK, issueSearchBody(t, 4,
		issueHit("octo-labs/engine", 20, "a-friend"),
		issueHit("octo-labs/engine", 21, "target"), // its own issue
		issueHit("octo-labs/engine", 22, "Target"),
		deleted, // opened by an account since deleted: nobody to compare
	))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Issues{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	got := issuesByRole(report)
	want := []string{
		"opened acme-corp/platform#1", "opened acme-corp/platform#2", "opened acme-corp/platform#11",
		"commented octo-labs/engine#20", "commented octo-labs/engine#23",
	}
	if len(got) != len(want) {
		t.Errorf("issues = %v, want exactly %v", got, want)
	}
	for _, key := range want {
		if _, ok := got[key]; !ok {
			t.Errorf("%s is missing from %v", key, got)
		}
	}
	text := reportText(t, report)
	for _, leak := range []string{"example.com", "target-bot", "my-target", "targett", "javascript:", "users/a-friend"} {
		if strings.Contains(text, leak) {
			t.Errorf("%q reached the report", leak)
		}
	}
	if got["opened acme-corp/platform#11"].URL != "https://github.com/acme-corp/platform/issues/11" {
		t.Errorf("the address of an issue was taken from the answer: %q", got["opened acme-corp/platform#11"].URL)
	}

	// Five rows were something else and come off the total. Three named no
	// issue: they stay in the total, and are said to be missing.
	if !hasGap(report, "issues", "5 row(s) the search returned for the issues the account opened were something else") ||
		!hasGap(report, "issues", "3 row(s) the search returned for the issues the account opened named no repository or no issue number") ||
		!hasGap(report, "issues", "2 row(s) the search returned for the issues the account commented in were something else") {
		t.Errorf("the dropped rows are not accounted for: %v", gapsOf(report, "issues"))
	}
	if s, _ := statOf(report, "Issues opened"); s.Value != 6 {
		t.Errorf("opened = %d, want 6: the 11 GitHub counted less the 5 that are not this account's issues", s.Value)
	}
	if s, _ := statOf(report, "Issues commented in"); s.Value != 2 {
		t.Errorf("commented in = %d, want 2", s.Value)
	}
}

// TestIssuesHugeTotalIsReportedNotChased: a count far past anything that can
// be read changes what the report says, not how much the scan spends.
func TestIssuesHugeTotalIsReportedNotChased(t *testing.T) {
	const huge = 4_000_000_000_000
	blank := issueHit("acme-corp/platform", 7, "target")
	blank["title"], blank["state"], blank["html_url"] = "", "", ""

	gh := newFakeGitHub(t)
	opened, commented := issueRoutes(gh)
	opened.reply(http.StatusOK, issueSearchBody(t, huge, blank))
	commented.reply(http.StatusOK, issueSearchBody(t, -5))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Issues{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(gh.requests()); n != 2 {
		t.Errorf("%d requests were made, want 2: a short page is the end of the list whatever the count says", n)
	}
	if s, _ := statOf(report, "Issues opened"); s.Value != huge {
		t.Errorf("opened = %d, want GitHub's count as given", s.Value)
	}
	if !hasGap(report, "issues", fmt.Sprintf("read the newest 1 of %d issues the account opened", huge)) {
		t.Errorf("the distance between the count and the list is not recorded: %v", gapsOf(report, "issues"))
	}
	// An issue with nothing in its text fields is still an issue.
	if is := issuesByRole(report)["opened acme-corp/platform#7"]; is.Number != 7 || is.Title != "" || is.URL == "" {
		t.Errorf("the issue with empty fields is recorded as %+v", is)
	}
	// A count below zero is no count. It is never published as one.
	if s, ok := statOf(report, "Issues commented in"); !ok || s.Value != 0 {
		t.Errorf("commented in = %+v (found %v), want 0", s, ok)
	}
}

// TestIssuesCancelledMidWayKeepsWhatWasRead: a scan stopped between the two
// searches keeps the first, publishes nothing about the second, and does not
// file the cancellation as a failed search.
func TestIssuesCancelledMidWayKeepsWhatWasRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gh := newFakeGitHub(t)
	opened, _ := issueRoutes(gh)
	opened.replyFunc(func(fakeRequest) fakeReply {
		cancel()
		return fakeReply{Status: http.StatusOK, Body: issueSearchBody(t, 1, issueHit("acme-corp/platform", 7, "target"))}
	})

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.Begin(Issues{}.Name())
	err := Issues{}.Collect(ctx, task)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect returned %v, want the cancellation", err)
	}
	report := task.Report()
	if len(report.Issues) != 1 || report.Issues[0].Role != issueRoleOpened {
		t.Errorf("issues = %+v, want the one read before the scan was stopped", report.Issues)
	}
	if s, ok := statOf(report, "Issues opened"); !ok || s.Value != 1 {
		t.Errorf("opened = %+v (found %v), want 1", s, ok)
	}
	if _, ok := statOf(report, "Issues commented in"); ok {
		t.Error("a count was published for a search that never ran")
	}
	if len(warningsOf(report, "issues")) != 0 {
		t.Errorf("the cancellation was filed as something else: %v", warningsOf(report, "issues"))
	}
	if n := len(gh.requests()); n != 1 {
		t.Errorf("%d requests were made, want 1: nothing is sent once the scan is stopped", n)
	}
}

// issueHitAs is an issue row that carries author_association: the standing,
// in the repository, of whoever opened the issue.
func issueHitAs(repo string, number int, author, standing string) map[string]any {
	hit := issueHit(repo, number, author)
	hit["author_association"] = standing
	return hit
}

// assertIssueStandings checks the standing each listed issue carries, by
// "role repo#number".
func assertIssueStandings(t *testing.T, report model.Report, want map[string]string) {
	t.Helper()
	got := issuesByRole(report)
	if len(got) != len(want) {
		t.Errorf("issues = %v, want exactly %v", got, want)
	}
	for key, standing := range want {
		is, ok := got[key]
		if !ok {
			t.Errorf("%s is missing from the report", key)
			continue
		}
		if is.Association != standing {
			t.Errorf("%s carries the standing %q, want %q", key, is.Association, standing)
		}
	}
}

// TestIssuesKeepTheStandingOfWhoeverOpenedThem: the search stamps every row
// with the standing of whoever opened the issue, and the collector used to
// drop it. Read with no token, it is what the public is shown and is kept as
// it came: the account's own on an issue it opened, somebody else's on one
// it commented in.
func TestIssuesKeepTheStandingOfWhoeverOpenedThem(t *testing.T) {
	gh := newFakeGitHub(t)
	opened, commented := issueRoutes(gh)
	opened.reply(http.StatusOK, issueSearchBody(t, 5,
		issueHitAs("acme-corp/platform", 1, "target", "COLLABORATOR"),
		issueHitAs("open-org/site", 2, "target", "MEMBER"),
		issueHitAs("octo-labs/engine", 3, "target", "NONE"),
		issueHitAs("target/app", 4, "target", "OWNER"),
		// A row with no standing, and one whose standing is no word of
		// GitHub's: an issue all the same, with nothing recorded for it.
		issueHit("octo-labs/engine", 5, "target"),
	))
	commented.reply(http.StatusOK, issueSearchBody(t, 3,
		issueHitAs("acme-corp/platform", 6, "a-friend", "MEMBER"),
		issueHitAs("octocat/hello", 7, "octocat", "OWNER"),
		issueHitAs("octo-labs/engine", 8, "a-friend", "<script>alert(1)</script>"),
	))

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	task.AddOrgs(model.Org{Login: "open-org", Membership: "public"})
	if err := runCollector(task, Issues{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	assertIssueStandings(t, report, map[string]string{
		"opened acme-corp/platform#1":    "COLLABORATOR",
		"opened open-org/site#2":         "MEMBER",
		"opened octo-labs/engine#3":      "NONE",
		"opened target/app#4":            "OWNER",
		"opened octo-labs/engine#5":      "",
		"commented acme-corp/platform#6": "MEMBER",
		"commented octocat/hello#7":      "OWNER",
		"commented octo-labs/engine#8":   "",
	})
	if strings.Contains(reportText(t, report), "script") {
		t.Error("a standing that is no word of GitHub's reached the report as it came")
	}
	if len(warningsOf(report, "issues")) != 0 {
		t.Errorf("nothing was replaced or left out, yet something was said: %v", warningsOf(report, "issues"))
	}
}

// TestIssuesMembershipOnlyTheTokenSeesIsNotRecorded: with a token the
// standing may be one the public is not shown. The account's own MEMBER is
// kept only for an organization it lists publicly. Somebody else's cannot be
// checked at all, so it is never kept. Both are said, by count and with no
// name.
func TestIssuesMembershipOnlyTheTokenSeesIsNotRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	opened, commented := issueRoutes(gh)
	opened.replyFunc(func(r fakeRequest) fakeReply {
		if r.param("page") == "2" {
			// Number 100 was already on page 1: it must not count twice.
			return fakeReply{Status: http.StatusOK, Body: issueSearchBody(t, 103,
				issueHitAs("acme-corp/platform", 100, "target", "MEMBER"),
				issueHitAs("acme-corp/internal-tools", 101, "target", "MEMBER"),
				issueHitAs("open-org/site", 102, "target", "MEMBER"),
				issueHitAs("target-bot/app", 103, "target", "OWNER"),
			)}
		}
		hits := make([]map[string]any, 0, 100)
		for n := 1; n <= 100; n++ {
			hits = append(hits, issueHitAs("acme-corp/platform", n, "target", "MEMBER"))
		}
		return fakeReply{Status: http.StatusOK, Body: issueSearchBody(t, 103, hits...)}
	})
	commented.reply(http.StatusOK, issueSearchBody(t, 5,
		issueHitAs("acme-corp/platform", 200, "a-friend", "MEMBER"),
		issueHitAs("open-org/site", 201, "a-friend", "MEMBER"),
		// The owner of a repository under their own name: the name says so.
		issueHitAs("octocat/hello", 202, "octocat", "OWNER"),
		// OWNER of a repository under another name is a standing held
		// through whoever owns it, like MEMBER.
		issueHitAs("acme-corp/platform", 203, "octocat", "OWNER"),
		issueHitAs("acme-corp/platform", 204, "a-friend", "CONTRIBUTOR"),
	))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddOrgs(
		model.Org{Login: "open-org", Membership: "public"},
		model.Org{Login: "acme-corp", Membership: "inferred"},
	)
	if err := runCollector(task, Issues{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	got := issuesByRole(report)
	for key, want := range map[string]string{
		"opened acme-corp/platform#1":         "COLLABORATOR",
		"opened acme-corp/platform#100":       "COLLABORATOR",
		"opened acme-corp/internal-tools#101": "COLLABORATOR",
		"opened open-org/site#102":            "MEMBER",
		"opened target-bot/app#103":           "COLLABORATOR",
		"commented acme-corp/platform#200":    "COLLABORATOR",
		// Listed publicly for the account, which says nothing about a-friend.
		"commented open-org/site#201":      "COLLABORATOR",
		"commented octocat/hello#202":      "OWNER",
		"commented acme-corp/platform#203": "COLLABORATOR",
		"commented acme-corp/platform#204": "CONTRIBUTOR",
	} {
		if is, ok := got[key]; !ok || is.Association != want {
			t.Errorf("%s carries the standing %q (listed %v), want %q", key, is.Association, ok, want)
		}
	}
	for _, is := range report.Issues {
		if is.Association == "MEMBER" && is.Repo != "open-org/site" {
			t.Errorf("%s#%d kept a membership the public is not shown", is.Repo, is.Number)
		}
	}

	// Three repositories of the account's own issues, counted once each
	// however many issues they hold, and three issues of somebody else's.
	for _, w := range warningsOf(report, "issues") {
		// A notice that fired only where a standing was replaced would
		// appear exactly when a concealed membership exists, and say so
		// by appearing. Nothing here may mention one.
		for _, leak := range []string{"MEMBER", "OWNER", "membership", "replaced"} {
			if strings.Contains(w, leak) {
				t.Errorf("a notice says a standing was replaced: %q", w)
			}
		}
	}
	// Somebody else's standing is replaced under the same rule, and the
	// same notice covers it: a count of those would say that a concealed
	// membership was seen, which is the thing an outside observer cannot
	// work out for themselves.
	for _, w := range report.Warnings {
		if w.Kind == model.KindWithheld && (strings.Contains(w.Message, "acme-corp") || strings.Contains(w.Message, "a-friend")) {
			t.Errorf("a notice names who it is about: %q", w.Message)
		}
	}
	if len(gapsOf(report, "issues")) != 0 {
		t.Errorf("nothing is missing from the section, yet gaps were recorded: %v", gapsOf(report, "issues"))
	}
}
