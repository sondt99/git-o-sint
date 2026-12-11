package collect

import (
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

const commitSearchPath = "/search/commits"

// searchCeilingBody is what GitHub answers past result 1000, with HTTP 422.
const searchCeilingBody = `{"message":"Only the first 1000 search results are available","documentation_url":"https://docs.github.com/v3/search/"}`

// commitHit is one result of GET /search/commits. The zero value of every
// optional field is the ordinary case: a commit by the target, in a public
// repository that is not a fork and belongs to a user account.
type commitHit struct {
	SHA  string
	Repo string
	// Date is the author date exactly as git recorded it, offset included.
	Date      string
	Fork      bool
	Private   bool
	OwnerType string
	// Linked is the account GitHub linked the commit to. Empty means target.
	Linked  string
	Email   string
	Message string
}

func (h commitHit) fixture() map[string]any {
	owner, _, _ := strings.Cut(h.Repo, "/")
	or := func(v, fallback string) string {
		if v == "" {
			return fallback
		}
		return v
	}
	return map[string]any{
		"sha":      h.SHA,
		"html_url": "https://github.com/" + h.Repo + "/commit/" + h.SHA,
		"commit": map[string]any{
			"message":   or(h.Message, "change "+h.SHA),
			"author":    map[string]any{"name": "Target Person", "email": or(h.Email, "user@example.com"), "date": h.Date},
			"committer": map[string]any{"name": "Target Person", "email": or(h.Email, "user@example.com"), "date": h.Date},
		},
		"author": map[string]any{"login": or(h.Linked, "target")},
		"repository": map[string]any{
			"full_name": h.Repo,
			"fork":      h.Fork,
			"private":   h.Private,
			"owner":     map[string]any{"login": owner, "type": or(h.OwnerType, "User")},
		},
	}
}

// commitSearchPage is the envelope of one search page.
func commitSearchPage(t testing.TB, total int, hits ...commitHit) string {
	items := make([]any, 0, len(hits))
	for _, h := range hits {
		items = append(items, h.fixture())
	}
	return toJSON(t, map[string]any{"total_count": total, "incomplete_results": false, "items": items})
}

// fullCommitPage is 100 distinct commits in one repository, a full page.
func fullCommitPage(prefix, repo string) []commitHit {
	hits := make([]commitHit, 0, 100)
	for i := 0; i < 100; i++ {
		hits = append(hits, commitHit{
			SHA:  fmt.Sprintf("%s%03d", prefix, i),
			Repo: repo,
			Date: fmt.Sprintf("2026-10-%02dT%02d:00:00Z", 1+i/24, i%24),
		})
	}
	return hits
}

// sampleOptions is a scan with a token and Deep off, which reads commits
// through the search sample alone.
func sampleOptions() Options {
	opts := DefaultOptions()
	opts.Deep = false
	return opts
}

func commitSHAs(report model.Report) []string {
	out := make([]string, 0, len(report.Commits))
	for _, c := range report.Commits {
		out = append(out, c.SHA)
	}
	sort.Strings(out)
	return out
}

func TestCommitSampleAsksForPublicOnly(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, 1,
		commitHit{SHA: "a1", Repo: "target/app", Date: "2026-11-02T10:00:00Z"}))

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}

	reqs := gh.requests()
	if len(reqs) != 1 || reqs[0].URL.Path != commitSearchPath {
		t.Fatalf("expected exactly one commit search, got %d request(s)", len(reqs))
	}
	q := reqs[0].param("q")
	// Search answers relative to the caller, so without is:public a token
	// with the repo scope is handed commits from private repositories.
	if !strings.Contains(q, "is:public") || !strings.Contains(q, "author:target") {
		t.Errorf("the commit search was %q, want author:target and is:public", q)
	}
	if reqs[0].param("sort") != "author-date" || reqs[0].param("order") != "desc" || reqs[0].param("per_page") != "100" {
		t.Errorf("the sample must be the newest commits, 100 a page, asked as %q", reqs[0].URL.RawQuery)
	}
}

