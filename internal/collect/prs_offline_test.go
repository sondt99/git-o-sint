package collect

import (
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

const prSearchPath = "/search/issues"

// prHit is one result of GET /search/issues. Issues and pull requests share
// the shape: only the pull_request object tells them apart, and its
// merged_at is the only place merge state lives.
type prHit struct {
	Repo     string
	Number   int
	Title    string
	State    string
	Created  string
	ClosedAt string
	MergedAt string
	Draft    bool
	Labels   []string
	// Issue drops the pull_request object, as for a plain issue.
	Issue bool
	// Association is author_association, the author's standing in the
	// repository, and Author the login of whoever opened it. A row carries
	// each only when it is set here.
	Association string
	Author      string
}

func (h prHit) fixture() map[string]any {
	nullable := func(v string) any {
		if v == "" {
			return nil
		}
		return v
	}
	labels := make([]any, 0, len(h.Labels))
	for _, l := range h.Labels {
		labels = append(labels, map[string]any{"name": l})
	}
	state := h.State
	if state == "" {
		state = "open"
	}
	created := h.Created
	if created == "" {
		created = "2026-11-01T10:00:00Z"
	}
	item := map[string]any{
		"repository_url": "https://api.github.com/repos/" + h.Repo,
		"number":         h.Number,
		"title":          h.Title,
		"state":          state,
		"draft":          h.Draft,
		"html_url":       fmt.Sprintf("https://github.com/%s/pull/%d", h.Repo, h.Number),
		"comments":       2,
		"labels":         labels,
		"created_at":     created,
		"closed_at":      nullable(h.ClosedAt),
	}
	if !h.Issue {
		item["pull_request"] = map[string]any{"merged_at": nullable(h.MergedAt)}
	}
	if h.Association != "" {
		item["author_association"] = h.Association
	}
	if h.Author != "" {
		item["user"] = map[string]any{"login": h.Author}
	}
	return item
}

func prSearchBody(t testing.TB, total int, hits ...prHit) string {
	items := make([]any, 0, len(hits))
	for _, h := range hits {
		items = append(items, h.fixture())
	}
	return toJSON(t, map[string]any{"total_count": total, "incomplete_results": false, "items": items})
}

// fullPRPage is 100 distinct pull requests in one repository.
func fullPRPage(repo string, firstNumber int) []prHit {
	hits := make([]prHit, 0, 100)
	for i := 0; i < 100; i++ {
		hits = append(hits, prHit{Repo: repo, Number: firstNumber + i, Title: "change"})
	}
	return hits
}

func prKeys(report model.Report) []string {
	out := make([]string, 0, len(report.PRs))
	for _, p := range report.PRs {
		out = append(out, p.Repo+"#"+strconv.Itoa(p.Number))
	}
	return out
}

// assertEveryPRSearchIsPublic checks each request the collector made. The
// search payload carries no private flag at all, so the qualifier is the
// only thing that keeps a private pull request out of the report.
func assertEveryPRSearchIsPublic(t *testing.T, gh *fakeGitHub) {
	t.Helper()
	reqs := gh.requestsTo(prSearchPath)
	if len(reqs) == 0 {
		t.Fatal("no pull request search was made")
	}
	for _, r := range reqs {
		q := r.param("q")
		for _, qualifier := range []string{"is:public", "author:target", "type:pr"} {
			if !strings.Contains(q, qualifier) {
				t.Errorf("a pull request search ran as %q, without %s", q, qualifier)
			}
		}
	}
}

func TestPRSampleReadsTheNewest(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).whereContains("q", "is:merged").reply(http.StatusOK, prSearchBody(t, 1))
	gh.rest(prSearchPath).reply(http.StatusOK, prSearchBody(t, 3,
		prHit{Repo: "acme-corp/platform", Number: 41, Title: "Fix the build", State: "closed",
			Created: "2026-11-03T08:00:00Z", ClosedAt: "2026-11-04T09:00:00Z", MergedAt: "2026-11-04T09:00:00Z", Labels: []string{"bug", "ci"}},
		prHit{Repo: "a-friend/side-project", Number: 7, Title: "Rejected idea", State: "closed",
			Created: "2026-10-01T08:00:00Z", ClosedAt: "2026-10-02T09:00:00Z"},
		prHit{Repo: "target/app", Number: 3, Title: "Work in progress", Draft: true},
		prHit{Repo: "target/app", Number: 4, Title: "Not a pull request", Issue: true},
	))

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	assertEveryPRSearchIsPublic(t, gh)

	if got, want := prKeys(report), []string{"acme-corp/platform#41", "a-friend/side-project#7", "target/app#3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pull requests = %v, want %v (the issue is not one)", got, want)
	}
	merged := report.PRs[0]
	if !merged.Merged || merged.State != "closed" || merged.ClosedAt == nil || merged.Title != "Fix the build" ||
		merged.URL != "https://github.com/acme-corp/platform/pull/41" || merged.Comments != 2 {
		t.Errorf("merged pull request = %+v", merged)
	}
	if !reflect.DeepEqual(merged.Labels, []string{"bug", "ci"}) {
		t.Errorf("labels = %v", merged.Labels)
	}
	// Closed is not merged: merged_at is null for a rejected pull request.
	if report.PRs[1].Merged {
		t.Error("a closed pull request with no merged_at was reported as merged")
	}
	if !report.PRs[2].Draft || report.PRs[2].ClosedAt != nil || report.PRs[2].Labels != nil {
		t.Errorf("open draft = %+v", report.PRs[2])
	}

	var listing fakeRequest
	for _, r := range gh.requestsTo(prSearchPath) {
		if !strings.Contains(r.param("q"), "is:merged") {
			listing = r
		}
	}
	if listing.param("sort") != "created" || listing.param("order") != "desc" || listing.param("per_page") != "100" || listing.param("page") != "1" {
		t.Errorf("the sample must be the newest pull requests, asked as %q", listing.URL.RawQuery)
	}

	if s, ok := statOf(report, "Pull requests"); !ok || s.Value != 3 {
		t.Errorf("Pull requests = %d (present %v), want the total search reported", s.Value, ok)
	}
	if s, ok := statOf(report, "Merged pull requests"); !ok || s.Value != 1 {
		t.Errorf("Merged pull requests = %d (present %v), want 1", s.Value, ok)
	}
	if len(report.Warnings) != 0 {
		t.Errorf("everything search counted was read, so nothing should be warned about: %v", report.Warnings)
	}
}

