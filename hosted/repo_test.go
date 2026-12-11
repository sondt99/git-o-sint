package hosted

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/scan"
)

const stubRepo = "acme-corp/engine"

type stubReply struct {
	status int
	body   string
	// nextPage, when set, is the page GitHub offers after this one.
	nextPage string
}

// stubGitHub stands in for api.github.com. A request the test did not plan
// for fails it rather than reaching the network.
type stubGitHub struct {
	t *testing.T
	// answer is asked for every request, by path and page number.
	answer func(path, page string) (stubReply, bool)

	mu    sync.Mutex
	paths []string
}

func (s *stubGitHub) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.paths = append(s.paths, req.URL.Path)
	s.mu.Unlock()
	reply, ok := s.answer(req.URL.Path, req.URL.Query().Get("page"))
	if !ok {
		s.t.Errorf("unexpected request to %s", req.URL)
		reply = stubReply{status: http.StatusNotFound, body: `{"message":"Not Found"}`}
	}
	header := http.Header{"Content-Type": {"application/json"}}
	if reply.nextPage != "" {
		header.Set("Link", fmt.Sprintf(`<https://api.github.com%s?per_page=100&page=%s>; rel="next"`, req.URL.Path, reply.nextPage))
	}
	return &http.Response{
		StatusCode: reply.status,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(reply.body)),
		Request:    req,
	}, nil
}

func (s *stubGitHub) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

// useStub points the handler at a GitHub that exists only in this test, and
// takes the wall clock out of the retry backoff so no test waits.
func useStub(t *testing.T, gh *stubGitHub) {
	t.Helper()
	old := sessionFor
	t.Cleanup(func() { sessionFor = old })
	sessionFor = func(*http.Request) (*ghclient.Client, scan.Options, bool) {
		c := ghclient.New(ghclient.WithToken("t"))
		c.HTTP = &http.Client{Transport: gh}
		c.Lim.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
		return c, Options(), false
	}
}

// repoReply is the repository record the history reads before anything else.
func repoReply(private bool) stubReply {
	return stubReply{status: http.StatusOK, body: fmt.Sprintf(
		`{"id":4242,"full_name":%q,"private":%v,"fork":false}`, stubRepo, private)}
}

// commitsPage is one page of the commits endpoint, with n commits by login.
func commitsPage(t *testing.T, n int, login, address string) string {
	t.Helper()
	rows := make([]any, 0, n)
	for i := 0; i < n; i++ {
		rows = append(rows, map[string]any{
			"sha":      fmt.Sprintf("%040d", i),
			"html_url": "https://github.com/" + stubRepo + "/commit/" + fmt.Sprintf("%040d", i),
			"author":   map[string]any{"login": login},
			"commit": map[string]any{
				"message":      "change the engine",
				"author":       map[string]any{"name": "Target", "email": address, "date": "2026-03-04T10:00:00Z"},
				"committer":    map[string]any{"date": "2026-03-04T10:00:00Z"},
				"verification": map[string]any{"verified": true},
			},
		})
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// onePage answers the repository record and a single page of commits.
func onePage(t *testing.T, n int, login, address string) func(string, string) (stubReply, bool) {
	t.Helper()
	page := commitsPage(t, n, login, address)
	return func(path, _ string) (stubReply, bool) {
		switch path {
		case "/repos/" + stubRepo:
			return repoReply(false), true
		case "/repos/" + stubRepo + "/commits":
			return stubReply{status: http.StatusOK, body: page}, true
		}
		return stubReply{}, false
	}
}

func askRepo(t *testing.T, url string, edit ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.RemoteAddr = "203.0.113.7:40000"
	for _, e := range edit {
		e(req)
	}
	rec := httptest.NewRecorder()
	RepoHistory(rec, req)
	return rec
}

func decodeHistory(t *testing.T, rec *httptest.ResponseRecorder) RepoEnvelope {
	t.Helper()
	var env RepoEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("the answer is not a repository history (%v): %s", err, rec.Body.String())
	}
	return env
}

func historySays(h model.RepoHistory, kind model.WarningKind, needle string) bool {
	for _, w := range h.Warnings {
		if w.Kind == kind && strings.Contains(w.Message, needle) {
			return true
		}
	}
	return false
}

// TestRepoHistoryReadsOneAccountsCommits is the whole point of the endpoint:
// named an account, it answers with that account's own commits there and the
// addresses it committed under.
func TestRepoHistoryReadsOneAccountsCommits(t *testing.T) {
	freshCounter(t, nil)
	gh := &stubGitHub{t: t, answer: onePage(t, 3, "target", "old.address@example.com")}
	useStub(t, gh)

	rec := askRepo(t, "/api/repo?repo="+stubRepo+"&author=@target")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("a response carrying reconnaissance data must not be cacheable")
	}
	env := decodeHistory(t, rec)
	if env.Mode != "hosted" {
		t.Errorf("mode = %q, want hosted", env.Mode)
	}
	h := env.History
	if h.Repo != stubRepo || h.Author != "target" || h.CommitsRead != 3 || len(h.Commits) != 3 {
		t.Fatalf("history = %+v", h)
	}
	if len(h.Addresses) != 1 || h.Addresses[0].Address != "old.address@example.com" {
		t.Errorf("the addresses the account committed under are %+v", h.Addresses)
	}
	// Every hosted history says it is a hosted one, whether or not it hit the
	// cap, so it is never read as the whole history the CLI reads.
	if !historySays(h, model.KindNote, "hosted read, capped at") {
		t.Errorf("the history does not say it was read on a bounded server: %+v", h.Warnings)
	}
	if !h.Complete {
		t.Error("a history that read everything there is reports itself incomplete")
	}
}

