package collect

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
)

const starredPath = "/users/target/starred"

// starFixture is one entry of GET /users/{u}/starred under the star media
// type: the repository wrapped together with the time the star was given.
func starFixture(repo, starredAt string, private bool) map[string]any {
	owner, _, _ := strings.Cut(repo, "/")
	return map[string]any{
		"starred_at": starredAt,
		"repo": map[string]any{
			"full_name":        repo,
			"private":          private,
			"language":         "Go",
			"stargazers_count": 77,
			"owner":            map[string]any{"login": owner},
		},
	}
}

// fullStarPage is 100 stars on public repositories, a full page.
func fullStarPage() []any {
	page := make([]any, 0, 100)
	for i := 0; i < 100; i++ {
		page = append(page, starFixture(fmt.Sprintf("acme-corp/repo-%03d", i), fmt.Sprintf("2026-10-%02dT%02d:00:00Z", 1+i/24, i%24), false))
	}
	return page
}

// starsFake is the fake GitHub of a test about the starred list alone. Once
// that list is read the collector reads the stars tab for the account's
// lists, so the tab is routed here and answers as it does for an account
// with none: an answer, which leaves no warning behind.
func starsFake(t *testing.T) *fakeGitHub {
	gh := newFakeGitHub(t)
	routeStarsTab(gh, "target", http.StatusOK, starsTab("target"))
	return gh
}

func starredRepos(report model.Report) []string {
	out := make([]string, 0, len(report.Starred))
	for _, s := range report.Starred {
		out = append(out, s.Repo)
	}
	return out
}

func TestStarsReadsDatedStars(t *testing.T) {
	gh := starsFake(t)
	gh.rest(starredPath).reply(http.StatusOK, toJSON(t, []any{
		starFixture("acme-corp/platform", "2026-11-02T10:00:00Z", false),
		starFixture("a-friend/side-project", "2026-11-05T10:00:00Z", false),
		starFixture("target/app", "2026-01-01T10:00:00Z", false),
		starFixture("acme-corp/unreleased-product", "2026-11-06T10:00:00Z", true),
	}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Stars{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if got, want := starredRepos(report), []string{"a-friend/side-project", "acme-corp/platform", "target/app"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("starred = %v, want %v (newest first, the private one left out)", got, want)
	}
	first := report.Starred[0]
	if first.Owner != "a-friend" || first.Language != "Go" || first.Stars != 77 || first.StarredAt.IsZero() {
		t.Errorf("star = %+v", first)
	}
	if strings.Contains(reportText(t, report), "unreleased-product") {
		t.Error("a starred private repository appears in the report")
	}
	if !hasWithheld(report, "stars", "1 starred private") {
		t.Errorf("a star left out must be counted, got %v", report.Warnings)
	}

	reqs := gh.requestsTo(starredPath)
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	// Without this media type GitHub leaves starred_at out and every date in
	// the section would be the zero time.
	if got := reqs[0].Header.Get("Accept"); got != ghclient.AcceptStar {
		t.Errorf("Accept = %q, want the star media type", got)
	}
	if reqs[0].param("sort") != "created" || reqs[0].param("direction") != "desc" {
		t.Errorf("the list must be newest first, asked as %q", reqs[0].URL.RawQuery)
	}
	if s, _ := statOf(report, "Starred repositories read"); s.Value != 3 {
		t.Errorf("Starred repositories read = %d, want 3", s.Value)
	}
	// The account's own repository is not somebody else's work.
	if s, _ := statOf(report, "Distinct owners starred"); s.Value != 2 {
		t.Errorf("Distinct owners starred = %d, want 2", s.Value)
	}
}

func TestStarsPageCapIsRecorded(t *testing.T) {
	gh := starsFake(t)
	gh.rest(starredPath).replyWith(http.StatusOK,
		linkNext("https://api.github.com/user/1/starred?sort=created&direction=desc&per_page=100&page=2"),
		toJSON(t, fullStarPage()))

	opts := DefaultOptions()
	opts.StarPages = 1
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Stars{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Starred) != 100 {
		t.Fatalf("starred = %d, want the one page read", len(report.Starred))
	}
	if !hasGap(report, "stars", "older stars are not in this report") {
		t.Errorf("a capped list must say so, got %v", report.Warnings)
	}
}

// TestStarsPageCapWithARowLeftOutIsRecorded is the same full page with one
// star on a private repository in it.
func TestStarsPageCapWithARowLeftOutIsRecorded(t *testing.T) {
	page := fullStarPage()
	page[40] = starFixture("acme-corp/unreleased-product", "2026-10-02T16:30:00Z", true)
	gh := starsFake(t)
	gh.rest(starredPath).replyWith(http.StatusOK,
		linkNext("https://api.github.com/user/1/starred?sort=created&direction=desc&per_page=100&page=2"),
		toJSON(t, page))

	opts := DefaultOptions()
	opts.StarPages = 1
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Stars{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Starred) != 99 {
		t.Fatalf("starred = %d, want 99", len(report.Starred))
	}
	if !hasGap(report, "stars", "older stars are not in this report") {
		t.Errorf("GitHub offered another page and the cap stopped the walk, yet nothing says older stars are missing: %v", report.Warnings)
	}
}

func TestStarsNotReadIsSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.StarPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Stars{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(gh.requests()) != 0 {
		t.Errorf("nothing should be asked, got %d request(s)", len(gh.requests()))
	}
	if !hasGap(task.Report(), "stars", "not read") {
		t.Errorf("a skipped collector must say so, got %v", task.Report().Warnings)
	}
}

func TestStarsFailedListing(t *testing.T) {
	cases := map[string]struct {
		status int
		header http.Header
	}{
		"server error": {status: http.StatusInternalServerError},
		"forbidden":    {status: http.StatusForbidden, header: spentAllowance()},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := starsFake(t)
			gh.rest(starredPath).replyWith(tc.status, tc.header, `{"message":"no"}`)

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			task.SetStarred([]model.Star{{Repo: "acme-corp/platform"}})
			task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})

			_ = runCollector(task, Stars{})
			report := task.Report()

			if len(gapsOf(report, "stars")) == 0 {
				t.Error("the listing failed and nothing in report.Warnings records it")
			}
			if _, ok := statOf(report, "Starred repositories read"); ok {
				t.Error("a star count was published although the listing never answered")
			}
			if len(report.Starred) != 1 || len(report.Repos) != 1 {
				t.Error("what was already in the report was lost")
			}
		})
	}
}

func TestStarsLaterPageFailureKeepsWhatWasRead(t *testing.T) {
	gh := starsFake(t)
	gh.rest(starredPath).where("page", "2").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest(starredPath).replyWith(http.StatusOK,
		linkNext("https://api.github.com/users/target/starred?sort=created&direction=desc&per_page=100&page=2"),
		toJSON(t, fullStarPage()))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Stars{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Starred) != 100 {
		t.Errorf("starred = %d: the page read before the failure must be kept", len(report.Starred))
	}
	if !hasGap(report, "stars", "may be short") {
		t.Errorf("a list that broke off must say so, got %v", report.Warnings)
	}
}
