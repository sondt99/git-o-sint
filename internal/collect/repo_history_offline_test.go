package collect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

// deadlineAt is a context whose time runs out the moment done is closed. A
// test cannot sit out a real deadline, and the difference between a budget
// that ran out and a person pressing Ctrl-C decides whether a partial history
// is returned or nothing is.
type deadlineAt struct {
	context.Context
	done chan struct{}
}

func (c *deadlineAt) Done() <-chan struct{} { return c.done }

func (c *deadlineAt) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

const (
	historyRepoPath    = "/repos/acme-corp/engine"
	historyCommitsPath = "/repos/acme-corp/engine/commits"
)

// historyCommit is one row of GET /repos/{owner}/{repo}/commits. login is
// empty for a commit GitHub linked to no account.
func historyCommit(sha, login, name, email, date string, signed bool) map[string]any {
	row := map[string]any{
		"sha":      sha,
		"html_url": "https://github.com/acme-corp/engine/commit/" + sha,
		"commit": map[string]any{
			"message":      "change " + sha,
			"author":       map[string]any{"name": name, "email": email, "date": date},
			"committer":    map[string]any{"date": date},
			"verification": map[string]any{"verified": signed},
		},
	}
	if login != "" {
		row["author"] = map[string]any{"login": login}
	}
	return row
}

func historyRepo(t *testing.T, gh *fakeGitHub, private bool) {
	gh.rest(historyRepoPath).reply(http.StatusOK, toJSON(t, map[string]any{
		"id": 4242, "full_name": "acme-corp/engine", "private": private, "fork": false,
	}))
}

func readHistory(t *testing.T, gh *fakeGitHub, opts RepoHistoryOptions) model.RepoHistory {
	t.Helper()
	h, err := ReadRepoHistory(context.Background(), tokenClient(t, gh), "acme-corp/engine", opts, nil)
	if err != nil {
		t.Fatalf("ReadRepoHistory: %v", err)
	}
	return h
}

func historyHas(h model.RepoHistory, kind model.WarningKind, needle string) bool {
	for _, w := range h.Warnings {
		if w.Kind == kind && strings.Contains(w.Message, needle) {
			return true
		}
	}
	return false
}

// TestRepoHistoryForEveryone: who committed, how much, when, how much is
// signed. Other people are counted by account, and their addresses are in
// nothing the history returns.
func TestRepoHistoryForEveryone(t *testing.T) {
	gh := newFakeGitHub(t)
	historyRepo(t, gh, false)
	gh.rest(historyCommitsPath).reply(http.StatusOK, toJSON(t, []any{
		historyCommit("a4", "a-friend", "A Friend", "a-friend@example.com", "2026-03-04T10:00:00Z", true),
		historyCommit("a3", "target", "Target", "target@example.com", "2026-03-03T10:00:00Z", false),
		historyCommit("a2", "a-friend", "A. Friend", "old-address@example.com", "2025-01-02T10:00:00Z", false),
		// Linked to no account: only the typed name is known, and two such
		// names are two entries, not one person.
		historyCommit("a1", "", "Somebody", "somebody@example.com", "2024-06-01T10:00:00Z", false),
		historyCommit("a0", "", "somebody else", "other@example.com", "2024-05-01T10:00:00Z", false),
	}))

	h := readHistory(t, gh, RepoHistoryOptions{})
	if h.CommitsRead != 5 || !h.Complete || h.RepoID != 4242 {
		t.Fatalf("history = %+v", h)
	}
	if len(h.Authors) != 4 {
		t.Fatalf("authors = %+v, want two accounts and two unlinked names", h.Authors)
	}
	top := h.Authors[0]
	if top.Login != "a-friend" || top.Commits != 2 || top.Signed != 1 {
		t.Errorf("first author = %+v, want a-friend with 2 commits, 1 signed", top)
	}
	if got := top.First.Format("2006-01-02") + ".." + top.Last.Format("2006-01-02"); got != "2025-01-02..2026-03-04" {
		t.Errorf("a-friend's span = %s", got)
	}
	if h.Oldest == nil || h.Newest == nil || h.Oldest.Year() != 2024 || h.Newest.Year() != 2026 {
		t.Errorf("span = %v .. %v", h.Oldest, h.Newest)
	}

	// Nobody was asked about, so nobody's address or commits are returned.
	text := fmt.Sprintf("%+v", h)
	for _, address := range []string{"a-friend@example.com", "old-address@example.com", "target@example.com", "somebody@example.com"} {
		if strings.Contains(text, address) {
			t.Errorf("%s is in a history read for everyone", address)
		}
	}
	if len(h.Commits) != 0 || len(h.Addresses) != 0 {
		t.Errorf("commits %d and addresses %d were returned without an account being asked about", len(h.Commits), len(h.Addresses))
	}
	if !historyHas(h, model.KindWithheld, "other people's commit addresses are not listed") {
		t.Errorf("the history does not say addresses were left out: %+v", h.Warnings)
	}
	if q := gh.requestsTo(historyCommitsPath)[0].param("author"); q != "" {
		t.Errorf("the listing was filtered by author %q", q)
	}
}

