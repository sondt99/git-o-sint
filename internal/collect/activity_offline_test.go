package collect

import (
	"fmt"
	"net/http"
	"strconv"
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