func TestPRSampleSaysWhenItIsASample(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).whereContains("q", "is:merged").reply(http.StatusOK, prSearchBody(t, 500))
	gh.rest(prSearchPath).reply(http.StatusOK, prSearchBody(t, 640, fullPRPage("acme-corp/platform", 1)...))

	opts := sampleOptions()
	opts.PRSearchPages = 1
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.PRs) != 100 {
		t.Fatalf("pull requests = %d, want the one page read", len(report.PRs))
	}
	if !hasGap(report, "prs", "newest 100 of 640") {
		t.Errorf("a list shorter than the total must say so, got %v", warningsOf(report, "prs"))
	}
	if s, _ := statOf(report, "Pull requests"); s.Value != 640 {
		t.Errorf("Pull requests = %d, want the exact total 640", s.Value)
	}
	if s, _ := statOf(report, "Merged pull requests"); s.Value != 500 {
		t.Errorf("Merged pull requests = %d, want 500", s.Value)
	}
}

func TestPRSampleSearchCeiling(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).whereContains("q", "is:merged").reply(http.StatusOK, prSearchBody(t, 900))
	gh.rest(prSearchPath).where("page", "2").reply(http.StatusUnprocessableEntity, searchCeilingBody)
	gh.rest(prSearchPath).reply(http.StatusOK, prSearchBody(t, 2500, fullPRPage("acme-corp/platform", 1)...))

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.PRs) != 100 {
		t.Errorf("pull requests = %d: the page read before the ceiling must be kept", len(report.PRs))
	}
	if !hasGap(report, "prs", "page 2 failed") || !hasGap(report, "prs", "ceiling") {
		t.Errorf("the ceiling must be named in a warning, got %v", warningsOf(report, "prs"))
	}
	if !hasGap(report, "prs", "newest 100 of 2500") {
		t.Errorf("the report must say how much is missing, got %v", warningsOf(report, "prs"))
	}
}