// TestRepoHistoryForEveryoneListsNobodysAddress holds the rule that is easiest
// to break on a new path: asked about the repository rather than an account,
// the answer counts authors and carries no address at all.
func TestRepoHistoryForEveryoneListsNobodysAddress(t *testing.T) {
	freshCounter(t, nil)
	useStub(t, &stubGitHub{t: t, answer: onePage(t, 2, "a-friend", "a-friend@example.com")})

	rec := askRepo(t, "/api/repo?repo="+stubRepo)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "a-friend@example.com") {
		t.Errorf("an address of somebody who was not asked about is in the answer: %s", rec.Body.String())
	}
	h := decodeHistory(t, rec).History
	if len(h.Addresses) != 0 || len(h.Commits) != 0 {
		t.Errorf("addresses %+v and commits %+v were returned without an account being asked about", h.Addresses, h.Commits)
	}
	if len(h.Authors) != 1 || h.Authors[0].Login != "a-friend" || h.Authors[0].Commits != 2 {
		t.Errorf("authors = %+v", h.Authors)
	}
	if !historySays(h, model.KindWithheld, "other people's commit addresses are not listed") {
		t.Errorf("the history does not say addresses were left out: %+v", h.Warnings)
	}
}

// TestRepoHistoryRefusesBadRequests: every refusal that can be made from the
// request alone is made before a single GitHub request is built from it.
func TestRepoHistoryRefusesBadRequests(t *testing.T) {
	freshCounter(t, nil)
	gh := &stubGitHub{t: t, answer: onePage(t, 1, "target", "target@example.com")}
	useStub(t, gh)

	cases := []struct {
		name   string
		method string
		url    string
		want   int
	}{
		{"bad method", http.MethodDelete, "/api/repo?repo=" + stubRepo, http.StatusMethodNotAllowed},
		{"no repository", http.MethodGet, "/api/repo", http.StatusBadRequest},
		{"an account and not a repository", http.MethodGet, "/api/repo?repo=octocat", http.StatusBadRequest},
		{"a path that climbs out", http.MethodGet, "/api/repo?repo=acme-corp%2F..%2F..%2Fusers%2Ftarget", http.StatusBadRequest},
		{"a query string", http.MethodGet, "/api/repo?repo=acme-corp%2Fengine%3Fper_page%3D1", http.StatusBadRequest},
		{"an address on another site", http.MethodGet, "/api/repo?repo=https%3A%2F%2Fexample.com%2Facme-corp%2Fengine", http.StatusBadRequest},
		{"an author who is not a username", http.MethodGet, "/api/repo?repo=" + stubRepo + "&author=not--valid", http.StatusBadRequest},
		{"an author with a slash", http.MethodGet, "/api/repo?repo=" + stubRepo + "&author=acme%2Ftarget", http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(c.method, c.url, nil)
			req.RemoteAddr = "203.0.113.7:40000"
			RepoHistory(rec, req)
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, c.want, rec.Body.String())
			}
		})
	}
	if n := len(gh.requests()); n != 0 {
		t.Errorf("%d request(s) were made for arguments that are not arguments", n)
	}
}

