package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/limiter"
	"github.com/sondt99/gosint/internal/model"
)

// Removed finds commits that a later push took out of a branch: a force push,
// an amend, a reset.
//
// Taking a commit out of a branch does not take it off GitHub. It is served
// by its id for as long as GitHub keeps it, and the public events feed says
// where every push started from. So what an account removed in the last
// weeks can be read by anyone, and is often exactly what it meant to unsay:
// a credential, a work address, a name.
//
// Measured on 2026-12-11, on 381 pushes taken from the global public feed:
//
//   - A PushEvent no longer lists its commits. Its payload holds before,
//     head, ref, push_id and repository_id and nothing else.
//   - GET /repos/{repo}/compare/{head}...{before} asks the question the
//     wrong way round on purpose. With the new tip as the base, the commits
//     it returns are the ones reachable from where the branch was and not
//     from where the push left it: what the push removed.
//   - 342 ordinary pushes answered status "behind", ahead_by 0,
//     total_commits 0 and no commits.
//   - 13 answered "diverged". Wherever it was looked at, ahead_by,
//     total_commits and the number of commits were equal, the commits came
//     oldest first and the last of them was before itself. The status is
//     not read here: a branch set back to an older commit answers "ahead"
//     (seen comparing two branches, never on a push), and the commits are
//     what counts either way.
//   - 26 answered 404. The reason was read for 16 of them and was the same
//     each time, "No common ancestor", with the repository public and both
//     commits still served. Such a push replaced the branch with a history
//     that shares nothing with the old one, which removes everything the
//     branch held. The client keeps only the status of a 404, so here that
//     cannot be told apart from a repository that is gone, and none of what
//     was removed is listed. It is reported as a gap that names the pushes.
//
// The feed is short: about 90 days and 300 events at most. This shows what
// was removed lately, never everything that was.
type Removed struct{}

// Name implements Collector.
func (Removed) Name() string { return "removed" }

const (
	removedSource = "GET /repos/{repo}/compare/{head}...{before}, for a PushEvent in GET /users/{login}/events/public"
	// removedMessageMax caps a commit message. A message can be megabytes
	// (a squash that pastes a whole log), and the report wants what was
	// said, not all of it.
	removedMessageMax = 2000
	// removedCompareMax is how many commits one comparison returns. Past it
	// total_commits still gives the true number.
	removedCompareMax = 250
	// removedNamed is how many pushes that could not be compared are named
	// in the gap. They are leads to follow by hand, not a list.
	removedNamed = 5
	// removedWipedSource is where a wiped branch's commits are read from.
	removedWipedSource = "GET /repos/{repo}/commits?sha={before}, for a push GitHub cannot compare because the two sides share no commit"
	// removedWipedPage is how many commits of a wiped branch are listed,
	// one page. The branch may be years deep, and the newest hundred say
	// what was there; the count is not known at all, so nothing is claimed
	// about the rest beyond that it existed.
	removedWipedPage = 100
	// removedNoAncestor is GitHub's wording when the two sides of a
	// comparison share no commit at all. Measured on live pushes: of 381
	// compared, 26 answered 404 and every body read said this.
	removedNoAncestor = "No common ancestor"
)

// removedEvent is one entry of the events feed. The payload is kept raw:
// every event type has its own, and a field that is a string in one type and
// an object in another must not fail the whole page.
type removedEvent struct {
	Type      string    `json:"type"`
	Public    *bool     `json:"public"`
	CreatedAt time.Time `json:"created_at"`
	Repo      struct {
		Name string `json:"name"`
	} `json:"repo"`
	Payload json.RawMessage `json:"payload"`
}

// removedPush is a push that moved a branch that already existed.
type removedPush struct {
	repo, ref    string
	head, before string
	at           time.Time
}

// removedFeed is what the events feed gave.
type removedFeed struct {
	pushes []removedPush
	// answered is false when not one page of the feed was read.
	answered bool
	events   int
	// more: the scan's page cap stopped the read while the feed held more.
	more bool
	// unreadable counts pushes that do not say what they moved.
	unreadable int
	// hidden counts pushes the feed itself marks as not public.
	hidden int
}

// removedCompare is the part of a comparison this reads. The commits have
// the shape of every other commit the REST API serves.
type removedCompare struct {
	TotalCommits int          `json:"total_commits"`
	Commits      []commitJSON `json:"commits"`
}