func TestPRSampleFailedSearch(t *testing.T) {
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
			gh.rest(prSearchPath).replyWith(tc.status, tc.header, `{"message":"no"}`)

			task := NewTask(tokenClient(t, gh), "target", sampleOptions())
			task.AddCommits(model.Commit{SHA: "kept", Repo: "target/app"})
			task.AddPRs(model.PullRequest{Repo: "target/app", Number: 1})

			_ = runCollector(task, PullRequests{})
			report := task.Report()

			if len(gapsOf(report, "prs")) == 0 {
				t.Error("the search failed and nothing in report.Warnings records it")
			}
			if len(report.Commits) != 1 || len(report.PRs) != 1 {
				t.Error("what was already in the report was lost")
			}
		})
	}
}

func TestPRSampleFailedSearchPublishesNoTotal(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)

	task := NewTask(tokenClient(t, gh), "target", sampleOptions())
	_ = runCollector(task, PullRequests{})

	if s, ok := statOf(task.Report(), "Pull requests"); ok {
		t.Errorf("the search never answered, yet the report states %d pull requests as %q", s.Value, s.Note)
	}
}

func TestPRsNotCollectedIsSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := sampleOptions()
	opts.PRSearchPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(gh.requests()) != 0 {
		t.Errorf("nothing should be asked, got %d request(s)", len(gh.requests()))
	}
	if !hasGap(task.Report(), "prs", "not collected") {
		t.Errorf("a skipped collector must say so, got %v", task.Report().Warnings)
	}
}

func TestPRsAnonymousScanReadsTheSample(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).whereContains("q", "is:merged").reply(http.StatusOK, prSearchBody(t, 0))
	gh.rest(prSearchPath).reply(http.StatusOK, prSearchBody(t, 1, prHit{Repo: "target/app", Number: 3, Title: "One"}))

	// Deep stays on in the options on purpose: with no token the collector
	// itself must refuse the sliced walk, which can spend dozens of searches.
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	assertEveryPRSearchIsPublic(t, gh)
	for _, r := range gh.requestsTo(prSearchPath) {
		if strings.Contains(r.param("q"), "created:") {
			t.Errorf("an anonymous scan ran the date sliced search: %q", r.param("q"))
		}
	}
	if len(task.Report().PRs) != 1 {
		t.Errorf("pull requests = %v", prKeys(task.Report()))
	}
}

// prStandings lists the standing each pull request in the report carries.
func prStandings(report model.Report) map[string]string {
	out := make(map[string]string, len(report.PRs))
	for _, p := range report.PRs {
		out[p.Repo+"#"+strconv.Itoa(p.Number)] = p.Association
	}
	return out
}

// TestPRKeepsTheStandingOfItsAuthor: the search stamps every row with its
// author's standing in the repository, and the collector used to drop it. It
// is kept when it is the account's, and only then.
func TestPRKeepsTheStandingOfItsAuthor(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).whereContains("q", "is:merged").reply(http.StatusOK, prSearchBody(t, 0))
	gh.rest(prSearchPath).reply(http.StatusOK, prSearchBody(t, 9,
		prHit{Repo: "acme-corp/platform", Number: 1, Association: "COLLABORATOR", Author: "target"},
		// A login is the same account in any case.
		prHit{Repo: "octo-labs/engine", Number: 2, Association: "CONTRIBUTOR", Author: "Target"},
		prHit{Repo: "target/app", Number: 3, Association: "OWNER", Author: "target"},
		prHit{Repo: "open-org/site", Number: 4, Association: "MEMBER", Author: "target"},
		// A row that names no author cannot be checked, and is left to the
		// query that asked for the account's own.
		prHit{Repo: "octo-labs/engine", Number: 5, Association: "FIRST_TIME_CONTRIBUTOR"},
		// Rows that name somebody else carry somebody else's standing.
		prHit{Repo: "acme-corp/platform", Number: 6, Association: "MEMBER", Author: "target-bot"},
		prHit{Repo: "acme-corp/platform", Number: 7, Association: "COLLABORATOR", Author: "a-friend"},
		// Not a standing at all.
		prHit{Repo: "acme-corp/platform", Number: 8, Association: "not one of GitHub's words", Author: "target"},
		prHit{Repo: "acme-corp/platform", Number: 9, Author: "target"},
	))

	// With no token, which is how the field was measured to be served too.
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	task.AddOrgs(model.Org{Login: "open-org", Membership: "public"})
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	want := map[string]string{
		"acme-corp/platform#1": "COLLABORATOR",
		"octo-labs/engine#2":   "CONTRIBUTOR",
		"target/app#3":         "OWNER",
		"open-org/site#4":      "MEMBER",
		"octo-labs/engine#5":   "FIRST_TIME_CONTRIBUTOR",
		"acme-corp/platform#6": "",
		"acme-corp/platform#7": "",
		"acme-corp/platform#8": "",
		"acme-corp/platform#9": "",
	}
	if got := prStandings(report); !reflect.DeepEqual(got, want) {
		t.Errorf("standings = %v, want %v", got, want)
	}
	// Nothing was replaced, so nothing is said: the row by target-bot was
	// not the account's standing to begin with.
	if len(report.Warnings) != 0 {
		t.Errorf("warnings = %v, want none", report.Warnings)
	}
}