func TestCommitSampleReadsPagesUntilAShortOne(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).where("page", "1").reply(http.StatusOK, commitSearchPage(t, 130, fullCommitPage("a", "target/app")...))
	gh.rest(commitSearchPath).where("page", "2").reply(http.StatusOK, commitSearchPage(t, 130, fullCommitPage("b", "target/app")[:30]...))
	// No route for page 3: a short page ends the walk.

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Commits) != 130 {
		t.Fatalf("commits = %d, want 130", len(report.Commits))
	}
	if s, ok := statOf(report, "Public commits attributed by GitHub"); !ok || s.Value != 130 {
		t.Errorf("total = %d (present %v), want 130", s.Value, ok)
	}
	if s, ok := statOf(report, "Commits read in detail"); !ok || s.Value != 130 {
		t.Errorf("read in detail = %d (present %v), want 130", s.Value, ok)
	}
	// Everything GitHub counted was read, so this is not a sample.
	if hasGap(report, "commits", "sample") {
		t.Errorf("a complete read was described as a sample: %v", warningsOf(report, "commits"))
	}
	for i := 1; i < len(report.Commits); i++ {
		if report.Commits[i].AuthoredAt.After(report.Commits[i-1].AuthoredAt) {
			t.Fatal("commits are not newest first")
		}
	}
}

func TestCommitSampleCountsOneHashOnce(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, 3,
		commitHit{SHA: "a1", Repo: "target/app", Date: "2026-11-02T10:00:00Z"},
		commitHit{SHA: "a1", Repo: "a-friend/app", Date: "2026-11-02T10:00:00Z", Fork: true},
		commitHit{SHA: "a1", Repo: "octocat/app", Date: "2026-11-02T10:00:00Z", Fork: true},
	))

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Commits) != 1 {
		t.Fatalf("one commit seen in three repositories is one commit, got %d", len(report.Commits))
	}
	if report.Commits[0].Repo != "target/app" {
		t.Errorf("the commit is filed under %q, want the repository it was written in", report.Commits[0].Repo)
	}
	if s, _ := statOf(report, "Commits read in detail"); s.Value != 1 {
		t.Errorf("Commits read in detail = %d, want 1", s.Value)
	}
	// Search counts sightings, so its total is 3 and the report must say
	// that only part of it is unique work.
	if !hasGap(report, "commits", "newest 1 of 3") {
		t.Errorf("the gap between sightings and commits must be stated, got %v", warningsOf(report, "commits"))
	}
}

// TestCommitSampleFilesACommitUnderItsBestHome pins where a commit seen in
// several repositories is filed: the target's own repository that is not a
// fork, then somebody else's (the upstream), then the target's own fork, and
// a stranger's fork only when nothing else carries it. Search is free to
// return the copies in any order, so the answer must not depend on it.
func TestCommitSampleFilesACommitUnderItsBestHome(t *testing.T) {
	const date = "2026-11-02T10:00:00Z"
	strangerFork := commitHit{SHA: "a1", Repo: "a-friend/app", Date: date, Fork: true}
	ownSource := commitHit{SHA: "a1", Repo: "target/app", Date: date}
	ownFork := commitHit{SHA: "a1", Repo: "target/platform", Date: date, Fork: true}
	upstream := commitHit{SHA: "a1", Repo: "acme-corp/platform", Date: date, OwnerType: "Organization"}
	otherFork := commitHit{SHA: "a1", Repo: "octocat/app", Date: date, Fork: true}

	cases := map[string]struct {
		hits []commitHit
		want string
	}{
		"stranger's fork first, own repository second": {[]commitHit{strangerFork, ownSource}, "target/app"},
		"own repository first, stranger's fork second": {[]commitHit{ownSource, strangerFork}, "target/app"},
		"own fork first, upstream second":              {[]commitHit{ownFork, upstream}, "acme-corp/platform"},
		"upstream first, own fork second":              {[]commitHit{upstream, ownFork}, "acme-corp/platform"},
		"stranger's fork first, own fork second":       {[]commitHit{strangerFork, ownFork}, "target/platform"},
		// Two homes of the same kind: the name decides, whichever came first.
		"two strangers' forks":           {[]commitHit{otherFork, strangerFork}, "a-friend/app"},
		"two strangers' forks, reversed": {[]commitHit{strangerFork, otherFork}, "a-friend/app"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, len(tc.hits), tc.hits...))

			task := NewTask(tokenClient(t, gh), "target", sampleOptions())
			if err := runCollector(task, Commits{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if len(report.Commits) != 1 {
				t.Fatalf("commits = %d, want 1", len(report.Commits))
			}
			if got := report.Commits[0].Repo; got != tc.want {
				t.Errorf("the commit is filed under %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCommitSampleKnowsAForkWhateverItsSpelling starts from a report that
// already holds a commit in the target's own fork, whose name has capitals,
// as a resumed scan does. Search then finds the same commit upstream. The
// inventory indexes fork flags in lower case: looked up as spelled, the fork
// read as the target's own source repository and kept the commit.
func TestCommitSampleKnowsAForkWhateverItsSpelling(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, 1,
		commitHit{SHA: "a1", Repo: "acme-corp/lib", Date: "2026-11-02T10:00:00Z", OwnerType: "Organization"}))

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	task.AddRepos(model.Repo{FullName: "Target/Forked-Lib", Owner: "Target", Name: "Forked-Lib", Fork: true, Relation: "owned"})
	task.AddCommits(model.Commit{SHA: "a1", Repo: "Target/Forked-Lib"})
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Commits) != 1 {
		t.Fatalf("commits = %v, want a1 once", commitSHAs(report))
	}
	if got := report.Commits[0].Repo; got != "acme-corp/lib" {
		t.Errorf("the commit is filed under %q: the target's fork was taken for its source repository, so the upstream lost", got)
	}
}

// TestCommitSampleZoneCounterCountsCommits checks the "Commits made at"
// counter against a commit that fork copies make search return three times.
func TestCommitSampleZoneCounterCountsCommits(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, 3,
		commitHit{SHA: "a1", Repo: "target/app", Date: "2026-11-02T21:15:00+07:00"},
		commitHit{SHA: "a1", Repo: "a-friend/app", Date: "2026-11-02T21:15:00+07:00", Fork: true},
		commitHit{SHA: "a1", Repo: "octocat/app", Date: "2026-11-02T21:15:00+07:00", Fork: true},
	))

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	read, _ := statOf(report, "Commits read in detail")
	zone, ok := statOf(report, "Commits made at")
	if !ok || zone.Text != "UTC+07:00" {
		t.Fatalf("zone counter = %+v (present %v)", zone, ok)
	}
	if zone.Value != read.Value {
		t.Errorf("%d commits were made at %s according to the report, which read %d commit(s) in detail", zone.Value, zone.Text, read.Value)
	}
}