// Collect implements Collector.
func (r Removed) Collect(ctx context.Context, t *Task) error {
	lookups := t.Opts.RemovedLookups
	if lookups <= 0 {
		t.Warn(r.Name(), "commits removed from a branch by a later push were not looked for in this scan")
		return nil
	}
	pages := t.Opts.ActivityPages
	if pages <= 0 {
		t.Warn(r.Name(), "commits removed from a branch by a later push were not looked for: they are found through the public events feed, and this scan was told to read none of it")
		return nil
	}

	feed, err := r.readFeed(ctx, t, pages)
	if err != nil {
		return err
	}
	if !feed.answered {
		return nil
	}
	if feed.more {
		t.Warn(r.Name(), "read the newest %d events and stopped at the scan's own page cap, while the feed held more: pushes further back were not checked", feed.events)
	}
	if feed.unreadable > 0 {
		t.Warn(r.Name(), "%d push(es) in the feed did not say which repository they moved, or from where to where, so they could not be checked", feed.unreadable)
	}
	if feed.hidden > 0 {
		t.Withheld(r.Name(), "%d push(es) the feed marks as not public were left out", feed.hidden)
	}

	todo := feed.pushes
	if len(todo) > lookups {
		t.Warn(r.Name(), "%d push(es) were left unchecked: this scan checks the newest %d of the %d in the feed that moved an existing branch", len(todo)-lookups, lookups, len(todo))
		todo = todo[:lookups]
	}

	var (
		out []model.RemovedCommit
		// checked counts the pushes GitHub compared.
		checked, removing, total int
		// cut counts pushes that removed more than one comparison returns,
		// unlisted the commits that are counted and not listed because of it.
		cut, unlisted int
		// broken counts commits returned without a usable id.
		broken int
		// othersAddresses counts the addresses that were not recorded.
		othersAddresses int
		unserved        []removedPush
		// wiped counts pushes that replaced a branch with an unrelated
		// history, and wipedFailed those whose commits could not be read.
		wiped, wipedFailed int
		// wipedCapped counts wiped branches that held more than one page.
		wipedCapped  int
		private      int
		failed       int
		firstFailure error
		// stopped is how many pushes were left when the allowance ran out.
		stopped int
	)
	visible := r.knownPublic(t)

pushes:
	for i, p := range todo {
		if ctx.Err() != nil {
			break
		}
		t.Say(r.Name(), "comparing push %d of %d", i+1, len(todo))

		state, err := r.visibility(ctx, t, p.repo, visible)
		var cmp removedCompare
		if err == nil && state == removedRepoPublic {
			err = t.Client.GetJSON(ctx, fmt.Sprintf("/repos/%s/compare/%s...%s", p.repo, p.head, p.before), &cmp)
		}
		switch {
		case err != nil && ctx.Err() != nil:
			// Not a failure of the request: the scan was stopped under it.
			// An answer that did arrive is still read, below.
			break pushes
		case state == removedRepoPrivate:
			private++
			continue
		case state == removedRepoGone:
			unserved = append(unserved, p)
			continue
		case errors.Is(err, ghclient.ErrNotFound):
			// A 404 here covers two different things, and only GitHub's
			// own message tells them apart. "No common ancestor" is not a
			// missing repository: it is a push that replaced the branch
			// with a history sharing no commit with the old one, so the
			// push removed everything the branch held. That is the most
			// thorough rewrite there is, and leaving it as a failed
			// comparison hid it.
			if msg, _ := ghclient.NotFoundMessage(err); !strings.Contains(msg, removedNoAncestor) {
				unserved = append(unserved, p)
				continue
			}
			wiped++
			n, full, perr := r.readWiped(ctx, t, p, &out, &broken, &othersAddresses)
			if perr != nil {
				if ctx.Err() != nil {
					break pushes
				}
				if errors.Is(perr, limiter.ErrExhausted) {
					stopped = len(todo) - i
					break pushes
				}
				wipedFailed++
				if firstFailure == nil {
					firstFailure = perr
				}
				continue
			}
			checked++
			if n > 0 {
				removing++
				total += n
			}
			if full {
				wipedCapped++
			}
			continue
		case errors.Is(err, limiter.ErrExhausted):
			// Every later request would be refused the same way.
			stopped = len(todo) - i
			break pushes
		case err != nil:
			failed++
			if firstFailure == nil {
				firstFailure = err
			}
			continue
		}
		checked++

		// total_commits is GitHub's count of what the push removed. The
		// list stops at 250, and can never hold more than the count.
		count := max(cmp.TotalCommits, len(cmp.Commits))
		if count == 0 {
			continue
		}
		removing++
		total += count
		if count > len(cmp.Commits) {
			cut++
			unlisted += count - len(cmp.Commits)
		}
		// Oldest first is how GitHub returns them. The report lists newest
		// first, like every other list in it.
		for j := len(cmp.Commits) - 1; j >= 0; j-- {
			rec, ok, withheld := removedRecord(p, cmp.Commits[j], t.Target)
			if !ok {
				broken++
				continue
			}
			if withheld {
				othersAddresses++
			}
			out = append(out, rec)
		}
	}

	// Kept on a cancelled scan too: what was read is true, and the runner
	// records that the collector was cut short.
	if len(out) > 0 {
		t.SetRemoved(out)
	}

	if len(unserved) > 0 {
		t.Warn(r.Name(), "%d push(es) could not be compared: GitHub answered 404 without saying the two sides share no commit, so the repository is gone or private now, or GitHub no longer keeps one of the commits. The answer does not say which, and commits they removed are missing from this report. To check by hand: %s",
			len(unserved), removedNames(unserved))
	}
	if wiped > 0 {
		t.Note(r.Name(), "%d push(es) replaced a branch with a history sharing no commit with the old one, which removes every commit the branch held. GitHub cannot compare the two sides, so what they removed was read from the old tip instead, newest first", wiped)
	}
	if wipedCapped > 0 {
		t.Warn(r.Name(), "%d branch(es) that a push replaced outright held more than the newest %d commits listed here. GitHub does not say how many, so the rest are missing and uncounted", wipedCapped, removedWipedPage)
	}
	if wipedFailed > 0 {
		t.Warn(r.Name(), "%d push(es) replaced a branch outright, but the commits it held could not be read, so none of them are in this report", wipedFailed)
	}
	if private > 0 {
		t.Withheld(r.Name(), "%d push(es) to repositories that are private now were not compared: only the scanning token can see them", private)
	}
	if failed > 0 {
		t.Warn(r.Name(), "%d push(es) could not be checked because a request failed (the first failure: %v), so commits they removed are missing", failed, firstFailure)
	}
	if stopped > 0 {
		t.Warn(r.Name(), "the request allowance ran out with %d push(es) still to check, so commits they removed are missing", stopped)
	}
	if cut > 0 {
		t.Warn(r.Name(), "%d push(es) removed more commits than one comparison returns (%d): %d removed commit(s) are counted and not listed", cut, removedCompareMax, unlisted)
	}
	if broken > 0 {
		t.Warn(r.Name(), "%d removed commit(s) came back without a usable id, and are counted and not listed", broken)
	}
	if othersAddresses > 0 {
		t.Withheld(r.Name(), "the author address of %d removed commit(s) was left out: GitHub does not attribute those commits to this account, and other people's addresses are not collected", othersAddresses)
	}

	t.Note(r.Name(), "removed commits are found through the public events feed, which reaches back about 90 days and 300 events at most. A push older than that leaves no trace here: this is what was removed lately, not everything that ever was")
	t.AddStats(
		model.Stat{Label: "Pushes checked", Value: checked,
			Note: fmt.Sprintf("compared by GitHub, of %d push(es) in the feed that moved an existing branch", len(feed.pushes))},
		model.Stat{Label: "Pushes that removed commits", Value: removing,
			Note: "a force push, an amend or a reset: the branch no longer reaches where it was"},
		model.Stat{Label: "Removed commits", Value: total,
			Note: fmt.Sprintf("GitHub's count over those pushes, %d of them listed. A removed commit may have been pushed again under another id", len(out))},
	)
	return ctx.Err()
}