// TestPRMembershipOnlyTheTokenSeesIsNotRecorded: GitHub shows MEMBER to a
// token inside the organization and COLLABORATOR to everybody else. Kept as
// it arrived, the pull requests of a scan run from inside would publish a
// membership the account does not show. Both scans below have to leave the
// same rows.
func TestPRMembershipOnlyTheTokenSeesIsNotRecorded(t *testing.T) {
	scan := func(word string) model.Report {
		gh := newFakeGitHub(t)
		gh.rest(prSearchPath).whereContains("q", "is:merged").reply(http.StatusOK, prSearchBody(t, 0))
		gh.rest(prSearchPath).reply(http.StatusOK, prSearchBody(t, 5,
			prHit{Repo: "acme-corp/platform", Number: 1, Association: word, Author: "target"},
			prHit{Repo: "acme-corp/platform", Number: 2, Association: word, Author: "target"},
			prHit{Repo: "acme-corp/internal-tools", Number: 3, Association: word, Author: "target"},
			prHit{Repo: "open-org/site", Number: 4, Association: "MEMBER", Author: "target"},
			prHit{Repo: "target/app", Number: 5, Association: "OWNER", Author: "target"},
		))
		task := NewTask(tokenClient(t, gh), "target", sampleOptions())
		task.AddOrgs(
			model.Org{Login: "open-org", Membership: "public"},
			// Inferred from where the account commits: not a membership it
			// shows, and not a reason to keep the word.
			model.Org{Login: "acme-corp", Membership: "inferred"},
		)
		if err := runCollector(task, PullRequests{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		return task.Report()
	}
	inside, outside := scan("MEMBER"), scan("COLLABORATOR")

	want := map[string]string{
		"acme-corp/platform#1":       "COLLABORATOR",
		"acme-corp/platform#2":       "COLLABORATOR",
		"acme-corp/internal-tools#3": "COLLABORATOR",
		"open-org/site#4":            "MEMBER",
		"target/app#5":               "OWNER",
	}
	if got := prStandings(inside); !reflect.DeepEqual(got, want) {
		t.Errorf("standings = %v, want %v", got, want)
	}
	strip := func(prs []model.PullRequest) []model.PullRequest {
		out := append([]model.PullRequest(nil), prs...)
		for i := range out {
			out[i].Prov.FetchedAt = time.Time{}
		}
		return out
	}
	if !reflect.DeepEqual(strip(inside.PRs), strip(outside.PRs)) {
		t.Errorf("the rows differ with what the token was shown:\n inside: %+v\noutside: %+v", strip(inside.PRs), strip(outside.PRs))
	}
	for _, w := range warningsOf(inside, "prs") {
		// A notice that fired only where a standing was replaced would
		// appear exactly when a concealed membership exists, and say so
		// by appearing. Nothing here may mention one.
		for _, leak := range []string{"MEMBER", "OWNER", "membership", "replaced"} {
			if strings.Contains(w, leak) {
				t.Errorf("a notice says a standing was replaced: %q", w)
			}
		}
	}
	for _, w := range inside.Warnings {
		if strings.Contains(w.Message, "acme-corp") {
			t.Errorf("the notice names the organization: %q", w.Message)
		}
	}
	if len(outside.Warnings) != 0 {
		t.Errorf("a scan from outside the organization replaced nothing, yet says: %v", outside.Warnings)
	}
}

// What follows covers the complete history: Deep on, with a token. The
// search is cut into windows of time that each hold 1000 results or fewer:
// whole days first, and the clock inside a day that is still too full.

var (
	prCreatedWindow = regexp.MustCompile(`created:(\S+?)\.\.(\S+)`)
	prOutOfReach    = regexp.MustCompile(`holds (\d+) pull requests and (\d+) could be reached`)
)

// prWindow reads the created: range of a search. An end is a day, or an
// instant to the second once the planner has cut inside a day. A day as the
// upper end runs to its last second, the way GitHub reads it.
func prWindow(t testing.TB, q string) (from, to time.Time) {
	m := prCreatedWindow.FindStringSubmatch(q)
	if m == nil {
		t.Errorf("a full history search carried no created: range: %q", q)
		return
	}
	parse := func(s string, upper bool) time.Time {
		if at, err := time.Parse("2006-01-02T15:04:05Z", s); err == nil {
			return at
		}
		day, err := time.Parse("2006-01-02", s)
		if err != nil {
			t.Errorf("created: range end %q is neither a day nor an instant", s)
		}
		if upper {
			return day.Add(24*time.Hour - time.Second)
		}
		return day
	}
	return parse(m[1], false), parse(m[2], true)
}

// prHistory is a fake search over a fixed history: one pull request for
// each instant in created, oldest first. It answers the count and the pages
// of whatever range it is asked for, in either order, and refuses to page
// past result 1000 the way GitHub does.
func prHistory(t testing.TB, created []time.Time) func(fakeRequest) fakeReply {
	return func(r fakeRequest) fakeReply {
		from, to := prWindow(t, r.param("q"))
		var in []int
		for i, at := range created {
			if !at.Before(from) && !at.After(to) {
				in = append(in, i)
			}
		}
		perPage, _ := strconv.Atoi(r.param("per_page"))
		page, _ := strconv.Atoi(r.param("page"))
		start := (page - 1) * perPage
		if start >= 1000 {
			return fakeReply{Status: http.StatusUnprocessableEntity, Body: searchCeilingBody}
		}
		var hits []prHit
		for i := start; i < start+perPage && i < len(in); i++ {
			at := in[i]
			if r.param("order") != "asc" {
				at = in[len(in)-1-i]
			}
			hits = append(hits, prHit{
				Repo:    "acme-corp/platform",
				Number:  at + 1,
				Title:   "change",
				Created: created[at].Format(time.RFC3339),
			})
		}
		return fakeReply{Status: http.StatusOK, Body: prSearchBody(t, len(in), hits...)}
	}
}

// utcDay is midnight UTC, offset days from today. Histories are placed on
// past days so that the range the collector walks always contains them.
func utcDay(offset int) time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, offset)
}

