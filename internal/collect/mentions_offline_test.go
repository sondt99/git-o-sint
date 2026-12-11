package collect

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

const (
	mentionSearchPath = "/search/issues"
	mentionPagePath   = "/search"
)

// mentionHit is one result of the issue search for threads that mention the
// account. A pull request is told from an issue by a key being present.
func mentionHit(repo string, number int, author string, pull bool) map[string]any {
	hit := map[string]any{
		"number":         number,
		"title":          fmt.Sprintf("thread %d", number),
		"state":          "open",
		"html_url":       fmt.Sprintf("https://github.com/%s/issues/%d", repo, number),
		"repository_url": "https://api.github.com/repos/" + repo,
		"comments":       3,
		"created_at":     "2026-11-01T10:00:00Z",
		"updated_at":     fmt.Sprintf("2026-11-%02dT10:00:00Z", 2+number%20),
		"user":           map[string]any{"login": author},
	}
	if pull {
		hit["pull_request"] = map[string]any{"url": "https://api.github.com/repos/" + repo + "/pulls/1"}
	}
	return hit
}

func mentionSearchBody(t *testing.T, total int, hits ...map[string]any) string {
	items := make([]any, 0, len(hits))
	for _, h := range hits {
		items = append(items, h)
	}
	return toJSON(t, map[string]any{"total_count": total, "items": items})
}

// pageResult is one discussion as the search page carries it.
type pageResult struct {
	Repo    string
	Number  int
	Opener  string
	Excerpt string
}

// mentionPage builds the search page the way github.com serves it: the
// results are JSON inside a script tag, for the page's own code to read.
func mentionPage(t *testing.T, count int, results ...pageResult) string {
	rows := make([]any, 0, len(results))
	for _, r := range results {
		rows = append(rows, map[string]any{
			"number":       r.Number,
			"title":        fmt.Sprintf("discussion %d", r.Number),
			"url":          fmt.Sprintf("/%s/discussions/%d", r.Repo, r.Number),
			"user_login":   r.Opener,
			"created":      "2026-10-01T09:00:00.000Z",
			"updated":      "2026-12-01T09:00:00.000Z",
			"num_comments": 51,
			"hl_text":      r.Excerpt,
		})
	}
	payload := toJSON(t, map[string]any{"payload": map[string]any{"blackbirdSearchRoute": map[string]any{
		"type": "discussions", "result_count": count, "results": rows,
	}}})
	return `<html><body><script type="application/json" data-target="react-app.embeddedData">` + payload + `</script></body></html>`
}

func mentionsByThread(report model.Report) map[string]model.Mention {
	out := make(map[string]model.Mention, len(report.Mentions))
	for _, m := range report.Mentions {
		out[fmt.Sprintf("%s#%d", m.Repo, m.Number)] = m
	}
	return out
}

