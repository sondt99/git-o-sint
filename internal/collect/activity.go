package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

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
// a repository being made public, a fork being created, or somebody being
// let into a repository.
type Activity struct{}

// Name implements Collector.
func (Activity) Name() string { return "activity" }

type eventJSON struct {
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
	Repo      struct {
		Name string `json:"name"`
	} `json:"repo"`
	// Payload is read on its own, one event at a time, so that an event
	// whose payload is not shaped as expected loses its detail and nothing
	// else. Read as part of the page, one such event failed all hundred.
	Payload json.RawMessage `json:"payload"`
}

// eventPayload holds, of every payload, the fields a detail is built from.
//
// The shapes were read off live events on 2026-12-12: 4977 from the public
// timeline and 899 from three accounts' own feeds, at least one of every
// type GitHub documents. What each type carried, and nothing is assumed
// beyond it:
//
//	PushEvent                      before, head, push_id, ref, repository_id.
//	                               No commits and no count any more.
//	CreateEvent                    ref, ref_type, full_ref, master_branch,
//	                               description, pusher_type. All 264 seen
//	                               were branches: no tag and no repository.
//	DeleteEvent                    ref, ref_type (branch or tag), full_ref,
//	                               pusher_type.
//	MemberEvent                    action "added", member (an account).
//	PublicEvent                    nothing: the payload is empty.
//	ForkEvent                      action "forked", forkee (a repository).
//	ReleaseEvent                   action "published", release.
//	GollumEvent                    pages, each with action, title, page_name.
//	PullRequestEvent               action, number, and a pull_request cut
//	                               down to base, head, id, number, url.
//	PullRequestReviewEvent         action, review (with its state), and the
//	                               same cut down pull_request.
//	PullRequestReviewCommentEvent  action "created", comment, pull_request.
//	IssuesEvent                    action, issue (number, title).
//	IssueCommentEvent              action "created", comment, issue. The
//	                               issue carries a pull_request key when the
//	                               thread is one: 79 of 117 were.
//	CommitCommentEvent             action "created", comment (commit_id).
//	WatchEvent                     action "started".
//	DiscussionEvent                action "created", discussion.
//
// No payload carries author_association: the feed cannot say where the
// account has access, which is why Access reads the threads themselves.
type eventPayload struct {
	Action  string `json:"action"`
	RefType string `json:"ref_type"`
	Ref     string `json:"ref"`
	Number  int    `json:"number"`
	Member  *struct {
		Login string `json:"login"`
	} `json:"member"`
	Forkee *struct {
		FullName string `json:"full_name"`
		Private  bool   `json:"private"`
	} `json:"forkee"`
	Release *struct {
		TagName    string `json:"tag_name"`
		Name       string `json:"name"`
		Prerelease bool   `json:"prerelease"`
	} `json:"release"`
	Pages []struct {
		Action   string `json:"action"`
		Title    string `json:"title"`
		PageName string `json:"page_name"`
	} `json:"pages"`
	Review *struct {
		State string `json:"state"`
	} `json:"review"`
	PullRequest *struct {
		Number int `json:"number"`
	} `json:"pull_request"`
	Issue *struct {
		Number      int              `json:"number"`
		Title       string           `json:"title"`
		PullRequest *json.RawMessage `json:"pull_request"`
	} `json:"issue"`
	Comment *struct {
		CommitID string `json:"commit_id"`
	} `json:"comment"`
	Discussion *struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
	} `json:"discussion"`
}

// payload reads the event's payload, and reports false for one that is not
// shaped the way its fields are declared above.
func (ev eventJSON) payload() (eventPayload, bool) {
	var p eventPayload
	if len(ev.Payload) == 0 {
		return p, true
	}
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		// A payload read half way is not used at all: a detail built from
		// the half that parsed would look like a whole one.
		return eventPayload{}, false
	}
	return p, true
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
	"DiscussionEvent":               "discussion",
}

