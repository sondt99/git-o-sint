package collect

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// The two GraphQL queries the collector sends, told apart by a field name
// that only one of them contains.
const (
	contribYearField  = "contributionsCollection"
	contribCrossField = "repositoriesContributedTo"
)

// calRepo is one repository bucket of a contributions collection.
type calRepo struct {
	Name    string
	Count   int
	Fork    bool
	Private bool
	// OwnerType is GitHub's __typename for the owner. Empty means User.
	OwnerType string
}

// calYear is the contributions collection of one window.
type calYear struct {
	Commits, Restricted, PRs, Reviews, Issues, ReposCreated int
	CommitRepos                                             []calRepo
	PRRepos                                                 []calRepo
}

// selectionOf returns the text of one field's selection set in a GraphQL
// query: everything between the braces that follow the field name.
func selectionOf(query, field string) string {
	i := strings.Index(query, field)
	if i < 0 {
		return ""
	}
	open := strings.IndexByte(query[i:], '{')
	if open < 0 {
		return ""
	}
	depth := 0
	for j := i + open; j < len(query); j++ {
		switch query[j] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return query[i+open : j+1]
			}
		}
	}
	return ""
}

// calBuckets renders repository buckets the way GraphQL would for the query
// that was sent. GraphQL returns a field only when the query selects it, and
// the fake has to be as strict: if it handed back isPrivate where the query
// never asked, a collector that forgot to ask would pass its tests and leak
// private repositories against the real API.
func calBuckets(query, field string, repos []calRepo) []any {
	asksPrivate := strings.Contains(selectionOf(query, field), "isPrivate")
	out := make([]any, 0, len(repos))
	for _, r := range repos {
		owner, _, _ := strings.Cut(r.Name, "/")
		ownerType := r.OwnerType
		if ownerType == "" {
			ownerType = "User"
		}
		repo := map[string]any{
			"nameWithOwner": r.Name,
			"isFork":        r.Fork,
			"owner":         map[string]any{"__typename": ownerType, "login": owner},
		}
		if asksPrivate {
			repo["isPrivate"] = r.Private
		}
		out = append(out, map[string]any{"repository": repo, "contributions": map[string]any{"totalCount": r.Count}})
	}
	return out
}

// calBody is the GraphQL answer for one window.
func calBody(t testing.TB, query string, y calYear) string {
	return toJSON(t, map[string]any{"data": map[string]any{"user": map[string]any{"contributionsCollection": map[string]any{
		"totalCommitContributions":             y.Commits,
		"restrictedContributionsCount":         y.Restricted,
		"totalPullRequestContributions":        y.PRs,
		"totalPullRequestReviewContributions":  y.Reviews,
		"totalIssueContributions":              y.Issues,
		"totalRepositoryContributions":         y.ReposCreated,
		"commitContributionsByRepository":      calBuckets(query, "commitContributionsByRepository", y.CommitRepos),
		"pullRequestContributionsByRepository": calBuckets(query, "pullRequestContributionsByRepository", y.PRRepos),
	}}}})
}

// windowOf reads the from and to variables of a yearly query.
func windowOf(t testing.TB, r fakeRequest) (time.Time, time.Time) {
	parse := func(name string) time.Time {
		s, _ := r.Variables[name].(string)
		at, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Errorf("the contributions query carried %s=%q, which is not an RFC 3339 time", name, s)
		}
		return at
	}
	return parse("from"), parse("to")
}

// calendar answers the yearly query from a table keyed by year. A year that
// is not in the table is a year with no activity.
func calendar(t testing.TB, years map[int]calYear) func(fakeRequest) fakeReply {
	return func(r fakeRequest) fakeReply {
		from, _ := windowOf(t, r)
		return fakeReply{Status: http.StatusOK, Body: calBody(t, r.GraphQL, years[from.Year()])}
	}
}