func TestCommitSamplePrivateRepositoryIsDropped(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, 2,
		commitHit{SHA: "a1", Repo: "target/app", Date: "2026-11-02T10:00:00Z"},
		commitHit{SHA: "5ec2e7", Repo: "acme-corp/acquisition-secret", Date: "2026-11-03T10:00:00Z", Private: true,
			OwnerType: "Organization", Email: "hidden@example.com", Message: "confidential plan"},
	))

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	MergeInferredOrgs(task)
	report := task.Finish()

	if got := commitSHAs(report); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Errorf("commits = %v, want only the public one", got)
	}
	text := reportText(t, report)
	for _, secret := range []string{"acquisition-secret", "acme-corp", "hidden@example.com", "confidential plan", "5ec2e7"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q, from a commit in a private repository, appears in the report", secret)
		}
	}
}

// TestCommitSampleKeepsTheAuthorOffset pins a finding the report states
// outright: the UTC offset the author's machine wrote into each commit.
func TestCommitSampleKeepsTheAuthorOffset(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, 4,
		commitHit{SHA: "a1", Repo: "target/app", Date: "2026-11-02T21:15:00+07:00"},
		commitHit{SHA: "a2", Repo: "target/app", Date: "2026-11-01T08:30:00+07:00"},
		commitHit{SHA: "a3", Repo: "target/app", Date: "2026-10-30T12:00:00Z"},
		commitHit{SHA: "a4", Repo: "target/app", Date: "2026-10-29T23:45:00-03:30"},
	))

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	wantOffset := map[string]int{"a1": 7 * 3600, "a2": 7 * 3600, "a3": 0, "a4": -(3*3600 + 1800)}
	for _, c := range report.Commits {
		if _, off := c.AuthoredAt.Zone(); off != wantOffset[c.SHA] {
			t.Errorf("%s: author offset is %d seconds, want %d: the offset was normalised away", c.SHA, off, wantOffset[c.SHA])
		}
	}
	// The offset has to survive serialisation too, or the saved report and
	// the web UI lose what the in memory report still holds.
	if text := reportText(t, report); !strings.Contains(text, `"authored_at":"2026-11-02T21:15:00+07:00"`) {
		t.Error("the serialised report does not carry the author date with its +07:00 offset")
	}

	var zones []model.Stat
	for _, s := range report.Stats {
		if s.Label == "Commits made at" {
			zones = append(zones, s)
		}
	}
	if len(zones) != 3 {
		t.Fatalf("zone counters = %+v, want three", zones)
	}
	if zones[0].Text != "UTC+07:00" || zones[0].Value != 2 {
		t.Errorf("the most used offset is reported as %s x%d, want UTC+07:00 x2", zones[0].Text, zones[0].Value)
	}
	got := map[string]int{}
	for _, z := range zones {
		got[z.Text] = z.Value
	}
	if got["UTC+00:00"] != 1 || got["UTC-03:30"] != 1 {
		t.Errorf("zone counters = %v", got)
	}
}