// readFeed reads the events feed and keeps the pushes that moved a branch
// that already existed, newest first. An error comes back only when the scan
// was cancelled: a feed that could not be read is recorded as a gap.
func (r Removed) readFeed(ctx context.Context, t *Task, pages int) (removedFeed, error) {
	// The same address and the same number of pages as the activity
	// collector, to the letter: the client's cache is keyed on the address,
	// and a second spelling of it would pay for the feed twice.
	if pages > 3 {
		pages = 3
	}
	path := fmt.Sprintf("/users/%s/events/public?per_page=100", t.Target)

	var feed removedFeed
	// What a push did, without when: the key two copies of one event share.
	type move struct{ repo, ref, head, before string }
	seen := make(map[move]struct{})
	more, err := t.Client.PaginateMore(ctx, path, "", pages, func(page []byte) (bool, error) {
		var chunk []removedEvent
		if err := json.Unmarshal(page, &chunk); err != nil {
			return false, err
		}
		feed.answered = true
		feed.events += len(chunk)
		for _, ev := range chunk {
			if ev.Type != "PushEvent" {
				continue
			}
			if ev.Public != nil && !*ev.Public {
				feed.hidden++
				continue
			}
			p, verdict := removedPushOf(ev)
			switch verdict {
			case removedPushUnreadable:
				feed.unreadable++
			case removedPushMoved:
				// An event that arrives between two requests shifts every
				// page by one, and the last push of a page comes back as
				// the first of the next. Compared twice, it would be paid
				// for twice and its commits listed twice.
				key := move{p.repo, p.ref, p.head, p.before}
				if _, dup := seen[key]; !dup {
					seen[key] = struct{}{}
					feed.pushes = append(feed.pushes, p)
				}
			}
		}
		return len(chunk) > 0, nil
	})
	if ctx.Err() != nil {
		return feed, ctx.Err()
	}
	if err != nil {
		// Said whether or not some pages were read. With none, this is the
		// only thing standing between a failure and "nothing was removed".
		t.Warn(r.Name(), "the public events feed could not be read in full (%v), so pushes that removed commits may be missing", err)
	}
	feed.more = more
	sort.SliceStable(feed.pushes, func(i, j int) bool { return feed.pushes[i].at.After(feed.pushes[j].at) })
	return feed, nil
}