// crossNode is one node of repositoriesContributedTo.
func crossNode(name string, private bool) map[string]any {
	owner, _, _ := strings.Cut(name, "/")
	return map[string]any{
		"nameWithOwner":    name,
		"description":      "described by the cross check",
		"homepageUrl":      "",
		"isFork":           false,
		"isPrivate":        private,
		"isArchived":       false,
		"isDisabled":       false,
		"stargazerCount":   40,
		"forkCount":        3,
		"diskUsage":        2048,
		"createdAt":        "2020-01-01T00:00:00Z",
		"updatedAt":        "2026-10-01T00:00:00Z",
		"pushedAt":         "2026-11-01T00:00:00Z",
		"owner":            map[string]any{"login": owner},
		"primaryLanguage":  map[string]any{"name": "Go"},
		"licenseInfo":      map[string]any{"spdxId": "MIT"},
		"defaultBranchRef": map[string]any{"name": "main"},
	}
}

func crossBody(t testing.TB, total int, nodes ...map[string]any) string {
	list := make([]any, 0, len(nodes))
	for _, n := range nodes {
		list = append(list, n)
	}
	return toJSON(t, map[string]any{"data": map[string]any{"user": map[string]any{
		"repositoriesContributedTo": map[string]any{"totalCount": total, "nodes": list},
	}}})
}

// thisYear is read once per test. The collector walks from the account's
// creation to the present, so fixtures are placed relative to it.
func thisYear() int { return time.Now().UTC().Year() }

// createdIn seeds the profile with an account created on 1 March of a year,
// so the walk covers that year and every one after it.
func createdIn(task *Task, year int) {
	task.SetProfile(model.Profile{Login: "target", CreatedAt: time.Date(year, 3, 1, 0, 0, 0, 0, time.UTC)})
}

func contribRows(report model.Report) map[string]model.RepoContribution {
	out := map[string]model.RepoContribution{}
	for _, rc := range report.RepoContribs {
		out[fmt.Sprintf("%s@%d", rc.Repo, rc.Year)] = rc
	}
	return out
}

func TestContribsAnonymousScanIsSkippedAndSaysSo(t *testing.T) {
	gh := newFakeGitHub(t)
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	createdIn(task, thisYear()-1)
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	// GraphQL answers an anonymous caller with 403 every time, so asking
	// would only spend time and fill the report with noise.
	if n := len(gh.requests()); n != 0 {
		t.Errorf("an anonymous scan made %d request(s), want none", n)
	}
	if !hasGap(report, "contribs", "skipped entirely") {
		t.Errorf("the missing contribution calendar must be explained, got %v", report.Warnings)
	}
	if len(report.Contribs) != 0 || len(report.RepoContribs) != 0 {
		t.Error("contribution rows appeared from nowhere")
	}
	if _, ok := statOf(report, "lifetime public commits"); ok {
		t.Error("a lifetime commit count was published by a collector that did not run")
	}
}