func TestCommitSampleRecordsWhereTheAccountWorks(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, 5,
		commitHit{SHA: "a1", Repo: "target/app", Date: "2026-11-02T10:00:00Z"},
		commitHit{SHA: "a2", Repo: "target/app", Date: "2025-06-01T10:00:00Z"},
		commitHit{SHA: "b1", Repo: "acme-corp/platform", Date: "2026-11-01T10:00:00Z", OwnerType: "Organization",
			Message: "fix the build\n\nCo-authored-by: A Friend <a-friend@example.com>"},
		commitHit{SHA: "c1", Repo: "a-friend/side-project", Date: "2026-10-01T10:00:00Z"},
		commitHit{SHA: "d1", Repo: "octocat/fork-of-something", Date: "2026-09-01T10:00:00Z", Fork: true},
	))

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	type row struct {
		repo string
		year int
	}
	rows := map[row]model.RepoContribution{}
	for _, rc := range report.RepoContribs {
		rows[row{rc.Repo, rc.Year}] = rc
	}
	if len(rows) != 5 {
		t.Fatalf("contribution rows = %+v, want one per repository and year", report.RepoContribs)
	}
	if r := rows[row{"target/app", 2026}]; r.Commits != 1 || !r.Owned {
		t.Errorf("target/app 2026 = %+v", r)
	}
	if r := rows[row{"target/app", 2025}]; r.Commits != 1 {
		t.Errorf("target/app 2025 = %+v", r)
	}
	if r := rows[row{"acme-corp/platform", 2026}]; r.OwnerType != "Organization" || r.Owned {
		t.Errorf("acme-corp/platform = %+v, want an organization the target does not own", r)
	}
	if r := rows[row{"a-friend/side-project", 2026}]; r.OwnerType != "User" {
		t.Errorf("a-friend/side-project = %+v, want a personal account", r)
	}
	if r := rows[row{"octocat/fork-of-something", 2026}]; !r.IsFork {
		t.Errorf("octocat/fork-of-something = %+v, want it flagged as a fork", r)
	}
	for _, rc := range report.RepoContribs {
		if !strings.Contains(rc.Prov.Note, "floor") {
			t.Errorf("a count taken from a sample must say it is a floor, got %q", rc.Prov.Note)
		}
	}

	// Repositories the target does not own are added to the inventory by name
	// only. Their stars and dates were never fetched, so they are Partial.
	got := map[string]model.Repo{}
	for _, r := range report.Repos {
		got[r.FullName] = r
	}
	if len(got) != 2 {
		t.Fatalf("inventory = %v, want the two foreign repositories that are not forks", repoNames(report))
	}
	for _, name := range []string{"acme-corp/platform", "a-friend/side-project"} {
		r, ok := got[name]
		if !ok || !r.Partial || r.Relation != "contributed" {
			t.Errorf("%s = %+v (present %v), want a partial, contributed record", name, r, ok)
		}
		if r.Watchers != nil || r.OpenIssues != nil {
			t.Errorf("%s reports counters that were never fetched", name)
		}
	}

	for _, c := range report.Commits {
		if c.SHA == "b1" && !reflect.DeepEqual(c.CoAuthors, []string{"A Friend <a-friend@example.com>"}) {
			t.Errorf("co-author trailer was lost: %v", c.CoAuthors)
		}
		if c.AuthorLogin != "target" || c.AuthorEmail != "user@example.com" {
			t.Errorf("%s: login %q, address %q", c.SHA, c.AuthorLogin, c.AuthorEmail)
		}
	}

	// The scan runner joins these rows into inferred organizations.
	MergeInferredOrgs(task)
	var inferred []string
	for _, o := range task.Report().Orgs {
		inferred = append(inferred, o.Login)
	}
	if !reflect.DeepEqual(inferred, []string{"acme-corp"}) {
		t.Errorf("inferred organizations = %v, want only acme-corp: a personal account and a fork owner are not organizations", inferred)
	}
}

