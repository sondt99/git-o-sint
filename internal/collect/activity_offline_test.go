package collect

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

const eventsPath = "/users/target/events/public"

// eventFixture is one entry of the public events feed.
func eventFixture(kind, repo, at string, payload map[string]any) map[string]any {
	if payload == nil {
		payload = map[string]any{}
	}
	return map[string]any{
		"type":       kind,
		"created_at": at,
		"repo":       map[string]any{"name": repo},
		"payload":    payload,
	}
}

// fullEventPage is 100 push events, one an hour going back from a day.
func fullEventPage(day int) []any {
	page := make([]any, 0, 100)
	for i := 0; i < 100; i++ {
		page = append(page, eventFixture("PushEvent", "target/app", fmt.Sprintf("2026-11-%02dT%02d:00:00Z", day-i/24, 23-i%24), nil))
	}
	return page
}

func TestActivityReadsTheFeed(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		eventFixture("PushEvent", "target/app", "2026-11-03T10:00:00Z", nil),
		eventFixture("CreateEvent", "target/new-thing", "2026-11-05T10:00:00Z", map[string]any{"ref_type": "branch", "ref": "main"}),
		eventFixture("PullRequestEvent", "acme-corp/platform", "2026-11-04T10:00:00Z", map[string]any{"action": "opened"}),
		eventFixture("PublicEvent", "target/was-private", "2026-11-01T10:00:00Z", nil),
		eventFixture("SomethingNewEvent", "target/app", "2026-11-02T10:00:00Z", nil),
	}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Activity{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Activity) != 5 {
		t.Fatalf("events = %d, want 5", len(report.Activity))
	}
	for i := 1; i < len(report.Activity); i++ {
		if report.Activity[i].At.After(report.Activity[i-1].At) {
			t.Fatal("events are not newest first")
		}
	}
	newest := report.Activity[0]
	if newest.Kind != "created" || newest.Repo != "target/new-thing" || newest.Detail != "branch main" {
		t.Errorf("newest event = %+v", newest)
	}
	if report.Activity[1].Kind != "pull request" || report.Activity[1].Detail != "opened" {
		t.Errorf("pull request event = %+v", report.Activity[1])
	}
	// An event type the collector has no word for must still show up.
	if report.Activity[3].Kind != "SomethingNewEvent" {
		t.Errorf("an unknown event type was renamed or lost: %+v", report.Activity[3])
	}
	if report.Activity[4].Kind != "made public" {
		t.Errorf("oldest event = %+v", report.Activity[4])
	}

	// The feed is a short window and the report must give its real span.
	if !hasNote(report, "activity", "5 events covering 5 day(s), from 2026-11-01 to 2026-11-05") {
		t.Errorf("the span the feed covered must be stated, got %v", report.Warnings)
	}
	if s, ok := statOf(report, "Recent public events"); !ok || s.Value != 5 {
		t.Errorf("Recent public events = %d (present %v), want 5", s.Value, ok)
	}
}

// TestActivityNeverAsksPastPageThree pins the limit of the feed itself: page
// four answers 422, so no setting may send the collector there.
func TestActivityNeverAsksPastPageThree(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).replyFunc(func(r fakeRequest) fakeReply {
		// The first request carries no page number.
		page, _ := strconv.Atoi(r.param("page"))
		if page == 0 {
			page = 1
		}
		if page > 3 {
			return fakeReply{Status: http.StatusUnprocessableEntity,
				Body: `{"message":"In order to keep the API fast for everyone, pagination is limited for this resource."}`}
		}
		return fakeReply{
			Status: http.StatusOK,
			Header: linkNext(fmt.Sprintf("https://api.github.com/users/target/events/public?per_page=100&page=%d", page+1)),
			Body:   toJSON(t, fullEventPage(28-5*(page-1))),
		}
	})

	opts := DefaultOptions()
	opts.ActivityPages = 10
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Activity{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if n := len(gh.requestsTo(eventsPath)); n != 3 {
		t.Errorf("%d pages were requested, want 3", n)
	}
	if n := len(task.Report().Activity); n != 300 {
		t.Errorf("events = %d, want 300", n)
	}
}