func TestContribsYearlyRows(t *testing.T) {
	now := thisYear()
	last := now - 1
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).replyFunc(calendar(t, map[int]calYear{
		last: {Commits: 120, Restricted: 30, PRs: 14, Reviews: 6, Issues: 3, ReposCreated: 2,
			CommitRepos: []calRepo{{Name: "target/app", Count: 120}}},
		now: {Commits: 45, Restricted: 5, PRs: 4, Reviews: 1, Issues: 0, ReposCreated: 1,
			CommitRepos: []calRepo{{Name: "target/app", Count: 45}}},
	}))
	gh.graphql(contribCrossField).reply(http.StatusOK, crossBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	createdIn(task, last)
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Contribs) != 2 {
		t.Fatalf("yearly rows = %+v, want one per calendar year", report.Contribs)
	}
	first := report.Contribs[0]
	if first.Year != last || first.Commits != 120 || first.PRs != 14 || first.Reviews != 6 || first.Issues != 3 ||
		first.ReposCreated != 2 || first.PrivateContributions != 30 || first.Saturated {
		t.Errorf("%d = %+v", last, first)
	}
	if report.Contribs[1].Year != now || report.Contribs[1].Commits != 45 {
		t.Errorf("%d = %+v", now, report.Contribs[1])
	}
	// The private counter is a number of contributions and never a list.
	if !strings.Contains(first.Prov.Note, "restrictedContributionsCount=30") {
		t.Errorf("the note must say what the private count is, got %q", first.Prov.Note)
	}

	var yearly []fakeRequest
	for _, r := range gh.requests() {
		if strings.Contains(r.GraphQL, contribYearField) {
			yearly = append(yearly, r)
		}
	}
	if len(yearly) != 2 {
		t.Fatalf("%d yearly queries were sent, want one per year", len(yearly))
	}
	from, to := windowOf(t, yearly[0])
	if yearly[0].Variables["u"] != "target" {
		t.Errorf("the query asked about %v", yearly[0].Variables["u"])
	}
	// Starting before the account existed would spend quota on empty time.
	if !from.Equal(time.Date(last, 3, 1, 0, 0, 0, 0, time.UTC)) || !to.Equal(time.Date(last, 12, 31, 23, 59, 59, 0, time.UTC)) {
		t.Errorf("first window is %s to %s, want the account's creation to the end of that year", from, to)
	}
	if _, to := windowOf(t, yearly[1]); to.After(time.Now().Add(time.Minute)) {
		t.Errorf("the last window ends at %s, in the future", to)
	}

	for label, want := range map[string]int{
		"lifetime public commits":        165,
		"lifetime private contributions": 35,
		"lifetime PRs":                   18,
		"lifetime reviews":               7,
		"distinct repos contributed to":  1,
	} {
		if s, ok := statOf(report, label); !ok || s.Value != want {
			t.Errorf("%s = %d (present %v), want %d", label, s.Value, ok, want)
		}
	}
	if len(report.Warnings) != 0 {
		t.Errorf("every year was walked, so nothing should be warned about: %v", report.Warnings)
	}
}

func TestContribsTellsPeopleFromOrganizations(t *testing.T) {
	now := thisYear()
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).replyFunc(calendar(t, map[int]calYear{
		now: {
			Commits: 30, PRs: 12,
			CommitRepos: []calRepo{
				{Name: "target/app", Count: 10},
				{Name: "acme-corp/platform", Count: 9, OwnerType: "Organization"},
				{Name: "a-friend/side-project", Count: 4, OwnerType: "User"},
				{Name: "octocat/forked-thing", Count: 7, Fork: true, OwnerType: "User"},
			},
			PRRepos: []calRepo{
				{Name: "acme-corp/platform", Count: 5, OwnerType: "Organization"},
				{Name: "example-org/tools", Count: 7, OwnerType: "Organization"},
			},
		},
	}))
	gh.graphql(contribCrossField).reply(http.StatusOK, crossBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	createdIn(task, now)
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	rows := contribRows(report)
	key := func(repo string) string { return fmt.Sprintf("%s@%d", repo, now) }

	if len(rows) != 5 {
		t.Fatalf("contribution rows = %+v, want five repositories", report.RepoContribs)
	}
	if r := rows[key("target/app")]; !r.Owned || r.Commits != 10 || r.OwnerType != "User" {
		t.Errorf("target/app = %+v", r)
	}
	// One repository in both buckets is one row carrying both counts.
	if r := rows[key("acme-corp/platform")]; r.Owned || r.Commits != 9 || r.PRs != 5 || r.OwnerType != "Organization" {
		t.Errorf("acme-corp/platform = %+v", r)
	}
	if r := rows[key("a-friend/side-project")]; r.OwnerType != "User" || r.Owned {
		t.Errorf("a-friend/side-project = %+v, want a personal account the target does not own", r)
	}
	if r := rows[key("octocat/forked-thing")]; !r.IsFork {
		t.Errorf("octocat/forked-thing = %+v, want it flagged as a fork", r)
	}
	if r := rows[key("example-org/tools")]; r.Commits != 0 || r.PRs != 7 || r.OwnerType != "Organization" {
		t.Errorf("example-org/tools = %+v, want pull requests only", r)
	}
	for _, rc := range report.RepoContribs {
		if rc.Prov.Confidence != model.Verified {
			t.Errorf("%s: a calendar row is verified, got %q", rc.Repo, rc.Prov.Confidence)
		}
	}

	// The runner joins these rows into organizations the account never
	// listed. A friend's personal account is a person, not an employer.
	MergeInferredOrgs(task)
	var inferred []string
	for _, o := range task.Report().Orgs {
		inferred = append(inferred, o.Login)
		if o.Membership != "inferred" || o.Prov.Confidence != model.Inferred {
			t.Errorf("%s: membership %q, confidence %q, want inferred", o.Login, o.Membership, o.Prov.Confidence)
		}
	}
	if !reflect.DeepEqual(inferred, []string{"acme-corp", "example-org"}) {
		t.Errorf("inferred organizations = %v, want acme-corp and example-org", inferred)
	}
	// An inferred membership is a lead the scan meant to produce, not a
	// shortfall of the organization listing.
	if !hasNote(task.Report(), "orgs", "inferred from the commit trail") {
		t.Errorf("inferred memberships must be explained in a note, got %v", task.Report().Warnings)
	}
}

