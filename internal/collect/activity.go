package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// Activity reads the account's recent public events.
//
// This is a window, not a history, and the report must never let it read as
// one. GitHub stops the feed at three pages of 100 (page four answers 422),
// and for a very active account that was measured at about five days. For a
// quieter one a single page reached back a month. So the collector reports
// the span it actually covered alongside the events.
//
// It earns its place anyway: it is the only surface that shows what the
// account did this week, including things no other collector reads, such as
// a repository being made public or a fork being created.
type Activity struct{}

// Name implements Collector.
func (Activity) Name() string { return "activity" }

type eventJSON struct {
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
	Repo      struct {
		Name string `json:"name"`
	} `json:"repo"`
	Payload struct {
		Action  string `json:"action"`
		RefType string `json:"ref_type"`
		Ref     string `json:"ref"`
	} `json:"payload"`
}

// eventWords turns an event type into what a person would call it. Types not
// listed fall back to the raw name, so a new event type shows up rather than
// vanishing.
var eventWords = map[string]string{
	"PushEvent":                     "pushed commits",
	"PullRequestEvent":              "pull request",
	"PullRequestReviewEvent":        "reviewed a pull request",
	"PullRequestReviewCommentEvent": "commented on a pull request review",
	"IssuesEvent":                   "issue",
	"IssueCommentEvent":             "commented on an issue",
	"CreateEvent":                   "created",
	"DeleteEvent":                   "deleted",
	"ForkEvent":                     "forked",
	"WatchEvent":                    "starred",
	"PublicEvent":                   "made public",
	"ReleaseEvent":                  "published a release",
	"MemberEvent":                   "collaborator change",
	"CommitCommentEvent":            "commented on a commit",
	"GollumEvent":                   "edited a wiki",
}

// Collect implements Collector.
func (a Activity) Collect(ctx context.Context, t *Task) error {
	pages := t.Opts.ActivityPages
	if pages <= 0 {
		t.Warn(a.Name(), "recent activity was not read in this scan")
		return nil
	}
	if pages > 3 {
		pages = 3
	}
	source := "GET /users/{login}/events/public"
	path := fmt.Sprintf("/users/%s/events/public?per_page=100", t.Target)

	var out []model.Activity
	more, err := t.Client.PaginateMore(ctx, path, "", pages, func(page []byte) (bool, error) {
		var chunk []eventJSON
		if err := json.Unmarshal(page, &chunk); err != nil {
			return false, err
		}
		for _, ev := range chunk {
			kind, ok := eventWords[ev.Type]
			if !ok {
				kind = ev.Type
			}
			out = append(out, model.Activity{
				Kind:   kind,
				Repo:   ev.Repo.Name,
				At:     ev.CreatedAt,
				Detail: eventDetail(ev),
				Prov:   Prov(source, model.Verified, "public event from the account's feed"),
			})
		}
		return len(chunk) > 0, nil
	})
	if err != nil && ctx.Err() == nil {
		t.Warn(a.Name(), "the public events feed could not be read in full (%v)", err)
	}
	if len(out) == 0 {
		return nil
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	t.SetActivity(out)

	oldest, newest := out[len(out)-1].At, out[0].At
	days := int(newest.Sub(oldest).Hours()/24) + 1
	// The feed being a short window is how GitHub works, and is a note. The
	// scan stopping before the end of that window is a different thing: it
	// is this scan's own cap, and the section is short because of it.
	if more {
		t.Warn(a.Name(), "read the newest %d events and stopped at the scan's own page cap, while the feed held more: older events that GitHub still keeps are not in this report", len(out))
	}
	t.Note(a.Name(), "recent activity is a window, not a history: %d events covering %d day(s), from %s to %s. GitHub keeps no more than about 300 events in this feed",
		len(out), days, oldest.Format("2006-01-02"), newest.Format("2006-01-02"))
	t.AddStats(model.Stat{Label: "Recent public events", Value: len(out),
		Note: fmt.Sprintf("covering %d day(s), the whole of what the feed still holds or the pages read", days)})
	return nil
}

func eventDetail(ev eventJSON) string {
	switch ev.Type {
	case "CreateEvent", "DeleteEvent":
		if ev.Payload.Ref != "" {
			return ev.Payload.RefType + " " + ev.Payload.Ref
		}
		return ev.Payload.RefType
	default:
		return ev.Payload.Action
	}
}