// spread returns n instants starting at from, one every step.
func spread(from time.Time, n int, step time.Duration) []time.Time {
	out := make([]time.Time, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, from.Add(time.Duration(i)*step))
	}
	return out
}

// accountAge seeds the profile the full history walk takes its start from.
func accountAge(task *Task, days int) {
	task.SetProfile(model.Profile{Login: "target", CreatedAt: utcDay(-days)})
}

// assertPRHistoryAccountedFor checks that nothing went missing in silence:
// every pull request of the history is either in the report, once, or
// counted in a gap that says how many a window held and how many of them
// could be reached.
func assertPRHistoryAccountedFor(t *testing.T, report model.Report, history int) {
	t.Helper()
	seen := map[string]bool{}
	for _, key := range prKeys(report) {
		if seen[key] {
			t.Fatalf("%s is listed twice", key)
		}
		seen[key] = true
	}
	stated := 0
	for _, gap := range gapsOf(report, "prs") {
		if m := prOutOfReach.FindStringSubmatch(gap); m != nil {
			held, _ := strconv.Atoi(m[1])
			reached, _ := strconv.Atoi(m[2])
			stated += held - reached
		}
	}
	if len(report.PRs)+stated != history {
		t.Errorf("the account opened %d pull requests: %d are in the report and %d are stated as out of reach, so %d went missing without a word",
			history, len(report.PRs), stated, history-len(report.PRs)-stated)
	}
	if s, _ := statOf(report, "Pull requests"); s.Value != len(report.PRs) {
		t.Errorf("Pull requests = %d, and the report lists %d", s.Value, len(report.PRs))
	}
}