func TestContribsPrivateRepositoryIsLeftOut(t *testing.T) {
	now := thisYear()
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).replyFunc(calendar(t, map[int]calYear{
		now: {
			Commits: 50,
			CommitRepos: []calRepo{
				{Name: "target/app", Count: 10},
				{Name: "acme-corp/unreleased-product", Count: 40, Private: true, OwnerType: "Organization"},
			},
			// The same repository again, in the bucket that carries no
			// private flag: the flag from the commit bucket has to stick.
			PRRepos: []calRepo{{Name: "acme-corp/unreleased-product", Count: 6, Private: true, OwnerType: "Organization"}},
		},
	}))
	gh.graphql(contribCrossField).reply(http.StatusOK, crossBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	createdIn(task, now)
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	MergeInferredOrgs(task)
	report := task.Finish()

	if rows := contribRows(report); len(rows) != 1 {
		t.Errorf("contribution rows = %+v, want only target/app", report.RepoContribs)
	}
	text := reportText(t, report)
	for _, secret := range []string{"unreleased-product", "acme-corp"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q, from a private repository, appears in the report", secret)
		}
	}
	if !hasWithheld(report, "contribs", "1 private repository") {
		t.Errorf("a private repository left out must be counted in a warning, got %v", report.Warnings)
	}
}

// TestContribsPrivateRepositoryWithOnlyPullRequests is a private repository
// the token can see, where the account opened pull requests in a year and
// has no commit counted: a pull request still open, or closed unmerged.
func TestContribsPrivateRepositoryWithOnlyPullRequests(t *testing.T) {
	now := thisYear()
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).replyFunc(calendar(t, map[int]calYear{
		now: {
			Commits: 10, PRs: 3,
			CommitRepos: []calRepo{{Name: "target/app", Count: 10}},
			PRRepos:     []calRepo{{Name: "acme-corp/unreleased-product", Count: 3, Private: true, OwnerType: "Organization"}},
		},
	}))
	gh.graphql(contribCrossField).reply(http.StatusOK, crossBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	createdIn(task, now)
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	MergeInferredOrgs(task)
	report := task.Finish()

	text := reportText(t, report)
	for _, secret := range []string{"unreleased-product", "acme-corp"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q, from a private repository, appears in the report", secret)
		}
	}
}