func TestCommitSampleLeavesExistingContributionRowsAlone(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, 1,
		commitHit{SHA: "b1", Repo: "acme-corp/platform", Date: "2026-11-01T10:00:00Z", OwnerType: "Organization"}))

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	// The GraphQL calendar already gave the yearly total for this repository.
	task.AddRepoContribs(model.RepoContribution{Repo: "acme-corp/platform", Year: 2026, Commits: 40})
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.RepoContribs) != 1 || report.RepoContribs[0].Commits != 40 {
		t.Errorf("a sampled floor was added next to a yearly total: %+v", report.RepoContribs)
	}
}

func TestCommitSampleIgnoresAnotherAccount(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, 2,
		commitHit{SHA: "a1", Repo: "target/app", Date: "2026-11-02T10:00:00Z"},
		commitHit{SHA: "z9", Repo: "octocat/hello", Date: "2026-11-02T11:00:00Z", Linked: "octocat"},
	))

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if got := commitSHAs(report); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Errorf("commits = %v: a commit GitHub links to another account was attributed to the target", got)
	}
	if !hasNote(report, "commits", "ignored 1 search result") {
		t.Errorf("a dropped result must be counted in a warning, got %v", warningsOf(report, "commits"))
	}
}

func TestCommitSampleSearchCeiling(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).where("page", "1").reply(http.StatusOK, commitSearchPage(t, 1500, fullCommitPage("a", "target/app")...))
	gh.rest(commitSearchPath).where("page", "2").reply(http.StatusUnprocessableEntity, searchCeilingBody)

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Commits) != 100 {
		t.Errorf("commits = %d: the page read before the ceiling must be kept", len(report.Commits))
	}
	if len(gh.requestsTo(commitSearchPath)) != 2 {
		t.Errorf("the ceiling is final and must not be retried or paged past, got %d requests", len(gh.requestsTo(commitSearchPath)))
	}
	if !hasGap(report, "commits", "newest 100 of 1500") {
		t.Errorf("a history cut off by the ceiling must say how much is missing, got %v", warningsOf(report, "commits"))
	}
	if s, _ := statOf(report, "Public commits attributed by GitHub"); s.Value != 1500 {
		t.Errorf("total = %d, want the 1500 GitHub reported", s.Value)
	}
}

func TestCommitSampleSpentSearchAllowance(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).where("page", "1").reply(http.StatusOK, commitSearchPage(t, 900, fullCommitPage("a", "target/app")...))
	gh.rest(commitSearchPath).where("page", "2").replyWith(http.StatusForbidden, spentAllowance(),
		`{"message":"API rate limit exceeded"}`)

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Commits) != 100 {
		t.Errorf("commits = %d: the page read before the allowance ran out must be kept", len(report.Commits))
	}
	if !hasGap(report, "commits", "search allowance ran out after 1 page") {
		t.Errorf("a sample cut short by the rate limit must say so, got %v", warningsOf(report, "commits"))
	}
	if !hasGap(report, "commits", "newest 100 of 900") {
		t.Errorf("the report must say how much is missing, got %v", warningsOf(report, "commits"))
	}
}

func TestCommitSampleFailedSearch(t *testing.T) {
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
			gh.rest(commitSearchPath).replyWith(tc.status, tc.header, `{"message":"no"}`)

			task := NewTask(tokenClient(t, gh), "target", sampleOptions())
			task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
			task.AddCommits(model.Commit{SHA: "kept", Repo: "target/app"})

			_ = runCollector(task, Commits{})
			report := task.Report()

			if len(gapsOf(report, "commits")) == 0 {
				t.Error("the search failed and nothing in report.Warnings records it")
			}
			if got := commitSHAs(report); !reflect.DeepEqual(got, []string{"kept"}) {
				t.Errorf("commits already in the report were lost: %v", got)
			}
			if len(report.Repos) != 1 {
				t.Error("the inventory was lost")
			}
		})
	}
}

func TestCommitSampleFailedSearchIsNotAnEmptyAnswer(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	_ = runCollector(task, Commits{})
	report := task.Report()

	if !hasGap(report, "commits", "page 1 failed") {
		t.Fatalf("the failure was not recorded: %v", report.Warnings)
	}
	if hasWarning(report, "commits", "returned nothing") {
		t.Errorf("the search failed, it did not return nothing: %v", warningsOf(report, "commits"))
	}
}