const (
	// eventTitleMax and eventNameMax cut what somebody else typed: a title,
	// and a name such as a branch. A detail says which thread or branch, and
	// is not the place to quote one at length.
	eventTitleMax = 80
	eventNameMax  = 100
	// eventPagesMax is how many wiki pages one event's detail names.
	eventPagesMax = 5
)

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
	// unread counts events whose payload could not be read, and private the
	// forks whose name was held back.
	unread, private := 0, 0
	// added holds the accounts this one let into a repository, and given the
	// repositories it was itself let into, both in lower case.
	added := make(map[string]struct{})
	given := make(map[string]struct{})
	more, err := t.Client.PaginateMore(ctx, path, "", pages, func(page []byte) (bool, error) {
		var chunk []eventJSON
		if err := json.Unmarshal(page, &chunk); err != nil {
			return false, err
		}
		for _, ev := range chunk {
			p, ok := ev.payload()
			if !ok {
				unread++
			}
			switch ev.Type {
			case "MemberEvent":
				if login := eventMember(p); login != "" && p.Action == "added" {
					if !strings.EqualFold(login, t.Target) {
						added[strings.ToLower(login)] = struct{}{}
					} else if ValidRepoName(ev.Repo.Name) {
						given[strings.ToLower(ev.Repo.Name)] = struct{}{}
					}
				}
			case "ForkEvent":
				if p.Forkee != nil && p.Forkee.Private {
					private++
				}
			}
			out = append(out, model.Activity{
				Kind:   eventKind(ev.Type, p),
				Repo:   ev.Repo.Name,
				At:     ev.CreatedAt,
				Detail: eventDetail(ev.Type, p, t.Target),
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
	if unread > 0 {
		t.Warn(a.Name(), "%d event(s) carried a payload that is not shaped the way this version reads it, so they are listed with no detail", unread)
	}
	if private > 0 {
		t.Withheld(a.Name(), "%d fork(s) are marked private in the feed, so the name of the fork was left out", private)
	}
	t.Note(a.Name(), "recent activity is a window, not a history: %d events covering %d day(s), from %s to %s. GitHub keeps no more than about 300 events in this feed",
		len(out), days, oldest.Format("2006-01-02"), newest.Format("2006-01-02"))
	// Both counts are over the window the feed covers. Giving somebody
	// access, and being given it, are the strongest ties this feed shows:
	// each took a decision by somebody who runs the repository.
	t.AddStats(
		model.Stat{Label: "Recent public events", Value: len(out),
			Note: fmt.Sprintf("covering %d day(s), the whole of what the feed still holds or the pages read", days)},
		model.Stat{Label: "Accounts given access to a repository", Value: len(added),
			Note: "distinct accounts the events read show this account adding as a collaborator. Over the window the feed covers, not a history"},
		model.Stat{Label: "Repositories the account was given access to", Value: len(given),
			Note: "repositories the events read show the account itself being added to as a collaborator. Over the window the feed covers, not a history"},
	)
	return nil
}

// eventKind is what a person would call the event.
func eventKind(kind string, p eventPayload) string {
	// GitHub files a comment on a pull request under the event for issues,
	// and 79 of 117 measured were on pull requests. The payload says which,
	// so the report does not call a pull request an issue.
	if kind == "IssueCommentEvent" && p.Issue != nil && p.Issue.PullRequest != nil {
		return "commented on a pull request"
	}
	if word, ok := eventWords[kind]; ok {
		return word
	}
	return kind
}

// eventReviewWords puts a review's state in words that read on before the
// number of the pull request.
var eventReviewWords = map[string]string{
	"approved":          "approved",
	"changes_requested": "requested changes on",
	"commented":         "commented on",
	"dismissed":         "review dismissed on",
}

// eventDetail says what happened, in words, from what the payload carries.
// It never asks for anything: an event whose payload lacks the fields named
// on eventPayload gets a shorter detail, or none.
func eventDetail(kind string, p eventPayload, target string) string {
	action := eventText(p.Action, eventNameMax)
	switch kind {
	case "CreateEvent", "DeleteEvent":
		return eventJoin(eventText(p.RefType, eventNameMax), eventText(p.Ref, eventNameMax))
	case "PushEvent":
		return eventPushed(p.Ref)
	case "MemberEvent":
		return eventMemberDetail(p, target)
	case "PublicEvent":
		// The payload is empty. The event itself is the statement: GitHub
		// records it when a private repository is made public.
		return "the repository was private until this moment"
	case "ForkEvent":
		// The feed holds public events only, so a private fork is not
		// expected in it. One marked that way keeps its name to itself.
		if p.Forkee != nil && !p.Forkee.Private && ValidRepoName(p.Forkee.FullName) {
			return "to " + p.Forkee.FullName
		}
		return ""
	case "ReleaseEvent":
		return eventRelease(p, action)
	case "GollumEvent":
		return eventPages(p)
	case "PullRequestReviewEvent":
		if p.Review == nil {
			return action
		}
		state := strings.ToLower(strings.TrimSpace(p.Review.State))
		words, known := eventReviewWords[state]
		if !known {
			words = eventText(strings.ReplaceAll(state, "_", " "), eventNameMax)
		}
		number := 0
		if p.PullRequest != nil {
			number = p.PullRequest.Number
		}
		return eventJoin(words, eventThread(number, ""))
	case "PullRequestEvent":
		number := p.Number
		if number <= 0 && p.PullRequest != nil {
			number = p.PullRequest.Number
		}
		return eventJoin(action, eventThread(number, ""))
	case "PullRequestReviewCommentEvent":
		if p.PullRequest != nil && p.PullRequest.Number > 0 {
			return eventThread(p.PullRequest.Number, "")
		}
		return action
	case "IssuesEvent":
		if p.Issue == nil {
			return action
		}
		return eventJoin(action, eventThread(p.Issue.Number, p.Issue.Title))
	case "IssueCommentEvent":
		if p.Issue != nil && p.Issue.Number > 0 {
			return eventThread(p.Issue.Number, p.Issue.Title)
		}
		return action
	case "DiscussionEvent":
		if p.Discussion == nil {
			return action
		}
		return eventJoin(action, eventThread(p.Discussion.Number, p.Discussion.Title))
	case "CommitCommentEvent":
		if p.Comment != nil && removedCommitID(p.Comment.CommitID) {
			return p.Comment.CommitID[:7]
		}
		return action
	case "WatchEvent":
		// "started" is the only action there is, and it means starred: the
		// kind already says so.
		if p.Action == "started" {
			return ""
		}
		return action
	}
	return action
}

// eventMember returns the account a MemberEvent is about, or "" when the
// payload names none that is shaped like a login.
func eventMember(p eventPayload) string {
	if p.Member == nil || !validGitHubLogin(p.Member.Login) || !plainLogin(p.Member.Login) {
		return ""
	}
	return p.Member.Login
}

// eventMemberDetail says who was let into the repository.
//
// The event sits in the feed of whoever acted, and that is not always the
// one who gave access. Measured on ten of them: in six the member added was
// the account whose feed it is, let into somebody else's repository. In two
// a person added somebody else, to its own repository and to an
// organization's. In two the actor was the organization that owns the
// repository. So the payload's member is held against the account to tell
// the two directions apart.
func eventMemberDetail(p eventPayload, target string) string {
	action := eventText(p.Action, eventNameMax)
	login := eventMember(p)
	switch {
	case login == "":
		return action
	case p.Action != "added":
		return eventJoin(action, login)
	case strings.EqualFold(login, target):
		return "the account itself was added as a collaborator"
	default:
		return "added " + login + " as a collaborator"
	}
}

// eventPushed names the branch or tag a push went to, from the full ref the
// payload carries.
func eventPushed(ref string) string {
	words := ""
	if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		ref, words = name, "to "
	} else if name, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
		ref, words = name, "to tag "
	}
	if ref = eventText(ref, eventNameMax); ref == "" {
		return ""
	}
	return words + ref
}

// eventRelease names the release: its tag, the name it was given when that
// is something else, and whether it was marked a prerelease.
func eventRelease(p eventPayload, action string) string {
	if p.Release == nil {
		return action
	}
	tag := eventText(p.Release.TagName, eventNameMax)
	name := eventText(p.Release.Name, eventTitleMax)
	detail := tag
	switch {
	case tag == "":
		detail = name
	case name != "" && name != tag:
		detail = tag + ": " + name
	}
	if detail == "" {
		return action
	}
	if p.Release.Prerelease {
		detail += " (prerelease)"
	}
	// "published" is the one action GitHub documents and the one seen, and
	// the kind already says it.
	if action != "" && action != "published" {
		detail = action + " " + detail
	}
	return detail
}

// eventPages lists the wiki pages an edit touched, each with what was done
// to it.
func eventPages(p eventPayload) string {
	var parts []string
	for _, page := range p.Pages {
		name := eventText(page.Title, eventTitleMax)
		if name == "" {
			name = eventText(page.PageName, eventTitleMax)
		}
		if name == "" {
			continue
		}
		parts = append(parts, eventJoin(eventText(page.Action, eventNameMax), name))
	}
	if extra := len(parts) - eventPagesMax; extra > 0 {
		return strings.Join(parts[:eventPagesMax], ", ") + fmt.Sprintf(" and %d more", extra)
	}
	return strings.Join(parts, ", ")
}

// eventThread names a thread by its number, with its title when the payload
// carries one.
func eventThread(number int, title string) string {
	if number <= 0 {
		return ""
	}
	out := "#" + strconv.Itoa(number)
	if title = eventText(title, eventTitleMax); title != "" {
		out += ": " + title
	}
	return out
}

// eventJoin puts the parts that are not empty side by side.
func eventJoin(parts ...string) string {
	kept := parts[:0:0]
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, " ")
}

// eventText makes something somebody typed fit on one line of a report: a
// title, a branch name, a wiki page. Line breaks and other control
// characters become spaces, runs of space collapse, and it is cut at max
// characters.
func eventText(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "..."
	}
	return s
}