func TestContribsCrossCheckAddsWhatTheWalkMissed(t *testing.T) {
	now := thisYear()
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).replyFunc(calendar(t, map[int]calYear{
		now: {Commits: 10, CommitRepos: []calRepo{{Name: "acme-corp/platform", Count: 10, OwnerType: "Organization"}}},
	}))
	gh.graphql(contribCrossField).reply(http.StatusOK, crossBody(t, 9,
		crossNode("acme-corp/platform", false),
		crossNode("target/app", false),
		crossNode("example-org/tools", false),
		crossNode("acme-corp/unreleased-product", true),
	))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	createdIn(task, now)
	task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned", Description: "from the owned listing"})
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Finish()

	// Already named by the walk, or already in the inventory: not added
	// again. Private: stopped at the door.
	if got, want := repoNames(report), []string{"target/app", "example-org/tools"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("inventory = %v, want %v", got, want)
	}
	if report.Repos[0].Description != "from the owned listing" {
		t.Error("the cross check replaced a record the repos collector wrote")
	}
	added := report.Repos[1]
	if added.Relation != "contributed" || added.Owner != "example-org" || added.Name != "tools" || added.Stars != 40 ||
		added.Language != "Go" || added.License != "MIT" || added.DefaultBranch != "main" || added.SizeKB != 2048 {
		t.Errorf("cross check record = %+v", added)
	}
	// GraphQL has no watchers or open issue count in this query, so they
	// must stay unknown and not read as zero.
	if added.Watchers != nil || added.OpenIssues != nil {
		t.Errorf("counters that were never fetched are set: %v %v", added.Watchers, added.OpenIssues)
	}
	if strings.Contains(reportText(t, report), "unreleased-product") {
		t.Error("a private repository named by the cross check appears in the report")
	}
	if !hasGap(report, "contribs", "reports 9 repositories but returns only the first 4") {
		t.Errorf("a truncated cross check must say so, got %v", warningsOf(report, "contribs"))
	}
}

func TestContribsCrossCheckCountsPublicRepositoriesOnly(t *testing.T) {
	now := thisYear()
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).replyFunc(calendar(t, map[int]calYear{
		now: {Commits: 10, CommitRepos: []calRepo{{Name: "target/app", Count: 10}}},
	}))
	gh.graphql(contribCrossField).reply(http.StatusOK, crossBody(t, 2,
		crossNode("example-org/tools", false),
		crossNode("acme-corp/unreleased-product", true),
	))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	createdIn(task, now)
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	s, _ := statOf(task.Report(), "distinct repos contributed to")
	if s.Value != 2 {
		t.Errorf("distinct repos contributed to = %d, want 2 (target/app and example-org/tools): a private repository was counted", s.Value)
	}
	if strings.Contains(s.Note, "including 2 found only") {
		t.Errorf("the note counts the private repository too: %q", s.Note)
	}
}

// TestContribsSaturatedYearIsBisected gives one year exactly 100 commit
// repositories, which is the cap GraphQL applies without saying so. The
// collector must treat a full page as truncated and ask again in halves.
func TestContribsSaturatedYearIsBisected(t *testing.T) {
	last := thisYear() - 1
	repos := func(from, to int) []calRepo {
		out := make([]calRepo, 0, to-from)
		for i := from; i < to; i++ {
			out = append(out, calRepo{Name: fmt.Sprintf("acme-corp/repo-%03d", i), Count: 1, OwnerType: "Organization"})
		}
		return out
	}
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).replyFunc(func(r fakeRequest) fakeReply {
		from, to := windowOf(t, r)
		var y calYear
		switch {
		case from.Year() != last:
			// The current year is quiet.
		case to.Sub(from) > 300*24*time.Hour:
			// The whole year: 130 repositories exist, 100 come back.
			y = calYear{Commits: 150, CommitRepos: repos(0, 100)}
		case from.Month() == time.January:
			y = calYear{Commits: 70, CommitRepos: repos(0, 70)}
		default:
			// Twenty repositories were active in both halves.
			y = calYear{Commits: 80, CommitRepos: repos(50, 130)}
		}
		return fakeReply{Status: http.StatusOK, Body: calBody(t, r.GraphQL, y)}
	})
	gh.graphql(contribCrossField).reply(http.StatusOK, crossBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetProfile(model.Profile{Login: "target", CreatedAt: time.Date(last, 1, 1, 0, 0, 0, 0, time.UTC)})
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	rows := contribRows(report)
	if len(rows) != 130 {
		t.Fatalf("contribution rows = %d, want all 130 repositories recovered by the two halves", len(rows))
	}
	// A repository active in both halves must have its halves added up, and
	// the truncated whole year page must not be counted on top.
	if r := rows[fmt.Sprintf("acme-corp/repo-060@%d", last)]; r.Commits != 2 {
		t.Errorf("repo-060 has %d commits, want 1 from each half", r.Commits)
	}
	if r := rows[fmt.Sprintf("acme-corp/repo-010@%d", last)]; r.Commits != 1 {
		t.Errorf("repo-010 has %d commits, want 1: the capped page was merged in as well", r.Commits)
	}
	if !report.Contribs[0].Saturated || report.Contribs[0].Commits != 150 {
		t.Errorf("%d = %+v, want it flagged saturated with the year's own total", last, report.Contribs[0])
	}
	if !hasNote(report, "contribs", "hit the 100 repository cap") {
		t.Errorf("a capped window must be recorded, got %v", warningsOf(report, "contribs"))
	}
	if hasGap(report, "contribs", "repositories are missing") {
		t.Errorf("the halves recovered everything, yet the report says repositories are missing: %v", warningsOf(report, "contribs"))
	}
}