// TestActivityPageCapIsAGap reads one page, which is what a scan with no
// token is allowed, from a feed that holds more. The feed's own limit is
// explained in a note. Stopping short of that limit is a different thing:
// events the feed still holds are missing from the section.
func TestActivityPageCapIsAGap(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).replyWith(http.StatusOK,
		linkNext("https://api.github.com/users/target/events/public?per_page=100&page=2"),
		toJSON(t, fullEventPage(28)))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Activity{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Activity) != 100 {
		t.Fatalf("events = %d, want the one page read", len(report.Activity))
	}
	if len(gapsOf(report, "activity")) == 0 {
		t.Errorf("the scan stopped after one page of a feed that had more, and no gap says so: %v", report.Warnings)
	}
}

func TestActivityNotReadIsSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.ActivityPages = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Activity{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(gh.requests()) != 0 {
		t.Errorf("nothing should be asked, got %d request(s)", len(gh.requests()))
	}
	if !hasGap(task.Report(), "activity", "not read") {
		t.Errorf("a skipped collector must say so, got %v", task.Report().Warnings)
	}
}

func TestActivityFailedFeed(t *testing.T) {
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
			gh.rest(eventsPath).replyWith(tc.status, tc.header, `{"message":"no"}`)

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			task.SetActivity([]model.Activity{{Kind: "pushed commits", Repo: "target/app"}})
			task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})

			_ = runCollector(task, Activity{})
			report := task.Report()

			if !hasGap(report, "activity", "could not be read in full") {
				t.Errorf("the feed failed and nothing in report.Warnings records it: %v", report.Warnings)
			}
			if _, ok := statOf(report, "Recent public events"); ok {
				t.Error("an event count was published although the feed never answered")
			}
			if len(report.Activity) != 1 || len(report.Repos) != 1 {
				t.Error("what was already in the report was lost")
			}
		})
	}
}

func TestActivityLaterPageFailureKeepsWhatWasRead(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).where("page", "2").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest(eventsPath).replyWith(http.StatusOK,
		linkNext("https://api.github.com/users/target/events/public?per_page=100&page=2"),
		toJSON(t, fullEventPage(28)))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Activity{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Activity) != 100 {
		t.Errorf("events = %d: the page read before the failure must be kept", len(report.Activity))
	}
	if !hasGap(report, "activity", "could not be read in full") {
		t.Errorf("a feed that broke off must say so, got %v", report.Warnings)
	}
}

// The payloads below carry the keys the feed was measured to carry on
// 2026-12-12, with invented values. The one exception is marked: a shape
// GitHub documents and the feed did not show.

// eventAccount is an account the way an event embeds one, cut down.
func eventAccount(login string) map[string]any {
	return map[string]any{"login": login, "id": 1001, "type": "User", "site_admin": false}
}

// eventPull is the pull request as a payload now carries it: cut down to
// base, head, id, number and url, with no title and no author.
func eventPull(number int) map[string]any {
	return map[string]any{
		"id": 5000 + number, "number": number,
		"url":  fmt.Sprintf("https://api.github.com/repos/acme-corp/platform/pulls/%d", number),
		"base": map[string]any{"ref": "main"}, "head": map[string]any{"ref": "a-branch"},
	}
}

// eventCase is one event and what the report should call it.
type eventCase struct {
	name       string
	kind       string
	payload    map[string]any
	wantKind   string
	wantDetail string
}

// runEventCases feeds the cases to the collector as one page, newest last,
// and returns what each came out as, by the name of its case.
func runEventCases(t *testing.T, cases []eventCase) (model.Report, map[string]model.Activity) {
	t.Helper()
	feed := make([]any, 0, len(cases))
	repoOf := make(map[string]string, len(cases))
	for i, c := range cases {
		repo := fmt.Sprintf("acme-corp/case-%03d", i)
		repoOf[repo] = c.name
		feed = append(feed, eventFixture(c.kind, repo, fmt.Sprintf("2026-11-03T%02d:%02d:00Z", i/60, i%60), c.payload))
	}
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, feed))
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Activity{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Activity) != len(cases) {
		t.Fatalf("events = %d, want all %d: no event may be dropped for its payload", len(report.Activity), len(cases))
	}
	if n := len(gh.requests()); n != 1 {
		t.Errorf("%d requests were made, want the 1 page of the feed: a detail never costs a request", n)
	}
	got := make(map[string]model.Activity, len(cases))
	for _, a := range report.Activity {
		got[repoOf[a.Repo]] = a
	}
	return report, got
}