// assertNoPageBeyondTen checks the paging stayed where GitHub answers.
func assertNoPageBeyondTen(t *testing.T, gh *fakeGitHub) {
	t.Helper()
	for _, r := range gh.requestsTo(prSearchPath) {
		if page, _ := strconv.Atoi(r.param("page")); page > 10 {
			t.Errorf("page %d was requested: past page 10 GitHub answers 422", page)
		}
	}
}

func TestPRHistoryReadsOneWindow(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).where("per_page", "1").reply(http.StatusOK, prSearchBody(t, 2))
	gh.rest(prSearchPath).where("per_page", "100").reply(http.StatusOK, prSearchBody(t, 2,
		prHit{Repo: "acme-corp/platform", Number: 41, Title: "Fix the build", State: "closed", MergedAt: "2026-11-04T09:00:00Z", ClosedAt: "2026-11-04T09:00:00Z"},
		prHit{Repo: "target/app", Number: 3, Title: "Open"},
	))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	accountAge(task, 30)
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	assertEveryPRSearchIsPublic(t, gh)

	if got, want := prKeys(report), []string{"acme-corp/platform#41", "target/app#3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pull requests = %v, want %v", got, want)
	}
	for label, want := range map[string]int{"Pull requests": 2, "Merged pull requests": 1, "Repos touched by PRs": 2} {
		if s, ok := statOf(report, label); !ok || s.Value != want {
			t.Errorf("%s = %d (present %v), want %d", label, s.Value, ok, want)
		}
	}
	// One count for the whole range, then one page: the count is memoised
	// because search is the scarce bucket.
	if n := len(gh.requestsTo(prSearchPath)); n != 2 {
		t.Errorf("%d searches were spent, want 2", n)
	}
	if len(report.Warnings) != 0 {
		t.Errorf("a complete history needs no warning, got %v", report.Warnings)
	}
}

// TestPRHistorySlicesPastTheCeiling gives the account 1600 pull requests
// over four days. One query can reach 1000, so the range has to be split.
func TestPRHistorySlicesPastTheCeiling(t *testing.T) {
	var history []time.Time
	for day := -4; day <= -1; day++ {
		history = append(history, spread(utcDay(day), 400, 3*time.Minute)...)
	}
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).replyFunc(prHistory(t, history))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	accountAge(task, 4)
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	assertEveryPRSearchIsPublic(t, gh)
	assertPRHistoryAccountedFor(t, report, len(history))
	assertNoPageBeyondTen(t, gh)

	if len(report.PRs) != len(history) {
		t.Errorf("pull requests = %d, want all %d", len(report.PRs), len(history))
	}
	if len(report.Warnings) != 0 {
		t.Errorf("every window fitted under the ceiling, so nothing is missing: %v", report.Warnings)
	}
}

// TestPRHistoryFullDayIsCutByTheClock gives the account 2500 pull requests
// in a single day. Search accepts a time of day in a range, so the day is
// cut into parts that each fit, and all of it is read.
func TestPRHistoryFullDayIsCutByTheClock(t *testing.T) {
	history := spread(utcDay(-1), 2500, 30*time.Second)
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).replyFunc(prHistory(t, history))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	accountAge(task, 1)
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	assertEveryPRSearchIsPublic(t, gh)
	assertPRHistoryAccountedFor(t, report, len(history))
	assertNoPageBeyondTen(t, gh)

	if len(report.PRs) != 2500 {
		t.Errorf("pull requests = %d, want all 2500", len(report.PRs))
	}
	if len(report.Warnings) != 0 {
		t.Errorf("the whole day was read, so there is nothing to warn about: %v", report.Warnings)
	}
	var clock int
	for _, r := range gh.requestsTo(prSearchPath) {
		if strings.Contains(r.param("q"), "T12:00:00Z..") {
			clock++
		}
	}
	if clock == 0 {
		t.Error("no search carried a time of day, so the day cannot have been cut")
	}
}