// TestContribsSaturatedPullRequestBucketIsRecorded fills the other capped
// list: 100 repositories with pull requests in one year.
func TestContribsSaturatedPullRequestBucketIsRecorded(t *testing.T) {
	now := thisYear()
	prRepos := make([]calRepo, 0, 100)
	for i := 0; i < 100; i++ {
		prRepos = append(prRepos, calRepo{Name: fmt.Sprintf("acme-corp/repo-%03d", i), Count: 1, OwnerType: "Organization"})
	}
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).replyFunc(calendar(t, map[int]calYear{
		now: {Commits: 5, PRs: 240, CommitRepos: []calRepo{{Name: "target/app", Count: 5}}, PRRepos: prRepos},
	}))
	gh.graphql(contribCrossField).reply(http.StatusOK, crossBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	createdIn(task, now)
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if !report.Contribs[0].Saturated && len(gapsOf(report, "contribs")) == 0 {
		t.Error("the pull request list came back full, which is the only sign of truncation GraphQL gives, and the report neither flags the year nor warns")
	}
}

func TestContribsWithoutProfileSaysWhatIsOutOfReach(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).replyFunc(calendar(t, nil))
	gh.graphql(contribCrossField).reply(http.StatusOK, crossBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if !hasGap(report, "contribs", "defaulting the contributions walk to the last 10 years") {
		t.Errorf("a shortened walk must be stated, got %v", report.Warnings)
	}
	if len(report.Contribs) != 11 {
		t.Errorf("yearly rows = %d, want the 11 calendar years the last 10 years touch", len(report.Contribs))
	}
}

func TestContribsSinceYearBoundsTheWalk(t *testing.T) {
	now := thisYear()
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).replyFunc(calendar(t, nil))
	gh.graphql(contribCrossField).reply(http.StatusOK, crossBody(t, 0))

	opts := DefaultOptions()
	opts.SinceYear = now
	task := NewTask(tokenClient(t, gh), "target", opts)
	createdIn(task, now-5)
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got := len(task.Report().Contribs); got != 1 {
		t.Errorf("yearly rows = %d, want only %d", got, now)
	}
}