// TestActivitySaysWhatHappened covers every event type GitHub documents. The
// detail used to be the payload's action and nothing else, which for most of
// them is the word "created".
func TestActivitySaysWhatHappened(t *testing.T) {
	hash := strings.Repeat("ab12", 10)
	cases := []eventCase{
		{"push to a branch", "PushEvent",
			map[string]any{"repository_id": 7, "push_id": 9, "ref": "refs/heads/main", "head": hash, "before": hash},
			"pushed commits", "to main"},
		{"push to a tag", "PushEvent", map[string]any{"repository_id": 7, "push_id": 9, "ref": "refs/tags/v1.2.0", "head": hash, "before": hash},
			"pushed commits", "to tag v1.2.0"},
		{"push to another kind of ref", "PushEvent", map[string]any{"ref": "refs/pull/7/head"}, "pushed commits", "refs/pull/7/head"},
		{"push with nothing in it", "PushEvent", nil, "pushed commits", ""},

		{"branch created", "CreateEvent",
			map[string]any{"ref": "feature/login", "ref_type": "branch", "full_ref": "refs/heads/feature/login", "master_branch": "main", "description": "An app", "pusher_type": "user"},
			"created", "branch feature/login"},
		// Documented, and not seen in 264 live CreateEvents: a repository has
		// no ref.
		{"repository created", "CreateEvent",
			map[string]any{"ref": nil, "ref_type": "repository", "master_branch": "main", "description": nil, "pusher_type": "user"},
			"created", "repository"},
		{"tag deleted", "DeleteEvent", map[string]any{"ref": "v0.9", "ref_type": "tag", "full_ref": "refs/tags/v0.9", "pusher_type": "user"},
			"deleted", "tag v0.9"},

		{"somebody let in", "MemberEvent", map[string]any{"action": "added", "member": eventAccount("a-friend")},
			"collaborator change", "added a-friend as a collaborator"},
		// The account's own feed holds this event when it is the one let in:
		// six of the ten measured were this way round.
		{"the account let in", "MemberEvent", map[string]any{"action": "added", "member": eventAccount("TARGET")},
			"collaborator change", "the account itself was added as a collaborator"},
		{"a login that only looks like the account's", "MemberEvent", map[string]any{"action": "added", "member": eventAccount("target-bot")},
			"collaborator change", "added target-bot as a collaborator"},
		{"another action on a member", "MemberEvent", map[string]any{"action": "removed", "member": eventAccount("a-friend")},
			"collaborator change", "removed a-friend"},
		{"no member named", "MemberEvent", map[string]any{"action": "added"}, "collaborator change", "added"},
		{"a member that is no login", "MemberEvent", map[string]any{"action": "added", "member": eventAccount("a friend; and more")},
			"collaborator change", "added"},

		{"made public", "PublicEvent", map[string]any{}, "made public", "the repository was private until this moment"},

		{"forked", "ForkEvent",
			map[string]any{"action": "forked", "forkee": map[string]any{"full_name": "target/platform", "private": false, "fork": true, "owner": eventAccount("target")}},
			"forked", "to target/platform"},
		{"fork with a name that is not a repository's", "ForkEvent",
			map[string]any{"action": "forked", "forkee": map[string]any{"full_name": "https://example.com/elsewhere", "private": false}},
			"forked", ""},

		{"release named after its tag", "ReleaseEvent",
			map[string]any{"action": "published", "release": map[string]any{"tag_name": "v1.2.0", "name": "v1.2.0", "draft": false, "prerelease": false, "target_commitish": "main", "body": "notes"}},
			"published a release", "v1.2.0"},
		{"prerelease with a name of its own", "ReleaseEvent",
			map[string]any{"action": "published", "release": map[string]any{"tag_name": "v2.0.0-rc1", "name": "Spring cleaning", "draft": false, "prerelease": true}},
			"published a release", "v2.0.0-rc1: Spring cleaning (prerelease)"},
		{"release with no name", "ReleaseEvent",
			map[string]any{"action": "published", "release": map[string]any{"tag_name": "v3", "name": nil, "prerelease": false}},
			"published a release", "v3"},
		{"release event with no release", "ReleaseEvent", map[string]any{"action": "published"}, "published a release", "published"},

		{"wiki pages", "GollumEvent",
			map[string]any{"pages": []any{
				map[string]any{"action": "edited", "title": "Home", "page_name": "Home", "summary": nil, "sha": hash, "html_url": "https://github.com/acme-corp/platform/wiki/Home"},
				map[string]any{"action": "created", "title": "Setup guide", "page_name": "Setup-guide", "summary": nil, "sha": hash},
				// A page with no title goes by its name.
				map[string]any{"action": "edited", "title": "", "page_name": "Glossary"},
			}},
			"edited a wiki", "edited Home, created Setup guide, edited Glossary"},
		{"more wiki pages than a line holds", "GollumEvent",
			map[string]any{"pages": []any{
				map[string]any{"action": "edited", "title": "P1"}, map[string]any{"action": "edited", "title": "P2"},
				map[string]any{"action": "edited", "title": "P3"}, map[string]any{"action": "edited", "title": "P4"},
				map[string]any{"action": "edited", "title": "P5"}, map[string]any{"action": "edited", "title": "P6"},
				map[string]any{"action": "edited", "title": "P7"},
			}},
			"edited a wiki", "edited P1, edited P2, edited P3, edited P4, edited P5 and 2 more"},

		{"review approved", "PullRequestReviewEvent",
			map[string]any{"action": "created", "review": map[string]any{"state": "approved", "body": "fine", "commit_id": hash, "user": eventAccount("target")}, "pull_request": eventPull(12)},
			"reviewed a pull request", "approved #12"},
		{"review asking for changes", "PullRequestReviewEvent",
			map[string]any{"action": "created", "review": map[string]any{"state": "changes_requested"}, "pull_request": eventPull(12)},
			"reviewed a pull request", "requested changes on #12"},
		{"review that only comments", "PullRequestReviewEvent",
			map[string]any{"action": "updated", "review": map[string]any{"state": "commented"}, "pull_request": eventPull(12)},
			"reviewed a pull request", "commented on #12"},
		{"review dismissed", "PullRequestReviewEvent",
			map[string]any{"action": "dismissed", "review": map[string]any{"state": "dismissed"}, "pull_request": eventPull(12)},
			"reviewed a pull request", "review dismissed on #12"},
		{"review in a state with no word for it", "PullRequestReviewEvent",
			map[string]any{"action": "created", "review": map[string]any{"state": "PENDING_REVIEW"}, "pull_request": eventPull(12)},
			"reviewed a pull request", "pending review #12"},
		{"review event with no review", "PullRequestReviewEvent", map[string]any{"action": "created", "pull_request": eventPull(12)},
			"reviewed a pull request", "created"},

		{"pull request merged", "PullRequestEvent", map[string]any{"action": "merged", "number": 41, "pull_request": eventPull(41)},
			"pull request", "merged #41"},
		{"pull request numbered only inside", "PullRequestEvent", map[string]any{"action": "closed", "pull_request": eventPull(42)},
			"pull request", "closed #42"},
		{"comment on a review", "PullRequestReviewCommentEvent",
			map[string]any{"action": "created", "comment": map[string]any{"body": "a nit", "path": "main.go"}, "pull_request": eventPull(12)},
			"commented on a pull request review", "#12"},

		{"issue opened", "IssuesEvent",
			map[string]any{"action": "opened", "issue": map[string]any{"number": 7, "title": "Crash on start", "state": "open", "user": eventAccount("target")}},
			"issue", "opened #7: Crash on start"},
		// A title is something somebody typed: it is put on one line, with
		// nothing in it that could drive a terminal.
		{"issue with a title over several lines", "IssuesEvent",
			map[string]any{"action": "closed", "issue": map[string]any{"number": 8, "title": "Crash\non\tstart\x1b[31m  again"}},
			"issue", "closed #8: Crash on start [31m again"},
		{"issue with a very long title", "IssuesEvent",
			map[string]any{"action": "labeled", "issue": map[string]any{"number": 9, "title": strings.Repeat("x", 300)}},
			"issue", "labeled #9: " + strings.Repeat("x", 80) + "..."},

		{"comment on an issue", "IssueCommentEvent",
			map[string]any{"action": "created", "issue": map[string]any{"number": 7, "title": "Crash on start", "state": "open"}, "comment": map[string]any{"body": "same here"}},
			"commented on an issue", "#7: Crash on start"},
		// GitHub files this under the same event type. The payload says the
		// thread is a pull request, and so does the report.
		{"comment on a pull request", "IssueCommentEvent",
			map[string]any{"action": "created", "issue": map[string]any{"number": 12, "title": "Fix the build", "state": "open",
				"pull_request": map[string]any{"url": "https://api.github.com/repos/acme-corp/platform/pulls/12"}}, "comment": map[string]any{"body": "looks right"}},
			"commented on a pull request", "#12: Fix the build"},
		{"comment event with no thread", "IssueCommentEvent", map[string]any{"action": "created"}, "commented on an issue", "created"},

		{"comment on a commit", "CommitCommentEvent",
			map[string]any{"action": "created", "comment": map[string]any{"commit_id": hash, "body": "why this", "path": nil, "line": nil}},
			"commented on a commit", "ab12ab1"},
		{"comment on something that is no commit", "CommitCommentEvent",
			map[string]any{"action": "created", "comment": map[string]any{"commit_id": "not-a-commit"}},
			"commented on a commit", "created"},

		{"star", "WatchEvent", map[string]any{"action": "started"}, "starred", ""},
		{"discussion", "DiscussionEvent",
			map[string]any{"action": "created", "discussion": map[string]any{"number": 5, "title": "Roadmap", "state": "open"}},
			"discussion", "created #5: Roadmap"},
		{"a type this version has no word for", "SomethingNewEvent", map[string]any{"action": "happened"}, "SomethingNewEvent", "happened"},
	}
	report, got := runEventCases(t, cases)

	for _, c := range cases {
		a, ok := got[c.name]
		if !ok {
			t.Errorf("%s: the event is not in the report", c.name)
			continue
		}
		if a.Kind != c.wantKind || a.Detail != c.wantDetail {
			t.Errorf("%s: recorded as %q with the detail %q, want %q with %q", c.name, a.Kind, a.Detail, c.wantKind, c.wantDetail)
		}
	}
	if len(gapsOf(report, "activity")) != 0 {
		t.Errorf("every payload could be read, yet gaps were recorded: %v", gapsOf(report, "activity"))
	}
	if strings.Contains(reportText(t, report), "example.com") {
		t.Error("a fork name that is not a repository's reached the report")
	}
}