// TestPRHistorySecondOverTheCeiling is the wall that remains: 2500 pull
// requests opened in one second. A range cannot be narrower, so the second
// is read from both ends, 1000 each, and the rest is stated.
func TestPRHistorySecondOverTheCeiling(t *testing.T) {
	instant := utcDay(-1).Add(12*time.Hour + 34*time.Minute + 56*time.Second)
	history := spread(instant, 2500, 0)
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).replyFunc(prHistory(t, history))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	accountAge(task, 1)
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	assertEveryPRSearchIsPublic(t, gh)
	assertPRHistoryAccountedFor(t, report, len(history))
	assertNoPageBeyondTen(t, gh)

	if len(report.PRs) != 2000 {
		t.Errorf("pull requests = %d, want the 1000 oldest and the 1000 newest", len(report.PRs))
	}
	if !hasGap(report, "prs", "holds 2500 pull requests and 2000 could be reached") {
		t.Errorf("the 500 out of reach must be stated as a gap, got %v", report.Warnings)
	}
	// The gap must name the one second, or a reader cannot tell how narrow
	// the unreadable part is.
	if !hasGap(report, "prs", "T12:34:56Z..") {
		t.Errorf("the gap does not name the second it is about: %v", gapsOf(report, "prs"))
	}
}

// TestPRHistoryPlanningBudget gives planning more work than its budget of
// 240 counts: twenty days that each hold 1001 pull requests in one second,
// about 35 counts a day to corner. Whatever the plan could not cut must be
// read as far as search reaches and the rest stated, not dropped.
func TestPRHistoryPlanningBudget(t *testing.T) {
	var history []time.Time
	for day := -20; day <= -1; day++ {
		history = append(history, spread(utcDay(day).Add(8*time.Hour), 1001, 0)...)
	}
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).replyFunc(prHistory(t, history))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	accountAge(task, 20)
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	assertEveryPRSearchIsPublic(t, gh)
	assertPRHistoryAccountedFor(t, report, len(history))
	assertNoPageBeyondTen(t, gh)

	said := 0
	for _, gap := range gapsOf(report, "prs") {
		if strings.Contains(gap, "stopped at its budget of 240 counts") {
			said++
		}
	}
	if said != 1 {
		t.Errorf("the budget running out must be stated once, as a gap: stated %d time(s) in %v", said, gapsOf(report, "prs"))
	}
	counts := 0
	for _, r := range gh.requestsTo(prSearchPath) {
		if r.param("per_page") == "1" {
			counts++
		}
	}
	// 240 for the plan, then one for each window it left unsized. Cornering
	// all twenty days would take about 700.
	if counts > 280 {
		t.Errorf("%d counts were spent: the budget did not hold", counts)
	}
	if len(report.PRs) == 0 || len(report.PRs) == len(history) {
		t.Errorf("pull requests = %d of %d: this history is meant to be read in part", len(report.PRs), len(history))
	}
	t.Logf("read %d of %d pull requests with %d counts and %d gap(s)", len(report.PRs), len(history), counts, len(gapsOf(report, "prs")))
}

func TestPRHistoryCeilingDuringPaging(t *testing.T) {
	gh := newFakeGitHub(t)
	// The count says the window fits. By the time it is paged it does not.
	gh.rest(prSearchPath).where("per_page", "1").reply(http.StatusOK, prSearchBody(t, 900))
	gh.rest(prSearchPath).where("per_page", "100").where("page", "2").reply(http.StatusUnprocessableEntity, searchCeilingBody)
	gh.rest(prSearchPath).where("per_page", "100").reply(http.StatusOK, prSearchBody(t, 900, fullPRPage("acme-corp/platform", 1)...))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	accountAge(task, 30)
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.PRs) != 100 {
		t.Errorf("pull requests = %d: the page read before the ceiling must be kept", len(report.PRs))
	}
	if !hasGap(report, "prs", "hit the 1000 result ceiling") {
		t.Errorf("a window cut off by the ceiling must be recorded, got %v", warningsOf(report, "prs"))
	}
}

func TestPRHistoryIncompleteSearchIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).where("per_page", "1").reply(http.StatusOK, prSearchBody(t, 1))
	gh.rest(prSearchPath).where("per_page", "100").reply(http.StatusOK,
		`{"total_count":1,"incomplete_results":true,"items":[`+toJSON(t, prHit{Repo: "target/app", Number: 3}.fixture())+`]}`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	accountAge(task, 30)
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !hasGap(task.Report(), "prs", "incomplete search") {
		t.Errorf("GitHub said the search timed out and the report does not, got %v", task.Report().Warnings)
	}
}