// TestRepoHistoryForOneAccount: every commit of the account asked about,
// with the names and addresses it committed under. This is where an address
// used years ago is still written.
func TestRepoHistoryForOneAccount(t *testing.T) {
	gh := newFakeGitHub(t)
	historyRepo(t, gh, false)
	gh.rest(historyCommitsPath).reply(http.StatusOK, toJSON(t, []any{
		historyCommit("b3", "target", "Target", "1001+target@users.noreply.github.com", "2026-03-03T10:00:00Z", true),
		historyCommit("b2", "target", "Target", "1001+target@users.noreply.github.com", "2025-03-03T10:00:00Z", true),
		historyCommit("b1", "target", "T. Arget", "Old.Address@example.com", "2021-01-02T10:00:00Z", false),
	}))

	h := readHistory(t, gh, RepoHistoryOptions{Author: "@target"})
	if q := gh.requestsTo(historyCommitsPath)[0].param("author"); q != "target" {
		t.Errorf("the listing was asked for author %q, want target", q)
	}
	if h.Author != "target" || len(h.Commits) != 3 {
		t.Fatalf("history = author %q, %d commits", h.Author, len(h.Commits))
	}
	if len(h.Addresses) != 2 {
		t.Fatalf("addresses = %+v", h.Addresses)
	}
	privacy, old := h.Addresses[0], h.Addresses[1]
	if !privacy.NoReply || privacy.Commits != 2 {
		t.Errorf("first address = %+v, want the privacy address with 2 commits", privacy)
	}
	if old.Address != "old.address@example.com" || old.NoReply || old.First.Year() != 2021 || len(old.Names) != 1 || old.Names[0] != "T. Arget" {
		t.Errorf("the address used before the switch is recorded as %+v", old)
	}
	if !h.Commits[0].Signed() || h.Commits[2].Signed() || h.Commits[2].Verified == nil {
		t.Errorf("signature verdicts are wrong or unmeasured: %v %v", h.Commits[0].Verified, h.Commits[2].Verified)
	}
	if historyHas(h, model.KindWithheld, "") {
		t.Errorf("something is said to be left out of a history that leaves nothing out: %+v", h.Warnings)
	}
}