func TestCommitSampleFailedSearchPublishesNoTotal(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	// A resumed or repeated step starts from a report that holds commits.
	task.AddCommits(model.Commit{SHA: "kept", Repo: "target/app"})
	_ = runCollector(task, Commits{})

	if s, ok := statOf(task.Report(), "Public commits attributed by GitHub"); ok {
		t.Errorf("the search never answered, yet the report states %d as %q", s.Value, s.Note)
	}
}

func TestCommitsNotCollectedIsSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := sampleOptions()
	opts.CommitSearchPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(gh.requests()) != 0 {
		t.Errorf("nothing should be asked, got %d request(s)", len(gh.requests()))
	}
	// An empty commits section must never read as "wrote no code".
	if !hasGap(task.Report(), "commits", "not collected") {
		t.Errorf("a skipped collector must say so, got %v", task.Report().Warnings)
	}
}

func TestCommitsAnonymousScanSamplesThroughSearch(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, 1,
		commitHit{SHA: "a1", Repo: "target/app", Date: "2026-11-02T10:00:00Z"}))

	// Deep stays on in the options on purpose: with no token the collector
	// itself must refuse the per repository walk, whatever it was asked.
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	for _, r := range gh.requests() {
		if r.URL.Path != commitSearchPath {
			t.Errorf("an anonymous scan asked for %s: the walk costs core requests it does not have", r.URL)
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("an anonymous request carried an Authorization header")
		}
	}
	if len(task.Report().Commits) != 1 {
		t.Errorf("commits = %d, want 1", len(task.Report().Commits))
	}
}

// walkCommit is one entry of GET /repos/{full}/commits. This endpoint, unlike
// search, rewrites dates to UTC and carries the signature verdict.
type walkCommit struct {
	SHA      string
	Date     string
	Verified bool
	Message  string
	// Unlinked is true for a commit whose address matches no account.
	Unlinked bool
}

func walkCommits(t testing.TB, repo string, commits ...walkCommit) string {
	items := make([]any, 0, len(commits))
	for _, c := range commits {
		msg := c.Message
		if msg == "" {
			msg = "change " + c.SHA
		}
		var linked any
		if !c.Unlinked {
			linked = map[string]any{"login": "target"}
		}
		items = append(items, map[string]any{
			"sha":      c.SHA,
			"html_url": "https://github.com/" + repo + "/commit/" + c.SHA,
			"commit": map[string]any{
				"message":      msg,
				"author":       map[string]any{"name": "Target Person", "email": "user@example.com", "date": c.Date},
				"committer":    map[string]any{"date": c.Date},
				"verification": map[string]any{"verified": c.Verified},
			},
			"author": linked,
		})
	}
	return toJSON(t, items)
}

// walkOptions is a full scan with a token, with the search sample turned off
// so that a test reads the per repository walk on its own.
func walkOptions() Options {
	opts := DefaultOptions()
	opts.CommitSearchPages = 0
	return opts
}

func TestCommitWalkReadsEachRepository(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/repos/target/app/commits").reply(http.StatusOK, walkCommits(t, "target/app",
		walkCommit{SHA: "a1", Date: "2026-11-02T14:15:00Z", Verified: true},
		walkCommit{SHA: "a2", Date: "2026-11-01T09:00:00Z", Unlinked: true,
			Message: "pair on the parser\n\nCo-authored-by: A Friend <a-friend@example.com>"},
	))
	gh.rest("/repos/acme-corp/platform/commits").reply(http.StatusOK, walkCommits(t, "acme-corp/platform",
		walkCommit{SHA: "b1", Date: "2026-10-20T09:00:00Z"}))

	task := NewTask(tokenClient(t, gh), "target", walkOptions())
	task.AddRepoContribs(
		model.RepoContribution{Repo: "target/app", Year: 2026, Commits: 5, Owned: true},
		model.RepoContribution{Repo: "acme-corp/platform", Year: 2026, Commits: 9},
	)
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if got := commitSHAs(report); !reflect.DeepEqual(got, []string{"a1", "a2", "b1"}) {
		t.Fatalf("commits = %v", got)
	}
	by := map[string]model.Commit{}
	for _, c := range report.Commits {
		by[c.SHA] = c
	}
	if !by["a1"].Signed() || by["a1"].AuthorLogin != "target" || by["a1"].Repo != "target/app" {
		t.Errorf("a1 = %+v", by["a1"])
	}
	// The linked account and the git trailer are separate facts: a commit
	// whose address matched no account must not be given a login.
	if by["a2"].AuthorLogin != "" || by["a2"].AuthorEmail != "user@example.com" {
		t.Errorf("a2 = login %q, address %q, want no login and the trailer address", by["a2"].AuthorLogin, by["a2"].AuthorEmail)
	}
	if !reflect.DeepEqual(by["a2"].CoAuthors, []string{"A Friend <a-friend@example.com>"}) {
		t.Errorf("co-author trailer was lost: %v", by["a2"].CoAuthors)
	}
	for _, path := range []string{"/repos/target/app/commits", "/repos/acme-corp/platform/commits"} {
		reqs := gh.requestsTo(path)
		if len(reqs) != 1 || reqs[0].param("author") != "target" || reqs[0].param("per_page") != "100" {
			t.Errorf("%s was asked %d time(s), want once with author=target", path, len(reqs))
		}
	}
	if s, _ := statOf(report, "unique authored commits"); s.Value != 3 {
		t.Errorf("unique authored commits = %d, want 3", s.Value)
	}
	if s, _ := statOf(report, "fork reach (sightings)"); s.Value != 3 {
		t.Errorf("sightings = %d, want 3", s.Value)
	}
}