func TestPRHistoryWithoutProfileSaysWhatIsOutOfReach(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).reply(http.StatusOK, prSearchBody(t, 0))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !hasGap(task.Report(), "prs", "falls back to the last 15 years") {
		t.Errorf("a shortened search range must be stated, got %v", task.Report().Warnings)
	}
}

func TestPRHistoryFailedSearch(t *testing.T) {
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
			gh.rest(prSearchPath).replyWith(tc.status, tc.header, `{"message":"no"}`)

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			accountAge(task, 30)
			task.AddPRs(model.PullRequest{Repo: "target/app", Number: 1})

			_ = runCollector(task, PullRequests{})
			report := task.Report()

			if len(gapsOf(report, "prs")) == 0 {
				t.Error("the search failed and nothing in report.Warnings records it")
			}
			if _, ok := statOf(report, "Pull requests"); ok {
				t.Error("a pull request count was published although the search never answered")
			}
			if len(report.PRs) != 1 || report.Profile == nil {
				t.Error("what was already in the report was lost")
			}
		})
	}
}

// TestPRHistoryLaterWindowFailure breaks the search after the plan was made
// and the first page read.
func TestPRHistoryLaterWindowFailure(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).where("per_page", "1").reply(http.StatusOK, prSearchBody(t, 150))
	gh.rest(prSearchPath).where("per_page", "100").where("page", "2").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest(prSearchPath).where("per_page", "100").reply(http.StatusOK, prSearchBody(t, 150, fullPRPage("acme-corp/platform", 1)...))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	accountAge(task, 30)
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.PRs) != 100 {
		t.Errorf("pull requests = %d: the page read before the failure must be kept", len(report.PRs))
	}
	if !hasGap(report, "prs", "page 2 failed") || !hasGap(report, "prs", "incomplete") {
		t.Errorf("a slice that broke off must be recorded as incomplete, got %v", warningsOf(report, "prs"))
	}
}

// TestPRHistoryRecordsTheStandingAsThePublicSeesIt: the complete walk keeps
// the standing by the same rule as the sample, and what it replaced is said
// once, counted by repository and not by pull request.
func TestPRHistoryRecordsTheStandingAsThePublicSeesIt(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(prSearchPath).where("per_page", "1").reply(http.StatusOK, prSearchBody(t, 4))
	gh.rest(prSearchPath).where("per_page", "100").reply(http.StatusOK, prSearchBody(t, 4,
		prHit{Repo: "acme-corp/platform", Number: 41, Association: "MEMBER", Author: "target"},
		prHit{Repo: "acme-corp/platform", Number: 42, Association: "MEMBER", Author: "target"},
		prHit{Repo: "open-org/site", Number: 3, Association: "MEMBER", Author: "target"},
		prHit{Repo: "octo-labs/engine", Number: 7, Association: "CONTRIBUTOR", Author: "target"},
	))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	accountAge(task, 30)
	task.AddOrgs(model.Org{Login: "open-org", Membership: "public"})
	if err := runCollector(task, PullRequests{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	// The walk that was meant to run: one count, one page.
	if n := len(gh.requestsTo(prSearchPath)); n != 2 {
		t.Fatalf("%d searches were spent, want 2", n)
	}

	want := map[string]string{
		"acme-corp/platform#41": "COLLABORATOR",
		"acme-corp/platform#42": "COLLABORATOR",
		"open-org/site#3":       "MEMBER",
		"octo-labs/engine#7":    "CONTRIBUTOR",
	}
	if got := prStandings(report); !reflect.DeepEqual(got, want) {
		t.Errorf("standings = %v, want %v", got, want)
	}
	for _, w := range warningsOf(report, "prs") {
		// A notice that fired only where a standing was replaced would
		// appear exactly when a concealed membership exists, and say so
		// by appearing. Nothing here may mention one.
		for _, leak := range []string{"MEMBER", "OWNER", "membership", "replaced"} {
			if strings.Contains(w, leak) {
				t.Errorf("a notice says a standing was replaced: %q", w)
			}
		}
	}
}
