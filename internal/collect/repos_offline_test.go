package collect

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

const reposPath = "/users/target/repos"

func TestReposListsWhatTheAccountOwns(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(reposPath).reply(http.StatusOK, toJSON(t, []any{
		repoFixture("target/app", map[string]any{
			"description":       "the main thing",
			"stargazers_count":  12,
			"watchers_count":    12,
			"forks_count":       3,
			"open_issues_count": 4,
			"language":          "Go",
			"topics":            []string{"osint", "cli"},
			"license":           map[string]any{"spdx_id": "MIT"},
		}),
		repoFixture("target/notes", map[string]any{"stargazers_count": 1, "language": "Go"}),
	}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Repos{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if got, want := repoNames(report), []string{"target/app", "target/notes"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("inventory is %v, want %v (most starred first)", got, want)
	}
	app := report.Repos[0]
	if app.Owner != "target" || app.Name != "app" || app.Relation != "owned" {
		t.Errorf("owner, name, relation = %q, %q, %q", app.Owner, app.Name, app.Relation)
	}
	if app.Stars != 12 || app.Forks != 3 || app.Language != "Go" || app.License != "MIT" || app.DefaultBranch != "main" {
		t.Errorf("fields were not carried over: %+v", app)
	}
	// Watchers and OpenIssues are pointers so that "not fetched" and "zero"
	// stay different. This listing does report them, so they must be set.
	if app.Watchers == nil || *app.Watchers != 12 || app.OpenIssues == nil || *app.OpenIssues != 4 {
		t.Errorf("watchers and open issues were reported by the API and must be set, got %v and %v", app.Watchers, app.OpenIssues)
	}
	if !reflect.DeepEqual(app.Topics, []string{"osint", "cli"}) {
		t.Errorf("topics = %v", app.Topics)
	}
	if app.CreatedAt.IsZero() || app.PushedAt.IsZero() {
		t.Error("dates were dropped")
	}
	if app.Prov.Confidence != model.Verified || app.Prov.Source == "" {
		t.Errorf("an owned repository is stated by the API and must be verified with a source, got %+v", app.Prov)
	}

	reqs := gh.requestsTo(reposPath)
	if len(reqs) != 1 {
		t.Fatalf("expected one listing request, got %d", len(reqs))
	}
	if reqs[0].param("sort") != "pushed" || reqs[0].param("per_page") != "100" {
		t.Errorf("listing was asked as %q: the cap relies on newest pushed first, 100 a page", reqs[0].URL.RawQuery)
	}
	if reqs[0].Header.Get("Authorization") != "Bearer t" {
		t.Error("the token was not sent to the API")
	}

	for label, want := range map[string]int{"Owned repos": 2, "Owned forks": 0, "Total stars": 13} {
		if s, ok := statOf(report, label); !ok || s.Value != want {
			t.Errorf("counter %q = %d (present %v), want %d", label, s.Value, ok, want)
		}
	}
	if s, ok := statOf(report, "Top language"); !ok || s.Text != "Go" || s.Value != 2 {
		t.Errorf("top language = %q x%d (present %v), want Go x2", s.Text, s.Value, ok)
	}
	if s, _ := statOf(report, "Owned repos"); s.Collector != "repos" {
		t.Errorf("counters must carry the collector that produced them, got %q", s.Collector)
	}
	if len(report.Warnings) != 0 {
		t.Errorf("a complete listing needs no warning, got %v", report.Warnings)
	}
}

func TestReposFollowsEveryPage(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(reposPath).where("page", "2").reply(http.StatusOK, toJSON(t, []any{repoFixture("target/second", nil)}))
	gh.rest(reposPath).replyWith(http.StatusOK,
		linkNext("https://api.github.com/users/target/repos?type=all&sort=pushed&per_page=100&page=2"),
		toJSON(t, []any{repoFixture("target/first", nil)}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Repos{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got, want := repoNames(task.Report()), []string{"target/first", "target/second"}; !reflect.DeepEqual(got, want) {
		t.Errorf("inventory is %v, want both pages %v", got, want)
	}
}

func TestReposForksFollowTheOption(t *testing.T) {
	listing := func(t *testing.T) string {
		return toJSON(t, []any{
			repoFixture("target/app", nil),
			// The account's own fork: its own work often lives there.
			repoFixture("target/upstream-lib", map[string]any{"fork": true}),
			// A fork that belongs to somebody else, listed because the
			// account was given access to it.
			repoFixture("a-friend/their-fork", map[string]any{"fork": true}),
		})
	}

	t.Run("left out by default, and the report says how many", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest(reposPath).reply(http.StatusOK, listing(t))
		task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
		if err := runCollector(task, Repos{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if got, want := repoNames(report), []string{"target/app", "target/upstream-lib"}; !reflect.DeepEqual(got, want) {
			t.Errorf("inventory is %v, want %v", got, want)
		}
		if !hasWithheld(report, "repos", "left out 1 fork") {
			t.Errorf("a dropped fork must be counted in a warning, got %v", warningsOf(report, "repos"))
		}
		if s, _ := statOf(report, "Owned forks"); s.Value != 1 {
			t.Errorf("Owned forks = %d, want 1", s.Value)
		}
	})

	t.Run("kept when asked for", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest(reposPath).reply(http.StatusOK, listing(t))
		opts := DefaultOptions()
		opts.IncludeForks = true
		task := NewTask(tokenClient(t, gh), "target", opts)
		if err := runCollector(task, Repos{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if len(report.Repos) != 3 {
			t.Errorf("inventory is %v, want all three", repoNames(report))
		}
		if len(report.Warnings) != 0 {
			t.Errorf("nothing was left out, so nothing should be warned about: %v", report.Warnings)
		}
	})
}

func TestReposMaxReposCapIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(reposPath).reply(http.StatusOK, toJSON(t, []any{
		repoFixture("target/newest", nil),
		repoFixture("target/middle", nil),
		repoFixture("target/oldest", nil),
	}))
	opts := DefaultOptions()
	opts.MaxRepos = 2
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Repos{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	// The listing is newest pushed first, so the cap must keep the head.
	if got, want := repoNames(report), []string{"target/middle", "target/newest"}; !reflect.DeepEqual(got, want) {
		t.Errorf("inventory is %v, want the two most recently pushed %v", got, want)
	}
	if !hasGap(report, "repos", "truncated to 2") {
		t.Errorf("a capped inventory must say so, got %v", warningsOf(report, "repos"))
	}
}

// TestReposPageCapIsRecorded covers the cap when it falls exactly on a page
// boundary, which is every anonymous scan: Options.Anonymous sets MaxRepos to
// 100, one page.
func TestReposPageCapIsRecorded(t *testing.T) {
	page := make([]any, 0, 100)
	for i := 0; i < 100; i++ {
		page = append(page, repoFixture(fmt.Sprintf("target/repo-%03d", i), nil))
	}
	gh := newFakeGitHub(t)
	// GitHub announces a second page: the account owns more than 100.
	gh.rest(reposPath).replyWith(http.StatusOK,
		linkNext("https://api.github.com/users/target/repos?type=all&sort=pushed&per_page=100&page=2"),
		toJSON(t, page))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Repos{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(gh.requestsTo(reposPath)) != 1 {
		t.Errorf("the cap is one page, but %d were requested", len(gh.requestsTo(reposPath)))
	}
	if len(report.Repos) != 100 {
		t.Fatalf("inventory holds %d, want the 100 of the first page", len(report.Repos))
	}
	if len(gapsOf(report, "repos")) == 0 {
		t.Error("GitHub offered another page and the cap stopped the walk: the inventory is incomplete and no warning says so")
	}
}

func TestReposPrivateRepositoryNeverReachesTheReport(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(reposPath).reply(http.StatusOK, toJSON(t, []any{
		repoFixture("target/app", nil),
		repoFixture("target/payroll-internal", map[string]any{"private": true, "description": "salary bands"}),
	}))
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Repos{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Finish()

	if got, want := repoNames(report), []string{"target/app"}; !reflect.DeepEqual(got, want) {
		t.Errorf("inventory is %v, want only the public repository", got)
	}
	text := reportText(t, report)
	for _, secret := range []string{"payroll-internal", "salary bands"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q, from a private repository, appears in the report", secret)
		}
	}
	if !hasWithheld(report, "runner", "1 private") {
		t.Errorf("a dropped private repository must be counted in a warning, got %v", report.Warnings)
	}
}

func TestReposPrivateRepositoryStaysOutOfTheCounters(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(reposPath).reply(http.StatusOK, toJSON(t, []any{
		repoFixture("target/app", map[string]any{"stargazers_count": 5, "language": "Go"}),
		repoFixture("target/secret-one", map[string]any{"private": true, "stargazers_count": 1000, "language": "Rust"}),
		repoFixture("target/secret-two", map[string]any{"private": true, "language": "Rust"}),
	}))
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Repos{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Finish()

	if s, _ := statOf(report, "Owned repos"); s.Value != 1 {
		t.Errorf("Owned repos = %d, want 1: the count includes private repositories", s.Value)
	}
	if s, _ := statOf(report, "Total stars"); s.Value != 5 {
		t.Errorf("Total stars = %d, want 5: stars of a private repository were added", s.Value)
	}
	if s, _ := statOf(report, "Top language"); s.Text != "Go" {
		t.Errorf("Top language = %q, want Go: the answer was taken from private repositories", s.Text)
	}
}

// TestReposCollaboratorRepositoryIsNotOwned feeds the listing a repository
// whose owner is somebody else. The collector asks for type=all, which is
// owner plus member, so GitHub does answer with repositories the account was
// only added to.
func TestReposCollaboratorRepositoryIsNotOwned(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(reposPath).reply(http.StatusOK, toJSON(t, []any{
		repoFixture("target/app", map[string]any{"stargazers_count": 2}),
		repoFixture("a-friend/popular-project", map[string]any{"stargazers_count": 900}),
	}))
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Repos{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	for _, r := range report.Repos {
		if r.FullName != "a-friend/popular-project" {
			continue
		}
		if r.Owner != "a-friend" {
			t.Errorf("owner = %q, want a-friend", r.Owner)
		}
		if r.Relation == "owned" || strings.Contains(r.Prov.Note, "owned by the target") {
			t.Errorf("a repository owned by a-friend is reported as relation %q, %q", r.Relation, r.Prov.Note)
		}
	}
	if s, _ := statOf(report, "Owned repos"); s.Value != 1 {
		t.Errorf("Owned repos = %d, want 1", s.Value)
	}
	if s, _ := statOf(report, "Total stars"); s.Value != 2 {
		t.Errorf("Total stars = %d, want 2: 900 stars of another account's repository were credited to the target", s.Value)
	}
}

// TestReposKeepsTheOrganizationInventory pins the merge. Orgs runs first, so
// by the time Repos writes, the report already holds organization
// repositories, and the fork filter must not take them down.
func TestReposKeepsTheOrganizationInventory(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(reposPath).reply(http.StatusOK, toJSON(t, []any{
		repoFixture("target/app", nil),
		repoFixture("acme-corp/shared", map[string]any{"description": "from the owned listing"}),
	}))
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(
		model.Repo{FullName: "acme-corp/vendored-fork", Owner: "acme-corp", Name: "vendored-fork", Fork: true, Relation: "org"},
		model.Repo{FullName: "acme-corp/shared", Owner: "acme-corp", Name: "shared", Relation: "org", Description: "from the org listing"},
	)
	if err := runCollector(task, Repos{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	byName := map[string]model.Repo{}
	for _, r := range report.Repos {
		if _, dup := byName[r.FullName]; dup {
			t.Errorf("%s is listed twice", r.FullName)
		}
		byName[r.FullName] = r
	}
	if _, ok := byName["acme-corp/vendored-fork"]; !ok {
		t.Error("an organization's fork was removed by the fork filter, which is meant for the owned listing only")
	}
	if byName["acme-corp/shared"].Description != "from the owned listing" {
		t.Errorf("a repository in both listings must keep the owned record, got %q", byName["acme-corp/shared"].Description)
	}
	if hasWithheld(report, "repos", "left out") {
		t.Errorf("no fork was left out, yet the report says one was: %v", warningsOf(report, "repos"))
	}
}

func TestReposLanguageBreakdown(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(reposPath).reply(http.StatusOK, toJSON(t, []any{
		repoFixture("target/app", nil),
		repoFixture("target/broken", nil),
	}))
	gh.rest("/repos/target/app/languages").reply(http.StatusOK, `{"Go": 9000, "Shell": 120}`)
	gh.rest("/repos/target/broken/languages").reply(http.StatusNotFound, `{"message":"Not Found"}`)

	opts := DefaultOptions()
	opts.FetchLanguages = true
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Repos{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	for _, r := range report.Repos {
		switch r.FullName {
		case "target/app":
			if !reflect.DeepEqual(r.Languages, map[string]int{"Go": 9000, "Shell": 120}) {
				t.Errorf("languages = %v", r.Languages)
			}
		case "target/broken":
			if r.Languages != nil {
				t.Errorf("a failed breakdown must stay absent, got %v", r.Languages)
			}
		}
	}
	if !hasGap(report, "repos", "language breakdown missing for 1") {
		t.Errorf("a failed breakdown must be counted in a warning, got %v", warningsOf(report, "repos"))
	}
	if !hasNote(report, "repos", "2 extra core API calls") {
		t.Errorf("the quota spend must be stated, got %v", warningsOf(report, "repos"))
	}
}

func TestReposFailedListing(t *testing.T) {
	cases := map[string]struct {
		status int
		header http.Header
		body   string
	}{
		"server error": {status: http.StatusInternalServerError, body: `{"message":"Server Error"}`},
		"forbidden":    {status: http.StatusForbidden, body: `{"message":"API rate limit exceeded"}`, header: spentAllowance()},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(reposPath).replyWith(tc.status, tc.header, tc.body)

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			task.AddOrgs(model.Org{Login: "acme-corp", Membership: "public"})
			task.AddRepos(model.Repo{FullName: "acme-corp/platform", Relation: "org"})

			err := runCollector(task, Repos{})
			report := task.Report()

			if err == nil && len(gapsOf(report, "repos")) == 0 {
				t.Fatal("the listing failed and the report carries neither an error nor a warning: an empty inventory would read as an account with no repositories")
			}
			if len(gapsOf(report, "repos")) == 0 {
				t.Error("the failure did not reach report.Warnings")
			}
			if _, ok := statOf(report, "Owned repos"); ok {
				t.Error("a failed listing must not publish an owned repository count")
			}
			if got := repoNames(report); !reflect.DeepEqual(got, []string{"acme-corp/platform"}) {
				t.Errorf("what the orgs collector recorded was lost: %v", got)
			}
			if len(report.Orgs) != 1 {
				t.Errorf("organizations were lost: %v", report.Orgs)
			}
		})
	}
}

// TestReposLaterPageFailure covers a listing that breaks on its second page.
// The gap has to be recorded, and the page that was read has to survive:
// throwing away what arrived because something later did not loses more than
// the failure did.
func TestReposLaterPageFailure(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(reposPath).where("page", "2").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest(reposPath).replyWith(http.StatusOK,
		linkNext("https://api.github.com/users/target/repos?type=all&sort=pushed&per_page=100&page=2"),
		toJSON(t, []any{repoFixture("target/first", nil)}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	_ = runCollector(task, Repos{})
	report := task.Report()

	if len(gapsOf(report, "repos")) == 0 {
		t.Fatal("a page failed and nothing in report.Warnings records it")
	}
	if _, ok := statOf(report, "Owned repos"); ok && !hasGap(report, "repos", "incomplete") {
		t.Error("an owned repository count was published from a listing that broke off, with no word that it is incomplete")
	}
	if got := repoNames(report); !reflect.DeepEqual(got, []string{"target/first"}) {
		t.Errorf("repositories = %v, want the one from the page that was read", got)
	}
}