func TestCommitWalkCountsOneHashOnce(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/repos/target/app/commits").reply(http.StatusOK, walkCommits(t, "target/app",
		walkCommit{SHA: "a1", Date: "2026-11-02T14:15:00Z"}))
	gh.rest("/repos/target/app-experiments/commits").reply(http.StatusOK, walkCommits(t, "target/app-experiments",
		walkCommit{SHA: "a1", Date: "2026-11-02T14:15:00Z"},
		walkCommit{SHA: "e1", Date: "2026-11-03T14:15:00Z"}))

	task := NewTask(tokenClient(t, gh), "target", walkOptions())
	task.AddRepos(
		model.Repo{FullName: "target/app", Relation: "owned", Stars: 3},
		model.Repo{FullName: "target/app-experiments", Relation: "owned", Fork: true},
	)
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if got := commitSHAs(report); !reflect.DeepEqual(got, []string{"a1", "e1"}) {
		t.Fatalf("commits = %v, want a1 once and e1", got)
	}
	for _, c := range report.Commits {
		if c.SHA == "a1" && c.Repo != "target/app" {
			t.Errorf("a1 is filed under %q, want the repository that is not a fork", c.Repo)
		}
	}
	if s, _ := statOf(report, "unique authored commits"); s.Value != 2 {
		t.Errorf("unique authored commits = %d, want 2", s.Value)
	}
	// The two numbers must never be read as the same thing.
	if s, _ := statOf(report, "fork reach (sightings)"); s.Value != 3 {
		t.Errorf("sightings = %d, want 3", s.Value)
	}
}

func TestCommitWalkRepositoryCapIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/repos/acme-corp/platform/commits").reply(http.StatusOK, walkCommits(t, "acme-corp/platform",
		walkCommit{SHA: "b1", Date: "2026-10-20T09:00:00Z"}))
	// No route for target/app: the cap must keep the walk away from it.

	opts := walkOptions()
	opts.CommitRepos = 1
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddRepoContribs(
		model.RepoContribution{Repo: "target/app", Year: 2026, Commits: 5},
		model.RepoContribution{Repo: "acme-corp/platform", Year: 2025, Commits: 4},
		model.RepoContribution{Repo: "acme-corp/platform", Year: 2026, Commits: 5},
	)
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if !hasGap(report, "commits", "1 others were not walked") {
		t.Errorf("repositories left out by the cap must be counted in a warning, got %v", warningsOf(report, "commits"))
	}
}

func TestCommitWalkPerRepositoryCapIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/repos/target/app/commits").reply(http.StatusOK, walkCommits(t, "target/app",
		walkCommit{SHA: "a3", Date: "2026-11-03T09:00:00Z"},
		walkCommit{SHA: "a2", Date: "2026-11-02T09:00:00Z"},
		walkCommit{SHA: "a1", Date: "2026-11-01T09:00:00Z"}))

	opts := walkOptions()
	opts.CommitsPerRepo = 2
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if got := commitSHAs(report); !reflect.DeepEqual(got, []string{"a2", "a3"}) {
		t.Errorf("commits = %v, want the two newest", got)
	}
	if !hasGap(report, "commits", "only the newest 2 were read") {
		t.Errorf("a capped history must say so, got %v", warningsOf(report, "commits"))
	}
}