// TestMentionsFindsThreadsAndDiscussions is the whole picture for an account
// named in an issue, a pull request and a discussion, read with no token:
// every part of it has to work for a caller GitHub gives nothing to.
func TestMentionsFindsThreadsAndDiscussions(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(mentionSearchPath).reply(http.StatusOK, mentionSearchBody(t, 2,
		mentionHit("acme-corp/platform", 7, "a-friend", false),
		mentionHit("octo-labs/engine", 31, "octocat", true),
	))
	gh.web(mentionPagePath).where("type", "discussions").reply(http.StatusOK, mentionPage(t, 2,
		pageResult{"acme-corp/platform", 2170, "a-friend", `... fixed several flaws. Thanks <em>@target</em>, @a-friend &amp; others`},
		pageResult{"octo-labs/engine", 9, "octocat", `the build target for arm64 is <em>target</em>-arm`},
	))

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Mentions{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	got := mentionsByThread(report)
	if len(got) != 4 {
		t.Fatalf("mentions = %v, want the issue, the pull request and two discussions", got)
	}

	// The search has to ask for public threads by name, and leave out the
	// account's own: a reply to something it wrote names it and says nothing.
	q := gh.requestsTo(mentionSearchPath)[0].param("q")
	for _, want := range []string{"mentions:target", "is:public", "-author:target"} {
		if !strings.Contains(q, want) {
			t.Errorf("the search query %q does not carry %q", q, want)
		}
	}
	pageQuery := gh.requestsTo(mentionPagePath)[0].param("q")
	for _, want := range []string{`"target"`, "is:public", "-author:target"} {
		if !strings.Contains(pageQuery, want) {
			t.Errorf("the discussion query %q does not carry %q", pageQuery, want)
		}
	}

	issue, pull := got["acme-corp/platform#7"], got["octo-labs/engine#31"]
	if issue.Kind != "issue" || pull.Kind != "pull_request" {
		t.Errorf("kinds are %q and %q, want issue and pull_request", issue.Kind, pull.Kind)
	}
	if issue.Author != "a-friend" || issue.Prov.Confidence != model.Verified {
		t.Errorf("the issue is recorded as %+v, want it opened by a-friend and stated by GitHub", issue)
	}

	// A discussion is found by its text. It is stated only when the passage
	// that matched addresses the account, and a guess when the word merely
	// appears: "target" is also an ordinary word.
	named, word := got["acme-corp/platform#2170"], got["octo-labs/engine#9"]
	if named.Kind != "discussion" || named.Prov.Confidence != model.Verified {
		t.Errorf("a discussion whose excerpt says @target is recorded as %q, %q", named.Kind, named.Prov.Confidence)
	}
	if word.Prov.Confidence != model.Inferred {
		t.Errorf("a discussion that only contains the word is recorded as %q, want inferred", word.Prov.Confidence)
	}
	// The excerpt is plain text: the page's highlighting is markup and its
	// entities are escapes, and neither belongs in a report.
	if want := "... fixed several flaws. Thanks @target, @a-friend & others"; named.Excerpt != want {
		t.Errorf("excerpt = %q, want %q", named.Excerpt, want)
	}
	if named.URL != "https://github.com/acme-corp/platform/discussions/2170" || named.Author != "a-friend" {
		t.Errorf("the discussion is recorded as %+v", named)
	}

	if s, ok := statOf(report, "Issues and pull requests mentioning the account"); !ok || s.Value != 2 {
		t.Errorf("issue total = %+v (found %v), want 2", s, ok)
	}
	if s, ok := statOf(report, "Discussions naming the account"); !ok || s.Value != 2 {
		t.Errorf("discussion total = %+v (found %v), want 2", s, ok)
	}
	if len(gapsOf(report, "mentions")) != 0 {
		t.Errorf("everything was read, but gaps were recorded: %v", gapsOf(report, "mentions"))
	}
	if !hasNote(report, "mentions", "the author shown is whoever opened the thread") {
		t.Errorf("the report does not say what a mention record is: %v", report.Warnings)
	}
	// No token was sent anywhere, and nothing asked GraphQL.
	for _, r := range gh.requests() {
		if r.Header.Get("Authorization") != "" || r.URL.Path == "/graphql" {
			t.Errorf("an anonymous scan made a request it cannot make: %s", r.URL)
		}
	}
}

// TestMentionsPageIsReadWithoutTheToken pins why the page is asked first even
// when there is a token: it is read as a visitor who is not signed in, so
// what it returns cannot be something only the token could see.
func TestMentionsPageIsReadWithoutTheToken(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(mentionSearchPath).reply(http.StatusOK, mentionSearchBody(t, 0))
	gh.web(mentionPagePath).reply(http.StatusOK, mentionPage(t, 1, pageResult{"acme-corp/platform", 5, "a-friend", "thanks <em>@target</em>"}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Mentions{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	for _, r := range gh.requestsTo(mentionPagePath) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the token was sent to the search page")
		}
	}
	for _, r := range gh.requests() {
		if r.URL.Path == "/graphql" {
			t.Error("the API was asked although the page answered")
		}
	}
	if len(task.Report().Mentions) != 1 {
		t.Errorf("mentions = %v", task.Report().Mentions)
	}
}

// TestMentionsFallsBackToTheAPIWithAToken covers the day the page changes.
// A caller with a token still gets discussions, from the API, and the report
// says they came that way. A private one the token could see stays out.
func TestMentionsFallsBackToTheAPIWithAToken(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(mentionSearchPath).reply(http.StatusOK, mentionSearchBody(t, 0))
	gh.web(mentionPagePath).reply(http.StatusOK, `<html><body>a page with no results in it</body></html>`)
	gh.graphql("type:DISCUSSION").reply(http.StatusOK, toJSON(t, map[string]any{"data": map[string]any{"search": map[string]any{
		"discussionCount": 2,
		"nodes": []any{
			map[string]any{"number": 12, "title": "Release notes", "url": "https://github.com/acme-corp/platform/discussions/12",
				"createdAt": "2026-10-01T09:00:00Z", "updatedAt": "2026-12-01T09:00:00Z",
				"author": map[string]any{"login": "a-friend"}, "comments": map[string]any{"totalCount": 4},
				"repository": map[string]any{"nameWithOwner": "acme-corp/platform", "isPrivate": false}},
			map[string]any{"number": 3, "title": "Roadmap", "url": "https://github.com/acme-corp/unreleased-product/discussions/3",
				"createdAt": "2026-10-01T09:00:00Z", "updatedAt": "2026-12-01T09:00:00Z",
				"author": map[string]any{"login": "a-friend"}, "comments": map[string]any{"totalCount": 1},
				"repository": map[string]any{"nameWithOwner": "acme-corp/unreleased-product", "isPrivate": true}},
		},
	}}}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Mentions{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	got := mentionsByThread(report)
	if _, ok := got["acme-corp/platform#12"]; !ok || len(got) != 1 {
		t.Fatalf("mentions = %v, want the one public discussion", got)
	}
	if got["acme-corp/platform#12"].Prov.Confidence != model.Inferred {
		t.Error("a discussion found by text alone, with no passage to check, was recorded as stated")
	}
	if strings.Contains(reportText(t, report), "unreleased-product") {
		t.Error("the name of a private repository reached the report")
	}
	if !hasWithheld(report, "mentions", "1 discussion(s) in private repositories were left out") {
		t.Errorf("the private discussion was dropped without a word: %v", report.Warnings)
	}
	if !hasNote(report, "mentions", "read through the API because the search page could not be") {
		t.Errorf("the report does not say the fallback was used: %v", report.Warnings)
	}
	if s, _ := statOf(report, "Discussions naming the account"); s.Value != 1 {
		t.Errorf("discussion total = %d, want 1: the private one is not part of a public count", s.Value)
	}
}

// TestMentionsBrokenPageIsNeverAnEmptyAnswer is the rule the advisory reader
// already follows. The page is not an API. Every way it can stop being what
// this reads has to come out as "could not be searched", never as "nobody
// names this account".
func TestMentionsBrokenPageIsNeverAnEmptyAnswer(t *testing.T) {
	signIn := toJSON(t, map[string]any{"payload": map[string]any{"signInRoute": map[string]any{"type": "login"}}})
	cases := map[string]struct {
		status int
		body   string
	}{
		"no results in the page at all":   {http.StatusOK, `<html><body>redesigned</body></html>`},
		"results that are not JSON":       {http.StatusOK, `<script type="application/json" data-target="react-app.embeddedData">{not json</script>`},
		"a page asking the visitor in":    {http.StatusOK, `<script type="application/json" data-target="react-app.embeddedData">` + signIn + `</script>`},
		"results of another kind":         {http.StatusOK, strings.Replace(mentionPage(t, 3), `"discussions"`, `"repositories"`, 1)},
		"a count that is missing":         {http.StatusOK, strings.Replace(mentionPage(t, 3), `"result_count":3,`, ``, 1)},
		"the page refusing the request":   {http.StatusTooManyRequests, `rate limited`},
		"the server failing":              {http.StatusInternalServerError, `oops`},
		"the page not being there at all": {http.StatusNotFound, `gone`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(mentionSearchPath).reply(http.StatusOK, mentionSearchBody(t, 1, mentionHit("acme-corp/platform", 7, "a-friend", false)))
			header := http.Header{}
			if tc.status == http.StatusTooManyRequests {
				header = spentAllowance()
			}
			gh.web(mentionPagePath).replyWith(tc.status, header, tc.body)

			task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
			if err := runCollector(task, Mentions{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if !hasGap(report, "mentions", "discussions that name this account could not be searched") {
				t.Errorf("no gap says the discussions were not searched: %v", report.Warnings)
			}
			if _, ok := statOf(report, "Discussions naming the account"); ok {
				t.Error("a count of discussions was published from a search that never answered")
			}
			// What the other search found is kept.
			if len(report.Mentions) != 1 {
				t.Errorf("mentions = %v, want the issue that was found", report.Mentions)
			}
		})
	}
}

// TestMentionsFailedSearchPublishesNoTotal: a search that failed is reported
// as failed and nothing more. An "exact total" of 0 on top of it would be a
// second statement, and a false one.
func TestMentionsFailedSearchPublishesNoTotal(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(mentionSearchPath).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.web(mentionPagePath).reply(http.StatusOK, mentionPage(t, 0))

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Mentions{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if !hasGap(report, "mentions", "failed on page 1") {
		t.Errorf("the failure is not recorded: %v", report.Warnings)
	}
	if _, ok := statOf(report, "Issues and pull requests mentioning the account"); ok {
		t.Error("a total was published from a search that failed")
	}
	// The discussions were searched and there are none: that is an answer.
	if s, ok := statOf(report, "Discussions naming the account"); !ok || s.Value != 0 {
		t.Errorf("discussion total = %+v (found %v), want a measured 0", s, ok)
	}
}

// TestMentionsSampleIsAGap: more threads than were read is said, with both
// numbers, and the total stays exact.
func TestMentionsSampleIsAGap(t *testing.T) {
	hits := make([]map[string]any, 0, 100)
	for i := 1; i <= 100; i++ {
		hits = append(hits, mentionHit("acme-corp/platform", i, "a-friend", i%2 == 0))
	}
	gh := newFakeGitHub(t)
	gh.rest(mentionSearchPath).reply(http.StatusOK, mentionSearchBody(t, 480, hits...))
	gh.web(mentionPagePath).reply(http.StatusOK, mentionPage(t, 75, pageResult{"acme-corp/platform", 900, "a-friend", "<em>@target</em>"}))

	// One page, as a scan with no token reads.
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Mentions{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(gh.requestsTo(mentionSearchPath)); n != 1 {
		t.Errorf("%d search pages were requested, want the 1 the plan allows", n)
	}
	if !hasGap(report, "mentions", "the newest 100 of 480 issues and pull requests") {
		t.Errorf("the sample is not recorded as one: %v", gapsOf(report, "mentions"))
	}
	if !hasGap(report, "mentions", "read 1 of 75 discussions") {
		t.Errorf("the discussions left unread are not recorded: %v", gapsOf(report, "mentions"))
	}
	if s, _ := statOf(report, "Issues and pull requests mentioning the account"); s.Value != 480 {
		t.Errorf("total = %d, want the exact 480", s.Value)
	}
}

// TestMentionsTurnedOffSaysSo: an empty section by choice is not an empty
// section by evidence, and it costs no request.
func TestMentionsTurnedOffSaysSo(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.MentionPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Mentions{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !hasGap(task.Report(), "mentions", "were not looked for in this scan") {
		t.Errorf("warnings = %v", task.Report().Warnings)
	}
	if n := len(gh.requests()); n != 0 {
		t.Errorf("%d request(s) were made with the collector turned off", n)
	}
}

// TestMentionsRowsThatAreNotThreadsAreDropped feeds both readers rows that do
// not name a real thread. Nothing built from them may reach the report.
func TestMentionsRowsThatAreNotThreadsAreDropped(t *testing.T) {
	odd := mentionHit("acme-corp/platform", 7, "a-friend", false)
	odd["repository_url"] = "https://example.com/somewhere/else"
	numberless := mentionHit("acme-corp/platform", 0, "a-friend", false)

	gh := newFakeGitHub(t)
	gh.rest(mentionSearchPath).reply(http.StatusOK, mentionSearchBody(t, 3, odd, numberless,
		mentionHit("acme-corp/platform", 8, "a-friend", false)))
	page := mentionPage(t, 3,
		pageResult{"acme-corp/platform", 5, "a-friend", "<em>@target</em>"},
		pageResult{"acme-corp", 6, "a-friend", "<em>@target</em>"},                      // not owner/name
		pageResult{"acme-corp/platform/extra/parts", 7, "a-friend", "<em>@target</em>"}, // too deep
	)
	page = strings.Replace(page, "/acme-corp/platform/extra/parts/discussions/7", "/acme-corp/platform/issues/7", 1)
	gh.web(mentionPagePath).reply(http.StatusOK, page)

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Mentions{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	got := mentionsByThread(task.Report())
	if len(got) != 2 || got["acme-corp/platform#8"].Kind != "issue" || got["acme-corp/platform#5"].Kind != "discussion" {
		t.Errorf("mentions = %v, want only the two well formed threads", got)
	}
	if strings.Contains(reportText(t, task.Report()), "example.com") {
		t.Error("an address that is not a GitHub repository reached the report")
	}
}

func TestMentionExcerpt(t *testing.T) {
	cases := map[string]string{
		`Thanks <em>@target</em> &amp; <strong>others</strong>`: "Thanks @target & others",
		"  spread\n over \t lines  ":                            "spread over lines",
		`&lt;script&gt;alert(1)&lt;/script&gt;`:                 "<script>alert(1)</script>",
		"":                                                      "",
	}
	for raw, want := range cases {
		if got := mentionExcerpt(raw); got != want {
			t.Errorf("mentionExcerpt(%q) = %q, want %q", raw, got, want)
		}
	}
	long := mentionExcerpt(strings.Repeat("字", 1000))
	if n := len([]rune(long)); n != discussionExcerptMax+3 {
		t.Errorf("a long passage was cut to %d characters, want %d and an ellipsis", n, discussionExcerptMax)
	}
}