type removedPushVerdict int

const (
	// removedPushNothing is a push that cannot have removed anything: it
	// made a new branch, or left the branch where it was.
	removedPushNothing removedPushVerdict = iota
	removedPushMoved
	removedPushUnreadable
)

// removedPushOf reads one PushEvent.
//
// Everything in it ends up in a request path, so nothing is taken on trust:
// the repository has to be owner/name and the two ids have to be commit ids.
func removedPushOf(ev removedEvent) (removedPush, removedPushVerdict) {
	var payload struct {
		Before string `json:"before"`
		Head   string `json:"head"`
		Ref    string `json:"ref"`
	}
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		return removedPush{}, removedPushUnreadable
	}
	// All zeros is git's way of writing "no commit": the branch did not
	// exist before this push, so there was nothing on it to remove. Asking
	// GitHub to compare against it would spend a request on a 404.
	if removedNoCommit(payload.Before) {
		return removedPush{}, removedPushNothing
	}
	// A head of all zeros would be a branch deleted by a push. No PushEvent
	// measured had one, and what it would mean was not measured either, so
	// it is not guessed at.
	if !ValidRepoName(ev.Repo.Name) || !removedCommitID(payload.Head) || !removedCommitID(payload.Before) || removedNoCommit(payload.Head) {
		return removedPush{}, removedPushUnreadable
	}
	if payload.Before == payload.Head {
		return removedPush{}, removedPushNothing
	}
	return removedPush{
		repo: ev.Repo.Name, ref: strings.TrimPrefix(payload.Ref, "refs/heads/"),
		head: payload.Head, before: payload.Before, at: ev.CreatedAt,
	}, removedPushMoved
}

// removedNoCommit reports whether s is the id git uses for "no commit": a
// full id made of zeros. A shorter run of zeros is not that, it is an id
// that cannot be read.
func removedNoCommit(s string) bool {
	return removedCommitID(s) && strings.Trim(s, "0") == ""
}

// removedCommitID reports whether s is a full commit id as GitHub writes
// one: 40 hex digits, or 64 in a repository that uses SHA-256. Both were
// seen in the live feed, so the longer kind is not a case for later.
func removedCommitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

type removedRepoState int

const (
	removedRepoPublic removedRepoState = iota
	removedRepoPrivate
	removedRepoGone
)

// knownPublic starts the list of repositories known to be public with the
// ones the scan already holds: every repository in the report came through
// the door that refuses private ones.
func (r Removed) knownPublic(t *Task) map[string]removedRepoState {
	known := make(map[string]removedRepoState)
	for _, repo := range t.SnapshotRepos() {
		known[strings.ToLower(repo.FullName)] = removedRepoPublic
	}
	return known
}

// visibility says whether a repository may be read into the report.
//
// A push in the public feed was public when it was made. The repository may
// have been made private since, and the comparison is answered relative to
// the caller: a token that can see the repository would be handed its
// commits, and their messages would go into a report on public exposure. A
// comparison carries no private flag to catch that with, so the repository
// is asked once, before anything in it is read.
//
// A caller with no token is only ever served what is public, and is not
// charged the request: its sixty an hour go to the comparisons.
//
// An error comes back when the question got no usable answer. Nothing is
// remembered then, so the next push to the same repository asks again.
func (r Removed) visibility(ctx context.Context, t *Task, repo string, known map[string]removedRepoState) (removedRepoState, error) {
	if t.Anonymous() {
		return removedRepoPublic, nil
	}
	key := strings.ToLower(repo)
	if state, ok := known[key]; ok {
		return state, nil
	}
	var answer struct {
		Private *bool `json:"private"`
	}
	state := removedRepoPublic
	switch err := t.Client.GetJSON(ctx, "/repos/"+repo, &answer); {
	case errors.Is(err, ghclient.ErrNotFound):
		state = removedRepoGone
	case err != nil:
		return removedRepoPublic, err
	case answer.Private == nil:
		// Taking silence for "public" would be the one mistake this
		// function exists to prevent.
		return removedRepoPublic, fmt.Errorf("GitHub did not say whether %s is private", repo)
	case *answer.Private:
		state = removedRepoPrivate
	}
	known[key] = state
	return state, nil
}

