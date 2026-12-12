package collect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// accessCommentsField is a field only the comments query asks for, which is
// how a route tells that query from any other.
const accessCommentsField = "issueComments"

// ownComment is one of the account's own comments, as GraphQL returns it.
type ownComment struct {
	Repo string
	Word string
	// At is when it was written. Empty means 1 November 2026.
	At      string
	Private bool
	// Person marks a repository that belongs to a personal account. Without
	// it the owner is an organization.
	Person bool
}

// commentsBody renders one page of comments the way GraphQL would for the
// query that was sent: a field comes back only when the query selects it. A
// fake that handed back isPrivate unasked would let a collector that forgot
// to ask pass its tests and publish private repositories against the real
// API.
func commentsBody(t testing.TB, query string, older bool, cursor string, comments ...ownComment) string {
	t.Helper()
	inNode, inRepo, inOwner := selectionOf(query, "nodes"), selectionOf(query, "repository"), selectionOf(query, "owner{")
	nodes := make([]any, 0, len(comments))
	for _, c := range comments {
		owner, _, _ := strings.Cut(c.Repo, "/")
		kind, at := "Organization", c.At
		if c.Person {
			kind = "User"
		}
		if at == "" {
			at = "2026-11-01T10:00:00Z"
		}
		repo := map[string]any{}
		if strings.Contains(inRepo, "nameWithOwner") {
			repo["nameWithOwner"] = c.Repo
		}
		if strings.Contains(inRepo, "isPrivate") {
			repo["isPrivate"] = c.Private
		}
		if inOwner != "" {
			who := map[string]any{}
			if strings.Contains(inOwner, "__typename") {
				who["__typename"] = kind
			}
			if strings.Contains(inOwner, "login") {
				who["login"] = owner
			}
			repo["owner"] = who
		}
		node := map[string]any{"repository": repo}
		if strings.Contains(inNode, "createdAt") {
			node["createdAt"] = at
		}
		if strings.Contains(inNode, "authorAssociation") {
			node["authorAssociation"] = c.Word
		}
		nodes = append(nodes, node)
	}
	info := map[string]any{"hasPreviousPage": older, "startCursor": nil}
	if cursor != "" {
		info["startCursor"] = cursor
	}
	return toJSON(t, map[string]any{"data": map[string]any{"user": map[string]any{
		"issueComments": map[string]any{"pageInfo": info, "nodes": nodes},
	}}})
}

// commentPages serves the account's comments as GitHub does: the newest page
// to a request with no cursor, and each older page to the cursor the page
// before it gave.
func commentPages(t testing.TB, pages ...[]ownComment) func(fakeRequest) fakeReply {
	return func(r fakeRequest) fakeReply {
		at := 0
		if cursor, _ := r.Variables["cursor"].(string); cursor != "" {
			n, err := strconv.Atoi(strings.TrimPrefix(cursor, "before-page-"))
			if err != nil || n < 1 || n >= len(pages) {
				t.Errorf("the comments were asked for with a cursor GitHub never gave: %q", cursor)
				return fakeReply{Status: http.StatusOK, Body: `{"data":{"user":null}}`}
			}
			at = n
		}
		return fakeReply{Status: http.StatusOK,
			Body: commentsBody(t, r.GraphQL, at < len(pages)-1, fmt.Sprintf("before-page-%d", at+1), pages[at]...)}
	}
}

// fullCommentPage is 100 comments in one repository, an hour apart.
func fullCommentPage(repo, word string, day int) []ownComment {
	page := make([]ownComment, 0, 100)
	for i := 0; i < 100; i++ {
		page = append(page, ownComment{Repo: repo, Word: word, At: fmt.Sprintf("2026-10-%02dT%02d:%02d:00Z", day, i/60, i%60)})
	}
	return page
}

// orgsListed puts the report in the state the orgs collector leaves behind:
// it ran, and these are the organizations the account lists publicly.
func orgsListed(task *Task, public ...string) {
	task.Ran(Orgs{}.Name())
	for _, login := range public {
		task.AddOrgs(model.Org{Login: login, Membership: "public"})
	}
}

// ownerKnown records what kind of account owns a repository the way the
// contributions collector does, so no lookup is needed to tell.
func ownerKnown(task *Task, repo, kind string) {
	task.AddRepoContribs(model.RepoContribution{Repo: repo, Year: 2026, Commits: 1, OwnerType: kind})
}

func threadDay(day string) time.Time {
	if day == "" {
		day = "2026-11-01"
	}
	at, err := time.Parse("2006-01-02", day)
	if err != nil {
		panic(err)
	}
	return at
}

// openedPR is a pull request as the pull request collector leaves it.
func openedPR(repo string, number int, word, day string) model.PullRequest {
	return model.PullRequest{Repo: repo, Number: number, Association: word, CreatedAt: threadDay(day)}
}

// openedIssue is an issue the account opened, as the issues collector
// leaves it.
func openedIssue(repo string, number int, word, day string) model.Issue {
	return model.Issue{Repo: repo, Number: number, Role: issueRoleOpened, Author: "target", Association: word, CreatedAt: threadDay(day)}
}