// TestRepoHistoryCapIsAGap: stopped at the cap with more behind it is said,
// and decided from what GitHub offers, not from the row count.
func TestRepoHistoryCapIsAGap(t *testing.T) {
	page := make([]any, 0, 100)
	for i := 0; i < 100; i++ {
		page = append(page, historyCommit(fmt.Sprintf("c%03d", i), "target", "Target", "t@example.com", "2026-01-01T10:00:00Z", false))
	}
	next := linkNext("https://api.github.com/repos/acme-corp/engine/commits?per_page=100&page=2")

	for name, tc := range map[string]struct {
		header   http.Header
		limit    int
		complete bool
		read     int
	}{
		"a whole page and GitHub offers another": {next, 100, false, 100},
		"a whole page and that is all there is":  {http.Header{}, 100, true, 100},
		"a cap inside the first page":            {http.Header{}, 30, false, 30},
	} {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			historyRepo(t, gh, false)
			gh.rest(historyCommitsPath).replyWith(http.StatusOK, tc.header, toJSON(t, page))
			h := readHistory(t, gh, RepoHistoryOptions{MaxCommits: tc.limit})
			if h.CommitsRead != tc.read || h.Complete != tc.complete {
				t.Errorf("read %d, complete %v, want %d and %v", h.CommitsRead, h.Complete, tc.read, tc.complete)
			}
			if got := historyHas(h, model.KindGap, "stopped at the cap"); got == tc.complete {
				t.Errorf("gap recorded = %v for a history that is complete = %v", got, tc.complete)
			}
			if n := len(gh.requestsTo(historyCommitsPath)); n != 1 {
				t.Errorf("%d pages were requested", n)
			}
		})
	}
}

// TestRepoHistoryRefusals: a private repository is not read, whoever asks,
// and a name that is not a repository's never becomes a request.
func TestRepoHistoryRefusals(t *testing.T) {
	gh := newFakeGitHub(t)
	historyRepo(t, gh, true)
	_, err := ReadRepoHistory(context.Background(), tokenClient(t, gh), "acme-corp/engine", RepoHistoryOptions{}, nil)
	if err == nil || !strings.Contains(err.Error(), "private repository") {
		t.Errorf("a private repository answered %v", err)
	}
	if n := len(gh.requestsTo(historyCommitsPath)); n != 0 {
		t.Errorf("%d request(s) for the commits of a private repository", n)
	}

	gh = newFakeGitHub(t)
	gh.rest(historyRepoPath).reply(http.StatusNotFound, `{"message":"Not Found"}`)
	if _, err := ReadRepoHistory(context.Background(), tokenClient(t, gh), "acme-corp/engine", RepoHistoryOptions{}, nil); err == nil || !strings.Contains(err.Error(), "no public repository") {
		t.Errorf("a missing repository answered %v", err)
	}

	gh = newFakeGitHub(t)
	for _, bad := range []string{"", "acme-corp", "acme-corp/", "/engine", "acme-corp/engine/extra", "acme corp/engine", "acme-corp/../../users/target", "acme-corp/engine?x=1", "-acme/engine", "acme-corp/en gine"} {
		if _, err := ReadRepoHistory(context.Background(), tokenClient(t, gh), bad, RepoHistoryOptions{}, nil); err == nil {
			t.Errorf("%q was accepted as a repository name", bad)
		}
	}
	if _, err := ReadRepoHistory(context.Background(), tokenClient(t, gh), "acme-corp/engine", RepoHistoryOptions{Author: "not a login"}, nil); err == nil {
		t.Error("a string that is not a username was accepted as an author")
	}
	if n := len(gh.requests()); n != 0 {
		t.Errorf("%d request(s) were made for names that are not names", n)
	}
}