// removedRecord maps one commit of a comparison. ok is false for a commit
// with no usable id. withheld reports that the commit carried an author
// address that was not recorded.
func removedRecord(p removedPush, c commitJSON, target string) (rec model.RemovedCommit, ok, withheld bool) {
	if !removedCommitID(c.SHA) {
		return model.RemovedCommit{}, false, false
	}
	rec = model.RemovedCommit{
		Repo: p.repo, Ref: p.ref, SHA: c.SHA, ReplacedBy: p.head,
		Message:    removedMessage(c.Commit.Message),
		AuthorName: c.Commit.Author.Name, AuthoredAt: c.Commit.Author.Date,
		RemovedAt: p.at,
		// Built here and not taken from html_url: the two were the same on
		// every commit measured, and this one cannot point anywhere else.
		URL: "https://github.com/" + p.repo + "/commit/" + c.SHA,
		Prov: Prov(removedSource, model.Verified,
			"GitHub serves this commit, and lists it as reachable from where the branch was before the push and not from where the push left it. That is all this says: the commit may have been rewritten and pushed again under another id (a rebase does that to every commit it moves), and it may still be on another branch"),
	}
	if c.Author != nil {
		rec.AuthorLogin = c.Author.Login
	}
	// The name on a commit is free text, and anyone can write this
	// account's name there. Only GitHub's own attribution makes the address
	// the account's, and a login is the same account in any case and only
	// then. Everybody else's address stays out.
	switch {
	case c.Commit.Author.Email == "":
	case rec.AuthorLogin != "" && strings.EqualFold(rec.AuthorLogin, target):
		rec.AuthorEmail = c.Commit.Author.Email
	default:
		withheld = true
	}
	return rec, true, withheld
}

// readWiped lists what a push removed when GitHub refuses to compare the two
// sides because they share no commit. Everything the branch held is gone, so
// the removed commits are simply the ones reachable from where the branch
// stood before the push. One page of them: a branch can be years deep, and
// the newest hundred say what was there.
//
// It appends to out and returns how many commits were listed, and whether
// the page came back full, which is the only sign that the branch held more.
func (r Removed) readWiped(ctx context.Context, t *Task, p removedPush, out *[]model.RemovedCommit, broken, othersAddresses *int) (listed int, full bool, err error) {
	var page []commitJSON
	path := fmt.Sprintf("/repos/%s/commits?sha=%s&per_page=%d", p.repo, p.before, removedWipedPage)
	if err := t.Client.GetJSON(ctx, path, &page); err != nil {
		return 0, false, err
	}
	for _, c := range page {
		rec, ok, withheld := removedRecord(p, c, t.Target)
		if !ok {
			*broken++
			continue
		}
		if withheld {
			*othersAddresses++
		}
		// Not the comparison's provenance: this commit was reachable from
		// the old tip, which is a different measurement and a different
		// caveat.
		rec.Prov = Prov(removedWipedSource, model.Verified,
			"the push replaced this branch with a history sharing no commit with the old one, so every commit the branch held was removed. This is one of them, read from the old tip of the branch. It may have been rewritten and pushed again under another id")
		*out = append(*out, rec)
		listed++
	}
	// GitHub never says how deep the branch was. A full page is the only
	// sign that there was more, and the caller turns it into a gap.
	return listed, len(page) >= removedWipedPage, nil
}

// removedMessage caps a message at removedMessageMax characters, the
// ellipsis that marks the cut included.
func removedMessage(s string) string {
	runes := []rune(s)
	if len(runes) <= removedMessageMax {
		return s
	}
	return string(runes[:removedMessageMax-3]) + "..."
}

// removedNames writes the first few pushes out for a reader to look up.
func removedNames(pushes []removedPush) string {
	names := make([]string, 0, removedNamed+1)
	for i, p := range pushes {
		if i == removedNamed {
			names = append(names, fmt.Sprintf("and %d more", len(pushes)-removedNamed))
			break
		}
		names = append(names, fmt.Sprintf("%s %s on %s", p.repo, p.ref, p.at.Format("2006-01-02")))
	}
	return strings.Join(names, ", ")
}