func runAccess(t *testing.T, task *Task) model.Report {
	t.Helper()
	if err := runCollector(task, Access{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return task.Report()
}

func accessByRepo(report model.Report) map[string]model.Access {
	out := make(map[string]model.Access, len(report.Access))
	for _, row := range report.Access {
		out[row.Repo] = row
	}
	return out
}

func accessOrder(report model.Report) []string {
	out := make([]string, 0, len(report.Access))
	for _, row := range report.Access {
		out = append(out, row.Repo)
	}
	return out
}

// orgPublicIs reads the three states of OrgPublic as a word.
func orgPublicIs(row model.Access) string {
	switch {
	case row.OrgPublic == nil:
		return "unknown"
	case *row.OrgPublic:
		return "public"
	}
	return "not public"
}

// withoutClock drops the one field of a row that differs between two scans
// of the same thing.
func withoutClock(rows []model.Access) []model.Access {
	out := append([]model.Access(nil), rows...)
	for i := range out {
		out[i].Prov.FetchedAt = time.Time{}
	}
	return out
}

// TestAccessReadsWhereTheAccountStands is the whole picture with a token:
// threads the report already holds, one page of the account's comments, and
// nothing else asked of GitHub.
func TestAccessReadsWhereTheAccountStands(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(accessCommentsField).replyFunc(commentPages(t, []ownComment{
		{Repo: "acme-corp/tools", Word: "COLLABORATOR", At: "2026-10-02T08:00:00Z"},
		{Repo: "acme-corp/tools", Word: "COLLABORATOR", At: "2026-10-20T08:00:00Z"},
		{Repo: "open-org/site", Word: "MEMBER", At: "2026-09-01T08:00:00Z"},
		{Repo: "a-friend/side-project", Word: "COLLABORATOR", Person: true},
		{Repo: "target/app", Word: "OWNER", Person: true},
		{Repo: "octo-labs/engine", Word: "NONE"},
	}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	orgsListed(task, "open-org")
	task.AddPRs(
		openedPR("acme-corp/platform", 1, "COLLABORATOR", "2025-03-01"),
		openedPR("acme-corp/platform", 2, "COLLABORATOR", "2026-05-01"),
		openedPR("open-org/site", 3, "MEMBER", "2026-01-01"),
		openedPR("a-friend/side-project", 4, "COLLABORATOR", "2026-02-01"),
		openedPR("octo-labs/engine", 5, "CONTRIBUTOR", "2026-03-01"),
		openedPR("target/app", 6, "OWNER", "2026-04-01"),
	)
	task.SetIssues([]model.Issue{
		openedIssue("acme-corp/platform", 9, "COLLABORATOR", "2024-02-02"),
		openedIssue("octo-labs/engine", 10, "NONE", "2026-06-01"),
	})
	report := runAccess(t, task)

	// The finding first, then by threads, then by name.
	want := []string{"acme-corp/platform", "acme-corp/tools", "a-friend/side-project", "open-org/site"}
	if got := accessOrder(report); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
	rows := accessByRepo(report)

	platform := rows["acme-corp/platform"]
	if platform.Owner != "acme-corp" || platform.Standing != model.StandingCollaborator || platform.Threads != 3 ||
		!platform.FirstSeen.Equal(threadDay("2024-02-02")) || !platform.LastSeen.Equal(threadDay("2026-05-01")) ||
		orgPublicIs(platform) != "not public" {
		t.Errorf("acme-corp/platform is recorded as %+v (organization %s)", platform, orgPublicIs(platform))
	}
	if platform.Prov.Confidence != model.Verified || platform.Prov.Source != accessSearchSource {
		t.Errorf("acme-corp/platform provenance = %+v, want it stated by GitHub and read off the search", platform.Prov)
	}
	// What the finding does and does not mean has to be on the row itself.
	for _, part := range []string{
		"has been given access to this repository",
		"acme-corp is an organization, and the account is not in its public member list",
		"an outside collaborator",
		"a member who does not show the membership",
		"GitHub does not say which",
		"do not say when access was given",
	} {
		if !strings.Contains(platform.Prov.Note, part) {
			t.Errorf("the note on the finding does not say %q: %q", part, platform.Prov.Note)
		}
	}

	tools := rows["acme-corp/tools"]
	if tools.Threads != 2 || tools.Prov.Source != accessCommentSource || orgPublicIs(tools) != "not public" ||
		tools.FirstSeen.Format(time.RFC3339) != "2026-10-02T08:00:00Z" || tools.LastSeen.Format(time.RFC3339) != "2026-10-20T08:00:00Z" {
		t.Errorf("acme-corp/tools, known from comments alone, is recorded as %+v", tools)
	}
	site := rows["open-org/site"]
	if site.Standing != model.StandingMember || site.Threads != 2 || orgPublicIs(site) != "public" ||
		site.Prov.Source != accessSearchSource+" and "+accessCommentSource {
		t.Errorf("open-org/site, a membership the account shows, is recorded as %+v", site)
	}
	friend := rows["a-friend/side-project"]
	if friend.Standing != model.StandingCollaborator || friend.Threads != 2 || orgPublicIs(friend) != "unknown" ||
		!strings.Contains(friend.Prov.Note, "a-friend is a personal account") {
		t.Errorf("a-friend/side-project, one person's repository, is recorded as %+v", friend)
	}

	for label, want := range map[string]int{
		"Repositories with more than a contributor's standing":       5,
		"Organizations it has access to without a public membership": 1,
		"Threads read for standing":                                  14,
	} {
		if s, ok := statOf(report, label); !ok || s.Value != want || s.Collector != "access" {
			t.Errorf("%s = %+v (found %v), want %d", label, s, ok, want)
		}
	}
	if s, _ := statOf(report, "Repositories with more than a contributor's standing"); !strings.Contains(s.Note, "1 of them are the account's own, which are not listed") {
		t.Errorf("the count does not say it holds the account's own repository: %q", s.Note)
	}
	if s, _ := statOf(report, "Threads read for standing"); !strings.Contains(s.Note, "6 pull request(s), 2 issue(s) the account opened and 6 of its own comments") ||
		!strings.Contains(s.Note, "11 carried owner, member or collaborator, and 3 a contributor's standing or none") {
		t.Errorf("the threads are not accounted for: %q", s.Note)
	}

	if !hasNote(report, "access", "standing was read from the threads this scan holds") ||
		!hasNote(report, "access", "A repository where it wrote none of those cannot appear") {
		t.Errorf("the report does not say what the list was read from: %v", report.Warnings)
	}
	// Two notes: what the list was read from, and the rule every token
	// scan states whether or not it replaced anything.
	if got := warningsOf(report, "access"); len(got) != 1 {
		t.Errorf("everything was read and nothing was left out, but %d things were said: %v", len(got), got)
	}
	if !rowsStateThePublicViewRule(report) {
		t.Errorf("a row does not say how its standing is to be read: %+v", report.Access)
	}

	reqs := gh.requests()
	if len(reqs) != 1 || reqs[0].URL.Path != "/graphql" {
		t.Fatalf("%d request(s) were made, want the one page of comments", len(reqs))
	}
	if reqs[0].Variables["l"] != "target" || reqs[0].Variables["cursor"] != nil {
		t.Errorf("the newest comments were asked for as %v", reqs[0].Variables)
	}
	// totalCount counts what the caller can see, private repositories
	// included, so it is not asked for at all.
	if strings.Contains(reqs[0].GraphQL, "totalCount") {
		t.Error("the comments query asks for totalCount")
	}
}

// TestAccessMembershipTheAccountShowsStaysMember is the first direction of
// the privacy rule: where the account lists the organization publicly, MEMBER
// is what everybody is shown, and it is recorded.
func TestAccessMembershipTheAccountShowsStaysMember(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(accessCommentsField).replyFunc(commentPages(t, []ownComment{{Repo: "acme-corp/platform", Word: "MEMBER"}}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	// An organization is the same one in any case.
	orgsListed(task, "ACME-Corp")
	task.AddPRs(openedPR("acme-corp/platform", 1, "MEMBER", "2026-01-01"))
	task.SetIssues([]model.Issue{openedIssue("acme-corp/platform", 2, "MEMBER", "2026-02-01")})
	report := runAccess(t, task)

	row, ok := accessByRepo(report)["acme-corp/platform"]
	if !ok || len(report.Access) != 1 {
		t.Fatalf("rows = %+v, want the one repository", report.Access)
	}
	if row.Standing != model.StandingMember || row.Threads != 3 || orgPublicIs(row) != "public" || row.Prov.Confidence != model.Verified {
		t.Errorf("a membership the account shows is recorded as %+v", row)
	}
	if !strings.Contains(row.Prov.Note, "is in the account's public organization list") {
		t.Errorf("the note does not say why MEMBER was kept: %q", row.Prov.Note)
	}
	if s, _ := statOf(report, "Organizations it has access to without a public membership"); s.Value != 0 {
		t.Errorf("a public membership was counted as access without one: %+v", s)
	}
	for _, w := range report.Warnings {
		if w.Kind == model.KindWithheld {
			t.Errorf("nothing was left out, yet the report says: %q", w.Message)
		}
	}
}

// TestAccessMembershipOnlyTheTokenSeesIsRecordedAsThePublicSeesIt is the
// other direction, and the reason the collector needs care. GitHub shows
// MEMBER to a token inside the organization and COLLABORATOR to everybody
// else. A report is what the public can see, so the two scans below have to
// come out the same, row for row.
func TestAccessMembershipOnlyTheTokenSeesIsRecordedAsThePublicSeesIt(t *testing.T) {
	scan := func(word string) model.Report {
		gh := newFakeGitHub(t)
		gh.graphql(accessCommentsField).replyFunc(commentPages(t, []ownComment{
			{Repo: "acme-corp/platform", Word: word, At: "2026-10-02T08:00:00Z"},
			{Repo: "acme-corp/internal-tools", Word: word, At: "2026-10-03T08:00:00Z"},
		}))
		task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
		// The account shows one organization, and it is not this one.
		orgsListed(task, "open-org")
		task.AddPRs(openedPR("acme-corp/platform", 1, word, "2026-01-01"), openedPR("acme-corp/platform", 2, word, "2026-02-01"))
		task.SetIssues([]model.Issue{openedIssue("acme-corp/platform", 3, word, "2025-12-01")})
		return runAccess(t, task)
	}
	inside, outside := scan("MEMBER"), scan("COLLABORATOR")

	if len(inside.Access) != 2 {
		t.Fatalf("rows = %+v, want the two repositories", inside.Access)
	}
	for _, row := range inside.Access {
		if row.Standing != model.StandingCollaborator || orgPublicIs(row) != "not public" {
			t.Errorf("%s: a membership the account does not show is recorded as %q, organization %s",
				row.Repo, row.Standing, orgPublicIs(row))
		}
	}
	// Nothing in a row may tell a membership the token saw from the access
	// of an outside collaborator: not the standing, the note or the source.
	if !reflect.DeepEqual(withoutClock(inside.Access), withoutClock(outside.Access)) {
		t.Errorf("the rows differ with what the token was shown:\n inside the organization: %+v\noutside the organization: %+v",
			withoutClock(inside.Access), withoutClock(outside.Access))
	}
	for _, label := range []string{
		"Repositories with more than a contributor's standing",
		"Organizations it has access to without a public membership",
		"Threads read for standing",
	} {
		in, _ := statOf(inside, label)
		out, _ := statOf(outside, label)
		if in.Value != out.Value || in.Note != out.Note {
			t.Errorf("%s differs with what the token was shown: %+v against %+v", label, in, out)
		}
	}

	// The rule is on record, and it is worded so that its presence says
	// nothing: a notice that fired only when a concealed membership was
	// seen would announce one every time it appeared.
	if !rowsStateThePublicViewRule(inside) {
		t.Errorf("a row does not say how its standing is to be read: %+v", inside.Access)
	}
	for _, w := range inside.Warnings {
		for _, leak := range []string{"only to the token", "only this token", "visible only"} {
			if strings.Contains(w.Message, leak) {
				t.Errorf("a notice says the token saw a membership the public cannot: %q", w.Message)
			}
		}
	}
	for _, w := range inside.Warnings {
		if w.Kind == model.KindWithheld && (strings.Contains(w.Message, "acme-corp") || strings.Contains(w.Message, "platform")) {
			t.Errorf("the notice names what it is about: %q", w.Message)
		}
	}
	if len(gapsOf(inside, "access")) != 0 {
		t.Errorf("nothing is missing from the section, yet gaps were recorded: %v", gapsOf(inside, "access"))
	}
	for _, w := range outside.Warnings {
		if w.Kind == model.KindWithheld {
			t.Errorf("a scan from outside the organization left nothing out, yet says: %q", w.Message)
		}
	}
}

// TestAccessNothingInTheReportTellsWhatOnlyTheTokenSaw runs every collector
// that keeps a standing, one after the other as a scan does, twice: once
// answered the way GitHub answers a token inside the organization, and once
// the way it answers everybody else. The two reports have to hold the same
// records. Only the notices of what was left out may differ, and they name
// nothing.
func TestAccessNothingInTheReportTellsWhatOnlyTheTokenSaw(t *testing.T) {
	scan := func(word string) model.Report {
		gh := newFakeGitHub(t)
		gh.rest(orgsPath).reply(http.StatusOK, `[{"login":"open-org"}]`)
		gh.rest("/orgs/open-org").reply(http.StatusOK, `{"login":"open-org","name":"Open Org","public_repos":1}`)
		gh.rest(prSearchPath).whereContains("q", "type:pr").whereContains("q", "is:merged").reply(http.StatusOK, prSearchBody(t, 0))
		gh.rest(prSearchPath).whereContains("q", "type:pr").reply(http.StatusOK, prSearchBody(t, 2,
			prHit{Repo: "acme-corp/platform", Number: 1, Association: word, Author: "target"},
			prHit{Repo: "open-org/site", Number: 2, Association: "MEMBER", Author: "target"},
		))
		opened, commented := issueRoutes(gh)
		opened.reply(http.StatusOK, issueSearchBody(t, 1, issueHitAs("acme-corp/platform", 3, "target", word)))
		commented.reply(http.StatusOK, issueSearchBody(t, 1, issueHitAs("acme-corp/platform", 4, "a-friend", word)))
		gh.graphql(accessCommentsField).replyFunc(commentPages(t, []ownComment{
			{Repo: "acme-corp/platform", Word: word},
			{Repo: "acme-corp/internal-tools", Word: word},
		}))

		opts := sampleOptions()
		opts.OrgRepos = false
		task := NewTask(tokenClient(t, gh), "target", opts)
		for _, c := range []Collector{Orgs{}, PullRequests{}, Issues{}, Access{}} {
			if err := runCollector(task, c); err != nil {
				t.Fatalf("%s: %v", c.Name(), err)
			}
		}
		return task.Report()
	}
	inside, outside := scan("MEMBER"), scan("COLLABORATOR")

	// The records of a report, with the one field that differs between any
	// two scans taken out, and the notices set aside.
	records := func(r model.Report) string {
		for i := range r.Orgs {
			r.Orgs[i].Prov.FetchedAt = time.Time{}
		}
		prs := append([]model.PullRequest(nil), r.PRs...)
		for i := range prs {
			prs[i].Prov.FetchedAt = time.Time{}
		}
		issues := append([]model.Issue(nil), r.Issues...)
		for i := range issues {
			issues[i].Prov.FetchedAt = time.Time{}
		}
		return toJSON(t, model.Report{Orgs: r.Orgs, PRs: prs, Issues: issues, Access: withoutClock(r.Access), Stats: r.Stats})
	}
	if in, out := records(inside), records(outside); in != out {
		t.Errorf("the reports differ with what the token was shown:\n inside the organization: %s\noutside the organization: %s", in, out)
	}
	if len(inside.Access) != 3 || len(inside.PRs) != 2 || len(inside.Issues) != 2 {
		t.Fatalf("the scan did not read what it was meant to: %d rows, %d pull requests, %d issues", len(inside.Access), len(inside.PRs), len(inside.Issues))
	}
	// The membership the account does show is still there, in both.
	if site := accessByRepo(inside)["open-org/site"]; site.Standing != model.StandingMember {
		t.Errorf("open-org/site = %+v, want the public membership kept", site)
	}

	// Each collector that replaced a standing says so, as something left out
	// on purpose. Nothing else separates the two reports.
	var extra []string
	for _, w := range inside.Warnings {
		if w.Kind != model.KindWithheld {
			continue
		}
		extra = append(extra, w.Collector)
		for _, name := range []string{"acme-corp", "platform", "internal-tools", "a-friend"} {
			if strings.Contains(w.Message, name) {
				t.Errorf("a notice names %q: %q", name, w.Message)
			}
		}
	}
	// Nothing is withheld, because a notice that fired only when a
	// concealed membership was seen would announce one by appearing.
	if len(extra) != 0 {
		t.Errorf("a notice fired only because a membership was replaced: %v", extra)
	}
	rest := func(r model.Report) []string {
		var out []string
		for _, w := range r.Warnings {
			if w.Kind != model.KindWithheld {
				out = append(out, w.Collector+": "+w.Message)
			}
		}
		return out
	}
	if in, out := rest(inside), rest(outside); !reflect.DeepEqual(in, out) {
		t.Errorf("the gaps and notes differ with what the token was shown:\n inside: %v\noutside: %v", in, out)
	}
	for _, w := range outside.Warnings {
		if w.Kind == model.KindWithheld {
			t.Errorf("a scan from outside the organization left nothing out, yet says: %q", w.Message)
		}
	}
}

// TestAccessOrgListThatWasNotReadIsNotAFinding: "not in the public list" says
// something only when the list was read. When it was not, every public
// membership would otherwise come out as access with no public membership,
// under a notice claiming a token saw what the public cannot.
func TestAccessOrgListThatWasNotReadIsNotAFinding(t *testing.T) {
	cases := map[string]func(t *testing.T, gh *fakeGitHub, task *Task){
		"the orgs collector never ran": func(*testing.T, *fakeGitHub, *Task) {},
		"it was left out by request": func(_ *testing.T, _ *fakeGitHub, task *Task) {
			task.Warn("orgs", "not run in this scan, by request, so whatever it would have found is absent")
		},
		"it failed": func(_ *testing.T, gh *fakeGitHub, task *Task) {
			gh.rest(orgsPath).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
			_ = runCollector(task, Orgs{})
		},
		"the allowance was spent": func(_ *testing.T, gh *fakeGitHub, task *Task) {
			gh.rest(orgsPath).replyWith(http.StatusForbidden, spentAllowance(), `{"message":"API rate limit exceeded"}`)
			_ = runCollector(task, Orgs{})
		},
	}
	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			opts := DefaultOptions()
			opts.AccessCommentPages = 0
			task := NewTask(tokenClient(t, gh), "target", opts)
			prepare(t, gh, task)
			before := len(gh.requests())

			task.AddPRs(
				openedPR("acme-corp/platform", 1, "MEMBER", "2026-01-01"),
				openedPR("octo-labs/engine", 2, "COLLABORATOR", "2026-02-01"),
				openedPR("unknown-owner/thing", 3, "COLLABORATOR", "2026-03-01"),
			)
			ownerKnown(task, "octo-labs/engine", "Organization")
			report := runAccess(t, task)

			rows := accessByRepo(report)
			if len(rows) != 3 {
				t.Fatalf("rows = %+v, want all three repositories", report.Access)
			}
			for repo, row := range rows {
				// MEMBER cannot be shown to be public, so it is not recorded.
				// And no row may say "not public" off a list nobody read.
				if row.Standing != model.StandingCollaborator || orgPublicIs(row) != "unknown" {
					t.Errorf("%s is recorded as %q, organization %s, off a list that was not read", repo, row.Standing, orgPublicIs(row))
				}
			}
			if !strings.Contains(rows["octo-labs/engine"].Prov.Note, "public organization list was not read in this scan") {
				t.Errorf("the row does not say why it has no verdict: %q", rows["octo-labs/engine"].Prov.Note)
			}
			if !hasGap(report, "access", "was not read in this scan, or not to its end, so the 3 row(s) recorded as collaborator do not say whether a membership is public") ||
				!hasGap(report, "access", "1 of those repositories carried a standing held through the organization that owns them") {
				t.Errorf("the unread list is not recorded as a gap: %v", report.Warnings)
			}
			if hasWarning(report, "access", "visible only to the token") {
				t.Errorf("a token is blamed for a membership nobody checked: %v", warningsOf(report, "access"))
			}
			s, _ := statOf(report, "Organizations it has access to without a public membership")
			if s.Value != 0 || !strings.Contains(s.Note, "A floor") {
				t.Errorf("organizations without a public membership = %+v, want 0 given as a floor", s)
			}
			// An owner's kind is worth a request only when it can be held
			// against the list.
			if n := len(gh.requests()) - before; n != 0 {
				t.Errorf("%d request(s) were made, want none: nothing could be checked", n)
			}
		})
	}
}

// TestAccessOrgListCutShortIsNotTrusted runs the orgs collector into a list
// that broke off after its first page. An organization on the part that was
// read is public. One that is not there may be on the part that was not.
//
// It also pins the words access.go looks for in that collector's gap: a
// change of wording in orgs.go fails here, not in a report.
func TestAccessOrgListCutShortIsNotTrusted(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(orgsPath).where("page", "2").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest(orgsPath).replyWith(http.StatusOK, linkNext("https://api.github.com/users/target/orgs?per_page=100&page=2"), `[{"login":"open-org"}]`)
	gh.rest("/orgs/open-org").reply(http.StatusOK, `{"login":"open-org","name":"Open Org","public_repos":1}`)

	opts := DefaultOptions()
	opts.OrgRepos = false
	opts.AccessCommentPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Orgs{}); err != nil {
		t.Fatalf("Orgs: %v", err)
	}
	if !hasGap(task.Report(), "orgs", orgListWhat) {
		t.Fatalf("the orgs collector no longer names its list as %q when the read falls short, which is what access.go looks for: %v",
			orgListWhat, warningsOf(task.Report(), "orgs"))
	}

	task.AddPRs(openedPR("open-org/site", 1, "MEMBER", "2026-01-01"), openedPR("acme-corp/platform", 2, "MEMBER", "2026-02-01"))
	report := runAccess(t, task)
	rows := accessByRepo(report)
	if site := rows["open-org/site"]; site.Standing != model.StandingMember || orgPublicIs(site) != "public" {
		t.Errorf("an organization on the part of the list that was read is recorded as %+v", site)
	}
	if platform := rows["acme-corp/platform"]; platform.Standing != model.StandingCollaborator || orgPublicIs(platform) != "unknown" {
		t.Errorf("an organization that may be on the unread part is recorded as %q, organization %s", platform.Standing, orgPublicIs(platform))
	}
	if !hasGap(report, "access", "or not to its end") || hasWarning(report, "access", "visible only to the token") {
		t.Errorf("warnings = %v, want the short list as a gap and no token blamed", warningsOf(report, "access"))
	}
}

// TestAccessOtherOrgGapsLeaveTheListWhole is the other side of the same
// check. The orgs collector records gaps about an organization's details and
// repositories, and none of those says the list is short.
func TestAccessOtherOrgGapsLeaveTheListWhole(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(orgsPath).reply(http.StatusOK, `[{"login":"open-org"}]`)
	gh.rest("/orgs/open-org").reply(http.StatusForbidden, `{"message":"Resource protected by organization SAML enforcement."}`)
	gh.rest("/users/acme-corp").reply(http.StatusOK, `{"login":"acme-corp","type":"Organization"}`)

	opts := DefaultOptions()
	opts.OrgRepos = false
	opts.AccessCommentPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Orgs{}); err != nil {
		t.Fatalf("Orgs: %v", err)
	}
	if len(gapsOf(task.Report(), "orgs")) < 2 {
		t.Fatalf("the orgs collector was meant to leave gaps of its own here: %v", warningsOf(task.Report(), "orgs"))
	}

	task.AddPRs(openedPR("acme-corp/platform", 1, "MEMBER", "2026-01-01"))
	report := runAccess(t, task)
	row := accessByRepo(report)["acme-corp/platform"]
	if row.Standing != model.StandingCollaborator || orgPublicIs(row) != "not public" {
		t.Errorf("the list was read whole, yet the row is %q, organization %s", row.Standing, orgPublicIs(row))
	}
	// The rule is stated, and nothing says a membership was actually seen.
	if !rowsStateThePublicViewRule(report) {
		t.Errorf("a row does not say how its standing is to be read: %+v", report.Access)
	}
	for _, w := range warningsOf(report, "access") {
		if strings.Contains(w, "only to the token") || strings.Contains(w, "visible only") {
			t.Errorf("a notice announces the concealed membership: %q", w)
		}
	}
}

// TestAccessNoPublicOrganizationIsAListThatWasRead: an account that shows no
// organization at all has a list that was read and is empty. Its hidden
// membership is the case the collector exists for.
func TestAccessNoPublicOrganizationIsAListThatWasRead(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(orgsPath).reply(http.StatusOK, `[]`)
	gh.graphql(accessCommentsField).replyFunc(commentPages(t, []ownComment{{Repo: "acme-corp/platform", Word: "MEMBER"}}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Orgs{}); err != nil {
		t.Fatalf("Orgs: %v", err)
	}
	report := runAccess(t, task)
	row := accessByRepo(report)["acme-corp/platform"]
	if row.Standing != model.StandingCollaborator || orgPublicIs(row) != "not public" {
		t.Errorf("row = %q, organization %s, want collaborator on an organization with no public membership", row.Standing, orgPublicIs(row))
	}
	if !rowsStateThePublicViewRule(report) {
		t.Errorf("a row does not say how its standing is to be read: %+v", report.Access)
	}
}

// TestAccessWithNoTokenAMismatchIsNotBlamedOnAToken: a scan with no token is
// an outside observer, so nothing it reads was shown to it alone. MEMBER on
// an organization missing from the list it read means the two were read at
// different moments. The weaker word is still the one recorded.
func TestAccessWithNoTokenAMismatchIsNotBlamedOnAToken(t *testing.T) {
	gh := newFakeGitHub(t)
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	orgsListed(task, "open-org")
	task.AddPRs(openedPR("acme-corp/platform", 1, "MEMBER", "2026-01-01"))
	ownerKnown(task, "acme-corp/platform", "Organization")
	report := runAccess(t, task)

	row := accessByRepo(report)["acme-corp/platform"]
	if row.Standing != model.StandingCollaborator || orgPublicIs(row) != "not public" {
		t.Errorf("row = %q, organization %s", row.Standing, orgPublicIs(row))
	}
	if !hasGap(report, "access", "The two readings disagree, so the weaker one was recorded: collaborator") {
		t.Errorf("the disagreement is not recorded as a gap: %v", report.Warnings)
	}
	if hasWarning(report, "access", "token running this scan") {
		t.Errorf("a scan with no token blames one: %v", warningsOf(report, "access"))
	}
	if len(gh.requests()) != 0 {
		t.Errorf("%d request(s) were made by a scan with no token", len(gh.requests()))
	}
}

// TestAccessPrivateCommentsAreDroppedAndCounted: the comments answer holds
// rows from private repositories when the token can see them. Nothing of
// such a row may reach the report: not its name, not its owner, not its
// standing.
func TestAccessPrivateCommentsAreDroppedAndCounted(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(accessCommentsField).replyFunc(commentPages(t, []ownComment{
		{Repo: "acme-corp/unreleased-product", Word: "COLLABORATOR", Private: true},
		{Repo: "hidden-org/classified", Word: "MEMBER", Private: true},
		{Repo: "acme-corp/platform", Word: "COLLABORATOR"},
	}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	orgsListed(task)
	report := runAccess(t, task)

	if got := accessOrder(report); !reflect.DeepEqual(got, []string{"acme-corp/platform"}) {
		t.Fatalf("rows = %v, want the one public repository", got)
	}
	text := reportText(t, report)
	for _, leak := range []string{"unreleased-product", "hidden-org", "classified"} {
		if strings.Contains(text, leak) {
			t.Errorf("%q, from a private repository, reached the report", leak)
		}
	}
	if !hasWithheld(report, "access", "2 of this account's comments sit in private repositories and were left out") {
		t.Errorf("the private comments were dropped without a word: %v", report.Warnings)
	}
	// The private MEMBER row is not a membership recorded as collaborator:
	// it is not recorded at all, and must not be counted as one.
	if hasWarning(report, "access", "standing held through the organization") {
		t.Errorf("a private row was counted among the standings replaced: %v", warningsOf(report, "access"))
	}
	if s, _ := statOf(report, "Threads read for standing"); s.Value != 1 || !strings.Contains(s.Note, "1 of its own comments") {
		t.Errorf("threads read = %+v, want the 1 public comment", s)
	}
	// The flag has to be asked for, or GraphQL does not send it.
	query := gh.requestsTo("/graphql")[0].GraphQL
	if !strings.Contains(selectionOf(query, "repository"), "isPrivate") {
		t.Errorf("the comments query does not ask whether a repository is private: %s", query)
	}
	if n := len(gh.requests()); n != 1 {
		t.Errorf("%d requests were made, want 1: no owner of a private repository is asked about", n)
	}
}

// TestAccessCommentedIssueIsSomebodyElsesStanding: on an issue the standing
// is that of whoever opened it. Read off an issue the account only commented
// in, it would be a maintainer's standing credited to the account.
func TestAccessCommentedIssueIsSomebodyElsesStanding(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.AccessCommentPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	orgsListed(task, "acme-corp")
	ownerKnown(task, "a-friend/side-project", "User")

	theirs := func(repo string, number int, role, author, word string) model.Issue {
		return model.Issue{Repo: repo, Number: number, Role: role, Author: author, Association: word, CreatedAt: threadDay("")}
	}
	task.SetIssues([]model.Issue{
		theirs("acme-corp/platform", 5, issueRoleCommented, "a-friend", "MEMBER"),
		theirs("octo-labs/engine", 6, issueRoleCommented, "a-friend", "COLLABORATOR"),
		theirs("octo-labs/engine", 7, issueRoleCommented, "octocat", "OWNER"),
		// Filed as opened, by somebody whose login only looks like the
		// account's. Not its standing either.
		theirs("octo-labs/engine", 8, issueRoleOpened, "target-bot", "COLLABORATOR"),
		theirs("octo-labs/engine", 9, issueRoleOpened, "my-target", "MEMBER"),
		// The account's own, spelled in another case.
		theirs("a-friend/side-project", 10, issueRoleOpened, "TARGET", "COLLABORATOR"),
	})
	report := runAccess(t, task)

	if got := accessOrder(report); !reflect.DeepEqual(got, []string{"a-friend/side-project"}) {
		t.Errorf("rows = %v, want only the repository of the issue the account opened", got)
	}
	if s, _ := statOf(report, "Threads read for standing"); s.Value != 1 {
		t.Errorf("threads read = %d, want 1: an issue somebody else opened says nothing about the account", s.Value)
	}
	if strings.Contains(reportText(t, model.Report{Access: report.Access}), "acme-corp") {
		t.Error("a repository the account only commented in was listed as one it has access to")
	}
}

// TestAccessLookAlikeNames: a name that only resembles the account's is
// somebody else's repository, and one that only resembles a listed
// organization is another organization.
func TestAccessLookAlikeNames(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.AccessCommentPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	orgsListed(task, "acme-corp")

	var prs []model.PullRequest
	number := 0
	add := func(word string, repos ...string) {
		for _, repo := range repos {
			number++
			prs = append(prs, openedPR(repo, number, word, "2026-01-01"))
		}
	}
	add("OWNER", "target/app", "Target/Site", "target-bot/app", "my-target/app", "targett/app", "targe/app")
	add("MEMBER", "acme-corp/platform", "ACME-Corp/Docs", "acme-corp-labs/x", "acme/x", "my-acme-corp/x")
	task.AddPRs(prs...)
	for _, repo := range []string{"target-bot/app", "my-target/app", "targett/app", "targe/app"} {
		ownerKnown(task, repo, "User")
	}
	for _, repo := range []string{"acme-corp-labs/x", "acme/x", "my-acme-corp/x"} {
		ownerKnown(task, repo, "Organization")
	}
	report := runAccess(t, task)
	rows := accessByRepo(report)

	// The account's own repositories, in any case, are counted and not
	// listed.
	for _, own := range []string{"target/app", "Target/Site"} {
		if _, listed := rows[own]; listed {
			t.Errorf("%s is the account's own repository and was listed", own)
		}
	}
	if s, _ := statOf(report, "Repositories with more than a contributor's standing"); s.Value != 11 || !strings.Contains(s.Note, "2 of them are the account's own") {
		t.Errorf("repositories = %+v, want 9 listed and the account's own 2", s)
	}
	for _, repo := range []string{"acme-corp/platform", "ACME-Corp/Docs"} {
		if row := rows[repo]; row.Standing != model.StandingMember || orgPublicIs(row) != "public" {
			t.Errorf("%s is in the listed organization and is recorded as %q, organization %s", repo, row.Standing, orgPublicIs(row))
		}
	}
	for _, repo := range []string{"acme-corp-labs/x", "acme/x", "my-acme-corp/x"} {
		if row := rows[repo]; row.Standing != model.StandingCollaborator || orgPublicIs(row) != "not public" {
			t.Errorf("%s only looks like the listed organization and is recorded as %q, organization %s", repo, row.Standing, orgPublicIs(row))
		}
	}
	// OWNER of a repository under somebody else's name is not kept as it
	// came: nothing shows the public is shown it.
	for _, repo := range []string{"target-bot/app", "my-target/app", "targett/app", "targe/app"} {
		if row := rows[repo]; row.Standing != model.StandingCollaborator || orgPublicIs(row) != "unknown" {
			t.Errorf("%s only looks like the account's and is recorded as %q, organization %s", repo, row.Standing, orgPublicIs(row))
		}
	}
	if !rowsStateThePublicViewRule(report) {
		t.Errorf("a row does not say how its standing is to be read: %+v", report.Access)
	}
	if s, _ := statOf(report, "Organizations it has access to without a public membership"); s.Value != 3 {
		t.Errorf("organizations without a public membership = %d, want the 3 that are organizations", s.Value)
	}
}

// TestAccessOwnerOfSomebodyElsesRepository: OWNER on a repository that does
// not stand under the account's own name is kept where the owner is an
// organization the account shows, and nowhere else.
func TestAccessOwnerOfSomebodyElsesRepository(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.AccessCommentPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	orgsListed(task, "open-org")
	ownerKnown(task, "acme-corp/platform", "Organization")
	task.AddPRs(openedPR("open-org/site", 1, "OWNER", "2026-01-01"), openedPR("acme-corp/platform", 2, "OWNER", "2026-02-01"))
	report := runAccess(t, task)
	rows := accessByRepo(report)

	site := rows["open-org/site"]
	if site.Standing != model.StandingOwner || orgPublicIs(site) != "public" ||
		!strings.Contains(site.Prov.Note, "stands under open-org and not under the account's own name") {
		t.Errorf("OWNER in an organization the account shows is recorded as %+v", site)
	}
	if platform := rows["acme-corp/platform"]; platform.Standing != model.StandingCollaborator || orgPublicIs(platform) != "not public" {
		t.Errorf("OWNER in an organization the account does not show is recorded as %q, organization %s", platform.Standing, orgPublicIs(platform))
	}
	if !rowsStateThePublicViewRule(report) {
		t.Errorf("a row does not say how its standing is to be read: %+v", report.Access)
	}
}

// TestAccessWithNoTokenAsksNothing: the anonymous allowance is sixty core
// requests an hour, shared by every visitor of a deployment. This collector
// takes none of them.
func TestAccessWithNoTokenAsksNothing(t *testing.T) {
	for name, opts := range map[string]Options{
		"on the anonymous plan": DefaultOptions().Anonymous(),
		// The options alone must not be what keeps it quiet.
		"with the options of a scan that has a token": DefaultOptions(),
	} {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			task := NewTask(anonymousClient(t, gh), "target", opts)
			orgsListed(task, "open-org")
			task.AddPRs(
				openedPR("acme-corp/platform", 1, "COLLABORATOR", "2026-01-01"),
				openedPR("octo-labs/engine", 2, "COLLABORATOR", "2026-02-01"),
				openedPR("octo-labs/engine", 3, "COLLABORATOR", "2026-03-01"),
				openedPR("open-org/site", 4, "MEMBER", "2026-04-01"),
				openedPR("a-friend/side-project", 5, "COLLABORATOR", "2026-05-01"),
			)
			// What the commit sample said about two of the owners.
			ownerKnown(task, "acme-corp/platform", "Organization")
			ownerKnown(task, "a-friend/side-project", "User")
			report := runAccess(t, task)

			if n := len(gh.requests()); n != 0 {
				t.Fatalf("%d request(s) were made with no token, want none", n)
			}
			rows := accessByRepo(report)
			for repo, want := range map[string]string{
				"acme-corp/platform":    "not public",
				"octo-labs/engine":      "unknown",
				"open-org/site":         "public",
				"a-friend/side-project": "unknown",
			} {
				if got := orgPublicIs(rows[repo]); got != want {
					t.Errorf("%s: organization %s, want %s", repo, got, want)
				}
			}
			if !strings.Contains(rows["octo-labs/engine"].Prov.Note, "Whether octo-labs is an organization was not checked in this scan") {
				t.Errorf("the row does not say why it has no verdict: %q", rows["octo-labs/engine"].Prov.Note)
			}
			if !hasGap(report, "access", "the standing on this account's own comments was not read") {
				t.Errorf("the unread comments are not recorded as a gap: %v", report.Warnings)
			}
			if !hasGap(report, "access", "1 repository owner(s) were not checked for being an organization: that takes a request each") ||
				!hasGap(report, "access", "The 1 row(s) under them do not say whether the access is to an organization") {
				t.Errorf("the unchecked owner is not recorded as a gap: %v", gapsOf(report, "access"))
			}
			s, _ := statOf(report, "Organizations it has access to without a public membership")
			if s.Value != 1 || !strings.Contains(s.Note, "A floor") {
				t.Errorf("organizations without a public membership = %+v, want 1 given as a floor", s)
			}
		})
	}
}

// TestAccessCommentsTurnedOffSaysSo: the option at zero turns the comments
// off and costs no request. The threads the report holds are read all the
// same.
func TestAccessCommentsTurnedOffSaysSo(t *testing.T) {
	for _, pages := range []int{0, -1} {
		gh := newFakeGitHub(t)
		opts := DefaultOptions()
		opts.AccessCommentPages = pages
		task := NewTask(tokenClient(t, gh), "target", opts)
		orgsListed(task)
		ownerKnown(task, "acme-corp/platform", "Organization")
		task.AddPRs(openedPR("acme-corp/platform", 1, "COLLABORATOR", "2026-01-01"))
		report := runAccess(t, task)

		if !hasGap(report, "access", "was not read in this scan") {
			t.Errorf("AccessCommentPages %d: warnings = %v", pages, report.Warnings)
		}
		if n := len(gh.requests()); n != 0 {
			t.Errorf("AccessCommentPages %d: %d request(s) were made with the comments turned off", pages, n)
		}
		if len(report.Access) != 1 || orgPublicIs(report.Access[0]) != "not public" {
			t.Errorf("AccessCommentPages %d: rows = %+v, want the one the pull request gives", pages, report.Access)
		}
	}
}

// TestAccessPartialAnswerIsAGap uses the shape GraphQL gives when part of a
// query was refused: data and errors together, HTTP 200, with null where the
// refused part would be. What arrived is kept and the report says some did
// not.
func TestAccessPartialAnswerIsAGap(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(accessCommentsField).reply(http.StatusOK, `{"data":{"user":{"issueComments":{
		"pageInfo":{"hasPreviousPage":false,"startCursor":"c1"},
		"nodes":[
			{"createdAt":"2026-10-02T08:00:00Z","authorAssociation":"COLLABORATOR","repository":{"nameWithOwner":"acme-corp/platform","isPrivate":false,"owner":{"__typename":"Organization","login":"acme-corp"}}},
			null,
			{"createdAt":"2026-10-03T08:00:00Z","authorAssociation":"MEMBER","repository":null}
		]}}},
		"errors":[{"type":"FORBIDDEN","message":"Resource protected by organization SAML enforcement. You must grant your OAuth token access to this organization."}]}`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	orgsListed(task)
	report := runAccess(t, task)

	if got := accessOrder(report); !reflect.DeepEqual(got, []string{"acme-corp/platform"}) {
		t.Fatalf("rows = %v, want the one comment that arrived whole", got)
	}
	if !hasGap(report, "access", "this account's own comments came back only in part") ||
		!hasGap(report, "access", "SAML enforcement") {
		t.Errorf("GitHub said part of the answer is missing and the report does not: %v", report.Warnings)
	}
	if !hasGap(report, "access", "2 row(s) name no repository") {
		t.Errorf("the rows that came back empty are not accounted for: %v", gapsOf(report, "access"))
	}
}

// TestAccessUnknownAccountIsSaid: GraphQL answers a login it cannot resolve
// with a null user. That is not an account with no comments.
func TestAccessUnknownAccountIsSaid(t *testing.T) {
	cases := map[string]string{
		"with the error GitHub sends": `{"data":{"user":null},"errors":[{"type":"NOT_FOUND","path":["user"],"message":"Could not resolve to a User with the login of 'target'."}]}`,
		"with nothing at all":         `{"data":{"user":null}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.graphql(accessCommentsField).reply(http.StatusOK, body)

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			orgsListed(task)
			ownerKnown(task, "acme-corp/platform", "Organization")
			task.AddPRs(openedPR("acme-corp/platform", 1, "COLLABORATOR", "2026-01-01"))
			report := runAccess(t, task)

			if !hasGap(report, "access", `GitHub returned no account named "target" when asked for its comments`) {
				t.Errorf("the missing account is not recorded as a gap: %v", report.Warnings)
			}
			// What the report already held is still read.
			if len(report.Access) != 1 {
				t.Errorf("rows = %+v, want the one the pull request gives", report.Access)
			}
			if n := len(gh.requests()); n != 1 {
				t.Errorf("%d requests were made, want 1: an account GitHub does not know is not asked about again", n)
			}
		})
	}
}

// TestAccessFailedCommentsAreNeverAnEmptyAnswer: whatever comes back that is
// not the comments has to come out as "could not be read", never as "this
// account commented nowhere". The threads in the report are judged all the
// same.
func TestAccessFailedCommentsAreNeverAnEmptyAnswer(t *testing.T) {
	node := `{"createdAt":"2026-10-02T08:00:00Z","authorAssociation":"COLLABORATOR","repository":{"nameWithOwner":"octo-labs/engine","isPrivate":false,"owner":{"__typename":"Organization","login":"octo-labs"}}}`
	page := func(nodes string) string {
		return `{"data":{"user":{"issueComments":{"pageInfo":{"hasPreviousPage":false,"startCursor":"c1"},"nodes":` + nodes + `}}}}`
	}
	cases := map[string]struct {
		status int
		header http.Header
		body   string
	}{
		"the server failing":                {http.StatusInternalServerError, nil, `{"message":"Server Error"}`},
		"the allowance spent":               {http.StatusForbidden, spentAllowance(), `{"message":"API rate limit exceeded"}`},
		"a page of HTML":                    {http.StatusOK, nil, `<!DOCTYPE html><html><body>Sign in to GitHub</body></html>`},
		"nothing at all":                    {http.StatusOK, nil, ``},
		"errors and no data":                {http.StatusOK, nil, `{"data":null,"errors":[{"type":"INTERNAL","message":"Something went wrong while executing your query"}]}`},
		"comments that are not a list":      {http.StatusOK, nil, page(`{"total":3}`)},
		"a standing that is a number":       {http.StatusOK, nil, page(`[` + strings.Replace(node, `"COLLABORATOR"`, `7`, 1) + `]`)},
		"a date that is not a date":         {http.StatusOK, nil, page(`[` + strings.Replace(node, `2026-10-02T08:00:00Z`, `last week`, 1) + `]`)},
		"a private flag that is not a flag": {http.StatusOK, nil, page(`[` + strings.Replace(node, `"isPrivate":false`, `"isPrivate":"no"`, 1) + `]`)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.graphql(accessCommentsField).replyWith(tc.status, tc.header, tc.body)

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			orgsListed(task)
			ownerKnown(task, "acme-corp/platform", "Organization")
			task.AddPRs(openedPR("acme-corp/platform", 1, "COLLABORATOR", "2026-01-01"))
			report := runAccess(t, task)

			if !hasGap(report, "access", "this account's own comments could not be read past the first 0") {
				t.Errorf("no gap says the comments were not read: %v", report.Warnings)
			}
			if got := accessOrder(report); !reflect.DeepEqual(got, []string{"acme-corp/platform"}) {
				t.Errorf("rows = %v, want only what the report already held", got)
			}
			if s, _ := statOf(report, "Threads read for standing"); s.Value != 1 || !strings.Contains(s.Note, "0 of its own comments") {
				t.Errorf("threads read = %+v, want the 1 pull request and no comment", s)
			}
		})
	}
}

// TestAccessReadsCommentPagesNewestFirst: each older page is asked for with
// the cursor the page before it gave, up to the cap, and stopping at the cap
// with more behind it is said.
func TestAccessReadsCommentPagesNewestFirst(t *testing.T) {
	three := [][]ownComment{
		fullCommentPage("acme-corp/platform", "COLLABORATOR", 20),
		fullCommentPage("acme-corp/platform", "COLLABORATOR", 10),
		fullCommentPage("acme-corp/platform", "COLLABORATOR", 1),
	}
	cursors := func(gh *fakeGitHub) []any {
		var out []any
		for _, r := range gh.requestsTo("/graphql") {
			out = append(out, r.Variables["cursor"])
		}
		return out
	}

	t.Run("the cap stops it", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.graphql(accessCommentsField).replyFunc(commentPages(t, three...))
		task := NewTask(tokenClient(t, gh), "target", DefaultOptions()) // AccessCommentPages is 2
		orgsListed(task)
		report := runAccess(t, task)

		if got, want := cursors(gh), []any{nil, "before-page-1"}; !reflect.DeepEqual(got, want) {
			t.Errorf("pages were asked for with cursors %v, want %v", got, want)
		}
		if row := accessByRepo(report)["acme-corp/platform"]; row.Threads != 200 ||
			row.FirstSeen.Format(time.RFC3339) != "2026-10-10T00:00:00Z" || row.LastSeen.Format(time.RFC3339) != "2026-10-20T01:39:00Z" {
			t.Errorf("row = %+v, want the 200 comments of the two pages read", row)
		}
		if !hasGap(report, "access", "read the newest 200 of this account's own comments and stopped at the scan's own cap") {
			t.Errorf("the cap is not recorded as a gap: %v", report.Warnings)
		}
	})

	t.Run("the end of the comments stops it", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.graphql(accessCommentsField).replyFunc(commentPages(t, three...))
		opts := DefaultOptions()
		opts.AccessCommentPages = 5
		task := NewTask(tokenClient(t, gh), "target", opts)
		orgsListed(task)
		report := runAccess(t, task)

		if got, want := cursors(gh), []any{nil, "before-page-1", "before-page-2"}; !reflect.DeepEqual(got, want) {
			t.Errorf("pages were asked for with cursors %v, want %v", got, want)
		}
		if row := accessByRepo(report)["acme-corp/platform"]; row.Threads != 300 {
			t.Errorf("threads = %d, want all 300", row.Threads)
		}
		if len(gapsOf(report, "access")) != 0 {
			t.Errorf("every comment was read, but gaps were recorded: %v", gapsOf(report, "access"))
		}
	})

	// A cursor that does not move would have the same hundred comments
	// counted once for every page the cap allows.
	t.Run("a cursor that leads nowhere stops it", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.graphql(accessCommentsField).replyFunc(func(r fakeRequest) fakeReply {
			return fakeReply{Status: http.StatusOK, Body: commentsBody(t, r.GraphQL, true, "the-same-cursor", three[0]...)}
		})
		opts := DefaultOptions()
		opts.AccessCommentPages = 5
		task := NewTask(tokenClient(t, gh), "target", opts)
		orgsListed(task)
		report := runAccess(t, task)

		if n := len(gh.requestsTo("/graphql")); n != 2 {
			t.Errorf("%d pages were requested, want 2: the second showed the cursor had not moved", n)
		}
		if row := accessByRepo(report)["acme-corp/platform"]; row.Threads != 100 {
			t.Errorf("threads = %d, want 100: the page that came back twice counts once", row.Threads)
		}
		if !hasGap(report, "access", "gave no cursor that leads to them") {
			t.Errorf("the older comments left unread are not recorded: %v", report.Warnings)
		}
	})

	t.Run("no cursor at all stops it", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.graphql(accessCommentsField).replyFunc(func(r fakeRequest) fakeReply {
			return fakeReply{Status: http.StatusOK, Body: commentsBody(t, r.GraphQL, true, "", three[0]...)}
		})
		task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
		orgsListed(task)
		report := runAccess(t, task)

		if n := len(gh.requestsTo("/graphql")); n != 1 {
			t.Errorf("%d pages were requested, want 1", n)
		}
		if !hasGap(report, "access", "gave no cursor that leads to them") {
			t.Errorf("the older comments left unread are not recorded: %v", report.Warnings)
		}
	})
}

// TestAccessAsksWhatKindOfAccountAnOwnerIs: collaborator on a person's
// repository is one person letting another in. Only on an organization's
// does it sit beside a membership that is or is not public. An owner nothing
// in the report tells apart costs one request.
func TestAccessAsksWhatKindOfAccountAnOwnerIs(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/users/acme-corp").reply(http.StatusOK, `{"login":"acme-corp","type":"Organization"}`)
	gh.rest("/users/a-friend").reply(http.StatusOK, `{"login":"a-friend","type":"User"}`)
	gh.rest("/users/gone-owner").reply(http.StatusNotFound, `{"message":"Not Found"}`)
	gh.rest("/users/flaky-owner").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest("/users/odd-owner").reply(http.StatusOK, `{"login":"odd-owner","type":"Bot"}`)
	gh.graphql(accessCommentsField).replyFunc(commentPages(t, []ownComment{
		{Repo: "typed-by-comments/thing", Word: "COLLABORATOR"},
		{Repo: "octo-labs/engine", Word: "CONTRIBUTOR"},
	}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	orgsListed(task, "open-org")
	ownerKnown(task, "typed-by-contributions/thing", "Organization")
	task.AddPRs(
		openedPR("acme-corp/platform", 1, "COLLABORATOR", "2026-01-01"),
		openedPR("acme-corp/tools", 2, "COLLABORATOR", "2026-01-02"),
		openedPR("a-friend/side-project", 3, "COLLABORATOR", "2026-01-03"),
		openedPR("gone-owner/thing", 4, "COLLABORATOR", "2026-01-04"),
		openedPR("flaky-owner/thing", 5, "COLLABORATOR", "2026-01-05"),
		openedPR("odd-owner/thing", 6, "COLLABORATOR", "2026-01-06"),
		openedPR("typed-by-contributions/thing", 7, "COLLABORATOR", "2026-01-07"),
		openedPR("open-org/site", 8, "MEMBER", "2026-01-08"),
		openedPR("open-org/docs", 9, "COLLABORATOR", "2026-01-09"),
		openedPR("target/app", 10, "OWNER", "2026-01-10"),
		openedPR("octo-labs/engine", 11, "NONE", "2026-01-11"),
	)
	report := runAccess(t, task)
	rows := accessByRepo(report)

	for repo, want := range map[string]string{
		"acme-corp/platform":           "not public",
		"acme-corp/tools":              "not public",
		"a-friend/side-project":        "unknown",
		"gone-owner/thing":             "unknown",
		"flaky-owner/thing":            "unknown",
		"odd-owner/thing":              "unknown",
		"typed-by-comments/thing":      "not public",
		"typed-by-contributions/thing": "not public",
		"open-org/site":                "public",
		"open-org/docs":                "public",
	} {
		if got := orgPublicIs(rows[repo]); got != want {
			t.Errorf("%s: organization %s, want %s", repo, got, want)
		}
	}
	if !strings.Contains(rows["a-friend/side-project"].Prov.Note, "a-friend is a personal account") {
		t.Errorf("a person's repository is described as %q", rows["a-friend/side-project"].Prov.Note)
	}

	// One request for each owner nothing told apart, however many of its
	// repositories are listed.
	for _, owner := range []string{"acme-corp", "a-friend", "gone-owner", "odd-owner"} {
		if n := len(gh.requestsTo("/users/" + owner)); n != 1 {
			t.Errorf("%s was asked about %d time(s), want once", owner, n)
		}
	}
	if len(gh.requestsTo("/users/flaky-owner")) == 0 {
		t.Error("flaky-owner was never asked about")
	}
	// And none where the report already says, or where nothing hangs on it:
	// the account itself, an organization it lists, an owner the comments or
	// the contributions typed, a repository it is only a contributor to.
	for _, r := range gh.requests() {
		switch r.URL.Path {
		case "/graphql", "/users/acme-corp", "/users/a-friend", "/users/gone-owner", "/users/flaky-owner", "/users/odd-owner":
		default:
			t.Errorf("a request nothing needed was made: %s", r.URL)
		}
	}
	if !hasGap(report, "access", "3 repository owner(s) were not checked for being an organization: the scan asks about 10 at most, and a lookup can fail") ||
		!hasGap(report, "access", "The 3 row(s) under them") {
		t.Errorf("the owners left unknown are not recorded as a gap: %v", gapsOf(report, "access"))
	}
	if s, _ := statOf(report, "Organizations it has access to without a public membership"); s.Value != 3 || !strings.Contains(s.Note, "A floor") {
		t.Errorf("organizations without a public membership = %+v, want 3 given as a floor", s)
	}
}

// TestAccessOwnerLookupsAreCapped: ten owners are asked about, the ones with
// the most threads, and the rest are said to be unchecked.
func TestAccessOwnerLookupsAreCapped(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.AccessCommentPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	orgsListed(task)

	// owner-01 has thirteen threads and owner-13 has one, except that the
	// last four have one each: among equals the name decides.
	var prs []model.PullRequest
	for i := 1; i <= 13; i++ {
		threads := 14 - i
		if i >= 10 {
			threads = 1
		}
		for n := 0; n < threads; n++ {
			prs = append(prs, openedPR(fmt.Sprintf("owner-%02d/thing", i), n+1, "COLLABORATOR", "2026-01-01"))
		}
		// Routes for the ten that should be asked about. A request for any
		// other finds no route and fails the test.
		if i <= 10 {
			gh.rest(fmt.Sprintf("/users/owner-%02d", i)).reply(http.StatusOK, `{"type":"Organization"}`)
		}
	}
	task.AddPRs(prs...)
	report := runAccess(t, task)

	if n := len(gh.requests()); n != accessOwnerLookups {
		t.Errorf("%d owners were asked about, want %d", n, accessOwnerLookups)
	}
	rows := accessByRepo(report)
	for i := 1; i <= 13; i++ {
		want := "not public"
		if i > 10 {
			want = "unknown"
		}
		if got := orgPublicIs(rows[fmt.Sprintf("owner-%02d/thing", i)]); got != want {
			t.Errorf("owner-%02d: organization %s, want %s", i, got, want)
		}
	}
	if !hasGap(report, "access", "3 repository owner(s) were not checked for being an organization: the scan asks about 10 at most") {
		t.Errorf("the owners past the cap are not recorded as a gap: %v", gapsOf(report, "access"))
	}
}

// TestAccessSpentAllowanceStopsTheLookups: once GitHub says the allowance is
// gone, the next owner would get the same answer. It is not asked.
func TestAccessSpentAllowanceStopsTheLookups(t *testing.T) {
	gh := newFakeGitHub(t)
	// Only the first owner has a route: a request for another fails the test.
	gh.rest("/users/acme-corp").replyWith(http.StatusForbidden, spentAllowance(), `{"message":"API rate limit exceeded"}`)

	opts := DefaultOptions()
	opts.AccessCommentPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	orgsListed(task)
	task.AddPRs(
		openedPR("acme-corp/platform", 1, "COLLABORATOR", "2026-01-01"),
		openedPR("acme-corp/platform", 2, "COLLABORATOR", "2026-01-02"),
		openedPR("octo-labs/engine", 3, "COLLABORATOR", "2026-01-03"),
		openedPR("zeta-org/thing", 4, "COLLABORATOR", "2026-01-04"),
	)
	report := runAccess(t, task)

	if n := len(gh.requests()); n != 1 {
		t.Errorf("%d requests were made into a spent allowance, want 1", n)
	}
	if len(report.Access) != 3 {
		t.Fatalf("rows = %+v, want all three kept", report.Access)
	}
	for _, row := range report.Access {
		if orgPublicIs(row) != "unknown" {
			t.Errorf("%s: organization %s, though nobody could be asked", row.Repo, orgPublicIs(row))
		}
	}
	if !hasGap(report, "access", "3 repository owner(s) were not checked for being an organization") {
		t.Errorf("the unchecked owners are not recorded as a gap: %v", gapsOf(report, "access"))
	}
}

// TestAccessRowsThatNameNothingNeverBecomeAccess feeds the collector what a
// broken or hostile answer would have left in the report. No row is built
// from any of it, nothing of it is sent anywhere, and each kind is counted.
func TestAccessRowsThatNameNothingNeverBecomeAccess(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.AccessCommentPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	orgsListed(task)
	ownerKnown(task, "acme-corp/platform", "Organization")
	task.AddPRs(
		// No repository to speak of.
		openedPR("", 1, "COLLABORATOR", ""),
		openedPR("https://example.com/somewhere/else", 2, "COLLABORATOR", ""),
		openedPR("acme-corp/platform/../../users/a-friend", 3, "COLLABORATOR", ""),
		openedPR("no-slash", 4, "MEMBER", ""),
		// No standing to speak of.
		openedPR("acme-corp/platform", 5, "", ""),
		openedPR("acme-corp/platform", 6, "COLLABORATOR; and more", ""),
		openedPR("acme-corp/platform", 7, strings.Repeat("A", 500), ""),
		// A word shaped like a standing that this version does not know.
		openedPR("acme-corp/platform", 8, "ADMIN", ""),
		// And one real standing, in a shape GitHub does not send.
		openedPR("acme-corp/platform", 9, " collaborator\n", "2026-01-01"),
	)
	report := runAccess(t, task)

	if len(report.Access) != 1 || report.Access[0].Repo != "acme-corp/platform" || report.Access[0].Threads != 1 {
		t.Fatalf("rows = %+v, want the one thread that carries a standing", report.Access)
	}
	if !hasGap(report, "access", "4 row(s) name no repository") ||
		!hasGap(report, "access", "3 pull request(s), issue(s) or comment(s) carry no standing that can be read as the account's") ||
		!hasGap(report, "access", "1 thread(s) carry a standing this version has no meaning for (ADMIN)") {
		t.Errorf("the rows left out are not accounted for: %v", gapsOf(report, "access"))
	}
	said := strings.Join(warningsOf(report, "access"), "\n") + reportText(t, model.Report{Access: report.Access, Stats: report.Stats})
	for _, leak := range []string{"example.com", "and more", "AAAA", "no-slash"} {
		if strings.Contains(said, leak) {
			t.Errorf("%q reached the section", leak)
		}
	}
	if n := len(gh.requests()); n != 0 {
		t.Errorf("%d request(s) were made, want none", n)
	}
}

// TestAccessHostileCommentRowsAreNotTrusted: a comment row whose owner does
// not match its repository says nothing reliable about either, and a name
// that is not a repository's is never asked about.
func TestAccessHostileCommentRowsAreNotTrusted(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/users/acme-corp").reply(http.StatusOK, `{"login":"acme-corp","type":"User"}`)
	gh.graphql(accessCommentsField).reply(http.StatusOK, `{"data":{"user":{"issueComments":{
		"pageInfo":{"hasPreviousPage":false,"startCursor":null},
		"nodes":[
			{"createdAt":"2026-10-02T08:00:00Z","authorAssociation":"COLLABORATOR","repository":{"nameWithOwner":"acme-corp/platform","isPrivate":false,"owner":{"__typename":"Organization","login":"somebody-else"}}},
			{"createdAt":"2026-10-02T08:00:00Z","authorAssociation":"COLLABORATOR","repository":{"nameWithOwner":"../../orgs/acme-corp","isPrivate":false,"owner":{"__typename":"Organization","login":".."}}},
			{"createdAt":"2026-10-02T08:00:00Z","authorAssociation":"COLLABORATOR","repository":{"nameWithOwner":"","isPrivate":false,"owner":{"__typename":"Organization","login":""}}},
			{"createdAt":null,"authorAssociation":"COLLABORATOR","repository":{"nameWithOwner":"acme-corp/platform","isPrivate":false,"owner":{"__typename":"Team","login":"acme-corp"}}}
		]}}}}`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	orgsListed(task)
	report := runAccess(t, task)

	if len(report.Access) != 1 {
		t.Fatalf("rows = %+v, want the one repository that has a name", report.Access)
	}
	row := report.Access[0]
	// The typename came with another owner's login, and then with a word
	// that is no kind of account: neither types acme-corp. GitHub is asked,
	// and what it says stands.
	if row.Repo != "acme-corp/platform" || row.Threads != 2 || orgPublicIs(row) != "unknown" || !strings.Contains(row.Prov.Note, "personal account") {
		t.Errorf("row = %+v (organization %s)", row, orgPublicIs(row))
	}
	// A comment with no date counts, and dates nothing.
	if row.FirstSeen.Format(time.RFC3339) != "2026-10-02T08:00:00Z" || !row.LastSeen.Equal(row.FirstSeen) {
		t.Errorf("first and last seen = %s, %s", row.FirstSeen, row.LastSeen)
	}
	if !hasGap(report, "access", "2 row(s) name no repository") {
		t.Errorf("the rows with no repository are not accounted for: %v", gapsOf(report, "access"))
	}
	for _, r := range gh.requests() {
		if r.URL.Path != "/graphql" && r.URL.Path != "/users/acme-corp" {
			t.Errorf("a request was built from a hostile row: %s", r.URL)
		}
	}
}

// TestAccessThreadsWithoutAStandingAreSaid: a report continued from a scan
// made before the standing was kept holds its threads without one. They say
// nothing, and that is not the same as saying the account has no access.
func TestAccessThreadsWithoutAStandingAreSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.AccessCommentPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	orgsListed(task)
	task.AddPRs(openedPR("acme-corp/platform", 1, "", ""), openedPR("acme-corp/platform", 2, "", ""))
	task.SetIssues([]model.Issue{openedIssue("octo-labs/engine", 3, "", "")})
	report := runAccess(t, task)

	if len(report.Access) != 0 {
		t.Errorf("rows = %+v, want none", report.Access)
	}
	if !hasGap(report, "access", "3 pull request(s), issue(s) or comment(s) carry no standing") ||
		!hasGap(report, "access", "An empty list here says nothing about where it has access") {
		t.Errorf("the empty list is not explained: %v", report.Warnings)
	}
	if len(report.Stats) != 0 {
		t.Errorf("counts were published from threads that say nothing: %+v", report.Stats)
	}
}

// TestAccessNothingToReadSaysSo: with no thread in the report and the
// comments off, an empty section is empty by lack of anything to read.
func TestAccessNothingToReadSaysSo(t *testing.T) {
	gh := newFakeGitHub(t)
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	orgsListed(task)
	// An earlier scan's list is not wiped by a scan that read nothing.
	task.SetAccess([]model.Access{{Repo: "acme-corp/platform", Standing: model.StandingCollaborator}})
	report := runAccess(t, task)

	if !hasGap(report, "access", "nothing in the report carries a standing of this account to read") {
		t.Errorf("the empty section is not explained: %v", report.Warnings)
	}
	if len(report.Stats) != 0 {
		t.Errorf("counts were published although nothing was read: %+v", report.Stats)
	}
	if len(report.Access) != 1 {
		t.Errorf("what was already in the report was lost: %+v", report.Access)
	}
	if len(gh.requests()) != 0 {
		t.Errorf("%d request(s) were made", len(gh.requests()))
	}
}

// TestAccessOnlyContributorsIsAMeasuredNothing: threads were read and none
// carries access. That is an answer, with counts, and not a gap.
func TestAccessOnlyContributorsIsAMeasuredNothing(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(accessCommentsField).replyFunc(commentPages(t, []ownComment{
		{Repo: "octo-labs/engine", Word: "CONTRIBUTOR"},
		{Repo: "octo-labs/engine", Word: "FIRST_TIME_CONTRIBUTOR"},
		{Repo: "acme-corp/platform", Word: "FIRST_TIMER"},
		{Repo: "acme-corp/platform", Word: "MANNEQUIN"},
		{Repo: "acme-corp/platform", Word: "NONE"},
	}))
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	orgsListed(task)
	report := runAccess(t, task)

	if len(report.Access) != 0 {
		t.Errorf("rows = %+v, want none: a contributor has not been let in", report.Access)
	}
	if len(gapsOf(report, "access")) != 0 {
		t.Errorf("everything was read, but gaps were recorded: %v", gapsOf(report, "access"))
	}
	for label, want := range map[string]int{
		"Repositories with more than a contributor's standing":       0,
		"Organizations it has access to without a public membership": 0,
		"Threads read for standing":                                  5,
	} {
		if s, ok := statOf(report, label); !ok || s.Value != want {
			t.Errorf("%s = %+v (found %v), want a measured %d", label, s, ok, want)
		}
	}
	if s, _ := statOf(report, "Threads read for standing"); !strings.Contains(s.Note, "0 carried owner, member or collaborator, and 5 a contributor's standing or none") {
		t.Errorf("the threads are not accounted for: %q", s.Note)
	}
}

// TestAccessTwoReadingsOfOneRepository: the mark is the standing at the
// moment it is read, so one scan gives a repository one standing. A scan
// continued from an earlier one can hold two, and the row says so.
func TestAccessTwoReadingsOfOneRepository(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(accessCommentsField).replyFunc(commentPages(t, []ownComment{
		{Repo: "open-org/site", Word: "MEMBER", At: "2026-10-02T08:00:00Z"},
		{Repo: "open-org/site", Word: "MEMBER", At: "2026-10-03T08:00:00Z"},
	}))
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	orgsListed(task, "open-org")
	task.AddPRs(openedPR("open-org/site", 1, "COLLABORATOR", "2025-01-01"))
	report := runAccess(t, task)

	if len(report.Access) != 1 {
		t.Fatalf("rows = %+v, want one row for the one repository", report.Access)
	}
	row := report.Access[0]
	if row.Standing != model.StandingMember || row.Threads != 2 || row.Prov.Source != accessCommentSource ||
		row.FirstSeen.Format(time.RFC3339) != "2026-10-02T08:00:00Z" {
		t.Errorf("row = %+v, want the stronger standing and the two comments that carry it", row)
	}
	if !strings.Contains(row.Prov.Note, "1 other thread(s) here read collaborator, at another moment") {
		t.Errorf("the other reading is not on the row: %q", row.Prov.Note)
	}
}

// TestAccessCancelledMidWayKeepsWhatWasRead: a scan stopped while the
// comments are read keeps the page that arrived and the threads, asks
// nothing more, and does not file the cancellation as a failure.
func TestAccessCancelledMidWayKeepsWhatWasRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gh := newFakeGitHub(t)
	gh.graphql(accessCommentsField).replyFunc(func(r fakeRequest) fakeReply {
		cancel()
		return fakeReply{Status: http.StatusOK,
			Body: commentsBody(t, r.GraphQL, true, "before-page-1", ownComment{Repo: "acme-corp/tools", Word: "COLLABORATOR"})}
	})

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	orgsListed(task)
	// Its owner is not typed anywhere, so a scan that went on would ask.
	task.AddPRs(openedPR("octo-labs/engine", 1, "COLLABORATOR", "2026-01-01"))
	task.Begin(Access{}.Name())
	err := Access{}.Collect(ctx, task)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect returned %v, want the cancellation", err)
	}
	report := task.Report()

	if got, want := accessOrder(report), []string{"acme-corp/tools", "octo-labs/engine"}; !reflect.DeepEqual(got, want) {
		t.Errorf("rows = %v, want %v: what was read before the scan was stopped", got, want)
	}
	if n := len(gh.requests()); n != 1 {
		t.Errorf("%d requests were made, want 1: nothing is sent once the scan is stopped", n)
	}
	for _, gap := range gapsOf(report, "access") {
		t.Errorf("the cancellation was filed as something else: %q", gap)
	}
}

// TestAccessCancelledBeforeAnythingArrived: a scan stopped before the first
// answer has read nothing, and says nothing of its own about why. The runner
// records the cancellation.
func TestAccessCancelledBeforeAnythingArrived(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	gh := newFakeGitHub(t)
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	orgsListed(task)
	task.Begin(Access{}.Name())
	if err := (Access{}).Collect(ctx, task); !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect returned %v, want the cancellation", err)
	}
	report := task.Report()
	if len(report.Warnings) != 0 || len(report.Stats) != 0 || len(report.Access) != 0 {
		t.Errorf("a scan that read nothing published something: warnings %v, stats %v, rows %v", report.Warnings, report.Stats, report.Access)
	}
	if n := len(gh.requests()); n != 0 {
		t.Errorf("%d request(s) were sent by a scan already stopped", n)
	}
}

// TestAccessCancelledWhileAskingAboutOwners: stopped part way through the
// lookups, the collector keeps every row, hands the cancellation back, and
// asks about nobody else.
func TestAccessCancelledWhileAskingAboutOwners(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gh := newFakeGitHub(t)
	// Only the owner with the most threads has a route. A request for the
	// other would find none and fail the test.
	gh.rest("/users/acme-corp").replyFunc(func(fakeRequest) fakeReply {
		cancel()
		return fakeReply{Status: http.StatusOK, Body: `{"login":"acme-corp","type":"Organization"}`}
	})
	opts := DefaultOptions()
	opts.AccessCommentPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	orgsListed(task)
	task.AddPRs(
		openedPR("acme-corp/platform", 1, "COLLABORATOR", "2026-01-01"),
		openedPR("acme-corp/platform", 2, "COLLABORATOR", "2026-01-02"),
		openedPR("octo-labs/engine", 3, "COLLABORATOR", "2026-01-03"),
	)
	task.Begin(Access{}.Name())
	if err := (Access{}).Collect(ctx, task); !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect returned %v, want the cancellation", err)
	}
	report := task.Report()
	rows := accessByRepo(report)
	if len(rows) != 2 || orgPublicIs(rows["acme-corp/platform"]) != "not public" || orgPublicIs(rows["octo-labs/engine"]) != "unknown" {
		t.Errorf("rows = %+v, want both kept and the one owner that answered typed", report.Access)
	}
	if n := len(gh.requests()); n != 1 {
		t.Errorf("%d requests were made, want 1", n)
	}
	// The only gap is the one about the comments, which were turned off.
	if got := gapsOf(report, "access"); len(got) != 1 || !strings.Contains(got[0], "was not read in this scan") {
		t.Errorf("the cancellation was filed as something else: %v", got)
	}
}

// TestStandingsRecordWhatThePublicIsShown pins the one rule every collector
// that keeps a standing goes through.
func TestStandingsRecordWhatThePublicIsShown(t *testing.T) {
	gh := newFakeGitHub(t)
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddOrgs(
		model.Org{Login: "Open-Org", Membership: "public"},
		// Inferred from where the account commits: not a membership it shows.
		model.Org{Login: "acme-corp", Membership: "inferred"},
	)
	shown := newStandings(task)

	own := []struct {
		repo, word, want string
		replaced         bool
	}{
		{"open-org/site", "MEMBER", "MEMBER", false},
		{"OPEN-ORG/site", "member", "MEMBER", false},
		{"acme-corp/platform", "MEMBER", "COLLABORATOR", true},
		{"open-org-labs/site", "MEMBER", "COLLABORATOR", true},
		{"open/site", "MEMBER", "COLLABORATOR", true},
		{"target/app", "OWNER", "OWNER", false},
		{"TARGET/app", "OWNER", "OWNER", false},
		{"target-bot/app", "OWNER", "COLLABORATOR", true},
		{"open-org/site", "OWNER", "OWNER", false},
		{"acme-corp/platform", "OWNER", "COLLABORATOR", true},
		{"acme-corp/platform", "COLLABORATOR", "COLLABORATOR", false},
		{"acme-corp/platform", "CONTRIBUTOR", "CONTRIBUTOR", false},
		{"acme-corp/platform", "NONE", "NONE", false},
		{"acme-corp/platform", "", "", false},
		{"acme-corp/platform", "not a standing", "", false},
		// Nobody to hold the standing against.
		{"", "MEMBER", "", false},
		{"https://example.com/x", "MEMBER", "", false},
		{"no-slash", "OWNER", "", false},
	}
	for _, tc := range own {
		got, replaced := shown.own(tc.repo, tc.word)
		if got != tc.want || replaced != tc.replaced {
			t.Errorf("own(%q, %q) = %q, %v, want %q, %v", tc.repo, tc.word, got, replaced, tc.want, tc.replaced)
		}
	}
	// Counted by repository, however many of its threads were replaced.
	if len(shown.replaced) != 4 {
		t.Errorf("replaced = %v, want the 4 repositories", shown.replaced)
	}

	// Somebody else's standing. Their public organizations are not known,
	// so with a token a membership is never recorded.
	other := []struct{ repo, author, word, want string }{
		{"acme-corp/platform", "a-friend", "MEMBER", "COLLABORATOR"},
		{"open-org/site", "a-friend", "MEMBER", "COLLABORATOR"},
		{"a-friend/side-project", "a-friend", "OWNER", "OWNER"},
		{"A-Friend/side-project", "a-friend", "OWNER", "OWNER"},
		{"acme-corp/platform", "a-friend", "OWNER", "COLLABORATOR"},
		{"acme-corp/platform", "", "OWNER", "COLLABORATOR"},
		{"acme-corp/platform", "a-friend", "COLLABORATOR", "COLLABORATOR"},
		{"acme-corp/platform", "a-friend", "NONE", "NONE"},
		{"acme-corp/platform", "a-friend", "", ""},
	}
	for _, tc := range other {
		if got := shown.other(tc.repo, tc.author, tc.word); got != tc.want {
			t.Errorf("with a token, other(%q, %q, %q) = %q, want %q", tc.repo, tc.author, tc.word, got, tc.want)
		}
	}
	if shown.others != 4 {
		t.Errorf("others = %d, want the 4 standings replaced", shown.others)
	}

	// With no token the scan is an outside observer: what it is shown is
	// what the public is shown, and it stays.
	outside := newStandings(NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous()))
	for _, tc := range other {
		want := strings.ToUpper(tc.word)
		if got := outside.other(tc.repo, tc.author, tc.word); got != want {
			t.Errorf("with no token, other(%q, %q, %q) = %q, want it as it came", tc.repo, tc.author, tc.word, got)
		}
	}
	if outside.others != 0 {
		t.Errorf("a scan with no token replaced %d standing(s)", outside.others)
	}
	if len(gh.requests()) != 0 {
		t.Errorf("%d request(s) were made", len(gh.requests()))
	}
}

// rowsStateThePublicViewRule reports whether every access row says how its
// standing is to be read. The rule lives on the row and not on the report:
// a warning that fired only where a standing was replaced would appear
// exactly when a concealed membership exists, and announce one.
func rowsStateThePublicViewRule(report model.Report) bool {
	if len(report.Access) == 0 {
		return false
	}
	for _, row := range report.Access {
		if !strings.Contains(row.Prov.Note, "the one an outside observer is shown") {
			return false
		}
	}
	return true
}