// TestActivityCountsWhoWasLetIn: giving somebody access to a repository, and
// being given it, are the strongest ties the feed shows. Both are counted
// over the events read, and the logins stay in the details: a login is
// public.
func TestActivityCountsWhoWasLetIn(t *testing.T) {
	added := func(repo, at, login string) map[string]any {
		return eventFixture("MemberEvent", repo, at, map[string]any{"action": "added", "member": eventAccount(login)})
	}
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		added("target/app", "2026-11-01T10:00:00Z", "a-friend"),
		// The same account let into a second repository is one account.
		added("target/site", "2026-11-02T10:00:00Z", "A-Friend"),
		added("acme-corp/platform", "2026-11-03T10:00:00Z", "octocat"),
		// The account itself let in, twice into the same repository.
		added("a-friend/side-project", "2026-11-04T10:00:00Z", "target"),
		added("A-Friend/Side-Project", "2026-11-05T10:00:00Z", "Target"),
		added("octo-labs/engine", "2026-11-06T10:00:00Z", "target"),
		// Not counted: another action, no login, a login that is none.
		eventFixture("MemberEvent", "target/app", "2026-11-07T10:00:00Z", map[string]any{"action": "removed", "member": eventAccount("someone-removed")}),
		eventFixture("MemberEvent", "target/app", "2026-11-08T10:00:00Z", map[string]any{"action": "added"}),
		added("target/app", "2026-11-09T10:00:00Z", "not a login"),
		eventFixture("PushEvent", "target/app", "2026-11-10T10:00:00Z", map[string]any{"ref": "refs/heads/main"}),
	}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Activity{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if s, ok := statOf(report, "Accounts given access to a repository"); !ok || s.Value != 2 || s.Collector != "activity" {
		t.Errorf("accounts given access = %+v (found %v), want a-friend and octocat", s, ok)
	}
	if s, ok := statOf(report, "Repositories the account was given access to"); !ok || s.Value != 2 {
		t.Errorf("repositories the account was let into = %+v (found %v), want 2", s, ok)
	}
	text := reportText(t, model.Report{Activity: report.Activity})
	for _, login := range []string{"added a-friend as a collaborator", "added octocat as a collaborator"} {
		if !strings.Contains(text, login) {
			t.Errorf("the report does not say %q", login)
		}
	}
	if strings.Contains(text, "not a login") {
		t.Error("something that is no login was recorded as an account")
	}
}