// TestCommitWalkPageCapIsRecorded is the per repository cap at its default
// kind of value, a multiple of the page size (the default is 300).
func TestCommitWalkPageCapIsRecorded(t *testing.T) {
	page := make([]walkCommit, 0, 100)
	for i := 0; i < 100; i++ {
		page = append(page, walkCommit{SHA: fmt.Sprintf("a%03d", i), Date: fmt.Sprintf("2026-10-%02dT%02d:00:00Z", 1+i/24, i%24)})
	}
	gh := newFakeGitHub(t)
	// GitHub announces a second page: the account has more commits here.
	gh.rest("/repos/target/app/commits").replyWith(http.StatusOK,
		linkNext("https://api.github.com/repositories/1/commits?author=target&per_page=100&page=2"),
		walkCommits(t, "target/app", page...))

	opts := walkOptions()
	opts.CommitsPerRepo = 100
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Commits) != 100 {
		t.Fatalf("commits = %d, want the 100 of the first page", len(report.Commits))
	}
	if len(gapsOf(report, "commits")) == 0 {
		t.Error("GitHub offered another page and the cap stopped the walk: older commits were not read and no warning says so")
	}
}

func TestCommitWalkOneRepositoryFailing(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/repos/target/app/commits").reply(http.StatusOK, walkCommits(t, "target/app",
		walkCommit{SHA: "a1", Date: "2026-11-02T14:15:00Z"}))
	// 409 is what GitHub answers for a repository with no commits at all.
	gh.rest("/repos/target/empty/commits").reply(http.StatusConflict, `{"message":"Git Repository is empty."}`)
	gh.rest("/repos/target/broken/commits").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)

	task := NewTask(tokenClient(t, gh), "target", walkOptions())
	task.AddRepos(
		model.Repo{FullName: "target/app", Relation: "owned"},
		model.Repo{FullName: "target/empty", Relation: "owned"},
		model.Repo{FullName: "target/broken", Relation: "owned"},
	)
	task.AddCommits(model.Commit{SHA: "kept", Repo: "target/app"})
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if got := commitSHAs(report); !reflect.DeepEqual(got, []string{"a1", "kept"}) {
		t.Errorf("commits = %v, want the working repository's commit and the one already in the report", got)
	}
	for _, repo := range []string{"target/empty", "target/broken"} {
		if !hasGap(report, "commits", "commits for "+repo+" failed") {
			t.Errorf("the failure for %s must be recorded, got %v", repo, warningsOf(report, "commits"))
		}
	}
}

func TestCommitWalkEveryRepositoryFailing(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/repos/target/app/commits").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)

	task := NewTask(tokenClient(t, gh), "target", walkOptions())
	task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
	_ = runCollector(task, Commits{})
	report := task.Report()

	if len(report.Commits) != 0 {
		t.Fatalf("commits = %v", commitSHAs(report))
	}
	if len(gapsOf(report, "commits")) == 0 {
		t.Error("no commit could be read and nothing in report.Warnings records it")
	}
	if len(report.Repos) != 1 {
		t.Error("the inventory was lost")
	}
}

func TestCommitWalkNothingToWalkIsSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	task := NewTask(tokenClient(t, gh), "target", walkOptions())
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !hasGap(task.Report(), "commits", "no repositories to walk") {
		t.Errorf("an empty commits section must be explained, got %v", task.Report().Warnings)
	}
}

// TestCommitFullScanKeepsTheSignatureVerdict runs the search sample and the
// walk together, as a default scan with a token does, over a commit both of
// them return.
func TestCommitFullScanKeepsTheSignatureVerdict(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, 1,
		commitHit{SHA: "a1", Repo: "target/app", Date: "2026-11-02T21:15:00+07:00"}))
	gh.rest("/repos/target/app/commits").reply(http.StatusOK, walkCommits(t, "target/app",
		walkCommit{SHA: "a1", Date: "2026-11-02T14:15:00Z", Verified: true}))

	opts := DefaultOptions()
	opts.CommitSearchPages = 1
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Commits) != 1 {
		t.Fatalf("commits = %v, want a1 once", commitSHAs(report))
	}
	if !report.Commits[0].Signed() {
		t.Error("the commits endpoint reported verified=true for a1 and the report says gpg_verified=false")
	}
}