func TestContribsOneFailedYearIsAFloor(t *testing.T) {
	now := thisYear()
	last := now - 1
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).replyFunc(func(r fakeRequest) fakeReply {
		from, _ := windowOf(t, r)
		if from.Year() == last {
			// A GraphQL failure arrives as HTTP 200 with an errors array.
			return fakeReply{Status: http.StatusOK, Body: `{"data":null,"errors":[{"type":"INTERNAL","message":"Something went wrong while executing your query"}]}`}
		}
		return fakeReply{Status: http.StatusOK, Body: calBody(t, r.GraphQL, calYear{Commits: 45, CommitRepos: []calRepo{{Name: "target/app", Count: 45}}})}
	})
	gh.graphql(contribCrossField).reply(http.StatusOK, crossBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	createdIn(task, last)
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Contribs) != 1 || report.Contribs[0].Year != now {
		t.Fatalf("yearly rows = %+v, want the year that worked", report.Contribs)
	}
	if !hasGap(report, "contribs", "failed") || !hasGap(report, "contribs", "walked 1 of 2 calendar years") {
		t.Errorf("a lifetime total missing a year must say it is a floor, got %v", warningsOf(report, "contribs"))
	}
}

func TestContribsUnknownUserIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).reply(http.StatusOK, `{"data":{"user":null}}`)
	gh.graphql(contribCrossField).reply(http.StatusOK, `{"data":{"user":null}}`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	createdIn(task, thisYear())
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Contribs) != 0 {
		t.Errorf("yearly rows = %+v", report.Contribs)
	}
	if !hasGap(report, "contribs", "no user node") || !hasGap(report, "contribs", "walked 0 of 1") {
		t.Errorf("a calendar that could not be read must say so, got %v", warningsOf(report, "contribs"))
	}
}

func TestContribsFailedGraphQL(t *testing.T) {
	cases := map[string]struct {
		status int
		header http.Header
	}{
		"server error": {status: http.StatusInternalServerError},
		"forbidden":    {status: http.StatusForbidden, header: spentAllowance()},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.graphql(contribYearField).replyWith(tc.status, tc.header, `{"message":"no"}`)
			gh.graphql(contribCrossField).replyWith(tc.status, tc.header, `{"message":"no"}`)

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			createdIn(task, thisYear()-1)
			task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
			task.AddOrgs(model.Org{Login: "acme-corp", Membership: "public"})

			_ = runCollector(task, Contribs{})
			report := task.Report()

			if len(report.Contribs) != 0 || len(report.RepoContribs) != 0 {
				t.Errorf("rows appeared although no query answered: %+v", report.Contribs)
			}
			if !hasGap(report, "contribs", "walked 0 of 2 calendar years") {
				t.Errorf("totals of zero from a walk that read nothing must be explained, got %v", warningsOf(report, "contribs"))
			}
			if !hasGap(report, "contribs", "cross check failed") {
				t.Errorf("the failed cross check must be recorded, got %v", warningsOf(report, "contribs"))
			}
			if len(report.Repos) != 1 || len(report.Orgs) != 1 || report.Profile == nil {
				t.Error("what earlier collectors recorded was lost")
			}
		})
	}
}

// TestContribsPartialGraphQLAnswerIsRecorded uses the shape GraphQL gives
// when part of a query could not be resolved: data and errors together,
// HTTP 200. An organization that enforces SAML single sign on does this to
// a token that was not authorised for it.
func TestContribsPartialGraphQLAnswerIsRecorded(t *testing.T) {
	now := thisYear()
	gh := newFakeGitHub(t)
	gh.graphql(contribYearField).replyFunc(func(r fakeRequest) fakeReply {
		body := calBody(t, r.GraphQL, calYear{Commits: 10, CommitRepos: []calRepo{{Name: "target/app", Count: 10}}})
		body = strings.TrimSuffix(body, "}") +
			`,"errors":[{"type":"FORBIDDEN","message":"Resource protected by organization SAML enforcement. You must grant your OAuth token access to this organization."}]}`
		return fakeReply{Status: http.StatusOK, Body: body}
	})
	gh.graphql(contribCrossField).reply(http.StatusOK, crossBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	createdIn(task, now)
	if err := runCollector(task, Contribs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Contribs) != 1 {
		t.Fatalf("yearly rows = %+v, want the partial year kept", report.Contribs)
	}
	if len(gapsOf(report, "contribs")) == 0 {
		t.Error("GitHub said part of the answer is missing and nothing in report.Warnings records it")
	}
}