// TestActivityNobodyLetInIsAMeasuredZero: a feed that was read and holds no
// such event says zero, for the window it covers.
func TestActivityNobodyLetInIsAMeasuredZero(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		eventFixture("PushEvent", "target/app", "2026-11-03T10:00:00Z", nil),
	}))
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Activity{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	for _, label := range []string{"Accounts given access to a repository", "Repositories the account was given access to"} {
		if s, ok := statOf(task.Report(), label); !ok || s.Value != 0 || !strings.Contains(s.Note, "Over the window the feed covers") {
			t.Errorf("%s = %+v (found %v), want a measured 0 that says what it covers", label, s, ok)
		}
	}
}

// TestActivityOddPayloadCostsItsDetailOnly: a payload that is not shaped as
// expected used to fail the page it was on, and the ninety nine events
// beside it. Now it loses its own detail, and the report says how many did.
func TestActivityOddPayloadCostsItsDetailOnly(t *testing.T) {
	odd := func(kind, at, payload string) string {
		return `{"type":"` + kind + `","created_at":"` + at + `","repo":{"name":"acme-corp/platform"},"payload":` + payload + `}`
	}
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, `[`+strings.Join([]string{
		odd("IssuesEvent", "2026-11-01T10:00:00Z", `"a string where an object belongs"`),
		odd("PullRequestEvent", "2026-11-02T10:00:00Z", `{"action":"opened","number":"forty one"}`),
		odd("MemberEvent", "2026-11-03T10:00:00Z", `{"action":"added","member":"a-friend"}`),
		odd("GollumEvent", "2026-11-04T10:00:00Z", `{"pages":{"title":"Home"}}`),
		odd("WatchEvent", "2026-11-05T10:00:00Z", `{"action":7}`),
		odd("PullRequestEvent", "2026-11-06T10:00:00Z", `{"action":"opened","number":1e40}`),
		odd("ForkEvent", "2026-11-07T10:00:00Z", `[1,2,3]`),
		// These two are whole: a payload of null, and an ordinary one.
		odd("PublicEvent", "2026-11-08T10:00:00Z", `null`),
		odd("IssuesEvent", "2026-11-09T10:00:00Z", `{"action":"opened","issue":{"number":7,"title":"Crash on start"}}`),
	}, ",")+`]`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Activity{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Activity) != 9 {
		t.Fatalf("events = %d, want all 9", len(report.Activity))
	}
	// Newest first.
	if a := report.Activity[0]; a.Kind != "issue" || a.Detail != "opened #7: Crash on start" {
		t.Errorf("the event with an ordinary payload is recorded as %+v", a)
	}
	if a := report.Activity[1]; a.Kind != "made public" || a.Detail == "" {
		t.Errorf("the event with a null payload is recorded as %+v", a)
	}
	for _, a := range report.Activity[2:] {
		// Nothing of a payload read half way is used: not the action that
		// parsed before the field that did not.
		if a.Detail != "" || a.Kind == "" {
			t.Errorf("an event whose payload could not be read is recorded as %+v", a)
		}
	}
	if !hasGap(report, "activity", "7 event(s) carried a payload that is not shaped the way this version reads it") {
		t.Errorf("the payloads that could not be read are not accounted for: %v", report.Warnings)
	}
	if hasGap(report, "activity", "could not be read in full") {
		t.Errorf("one odd payload failed the feed: %v", gapsOf(report, "activity"))
	}
	if s, _ := statOf(report, "Accounts given access to a repository"); s.Value != 0 {
		t.Errorf("an account was counted from a payload that could not be read: %+v", s)
	}
}

// TestActivityPrivateForkKeepsItsName: the feed holds public events, so a
// fork marked private is not expected in it. One that is keeps the event and
// loses the name.
func TestActivityPrivateForkKeepsItsName(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(eventsPath).reply(http.StatusOK, toJSON(t, []any{
		eventFixture("ForkEvent", "acme-corp/platform", "2026-11-03T10:00:00Z",
			map[string]any{"action": "forked", "forkee": map[string]any{"full_name": "target/unreleased-fork", "private": true, "fork": true}}),
	}))
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Activity{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Activity) != 1 || report.Activity[0].Kind != "forked" || report.Activity[0].Detail != "" {
		t.Errorf("events = %+v, want the fork listed with no name", report.Activity)
	}
	if strings.Contains(reportText(t, report), "unreleased-fork") {
		t.Error("the name of a private fork reached the report")
	}
	if !hasWithheld(report, "activity", "1 fork(s) are marked private in the feed, so the name of the fork was left out") {
		t.Errorf("the name was dropped without a word: %v", report.Warnings)
	}
}