// TestRepoHistoryEdges: an empty repository, a failure part way, and an
// account with no commits there.
func TestRepoHistoryEdges(t *testing.T) {
	t.Run("a repository with no commits", func(t *testing.T) {
		gh := newFakeGitHub(t)
		historyRepo(t, gh, false)
		gh.rest(historyCommitsPath).reply(http.StatusConflict, `{"message":"Git Repository is empty."}`)
		h := readHistory(t, gh, RepoHistoryOptions{})
		if h.CommitsRead != 0 || !h.Complete || !historyHas(h, model.KindNote, "has no commits") {
			t.Errorf("history = %+v", h)
		}
	})
	t.Run("a failure on the second page keeps the first", func(t *testing.T) {
		gh := newFakeGitHub(t)
		historyRepo(t, gh, false)
		gh.rest(historyCommitsPath).where("page", "2").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
		gh.rest(historyCommitsPath).replyWith(http.StatusOK,
			linkNext("https://api.github.com/repos/acme-corp/engine/commits?per_page=100&page=2"),
			toJSON(t, []any{historyCommit("d1", "target", "Target", "t@example.com", "2026-01-01T10:00:00Z", false)}))
		h := readHistory(t, gh, RepoHistoryOptions{})
		if h.CommitsRead != 1 || h.Complete || !historyHas(h, model.KindGap, "so it is incomplete") {
			t.Errorf("history = read %d, complete %v, warnings %+v", h.CommitsRead, h.Complete, h.Warnings)
		}
	})
	t.Run("out of time keeps what was read and says so", func(t *testing.T) {
		// What a hosted deployment hits: a function has a wall clock, the
		// caller hands the read a deadline, and a repository with more
		// history than fits in it must still answer with what it read.
		gh := newFakeGitHub(t)
		historyRepo(t, gh, false)
		expired := make(chan struct{})
		gh.rest(historyCommitsPath).replyFunc(func(fakeRequest) fakeReply {
			// The page is served, and the clock runs out before the next one
			// can be asked for.
			close(expired)
			return fakeReply{Status: http.StatusOK, Header: linkNext("https://api.github.com/repos/acme-corp/engine/commits?per_page=100&page=2"),
				Body: toJSON(t, []any{historyCommit("e1", "target", "Target", "t@example.com", "2026-01-01T10:00:00Z", false)})}
		})
		h, err := ReadRepoHistory(&deadlineAt{Context: context.Background(), done: expired}, tokenClient(t, gh), "acme-corp/engine", RepoHistoryOptions{}, nil)
		if err != nil {
			t.Fatalf("ReadRepoHistory: %v, want the partial history and no error", err)
		}
		if h.CommitsRead != 1 || h.Complete {
			t.Errorf("history = read %d, complete %v, want the one commit read and a partial history", h.CommitsRead, h.Complete)
		}
		if !historyHas(h, model.KindGap, "the time limit was reached") {
			t.Errorf("a history cut short by the clock does not say so: %+v", h.Warnings)
		}
	})
	t.Run("a cancelled read returns nothing", func(t *testing.T) {
		// A deadline is a budget. A cancel is a person pressing Ctrl-C, and
		// there is no report to hand them.
		gh := newFakeGitHub(t)
		historyRepo(t, gh, false)
		ctx, cancel := context.WithCancel(context.Background())
		gh.rest(historyCommitsPath).replyFunc(func(fakeRequest) fakeReply {
			cancel()
			return fakeReply{Status: http.StatusOK, Header: linkNext("https://api.github.com/repos/acme-corp/engine/commits?per_page=100&page=2"),
				Body: toJSON(t, []any{historyCommit("f1", "target", "Target", "t@example.com", "2026-01-01T10:00:00Z", false)})}
		})
		defer cancel()
		if _, err := ReadRepoHistory(ctx, tokenClient(t, gh), "acme-corp/engine", RepoHistoryOptions{}, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("a cancelled read returned %v, want context.Canceled", err)
		}
	})
	t.Run("an account with no commits there", func(t *testing.T) {
		gh := newFakeGitHub(t)
		historyRepo(t, gh, false)
		gh.rest(historyCommitsPath).reply(http.StatusOK, `[]`)
		h := readHistory(t, gh, RepoHistoryOptions{Author: "target"})
		// Said as what it is: no commit is LINKED to the account, which is
		// not the same as the account having written none.
		if h.CommitsRead != 0 || !historyHas(h, model.KindNote, "links no commit") {
			t.Errorf("history = %+v", h)
		}
	})
}
