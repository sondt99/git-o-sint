package collect

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

func discussionsByThread(report model.Report) map[string]model.Discussion {
	out := make(map[string]model.Discussion, len(report.Discussions))
	for _, d := range report.Discussions {
		out[d.Repo+"#"+itoa(d.Number)] = d
	}
	return out
}

func itoa(n int) string { return strconv.Itoa(n) }

// graphDiscussions is one answer of the GraphQL discussion search.
func graphDiscussions(t *testing.T, total int, nodes ...map[string]any) string {
	list := make([]any, 0, len(nodes))
	for _, n := range nodes {
		list = append(list, n)
	}
	return toJSON(t, map[string]any{"data": map[string]any{"search": map[string]any{"discussionCount": total, "nodes": list}}})
}

func graphDiscussion(repo string, number int, opener string, private bool) map[string]any {
	return map[string]any{
		"number": number, "title": "thread", "url": "https://github.com/" + repo + "/discussions/" + itoa(number),
		"createdAt": "2026-10-01T09:00:00Z", "updatedAt": "2026-12-01T09:00:00Z",
		"author": map[string]any{"login": opener}, "comments": map[string]any{"totalCount": 4},
		"repository": map[string]any{"nameWithOwner": repo, "isPrivate": private},
	}
}

// TestDiscussionsWithATokenAsksTheAPI: the two roles are two searches, each
// asking for public threads, and the account's own are left out of the
// second so nothing is counted twice.
func TestDiscussionsWithATokenAsksTheAPI(t *testing.T) {
	gh := newFakeGitHub(t)
	var queries []string
	gh.graphql("type:DISCUSSION").replyFunc(func(r fakeRequest) fakeReply {
		// The search text is a variable of the query, not part of its text.
		q, _ := r.Variables["q"].(string)
		queries = append(queries, q)
		if strings.Contains(q, "commenter:target") {
			return fakeReply{Status: http.StatusOK, Body: graphDiscussions(t, 3,
				graphDiscussion("acme-corp/platform", 31, "a-friend", false),
				graphDiscussion("acme-corp/unreleased-product", 2, "a-friend", true),
			)}
		}
		return fakeReply{Status: http.StatusOK, Body: graphDiscussions(t, 1, graphDiscussion("target/app", 5, "target", false))}
	})

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Discussions{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	got := discussionsByThread(report)
	if len(got) != 2 || got["target/app#5"].Role != "opened" || got["acme-corp/platform#31"].Role != "commented" {
		t.Fatalf("discussions = %v", got)
	}
	if got["acme-corp/platform#31"].Author != "a-friend" {
		t.Errorf("the discussion it commented in is recorded as opened by %q", got["acme-corp/platform#31"].Author)
	}
	all := strings.Join(queries, "\n")
	for _, want := range []string{"author:target is:public", "commenter:target is:public -author:target"} {
		if !strings.Contains(all, want) {
			t.Errorf("no search carried %q", want)
		}
	}
	// A private one the token could see stays out, of the list and of the count.
	if strings.Contains(reportText(t, report), "unreleased-product") {
		t.Error("the name of a private repository reached the report")
	}
	if !hasWithheld(report, "discussions", "private repositories and were left out") {
		t.Errorf("the private discussion was dropped without a word: %v", report.Warnings)
	}
	if s, _ := statOf(report, "Discussions commented in"); s.Value != 2 {
		t.Errorf("commented total = %d, want 2: the private one is not part of a public count", s.Value)
	}
	// One of the two it could list is missing from the first page: said.
	if !hasGap(report, "discussions", "read 1 of 2 discussions this account commented in") {
		t.Errorf("the unread discussion is not recorded: %v", gapsOf(report, "discussions"))
	}
	if len(gh.requestsTo(mentionPagePath)) != 0 {
		t.Error("the search page was read although the API answered")
	}
}

// TestDiscussionsWithoutATokenReadsThePage: ten to a page, as many pages as
// the plan allows, and the total against what was read says what is missing.
func TestDiscussionsWithoutATokenReadsThePage(t *testing.T) {
	gh := newFakeGitHub(t)
	// One route for both searches. The second query also contains the text
	// of the first, as an exclusion, so they are told apart by how they start.
	gh.web(mentionPagePath).replyFunc(func(r fakeRequest) fakeReply {
		if strings.HasPrefix(r.param("q"), "commenter:target") {
			return fakeReply{Status: http.StatusOK, Body: strings.Replace(
				mentionPage(t, 37, pageResult{"acme-corp/platform", 31, "a-friend", ""}),
				`"result_count":37`, `"result_count":37,"page_count":4`, 1)}
		}
		return fakeReply{Status: http.StatusOK, Body: mentionPage(t, 1, pageResult{"target/app", 5, "target", ""})}
	})

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Discussions{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if got := discussionsByThread(report); len(got) != 2 {
		t.Fatalf("discussions = %v", got)
	}
	// The plan with no token is one page for each role.
	if n := len(gh.requestsTo(mentionPagePath)); n != 2 {
		t.Errorf("%d pages were read, want one for each of the two roles", n)
	}
	if !hasGap(report, "discussions", "read 1 of 37 discussions this account commented in") {
		t.Errorf("the rest is not recorded as unread: %v", gapsOf(report, "discussions"))
	}
	if s, _ := statOf(report, "Discussions opened"); s.Value != 1 {
		t.Errorf("opened total = %d", s.Value)
	}
	for _, r := range gh.requests() {
		if r.URL.Path == "/graphql" || r.Header.Get("Authorization") != "" {
			t.Errorf("a scan with no token made a request it cannot make: %s", r.URL)
		}
	}
}

// TestDiscussionsFallBackToThePage: with a token and an API that fails, the
// page still answers.
func TestDiscussionsFallBackToThePage(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql("type:DISCUSSION").reply(http.StatusOK, `{"data":null,"errors":[{"message":"Something went wrong"}]}`)
	gh.web(mentionPagePath).reply(http.StatusOK, mentionPage(t, 1, pageResult{"target/app", 5, "target", ""}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Discussions{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if n := len(task.Report().Discussions); n != 2 {
		t.Errorf("%d discussions, want the page's answer for each role", n)
	}
	for _, r := range gh.requestsTo(mentionPagePath) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the token was sent to the search page")
		}
	}
}

// TestDiscussionsUnreadableIsNeverNone: when neither source answers, the
// report says they could not be searched and publishes no count.
func TestDiscussionsUnreadableIsNeverNone(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.web(mentionPagePath).reply(http.StatusOK, `<html><body>redesigned</body></html>`)

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Discussions{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(gapsOf(report, "discussions")); n != 2 {
		t.Errorf("%d gaps, want one for each role that could not be searched: %v", n, report.Warnings)
	}
	for _, label := range []string{"Discussions opened", "Discussions commented in"} {
		if _, ok := statOf(report, label); ok {
			t.Errorf("%q was published from a search that never answered", label)
		}
	}
}

func TestDiscussionsTurnedOffSaysSo(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.DiscussionPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Discussions{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !hasGap(task.Report(), "discussions", "were not read in this scan") || len(gh.requests()) != 0 {
		t.Errorf("warnings = %v, requests = %d", task.Report().Warnings, len(gh.requests()))
	}
}

// TestThreadsFeedTheRanking: what the mentions and discussions collectors
// found becomes two relationship signals, without a request.
func TestThreadsFeedTheRanking(t *testing.T) {
	gh := newFakeGitHub(t)
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetDiscussions([]model.Discussion{
		{Role: "commented", Repo: "acme-corp/platform", Number: 1, Author: "a-friend"},
		{Role: "commented", Repo: "acme-corp/platform", Number: 2, Author: "a-friend"},
		{Role: "opened", Repo: "target/app", Number: 3, Author: "target"}, // its own: no one to credit
		{Role: "commented", Repo: "acme-corp/platform", Number: 4, Author: "release-bot[bot]"},
	})
	mentions := []model.Mention{{Kind: "issue", Repo: "octo-labs/engine", Number: 9, Author: "target"}} // named in its own thread
	for i := 0; i < 8; i++ {
		mentions = append(mentions, model.Mention{Kind: "discussion", Repo: "octo-labs/engine", Number: 10 + i, Author: "octocat"})
	}
	mentions = append(mentions, model.Mention{Kind: "issue", Repo: "octo-labs/engine", Number: 30, Author: ""})
	task.SetMentions(mentions)

	b := newRelBuilder("target")
	relThreads(task, b)
	ranked := b.rank(10)
	by := make(map[string]model.Relation, len(ranked))
	for _, r := range ranked {
		by[r.Login] = r
	}
	if len(by) != 2 {
		t.Fatalf("ranked %v, want a-friend and octocat only: not the target, not a bot, not nobody", by)
	}
	signal := func(login, kind string) model.RelationSignal {
		for _, s := range by[login].Signals {
			if s.Kind == kind {
				return s
			}
		}
		return model.RelationSignal{}
	}
	if s := signal("a-friend", "commented_on_their_thread"); s.Count != 2 {
		t.Errorf("a-friend's threads commented in = %d, want 2", s.Count)
	}
	// Eight threads by one person, capped: someone whose weekly notes thank
	// the same people must not outrank someone the target writes code with.
	if s := signal("octocat", "named_target_in_their_thread"); s.Count != relNamedCap || s.Score != float64(relNamedCap)*wNamed {
		t.Errorf("octocat's naming signal = %+v, want it capped at %d", s, relNamedCap)
	}
	// Being named by someone is a lead, not an observed collaboration.
	if by["octocat"].Prov.Confidence != model.Inferred {
		t.Errorf("a relationship built only on being named is recorded as %q", by["octocat"].Prov.Confidence)
	}
	if len(gh.requests()) != 0 {
		t.Errorf("%d request(s) were made to read what the report already held", len(gh.requests()))
	}
}