// TestRepoHistoryKeepsPrivateRepositoriesOut: the server's own token may see
// what the visitor cannot, and this is the path where that would leak.
func TestRepoHistoryKeepsPrivateRepositoriesOut(t *testing.T) {
	freshCounter(t, nil)
	gh := &stubGitHub{t: t, answer: func(path, _ string) (stubReply, bool) {
		if path == "/repos/"+stubRepo {
			return repoReply(true), true
		}
		return stubReply{}, false
	}}
	useStub(t, gh)

	rec := askRepo(t, "/api/repo?repo="+stubRepo)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "private repository") {
		t.Errorf("a private repository answered %d: %s", rec.Code, rec.Body.String())
	}
	for _, path := range gh.requests() {
		if strings.HasSuffix(path, "/commits") {
			t.Error("the commits of a private repository were asked for")
		}
	}

	// A repository that is not there at all is the same answer to a visitor,
	// and it says what to do about it.
	freshCounter(t, nil)
	useStub(t, &stubGitHub{t: t, answer: func(string, string) (stubReply, bool) {
		return stubReply{status: http.StatusNotFound, body: `{"message":"Not Found"}`}, true
	}})
	rec = askRepo(t, "/api/repo?repo="+stubRepo)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no public repository") {
		t.Errorf("a missing repository answered %d: %s", rec.Code, rec.Body.String())
	}
}

// TestRepoHistoryComesBackPartialRatherThanEmpty: a read that cannot finish
// hands back what it has and says what is missing. Truncating it silently, or
// answering with nothing, are both worse than a history that knows its own
// shortfall.
func TestRepoHistoryComesBackPartial(t *testing.T) {
	freshCounter(t, nil)
	first := commitsPage(t, 100, "target", "target@example.com")
	gh := &stubGitHub{t: t, answer: func(path, page string) (stubReply, bool) {
		switch {
		case path == "/repos/"+stubRepo:
			return repoReply(false), true
		case strings.HasSuffix(path, "/commits") && page == "":
			return stubReply{status: http.StatusOK, body: first, nextPage: "2"}, true
		case strings.HasSuffix(path, "/commits"):
			// The second page never comes: this is what a history too large
			// for one invocation looks like from here.
			return stubReply{status: http.StatusInternalServerError, body: `{"message":"Server Error"}`}, true
		}
		return stubReply{}, false
	}}
	useStub(t, gh)

	rec := askRepo(t, "/api/repo?repo="+stubRepo+"&author=target")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want the partial history: %s", rec.Code, rec.Body.String())
	}
	h := decodeHistory(t, rec).History
	if h.CommitsRead != 100 || len(h.Commits) != 100 {
		t.Errorf("the hundred commits that were read came back as %d", h.CommitsRead)
	}
	if h.Complete {
		t.Error("a history that stopped part way says it is complete")
	}
	if !historySays(h, model.KindGap, "so it is incomplete") {
		t.Errorf("a partial history does not say what is missing: %+v", h.Warnings)
	}
}

// TestRepoHistoryCostsTheVisitorMoreThanOneCollector pins the charge. Reading
// ten thousand commits is not one collector's work, and a limit that counted
// it as one would let a visitor spend the server's whole allowance on them.
func TestRepoHistoryCostsTheVisitorMoreThanOneCollector(t *testing.T) {
	if repoHistoryCost < 2 {
		t.Fatalf("a repository history costs %d collector run(s)", repoHistoryCost)
	}
	t.Setenv("GOSINT_VISITOR_RUNS", strconv.Itoa(repoHistoryCost))
	freshCounter(t, nil)
	gh := &stubGitHub{t: t, answer: onePage(t, 1, "target", "target@example.com")}
	useStub(t, gh)

	if rec := askRepo(t, "/api/repo?repo="+stubRepo); rec.Code != http.StatusOK {
		t.Fatalf("the first history was refused: %d %s", rec.Code, rec.Body.String())
	}
	rec := askRepo(t, "/api/repo?repo="+stubRepo)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the second history answered %d, want the visitor limit", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("the refusal is not JSON: %s", rec.Body.String())
	}
	// The page tells this refusal from GitHub's own rate limit by the code.
	if body["code"] != "visitor_limit" || !strings.Contains(body["error"], "your own GitHub token") {
		t.Errorf("refusal = %v", body)
	}
	// Refused before anything was read: the repository record of the second
	// request was never asked for.
	if n := len(gh.requests()); n != 2 {
		t.Errorf("%d request(s) were made, want the two of the one history that ran", n)
	}

	// A visitor who brings their own token spends their own allowance.
	if rec := askRepo(t, "/api/repo?repo="+stubRepo, func(r *http.Request) {
		r.Header.Set("X-GitHub-Token", "a-token")
	}); rec.Code != http.StatusOK {
		t.Errorf("a visitor with their own token was refused: %d %s", rec.Code, rec.Body.String())
	}
}
