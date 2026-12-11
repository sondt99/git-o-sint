package ghclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/limiter"
)

// Nothing in this file opens a socket or waits. Three stand-ins make that so:
//
//   - fakeTransport is the client's http.RoundTripper. It answers from a
//     table keyed by method and full URL and keeps every request it saw. A
//     request with no entry fails the test, so the client cannot start
//     talking to a new address unnoticed.
//   - memCache is the Cache, in place of the SQLite store.
//   - harness.freshLimiter is the rate limiter. The limiter has no clock to
//     replace, so pacing is switched off a different way, explained there.

const (
	testToken = "test-token"

	// The two bodies GitHub sends with a rate limit 403, word for word.
	primaryLimitBody   = `{"message":"API rate limit exceeded for user ID 1.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api"}`
	secondaryLimitBody = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api"}`

	// slack is how much shorter than nominal a wait computed from the real
	// clock may come out: the time the test took to get there, plus up to a
	// second lost because GitHub gives reset times in whole seconds.
	slack = 5 * time.Second
)

func api(path string) string { return "https://api.github.com" + path }
func web(path string) string { return "https://github.com" + path }

// exchange is one request as the fake saw it.
type exchange struct {
	Method string
	URL    string
	Header http.Header
	Body   string
}

// reply is one canned answer. A non nil err stands for a failure below HTTP,
// such as a reset connection, and badBody for a response that breaks off
// while its body is being read.
type reply struct {
	status  int
	header  http.Header
	body    string
	err     error
	badBody error
}

// responder computes a reply from the request, for a route whose answer
// depends on a request header.
type responder func(exchange) reply

// respond builds a reply. headers are name, value pairs.
func respond(status int, body string, headers ...string) reply {
	h := http.Header{}
	for i := 0; i+1 < len(headers); i += 2 {
		h.Set(headers[i], headers[i+1])
	}
	return reply{status: status, header: h, body: body}
}

// conditional answers the way GitHub does for a resource whose current
// validator is etag: 304 with no body when the request already holds it, the
// full body otherwise. Both carry the extra headers, because GitHub repeats
// Link on a 304.
func conditional(etag, body string, headers ...string) responder {
	headers = append([]string{"ETag", etag}, headers...)
	return func(ex exchange) reply {
		if ex.Header.Get("If-None-Match") == etag {
			return respond(http.StatusNotModified, "", headers...)
		}
		return respond(http.StatusOK, body, headers...)
	}
}

// rateHeaders is the X-RateLimit pair as GitHub sends it.
func rateHeaders(remaining int, reset time.Time) []string {
	return []string{
		"X-RateLimit-Remaining", strconv.Itoa(remaining),
		"X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10),
	}
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

// fakeTransport is safe for concurrent use: collectors fan out over workers
// that share one client.
type fakeTransport struct {
	t testing.TB

	mu       sync.Mutex
	routes   map[string][]responder
	seen     []exchange
	attempts int
	// beforeReply runs on every round trip before the answer is chosen.
	beforeReply func()
}

// on scripts the answers for one method and URL. Each reply is used once, in
// order, and the last one answers every request after that.
func (f *fakeTransport) on(method, rawURL string, replies ...reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := method + " " + rawURL
	for _, r := range replies {
		f.routes[key] = append(f.routes[key], func(exchange) reply { return r })
	}
}

func (f *fakeTransport) onFunc(method, rawURL string, fn responder) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[method+" "+rawURL] = []responder{fn}
}

func (f *fakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.attempts++
	f.mu.Unlock()
	// The real transport refuses a request whose context is already done. A
	// fake that answered anyway would hide a client that keeps going after
	// it was told to stop.
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		req.Body.Close()
	}
	ex := exchange{Method: req.Method, URL: req.URL.String(), Header: req.Header.Clone(), Body: string(body)}
	key := ex.Method + " " + ex.URL

	f.mu.Lock()
	f.seen = append(f.seen, ex)
	var next responder
	if queue := f.routes[key]; len(queue) > 0 {
		next = queue[0]
		if len(queue) > 1 {
			f.routes[key] = queue[1:]
		}
	}
	hook := f.beforeReply
	f.mu.Unlock()

	if hook != nil {
		hook()
	}
	if next == nil {
		f.t.Errorf("unexpected request: %s", key)
		return nil, fmt.Errorf("fake transport: no route for %s", key)
	}
	r := next(ex)
	if r.err != nil {
		return nil, r.err
	}
	header := r.header.Clone()
	if header == nil {
		header = http.Header{}
	}
	var rc io.ReadCloser = io.NopCloser(strings.NewReader(r.body))
	if r.badBody != nil {
		rc = io.NopCloser(failingReader{r.badBody})
	}
	return &http.Response{
		StatusCode: r.status,
		Status:     fmt.Sprintf("%d %s", r.status, http.StatusText(r.status)),
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     header,
		Body:       rc,
		Request:    req,
	}, nil
}

func (f *fakeTransport) requests() []exchange {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]exchange(nil), f.seen...)
}

// roundTrips counts every time the client reached for the network, including
// the times the fake turned it away because the context was done.
func (f *fakeTransport) roundTrips() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attempts
}

// errCacheMiss mirrors the real store, which reports a miss as an error and
// not as a nil entry.
var errCacheMiss = errors.New("test: cache miss")

type memCache struct {
	mu      sync.Mutex
	entries map[string]CacheEntry
	touched []string
	gets    int
	puts    int
	// Set to make the store fail, as a full or locked disk would.
	getErr, putErr error
}

func newMemCache() *memCache { return &memCache{entries: map[string]CacheEntry{}} }

func (m *memCache) GetCache(key string) (*CacheEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gets++
	if m.getErr != nil {
		return nil, m.getErr
	}
	e, ok := m.entries[key]
	if !ok {
		return nil, errCacheMiss
	}
	e.Body = slices.Clone(e.Body)
	return &e, nil
}

func (m *memCache) PutCache(e *CacheEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.puts++
	if m.putErr != nil {
		return m.putErr
	}
	stored := *e
	stored.Body = slices.Clone(e.Body)
	m.entries[e.URL] = stored
	return nil
}

func (m *memCache) TouchCache(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.touched = append(m.touched, key)
	return nil
}

func (m *memCache) keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.entries))
	for k := range m.entries {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (m *memCache) entry(t *testing.T, key string) CacheEntry {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[key]
	if !ok {
		t.Fatalf("nothing cached under %q", key)
	}
	return e
}

func (m *memCache) counts() (gets, puts int, touched []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.gets, m.puts, slices.Clone(m.touched)
}

type harness struct {
	t  *testing.T
	c  *Client
	gh *fakeTransport

	mu    sync.Mutex
	waits []time.Duration
}

// tokenClient and anonymousClient are the only two ways a test builds a
// client. A bare New() would go looking for a credential in the environment
// and then run the gh CLI, which is the developer's real token.
func tokenClient(t *testing.T, opts ...Option) *harness {
	t.Helper()
	return newHarness(t, New(append([]Option{WithToken(testToken)}, opts...)...))
}

func anonymousClient(t *testing.T, opts ...Option) *harness {
	t.Helper()
	return newHarness(t, New(append([]Option{WithAnonymous(true)}, opts...)...))
}

func newHarness(t *testing.T, c *Client) *harness {
	t.Helper()
	h := &harness{t: t, c: c, gh: &fakeTransport{t: t, routes: map[string][]responder{}}}
	c.HTTP = &http.Client{Transport: h.gh}
	c.Lim = h.freshLimiter()
	h.gh.beforeReply = func() { c.Lim = h.freshLimiter() }
	return h
}

// freshLimiter builds the limiter the client paces itself with in a test.
//
// The limiter reads time.Now itself, so a Sleep that merely returns does not
// make a wait pass: Acquire calls it again and again until the real clock
// has caught up. Two things stand in for the clock it does not have.
//
// Pacing: the transport hands the client a new limiter on every round trip
// (see newHarness), one that has never granted a call and so has no gap to
// keep. Spacing requests out is the limiter's own business and is tested in
// its package. What a response then tells the limiter (Observe from the rate
// headers, Penalise after a 403) lands on that new limiter and still governs
// the next attempt, which is the part these tests are about.
//
// Refills: when Sleep is asked to wait d, every bucket whose reset falls
// within d is marked as reset. That is the one thing a real wait of d would
// have changed in the limiter's eyes.
func (h *harness) freshLimiter() *limiter.Limiter {
	l := limiter.New()
	if h.c.Anonymous() {
		l.SetAnonymous()
	}
	l.Sleep = func(ctx context.Context, d time.Duration) error {
		// The real Sleep gives up on a finished context, and the client
		// leans on that to stop retrying.
		if err := ctx.Err(); err != nil {
			return err
		}
		h.mu.Lock()
		h.waits = append(h.waits, d)
		h.mu.Unlock()
		horizon := time.Now().Add(d)
		for _, s := range l.Snapshot() {
			if !s.ResetAt.IsZero() && !s.ResetAt.After(horizon) {
				l.Observe(s.Bucket, -1, 1)
			}
		}
		return nil
	}
	return l
}

func (h *harness) waited() []time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.waits)
}

func (h *harness) urls() []string {
	var out []string
	for _, ex := range h.gh.requests() {
		out = append(out, ex.URL)
	}
	return out
}

func (h *harness) onlyRequest() exchange {
	h.t.Helper()
	reqs := h.gh.requests()
	if len(reqs) != 1 {
		h.t.Fatalf("%d requests were sent, want exactly 1: %q", len(reqs), h.urls())
	}
	return reqs[0]
}

func (h *harness) bucket(name limiter.Bucket) limiter.Snapshot {
	h.t.Helper()
	for _, s := range h.c.RateSnapshot() {
		if s.Bucket == name {
			return s
		}
	}
	h.t.Fatalf("RateSnapshot has no %q bucket", name)
	return limiter.Snapshot{}
}

func assertURLs(t *testing.T, h *harness, want ...string) {
	t.Helper()
	if got := h.urls(); !slices.Equal(got, want) {
		t.Errorf("requests sent:\n  got  %q\n  want %q", got, want)
	}
}

func assertHeader(t *testing.T, ex exchange, name, want string) {
	t.Helper()
	if got := ex.Header.Get(name); got != want {
		t.Errorf("%s %s: header %s = %q, want %q", ex.Method, ex.URL, name, got, want)
	}
}

func assertNoHeader(t *testing.T, ex exchange, name string) {
	t.Helper()
	if got, ok := ex.Header[http.CanonicalHeaderKey(name)]; ok {
		t.Errorf("%s %s: header %s = %q, want it absent", ex.Method, ex.URL, name, got)
	}
}

func assertWaits(t *testing.T, h *harness, want ...time.Duration) {
	t.Helper()
	if got := h.waited(); !slices.Equal(got, want) {
		t.Errorf("waits asked for: %v, want %v", got, want)
	}
}

type login struct {
	Login string `json:"login"`
}

// ---- who the client says it is ------------------------------------------

func TestAPIRequestCarriesTokenAgentAndVersion(t *testing.T) {
	h := tokenClient(t)
	h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusOK, `{"login":"octocat"}`))

	var got login
	if err := h.c.GetJSON(context.Background(), "/users/octocat", &got); err != nil {
		t.Fatalf("GetJSON: %v", err)
	}

	if got.Login != "octocat" {
		t.Errorf("decoded login %q, want octocat", got.Login)
	}
	req := h.onlyRequest()
	if req.Method != http.MethodGet {
		t.Errorf("method %s, want GET", req.Method)
	}
	assertHeader(t, req, "Authorization", "Bearer "+testToken)
	// GitHub answers a request with no User-Agent with a 403.
	assertHeader(t, req, "User-Agent", "gosint")
	assertHeader(t, req, "Accept", "application/vnd.github+json")
	assertHeader(t, req, "X-GitHub-Api-Version", "2022-11-28")
	assertNoHeader(t, req, "Content-Type")
	assertNoHeader(t, req, "If-None-Match")
}

func TestRelativeAndAbsolutePathsResolve(t *testing.T) {
	cases := []struct{ path, want string }{
		{"/users/octocat", api("/users/octocat")},
		{"users/octocat", api("/users/octocat")},
		// What a Link header hands back: already absolute, used as it is.
		{api("/user/1/repos?page=2"), api("/user/1/repos?page=2")},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			h := tokenClient(t)
			h.gh.on(http.MethodGet, tc.want, respond(http.StatusOK, `{}`))
			if err := h.c.GetJSON(context.Background(), tc.path, nil); err != nil {
				t.Fatalf("GetJSON: %v", err)
			}
			assertURLs(t, h, tc.want)
		})
	}
}

func TestAnonymousClientSendsNoAuthorization(t *testing.T) {
	// A token lying around in the environment must not leak into a scan
	// that was asked to run without one.
	t.Setenv("GITHUB_TOKEN", "from-the-environment")
	h := anonymousClient(t)
	h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusOK, `{"login":"octocat"}`))

	if !h.c.Anonymous() {
		t.Fatal("Anonymous() = false for a client built WithAnonymous(true)")
	}
	if err := h.c.GetJSON(context.Background(), "/users/octocat", nil); err != nil {
		t.Fatalf("GetJSON: %v", err)
	}

	req := h.onlyRequest()
	assertNoHeader(t, req, "Authorization")
	assertHeader(t, req, "User-Agent", "gosint")
}

func TestWebFetchesGoToGitHubWithoutTheToken(t *testing.T) {
	h := tokenClient(t)
	h.gh.on(http.MethodGet, web("/advisories?query=credit%3Atarget&type=reviewed"), respond(http.StatusOK, "<html>advisories</html>"))
	h.gh.on(http.MethodGet, web("/advisories"), respond(http.StatusOK, "<html>all</html>"))
	h.gh.on(http.MethodGet, web("/octocat.keys"), respond(http.StatusOK, "ssh-ed25519 AAAA\n"))
	ctx := context.Background()

	page, err := h.c.GetHTML(ctx, "/advisories", url.Values{"query": {"credit:target"}, "type": {"reviewed"}})
	if err != nil || string(page) != "<html>advisories</html>" {
		t.Errorf("GetHTML with a query = %q, %v", page, err)
	}
	page, err = h.c.GetHTML(ctx, "advisories", nil)
	if err != nil || string(page) != "<html>all</html>" {
		t.Errorf("GetHTML without a leading slash = %q, %v", page, err)
	}
	keys, err := h.c.GetRaw(ctx, web("/octocat.keys"))
	if err != nil || string(keys) != "ssh-ed25519 AAAA\n" {
		t.Errorf("GetRaw = %q, %v", keys, err)
	}

	reqs := h.gh.requests()
	if len(reqs) != 3 {
		t.Fatalf("%d requests, want 3: %q", len(reqs), h.urls())
	}
	wantAccept := []string{"text/html,application/xhtml+xml", "text/html,application/xhtml+xml", "*/*"}
	for i, req := range reqs {
		u, err := url.Parse(req.URL)
		if err != nil || u.Host != "github.com" || u.Scheme != "https" {
			t.Errorf("request %d went to %s, want https://github.com", i+1, req.URL)
		}
		// github.com is a web page, not the API: the token buys nothing
		// there and has no business being sent.
		assertNoHeader(t, req, "Authorization")
		assertNoHeader(t, req, "X-GitHub-Api-Version")
		assertHeader(t, req, "User-Agent", "gosint")
		assertHeader(t, req, "Accept", wantAccept[i])
	}
}

func TestTokenIsNeverSentOffGitHub(t *testing.T) {
	cases := []struct {
		name string
		call func(h *harness) error
		// routes are the URLs the call is expected to reach.
		routes map[string]reply
	}{
		{
			name: "GetRaw to another host",
			call: func(h *harness) error {
				_, err := h.c.GetRaw(context.Background(), "https://example.com/a.patch")
				return err
			},
			routes: map[string]reply{"https://example.com/a.patch": respond(http.StatusOK, "patch")},
		},
		{
			name:   "GetJSON with an absolute URL",
			call:   func(h *harness) error { return h.c.GetJSON(context.Background(), "https://example.com/api/user", nil) },
			routes: map[string]reply{"https://example.com/api/user": respond(http.StatusOK, `{}`)},
		},
		{
			name: "a host that only starts like the API",
			call: func(h *harness) error {
				_, err := h.c.GetRaw(context.Background(), "https://api.github.com.example.com/user")
				return err
			},
			routes: map[string]reply{"https://api.github.com.example.com/user": respond(http.StatusOK, `{}`)},
		},
		{
			name: "a next link that leaves GitHub",
			call: func(h *harness) error {
				return h.c.Paginate(context.Background(), "/users/target/repos", 0, func([]byte) (bool, error) { return true, nil })
			},
			routes: map[string]reply{
				api("/users/target/repos?per_page=100"): respond(http.StatusOK, `[1]`, "Link", `<https://example.com/page2>; rel="next"`),
				"https://example.com/page2":             respond(http.StatusOK, `[2]`),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := tokenClient(t)
			for u, r := range tc.routes {
				h.gh.on(http.MethodGet, u, r)
			}
			// The client does more than leave the token off: it will not
			// request an address that is not GitHub's at all. Every address
			// it uses is one it built or one GitHub gave it as a next page,
			// so anything else is a mistake or an attempt to steer it.
			if err := tc.call(h); !errors.Is(err, ErrNotGitHub) {
				t.Fatalf("call = %v, want ErrNotGitHub", err)
			}
			for _, req := range h.gh.requests() {
				u, err := url.Parse(req.URL)
				if err != nil {
					t.Fatal(err)
				}
				if u.Host != "api.github.com" && u.Host != "github.com" {
					t.Errorf("a request left GitHub: %s", req.URL)
				}
			}
		})
	}
}

// ---- the cache -----------------------------------------------------------

func TestSecondFetchRevalidatesAndIsServedFromTheCache(t *testing.T) {
	const etag = `W/"v1"`
	const body = `{"login":"octocat"}`
	u := api("/users/octocat")
	store := newMemCache()

	first := tokenClient(t, WithStore(store))
	first.gh.onFunc(http.MethodGet, u, conditional(etag, body))
	var got login
	if err := first.c.GetJSON(context.Background(), "/users/octocat", &got); err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	assertNoHeader(t, first.onlyRequest(), "If-None-Match")
	if e := store.entry(t, u); e.ETag != etag || string(e.Body) != body || e.Status != http.StatusOK {
		t.Fatalf("cached %+v, want etag %s, status 200 and the body", e, etag)
	}

	// The second scan: a new client, the same store on disk.
	second := tokenClient(t, WithStore(store))
	second.gh.onFunc(http.MethodGet, u, conditional(etag, body))
	got = login{}
	if err := second.c.GetJSON(context.Background(), "/users/octocat", &got); err != nil {
		t.Fatalf("second fetch: %v", err)
	}

	assertHeader(t, second.onlyRequest(), "If-None-Match", etag)
	// The 304 had no body, so the only place this can have come from is the
	// cache.
	if got.Login != "octocat" {
		t.Errorf("second fetch decoded %+v, want the cached body", got)
	}
	if _, _, touched := store.counts(); !slices.Equal(touched, []string{u}) {
		t.Errorf("touched %q after a 304, want %q", touched, []string{u})
	}
	if e := store.entry(t, u); string(e.Body) != body {
		t.Errorf("a 304 rewrote the cached body to %q", e.Body)
	}
}

func TestChangedResourceReplacesTheCachedCopy(t *testing.T) {
	u := api("/users/octocat")
	store := newMemCache()
	if err := store.PutCache(&CacheEntry{URL: u, ETag: `"old"`, Status: http.StatusOK, Body: []byte(`{"login":"before"}`)}); err != nil {
		t.Fatal(err)
	}
	h := tokenClient(t, WithStore(store))
	h.gh.onFunc(http.MethodGet, u, conditional(`"new"`, `{"login":"after"}`))

	var got login
	if err := h.c.GetJSON(context.Background(), "/users/octocat", &got); err != nil {
		t.Fatalf("GetJSON: %v", err)
	}

	assertHeader(t, h.onlyRequest(), "If-None-Match", `"old"`)
	if got.Login != "after" {
		t.Errorf("decoded %q, want the fresh body and not the cached one", got.Login)
	}
	if e := store.entry(t, u); e.ETag != `"new"` || string(e.Body) != `{"login":"after"}` {
		t.Errorf("cache still holds %+v after a 200", e)
	}
}

// The starred list is the case in the source comment: one URL, two shapes.
// The fake gives both shapes the same validator, which is the worst case for
// a cache keyed by URL alone: the entry for one shape would revalidate fine
// and be handed to the caller that asked for the other.
func TestCacheKeepsMediaTypesApart(t *testing.T) {
	const (
		etag    = `"same-for-both"`
		plain   = `[{"id":1,"full_name":"octocat/hello-world"}]`
		starred = `[{"starred_at":"2024-01-02T03:04:05Z","repo":{"id":1,"full_name":"octocat/hello-world"}}]`
	)
	u := api("/users/target/starred?per_page=100")
	store := newMemCache()
	h := tokenClient(t, WithStore(store))
	h.gh.onFunc(http.MethodGet, u, func(ex exchange) reply {
		if ex.Header.Get("If-None-Match") == etag {
			return respond(http.StatusNotModified, "", "ETag", etag)
		}
		if ex.Header.Get("Accept") == AcceptStar {
			return respond(http.StatusOK, starred, "ETag", etag)
		}
		return respond(http.StatusOK, plain, "ETag", etag)
	})
	fetch := func(accept string) string {
		t.Helper()
		var page string
		err := h.c.PaginateAccept(context.Background(), "/users/target/starred", accept, 1, func(p []byte) (bool, error) {
			page = string(p)
			return false, nil
		})
		if err != nil {
			t.Fatalf("fetch with Accept %s: %v", accept, err)
		}
		return page
	}

	// The first round fills the cache, the second is answered from it.
	for round := 1; round <= 2; round++ {
		if got := fetch("application/vnd.github+json"); got != plain {
			t.Errorf("round %d, default media type: got %s", round, got)
		}
		if got := fetch(AcceptStar); got != starred {
			t.Errorf("round %d, star media type: got %s", round, got)
		}
	}

	reqs := h.gh.requests()
	if len(reqs) != 4 {
		t.Fatalf("%d requests, want 4", len(reqs))
	}
	assertNoHeader(t, reqs[0], "If-None-Match")
	assertNoHeader(t, reqs[1], "If-None-Match")
	assertHeader(t, reqs[2], "If-None-Match", etag)
	assertHeader(t, reqs[3], "If-None-Match", etag)
	wantKeys := []string{u, u + "#accept=" + AcceptStar}
	if got := store.keys(); !slices.Equal(got, wantKeys) {
		t.Errorf("cache keys %q, want %q", got, wantKeys)
	}
	// Each 304 has to refresh the entry it was answered from, not the one
	// that happens to share its URL.
	if _, _, touched := store.counts(); !slices.Equal(touched, wantKeys) {
		t.Errorf("touched %q, want %q", touched, wantKeys)
	}
}

func TestWithoutAStoreEveryCallHitsTheNetwork(t *testing.T) {
	u := api("/users/octocat")
	h := tokenClient(t)
	h.gh.onFunc(http.MethodGet, u, conditional(`"v1"`, `{"login":"octocat"}`))

	for i := 1; i <= 2; i++ {
		var got login
		if err := h.c.GetJSON(context.Background(), "/users/octocat", &got); err != nil || got.Login != "octocat" {
			t.Fatalf("fetch %d: %+v, %v", i, got, err)
		}
	}

	reqs := h.gh.requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	for _, req := range reqs {
		assertNoHeader(t, req, "If-None-Match")
	}
}

// A response with no validator can never be revalidated, so there is nothing
// to send on the next request. An empty If-None-Match would be a malformed
// header.
func TestNoETagMeansNoConditionalRequest(t *testing.T) {
	u := api("/users/octocat")
	store := newMemCache()
	h := tokenClient(t, WithStore(store))
	h.gh.on(http.MethodGet, u, respond(http.StatusOK, `{"login":"octocat"}`))

	for i := 1; i <= 2; i++ {
		if err := h.c.GetJSON(context.Background(), "/users/octocat", nil); err != nil {
			t.Fatalf("fetch %d: %v", i, err)
		}
	}

	for _, req := range h.gh.requests() {
		assertNoHeader(t, req, "If-None-Match")
	}
}

func TestOnlySuccessfulGETsAreCached(t *testing.T) {
	store := newMemCache()
	h := tokenClient(t, WithStore(store))
	ctx := context.Background()
	h.gh.on(http.MethodPost, api("/graphql"), respond(http.StatusOK, `{"data":{"viewer":{"login":"octocat"}}}`, "ETag", `"gql"`))
	h.gh.on(http.MethodGet, api("/users/nobody"), respond(http.StatusNotFound, `{"message":"Not Found"}`, "ETag", `"404"`))
	h.gh.on(http.MethodGet, api("/search/users?q=x&page=11"), respond(http.StatusUnprocessableEntity, `{"message":"Only the first 1000 search results are available"}`))
	h.gh.on(http.MethodGet, api("/users/flaky"), respond(http.StatusBadGateway, ``, "ETag", `"502"`))

	if err := h.c.GraphQL(ctx, "{viewer{login}}", nil, nil); err != nil {
		t.Fatalf("GraphQL: %v", err)
	}
	// A POST is not idempotent in general and its body is part of the
	// question, so the URL says nothing about the answer.
	if gets, puts, _ := store.counts(); gets != 0 || puts != 0 {
		t.Errorf("a POST read the cache %d times and wrote it %d times, want neither", gets, puts)
	}

	for _, path := range []string{"/users/nobody", "/search/users?q=x&page=11", "/users/flaky"} {
		if err := h.c.GetJSON(ctx, path, nil); err == nil {
			t.Errorf("GetJSON(%s) succeeded, want an error", path)
		}
	}
	// A cached error would be replayed as the truth on every later scan.
	if keys := store.keys(); len(keys) != 0 {
		t.Errorf("failed responses were cached under %q", keys)
	}
}

// The cache is an optimisation. A store that cannot be read or written must
// cost a scan nothing but the saving.
func TestBrokenStoreDoesNotBreakTheCall(t *testing.T) {
	store := newMemCache()
	store.getErr = errors.New("database is locked")
	store.putErr = errors.New("disk full")
	h := tokenClient(t, WithStore(store))
	h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusOK, `{"login":"octocat"}`, "ETag", `"v1"`))

	var got login
	if err := h.c.GetJSON(context.Background(), "/users/octocat", &got); err != nil {
		t.Fatalf("GetJSON: %v", err)
	}

	if got.Login != "octocat" {
		t.Errorf("decoded %+v, want octocat", got)
	}
	assertNoHeader(t, h.onlyRequest(), "If-None-Match")
}

// GitHub repeats the Link header on a 304 (checked against the live API on
// 2026-12-11). The cache keeps only the body, so on a second scan the walk
// to page two depends on that.
func TestCachedPagesStillLeadToTheNextPage(t *testing.T) {
	p1 := api("/users/target/repos?per_page=100")
	p2 := api("/user/1/repos?per_page=100&page=2")
	store := newMemCache()
	scan := func() (*harness, []string) {
		t.Helper()
		h := tokenClient(t, WithStore(store))
		h.gh.onFunc(http.MethodGet, p1, conditional(`"p1"`, `[1]`, "Link", `<`+p2+`>; rel="next"`))
		h.gh.onFunc(http.MethodGet, p2, conditional(`"p2"`, `[2]`))
		var pages []string
		err := h.c.Paginate(context.Background(), "/users/target/repos", 0, func(p []byte) (bool, error) {
			pages = append(pages, string(p))
			return true, nil
		})
		if err != nil {
			t.Fatalf("Paginate: %v", err)
		}
		return h, pages
	}

	_, first := scan()
	second, again := scan()

	want := []string{`[1]`, `[2]`}
	if !slices.Equal(first, want) || !slices.Equal(again, want) {
		t.Errorf("pages: first scan %q, second scan %q, want both %q", first, again, want)
	}
	assertURLs(t, second, p1, p2)
	for _, req := range second.gh.requests() {
		if req.Header.Get("If-None-Match") == "" {
			t.Errorf("second scan fetched %s unconditionally", req.URL)
		}
	}
}

func TestOnCallReportsEveryExchange(t *testing.T) {
	type seen struct {
		bucket limiter.Bucket
		method string
		url    string
		status int
		cached bool
	}
	store := newMemCache()
	h := tokenClient(t, WithStore(store))
	var got []seen
	h.c.OnCall = func(b limiter.Bucket, method, u string, status int, cached bool) {
		got = append(got, seen{b, method, u, status, cached})
	}
	user, search, missing, page := api("/users/octocat"), api("/search/users?q=target"), api("/users/nobody"), web("/advisories")
	h.gh.onFunc(http.MethodGet, user, conditional(`"v1"`, `{}`))
	h.gh.on(http.MethodGet, search, respond(http.StatusOK, `{}`))
	h.gh.on(http.MethodGet, missing, respond(http.StatusNotFound, `{}`))
	h.gh.on(http.MethodGet, page, respond(http.StatusOK, `<html></html>`))
	ctx := context.Background()

	_ = h.c.GetJSON(ctx, "/users/octocat", nil)
	_ = h.c.GetJSON(ctx, "/users/octocat", nil)
	_ = h.c.GetJSON(ctx, "/search/users?q=target", nil)
	_ = h.c.GetJSON(ctx, "/users/nobody", nil)
	_, _ = h.c.GetHTML(ctx, "/advisories", nil)

	want := []seen{
		{limiter.Core, http.MethodGet, user, http.StatusOK, false},
		// The hook has to see the 304 itself, flagged as cached, and not the
		// 200 the caller is handed: it is the only place where a
		// revalidation can be told from a fetch.
		{limiter.Core, http.MethodGet, user, http.StatusNotModified, true},
		{limiter.Search, http.MethodGet, search, http.StatusOK, false},
		{limiter.Core, http.MethodGet, missing, http.StatusNotFound, false},
		{limiter.HTML, http.MethodGet, page, http.StatusOK, false},
	}
	if !slices.Equal(got, want) {
		t.Errorf("OnCall saw\n  %+v\nwant\n  %+v", got, want)
	}
}

// ---- pagination ----------------------------------------------------------

// threePages scripts a list of three pages the way GitHub links them: the
// first URL is the one the caller asked for, the rest are whatever the Link
// header says, which is a different path.
func threePages(h *harness) (p1, p2, p3 string) {
	p1 = api("/users/target/repos?per_page=100")
	p2 = api("/user/1/repos?per_page=100&page=2")
	p3 = api("/user/1/repos?per_page=100&page=3")
	h.gh.on(http.MethodGet, p1, respond(http.StatusOK, `[{"id":1}]`,
		"Link", `<`+p2+`>; rel="next", <`+p3+`>; rel="last"`))
	// From page two on, "prev" comes first. A parser that takes the first
	// URL in the header would walk backwards for ever.
	h.gh.on(http.MethodGet, p2, respond(http.StatusOK, `[{"id":2}]`,
		"Link", `<`+p1+`>; rel="prev", <`+p3+`>; rel="next", <`+p3+`>; rel="last", <`+p1+`>; rel="first"`))
	h.gh.on(http.MethodGet, p3, respond(http.StatusOK, `[{"id":3}]`,
		"Link", `<`+p2+`>; rel="prev", <`+p1+`>; rel="first"`))
	return p1, p2, p3
}

func collectPages(pages *[]string) func([]byte) (bool, error) {
	return func(p []byte) (bool, error) {
		*pages = append(*pages, string(p))
		return true, nil
	}
}

func TestPaginateFollowsNextLinksToTheEnd(t *testing.T) {
	h := tokenClient(t)
	p1, p2, p3 := threePages(h)

	var pages []string
	if err := h.c.Paginate(context.Background(), "/users/target/repos", 0, collectPages(&pages)); err != nil {
		t.Fatalf("Paginate: %v", err)
	}

	assertURLs(t, h, p1, p2, p3)
	if want := []string{`[{"id":1}]`, `[{"id":2}]`, `[{"id":3}]`}; !slices.Equal(pages, want) {
		t.Errorf("pages %q, want %q", pages, want)
	}
}

func TestPaginateStopsAtThePageLimit(t *testing.T) {
	for _, limit := range []int{1, 2} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			h := tokenClient(t)
			p1, p2, _ := threePages(h)

			var pages []string
			if err := h.c.Paginate(context.Background(), "/users/target/repos", limit, collectPages(&pages)); err != nil {
				t.Fatalf("Paginate: %v", err)
			}

			assertURLs(t, h, []string{p1, p2}[:limit]...)
			if len(pages) != limit {
				t.Errorf("callback saw %d pages, want %d", len(pages), limit)
			}
		})
	}
}

func TestPaginateAsksForFullPagesUnlessTold(t *testing.T) {
	cases := []struct{ path, want string }{
		{"/users/target/repos", api("/users/target/repos?per_page=100")},
		{"/users/target/repos?type=owner", api("/users/target/repos?type=owner&per_page=100")},
		// The caller chose a page size (the events feed is asked for in
		// smaller pages), and that choice stands.
		{"/users/target/repos?per_page=30", api("/users/target/repos?per_page=30")},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			h := tokenClient(t)
			h.gh.on(http.MethodGet, tc.want, respond(http.StatusOK, `[]`))
			var pages []string
			if err := h.c.Paginate(context.Background(), tc.path, 0, collectPages(&pages)); err != nil {
				t.Fatalf("Paginate: %v", err)
			}
			assertURLs(t, h, tc.want)
		})
	}
}

func TestPaginateCallbackControlsTheWalk(t *testing.T) {
	t.Run("false stops it", func(t *testing.T) {
		h := tokenClient(t)
		p1, _, _ := threePages(h)
		err := h.c.Paginate(context.Background(), "/users/target/repos", 0, func([]byte) (bool, error) { return false, nil })
		if err != nil {
			t.Errorf("Paginate = %v, want nil", err)
		}
		assertURLs(t, h, p1)
	})

	t.Run("an error stops it and is returned", func(t *testing.T) {
		h := tokenClient(t)
		p1, _, _ := threePages(h)
		boom := errors.New("cannot use this page")
		err := h.c.Paginate(context.Background(), "/users/target/repos", 0, func([]byte) (bool, error) { return true, boom })
		if !errors.Is(err, boom) {
			t.Errorf("Paginate = %v, want the callback's error", err)
		}
		assertURLs(t, h, p1)
	})
}

type item struct {
	ID int `json:"id"`
}

func ids(items []item) []int {
	var out []int
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func TestPaginateIntoCollectsEveryPage(t *testing.T) {
	h := tokenClient(t)
	threePages(h)

	got, err := PaginateInto[item](context.Background(), h.c, "/users/target/repos", 0)
	if err != nil {
		t.Fatalf("PaginateInto: %v", err)
	}

	if want := []int{1, 2, 3}; !slices.Equal(ids(got), want) {
		t.Errorf("ids %v, want %v", ids(got), want)
	}
}

// An empty page is the end of a list whatever the Link header claims. The
// route for page three is deliberately missing: asking for it fails the test.
func TestPaginateIntoStopsAtAnEmptyPage(t *testing.T) {
	h := tokenClient(t)
	p1 := api("/users/target/repos?per_page=100")
	p2 := api("/user/1/repos?per_page=100&page=2")
	p3 := api("/user/1/repos?per_page=100&page=3")
	h.gh.on(http.MethodGet, p1, respond(http.StatusOK, `[{"id":1}]`, "Link", `<`+p2+`>; rel="next"`))
	h.gh.on(http.MethodGet, p2, respond(http.StatusOK, `[]`, "Link", `<`+p3+`>; rel="next"`))

	got, err := PaginateInto[item](context.Background(), h.c, "/users/target/repos", 0)
	if err != nil {
		t.Fatalf("PaginateInto: %v", err)
	}

	assertURLs(t, h, p1, p2)
	if want := []int{1}; !slices.Equal(ids(got), want) {
		t.Errorf("ids %v, want %v", ids(got), want)
	}
}

func TestPaginateIntoReportsAPageThatIsNotAList(t *testing.T) {
	h := tokenClient(t)
	h.gh.on(http.MethodGet, api("/users/target/repos?per_page=100"), respond(http.StatusOK, `{"message":"this is an object"}`))

	if _, err := PaginateInto[item](context.Background(), h.c, "/users/target/repos", 0); err == nil {
		t.Error("PaginateInto decoded an object as a list without complaint")
	}
}

const paginationCapBody = `{"message":"In order to keep the API fast for everyone, pagination is limited for this resource. Check the rel=last link relation in the Link response header to see how far back you can traverse.","documentation_url":"https://docs.github.com/v3/#pagination"}`

// cappedAfterOnePage scripts a list that gives one page and then refuses.
func cappedAfterOnePage(h *harness, refusal string) {
	p1 := api("/users/target/events/public?per_page=100")
	p2 := api("/user/1/events/public?per_page=100&page=2")
	h.gh.on(http.MethodGet, p1, respond(http.StatusOK, `[{"id":1}]`, "Link", `<`+p2+`>; rel="next"`))
	h.gh.on(http.MethodGet, p2, respond(http.StatusUnprocessableEntity, refusal))
}

func TestPaginateReturnsThePaginationCap(t *testing.T) {
	h := tokenClient(t)
	cappedAfterOnePage(h, paginationCapBody)

	var pages []string
	err := h.c.Paginate(context.Background(), "/users/target/events/public", 0, collectPages(&pages))

	if !errors.Is(err, ErrPaginationCapped) {
		t.Errorf("Paginate = %v, want ErrPaginationCapped", err)
	}
	if len(pages) != 1 {
		t.Errorf("callback saw %d pages before the cap, want 1", len(pages))
	}
}

func TestPaginateIntoKeepsThePagesBeforeACap(t *testing.T) {
	h := tokenClient(t)
	cappedAfterOnePage(h, paginationCapBody)

	// The error is deliberately not looked at here, see the test below.
	got, _ := PaginateInto[item](context.Background(), h.c, "/users/target/events/public", 0)

	if want := []int{1}; !slices.Equal(ids(got), want) {
		t.Errorf("ids %v, want %v", ids(got), want)
	}
}

func TestPaginateIntoTellsTheCallerTheListWasCapped(t *testing.T) {
	h := tokenClient(t)
	cappedAfterOnePage(h, paginationCapBody)

	_, err := PaginateInto[item](context.Background(), h.c, "/users/target/events/public", 0)

	if !errors.Is(err, ErrPaginationCapped) {
		t.Errorf("PaginateInto on a capped list = %v, want ErrPaginationCapped alongside the pages", err)
	}
}

func TestPaginateIntoReturnsTheSearchCapWithWhatItHas(t *testing.T) {
	h := tokenClient(t)
	cappedAfterOnePage(h, `{"message":"Only the first 1000 search results are available","documentation_url":"https://docs.github.com/v3/search/"}`)

	got, err := PaginateInto[item](context.Background(), h.c, "/users/target/events/public", 0)

	if !errors.Is(err, ErrSearchCapped) {
		t.Errorf("PaginateInto = %v, want ErrSearchCapped", err)
	}
	if want := []int{1}; !slices.Equal(ids(got), want) {
		t.Errorf("ids %v, want %v", ids(got), want)
	}
}

// ---- error mapping -------------------------------------------------------

func TestNotFound(t *testing.T) {
	h := tokenClient(t)
	u := api("/users/nobody")
	h.gh.on(http.MethodGet, u, respond(http.StatusNotFound, `{"message":"Not Found"}`))

	err := h.c.GetJSON(context.Background(), "/users/nobody", nil)

	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetJSON = %v, want ErrNotFound", err)
	}
	if !strings.Contains(err.Error(), u) {
		t.Errorf("error %q does not say what was not found", err)
	}
	assertURLs(t, h, u)
	assertWaits(t, h)
}

func TestUnprocessableEntityIsToldApart(t *testing.T) {
	cases := []struct {
		name string
		body string
		want error
	}{
		{
			name: "search ceiling",
			body: `{"message":"Only the first 1000 search results are available","documentation_url":"https://docs.github.com/v3/search/"}`,
			want: ErrSearchCapped,
		},
		{
			name: "pagination ceiling",
			body: paginationCapBody,
			want: ErrPaginationCapped,
		},
		{
			name: "anything else",
			body: `{"message":"Validation Failed","errors":[{"resource":"Search","field":"q","code":"missing"}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := tokenClient(t)
			u := api("/search/commits?q=author%3Atarget&page=11")
			h.gh.on(http.MethodGet, u, respond(http.StatusUnprocessableEntity, tc.body))

			err := h.c.GetJSON(context.Background(), "/search/commits?q=author%3Atarget&page=11", nil)

			if err == nil {
				t.Fatal("GetJSON succeeded on a 422")
			}
			for _, sentinel := range []error{ErrSearchCapped, ErrPaginationCapped} {
				if got, want := errors.Is(err, sentinel), sentinel == tc.want; got != want {
					t.Errorf("errors.Is(%q, %q) = %v, want %v", err, sentinel, got, want)
				}
			}
			if tc.want == nil && (!strings.Contains(err.Error(), "422") || !strings.Contains(err.Error(), "Validation Failed")) {
				t.Errorf("error %q hides the status or GitHub's reason", err)
			}
			// Both ceilings are final. Asking again gets the same answer
			// and, on search, costs one of thirty calls a minute.
			assertURLs(t, h, u)
			assertWaits(t, h)
		})
	}
}

func TestOtherClientErrorsAreReturnedAtOnceWithGitHubsReason(t *testing.T) {
	cases := []struct {
		status int
		reason string
	}{
		{http.StatusBadRequest, "Problems parsing JSON"},
		// The hosted front end recognises a rejected token by these words.
		{http.StatusUnauthorized, "Bad credentials"},
		{http.StatusConflict, "Git Repository is empty."},
		{http.StatusGone, "This repository has been deleted"},
		{http.StatusUnavailableForLegalReasons, "Repository access blocked"},
	}
	for _, tc := range cases {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			h := tokenClient(t)
			u := api("/repos/acme-corp/widgets")
			h.gh.on(http.MethodGet, u, respond(tc.status, `{"message":"`+tc.reason+`"}`))

			err := h.c.GetJSON(context.Background(), "/repos/acme-corp/widgets", nil)

			if err == nil {
				t.Fatalf("GetJSON succeeded on a %d", tc.status)
			}
			if !strings.Contains(err.Error(), strconv.Itoa(tc.status)) || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("error %q, want the status %d and the reason %q", err, tc.status, tc.reason)
			}
			for _, sentinel := range []error{ErrNotFound, ErrSearchCapped, ErrPaginationCapped, limiter.ErrExhausted} {
				if errors.Is(err, sentinel) {
					t.Errorf("a %d was reported as %q", tc.status, sentinel)
				}
			}
			assertURLs(t, h, u)
			assertWaits(t, h)
		})
	}
}

// An error page from a proxy in front of GitHub can be a whole HTML
// document. It ends up in a report warning, so it is cut short.
func TestLongErrorBodyIsCutShort(t *testing.T) {
	h := tokenClient(t)
	h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusBadRequest, strings.Repeat("x", 500)))

	err := h.c.GetJSON(context.Background(), "/users/octocat", nil)

	if err == nil {
		t.Fatal("GetJSON succeeded on a 400")
	}
	if got := strings.Count(err.Error(), "x"); got != 200 {
		t.Errorf("error carries %d characters of the body, want 200", got)
	}
	if !strings.HasSuffix(err.Error(), "...") {
		t.Errorf("error %q does not show that the body was cut", err)
	}
}

func TestGetJSONDecoding(t *testing.T) {
	h := tokenClient(t)
	h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusOK, `<html>not json</html>`))
	ctx := context.Background()

	var got login
	if err := h.c.GetJSON(ctx, "/users/octocat", &got); err == nil {
		t.Error("GetJSON decoded HTML into a struct without complaint")
	}
	// With nowhere to put the answer the body is not the caller's concern:
	// this is how a bare existence check is made.
	if err := h.c.GetJSON(ctx, "/users/octocat", nil); err != nil {
		t.Errorf("GetJSON with a nil target = %v, want nil", err)
	}
}

// ---- retries -------------------------------------------------------------

func TestServerErrorIsRetriedUntilItClears(t *testing.T) {
	h := tokenClient(t)
	u := api("/users/octocat")
	h.gh.on(http.MethodGet, u,
		respond(http.StatusServiceUnavailable, ""),
		respond(http.StatusBadGateway, ""),
		respond(http.StatusOK, `{"login":"octocat"}`))

	var got login
	if err := h.c.GetJSON(context.Background(), "/users/octocat", &got); err != nil {
		t.Fatalf("GetJSON: %v", err)
	}

	if got.Login != "octocat" {
		t.Errorf("decoded %+v, want octocat", got)
	}
	assertURLs(t, h, u, u, u)
	assertWaits(t, h, 2*time.Second, 4*time.Second)
}

func TestServerErrorThatNeverClearsGivesUpAfterFourAttempts(t *testing.T) {
	h := tokenClient(t)
	u := api("/users/octocat")
	h.gh.on(http.MethodGet, u, respond(http.StatusBadGateway, "<html>bad gateway</html>"))

	err := h.c.GetJSON(context.Background(), "/users/octocat", nil)

	if err == nil {
		t.Fatal("GetJSON succeeded against a server that only answers 502")
	}
	if !strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), "4 attempts") {
		t.Errorf("error %q, want the status and the number of attempts", err)
	}
	assertURLs(t, h, u, u, u, u)
	// Each wait doubles. Only the waits between attempts are checked here,
	// what happens after the last one is the test below.
	if got := h.waited(); len(got) < 3 || !slices.Equal(got[:3], []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}) {
		t.Errorf("waits between attempts %v, want 2s, 4s, 8s", got)
	}
}

func TestNoBackoffAfterTheLastAttempt(t *testing.T) {
	h := tokenClient(t)
	h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusBadGateway, ""))

	_ = h.c.GetJSON(context.Background(), "/users/octocat", nil)

	assertWaits(t, h, 2*time.Second, 4*time.Second, 8*time.Second)
}

func TestTransportErrorIsRetried(t *testing.T) {
	reset := errors.New("read: connection reset by peer")

	t.Run("until it clears", func(t *testing.T) {
		h := tokenClient(t)
		u := api("/users/octocat")
		h.gh.on(http.MethodGet, u, reply{err: reset}, reply{err: reset}, respond(http.StatusOK, `{"login":"octocat"}`))

		var got login
		if err := h.c.GetJSON(context.Background(), "/users/octocat", &got); err != nil {
			t.Fatalf("GetJSON: %v", err)
		}
		if got.Login != "octocat" {
			t.Errorf("decoded %+v, want octocat", got)
		}
		assertURLs(t, h, u, u, u)
	})

	t.Run("four attempts at most", func(t *testing.T) {
		h := tokenClient(t)
		u := api("/users/octocat")
		h.gh.on(http.MethodGet, u, reply{err: reset})

		err := h.c.GetJSON(context.Background(), "/users/octocat", nil)

		if !errors.Is(err, reset) {
			t.Errorf("GetJSON = %v, want the transport error kept in the chain", err)
		}
		assertURLs(t, h, u, u, u, u)
	})
}

func TestResponseThatBreaksOffMidBodyIsRetried(t *testing.T) {
	h := tokenClient(t)
	u := api("/users/octocat")
	h.gh.on(http.MethodGet, u,
		reply{status: http.StatusOK, badBody: io.ErrUnexpectedEOF},
		respond(http.StatusOK, `{"login":"octocat"}`))

	var got login
	if err := h.c.GetJSON(context.Background(), "/users/octocat", &got); err != nil {
		t.Fatalf("GetJSON: %v", err)
	}

	if got.Login != "octocat" {
		t.Errorf("decoded %+v, want octocat", got)
	}
	assertURLs(t, h, u, u)
}

// A GraphQL retry has to send the query again. The body is a reader, and a
// reader that was consumed by the first attempt would send an empty POST.
func TestRetryResendsTheRequestBody(t *testing.T) {
	h := tokenClient(t)
	h.gh.on(http.MethodPost, api("/graphql"),
		respond(http.StatusBadGateway, ""),
		respond(http.StatusOK, `{"data":{"viewer":{"login":"octocat"}}}`))

	if err := h.c.GraphQL(context.Background(), "{viewer{login}}", nil, nil); err != nil {
		t.Fatalf("GraphQL: %v", err)
	}

	reqs := h.gh.requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	if reqs[0].Body == "" || reqs[1].Body != reqs[0].Body {
		t.Errorf("first attempt sent %q, the retry sent %q", reqs[0].Body, reqs[1].Body)
	}
}

func TestCancelledContextStopsTheRetryLoop(t *testing.T) {
	t.Run("cancelled before the call", func(t *testing.T) {
		h := tokenClient(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := h.c.GetJSON(ctx, "/users/octocat", nil)

		if !errors.Is(err, context.Canceled) {
			t.Errorf("GetJSON = %v, want context.Canceled", err)
		}
		if got := h.gh.roundTrips(); got > 1 {
			t.Errorf("reached for the network %d times on a cancelled context, want at most once", got)
		}
		if got := len(h.gh.requests()); got != 0 {
			t.Errorf("%d requests left the client on a cancelled context", got)
		}
	})

	t.Run("cancelled while a failed attempt backs off", func(t *testing.T) {
		h := tokenClient(t)
		u := api("/users/octocat")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h.gh.onFunc(http.MethodGet, u, func(exchange) reply {
			cancel()
			return respond(http.StatusBadGateway, "")
		})

		err := h.c.GetJSON(ctx, "/users/octocat", nil)

		if !errors.Is(err, context.Canceled) {
			t.Errorf("GetJSON = %v, want context.Canceled", err)
		}
		assertURLs(t, h, u)
	})
}

// ---- rate limits ---------------------------------------------------------

// surfaces is one call on each of the five rate limit pools.
var surfaces = []struct {
	bucket limiter.Bucket
	method string
	url    string
	call   func(c *Client) error
}{
	{limiter.Core, http.MethodGet, api("/users/octocat"),
		func(c *Client) error { return c.GetJSON(context.Background(), "/users/octocat", nil) }},
	{limiter.GraphQL, http.MethodPost, api("/graphql"),
		func(c *Client) error { return c.GraphQL(context.Background(), "{viewer{login}}", nil, nil) }},
	{limiter.Search, http.MethodGet, api("/search/users?q=target"),
		func(c *Client) error { return c.GetJSON(context.Background(), "/search/users?q=target", nil) }},
	{limiter.CodeSearch, http.MethodGet, api("/search/code?q=target"),
		func(c *Client) error { return c.GetJSON(context.Background(), "/search/code?q=target", nil) }},
	{limiter.HTML, http.MethodGet, web("/advisories"),
		func(c *Client) error { _, err := c.GetHTML(context.Background(), "/advisories", nil); return err }},
}

func TestEveryRequestIsChargedToItsOwnBucket(t *testing.T) {
	for _, tc := range surfaces {
		t.Run(string(tc.bucket), func(t *testing.T) {
			h := tokenClient(t)
			// One limiter from start to finish, so that the charge can be
			// read back. A single request has no pacing gap to wait for.
			h.gh.beforeReply = nil
			h.gh.on(tc.method, tc.url, respond(http.StatusOK, `{"data":{}}`))

			if err := tc.call(h.c); err != nil {
				t.Fatalf("call: %v", err)
			}

			for _, s := range h.c.RateSnapshot() {
				want := s.Limit
				if s.Bucket == tc.bucket {
					want--
				}
				if s.Remaining != want {
					t.Errorf("%s has %d of %d left after one %s call, want %d", s.Bucket, s.Remaining, s.Limit, tc.bucket, want)
				}
			}
		})
	}
}

func TestRateHeadersReachTheRightBucket(t *testing.T) {
	reset := time.Now().Add(20 * time.Minute).Truncate(time.Second)
	for _, tc := range surfaces {
		if tc.bucket == limiter.HTML {
			// github.com pages carry no rate limit headers.
			continue
		}
		t.Run(string(tc.bucket), func(t *testing.T) {
			h := tokenClient(t)
			h.gh.on(tc.method, tc.url, respond(http.StatusOK, `{"data":{}}`, rateHeaders(17, reset)...))

			if err := tc.call(h.c); err != nil {
				t.Fatalf("call: %v", err)
			}

			for _, s := range h.c.RateSnapshot() {
				if s.Bucket == tc.bucket {
					if s.Remaining != 17 || !s.ResetAt.Equal(reset) {
						t.Errorf("%s: remaining %d, reset %s, want 17 and %s", s.Bucket, s.Remaining, s.ResetAt, reset)
					}
					continue
				}
				if !s.ResetAt.IsZero() {
					t.Errorf("%s took on a reset time from a %s response", s.Bucket, tc.bucket)
				}
			}
		})
	}
}

// Half a pair, or a pair that does not parse, says nothing reliable. It must
// not be read as "zero left", which would close the bucket.
func TestUnusableRateHeadersAreIgnored(t *testing.T) {
	cases := map[string][]string{
		"none":             nil,
		"remaining only":   {"X-RateLimit-Remaining", "0"},
		"reset only":       {"X-RateLimit-Reset", "1700000000"},
		"remaining a word": {"X-RateLimit-Remaining", "plenty", "X-RateLimit-Reset", "1700000000"},
		"reset a date":     {"X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "Fri, 11 Dec 2026 02:36:25 GMT"},
	}
	for name, headers := range cases {
		t.Run(name, func(t *testing.T) {
			h := tokenClient(t)
			h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusOK, `{}`, headers...))

			if err := h.c.GetJSON(context.Background(), "/users/octocat", nil); err != nil {
				t.Fatalf("GetJSON: %v", err)
			}

			if s := h.bucket(limiter.Core); s.Remaining != s.Limit || !s.ResetAt.IsZero() {
				t.Errorf("core reads %+v after unusable headers, want it untouched", s)
			}
		})
	}
}

// An allowance that is spent and will not come back for half an hour: the
// call has to fail now, say whose limit it was, and not be tried again.
func TestSpentAllowanceFailsFastInGitHubsWords(t *testing.T) {
	modes := map[string]func(*testing.T, ...Option) *harness{
		"token":     tokenClient,
		"anonymous": anonymousClient,
	}
	for mode, build := range modes {
		for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
			t.Run(fmt.Sprintf("%s %d", mode, status), func(t *testing.T) {
				h := build(t)
				u := api("/users/octocat")
				reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
				h.gh.on(http.MethodGet, u, respond(status, primaryLimitBody, rateHeaders(0, reset)...))

				err := h.c.GetJSON(context.Background(), "/users/octocat", nil)

				if !errors.Is(err, limiter.ErrExhausted) {
					t.Fatalf("GetJSON = %v, want limiter.ErrExhausted", err)
				}
				if !strings.Contains(err.Error(), "API rate limit exceeded") {
					t.Errorf("error %q lost GitHub's own message", err)
				}
				assertURLs(t, h, u)
				assertWaits(t, h)
				s := h.bucket(limiter.Core)
				if s.Remaining != 0 || s.ResetAt.Before(reset) || s.ResetAt.After(reset.Add(slack)) {
					t.Errorf("core reads remaining %d, reset %s, want 0 and %s", s.Remaining, s.ResetAt, reset)
				}
			})
		}
	}
}

// The other side of the same line: an allowance that comes back within
// MaxWait is waited for, and the call then goes through.
func TestAllowanceThatResetsSoonIsWaitedFor(t *testing.T) {
	const untilReset = 40 * time.Second
	h := anonymousClient(t)
	u := api("/users/octocat")
	h.gh.on(http.MethodGet, u,
		respond(http.StatusForbidden, primaryLimitBody, rateHeaders(0, time.Now().Add(untilReset))...),
		respond(http.StatusOK, `{"login":"octocat"}`, rateHeaders(59, time.Now().Add(untilReset+time.Hour))...))

	var got login
	if err := h.c.GetJSON(context.Background(), "/users/octocat", &got); err != nil {
		t.Fatalf("GetJSON: %v", err)
	}

	if got.Login != "octocat" {
		t.Errorf("decoded %+v, want octocat", got)
	}
	assertURLs(t, h, u, u)
	if waits := h.waited(); len(waits) != 1 || waits[0] > untilReset || waits[0] <= untilReset-slack {
		t.Errorf("waited %v, want one wait of about %s", waits, untilReset)
	}
}

func TestRetryAfterBeyondMaxWaitFailsFast(t *testing.T) {
	h := tokenClient(t)
	u := api("/users/octocat")
	h.gh.on(http.MethodGet, u, respond(http.StatusForbidden, secondaryLimitBody, "Retry-After", "600"))

	err := h.c.GetJSON(context.Background(), "/users/octocat", nil)

	if !errors.Is(err, limiter.ErrExhausted) {
		t.Fatalf("GetJSON = %v, want limiter.ErrExhausted", err)
	}
	if !strings.Contains(err.Error(), "secondary rate limit") {
		t.Errorf("error %q lost GitHub's own message", err)
	}
	assertURLs(t, h, u)
	assertWaits(t, h)
}

// The retry loop for a secondary limit whose Retry-After outlasts the
// bucket's own window, which is when the limiter does wait as long as GitHub
// asked (the shorter case is the skipped test below). It must wait that long
// each time and it must stop: four requests, then the 403 itself as the
// error.
func TestRateLimitedCallIsRetriedAtMostFourTimes(t *testing.T) {
	const retryAfter = 75 * time.Second
	h := tokenClient(t)
	u := api("/search/users?q=target")
	h.gh.on(http.MethodGet, u, respond(http.StatusForbidden, secondaryLimitBody, "Retry-After", "75"))

	err := h.c.GetJSON(context.Background(), "/search/users?q=target", nil)

	if err == nil {
		t.Fatal("GetJSON succeeded against a server that only answers 403")
	}
	if errors.Is(err, limiter.ErrExhausted) || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "secondary rate limit") {
		t.Errorf("error %q, want the last 403 with GitHub's message", err)
	}
	assertURLs(t, h, u, u, u, u)
	waits := h.waited()
	if len(waits) != 3 {
		t.Fatalf("waited %v, want one wait before each of the three retries", waits)
	}
	for _, w := range waits {
		if w > retryAfter || w <= retryAfter-slack {
			t.Errorf("waited %s before a retry, want the Retry-After of %s", w, retryAfter)
		}
	}
}

func TestShortRetryAfterIsWaitedOutAndRetried(t *testing.T) {
	h := tokenClient(t)
	u := api("/users/octocat")
	// What a secondary limit looks like on the wire: the hourly allowance is
	// nearly untouched, the server only wants a short pause.
	headers := append(rateHeaders(4990, time.Now().Add(time.Hour)), "Retry-After", "2")
	h.gh.on(http.MethodGet, u,
		respond(http.StatusForbidden, secondaryLimitBody, headers...),
		respond(http.StatusOK, `{"login":"octocat"}`))

	var got login
	err := h.c.GetJSON(context.Background(), "/users/octocat", &got)

	if err != nil || got.Login != "octocat" {
		t.Errorf("GetJSON = %+v, %v, want the answer from the retry", got, err)
	}
	assertURLs(t, h, u, u)
	if waits := h.waited(); len(waits) != 1 || waits[0] > 2*time.Second || waits[0] < time.Second {
		t.Errorf("waited %v, want one wait of the 2s GitHub asked for", waits)
	}
}

func TestForbiddenThatIsNotARateLimitLeavesTheBucketOpen(t *testing.T) {
	h := tokenClient(t)
	rate := rateHeaders(4990, time.Now().Add(time.Hour))
	// A real answer from a public endpoint, for a repository with a very
	// long history. It is about the repository, not about the caller.
	h.gh.on(http.MethodGet, api("/repos/acme-corp/kernel/contributors?per_page=100"),
		respond(http.StatusForbidden, `{"message":"The history or contributor list is too large to list contributors for this repository via the API."}`, rate...))
	h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusOK, `{"login":"octocat"}`, rate...))
	ctx := context.Background()

	_, err := PaginateInto[item](ctx, h.c, "/repos/acme-corp/kernel/contributors?per_page=100", 2)
	if err == nil {
		t.Fatal("PaginateInto succeeded on a 403")
	}
	if errors.Is(err, limiter.ErrExhausted) {
		t.Errorf("a 403 with 4990 calls left was reported as a spent rate limit: %v", err)
	}

	var got login
	if err := h.c.GetJSON(ctx, "/users/octocat", &got); err != nil || got.Login != "octocat" {
		t.Errorf("the next core call = %+v, %v, want it to go through", got, err)
	}
}

func TestRetryAfterHeaderParsing(t *testing.T) {
	inTenMinutes := strconv.FormatInt(time.Now().Add(10*time.Minute).Unix(), 10)
	tenMinutesAgo := strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10)
	cases := []struct {
		name    string
		headers []string
		want    time.Duration
		// untilReset marks a wait measured against the real clock, which
		// comes out a little under its nominal value.
		untilReset bool
	}{
		{name: "nothing to go on", want: 0},
		{name: "Retry-After in seconds", headers: []string{"Retry-After", "7"}, want: 7 * time.Second},
		{name: "Retry-After wins over the reset", headers: []string{"Retry-After", "7", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", inTenMinutes}, want: 7 * time.Second},
		{name: "spent allowance waits for the reset", headers: []string{"X-RateLimit-Remaining", "0", "X-RateLimit-Reset", inTenMinutes}, want: 10 * time.Minute, untilReset: true},
		{name: "unreadable Retry-After falls back to the reset", headers: []string{"Retry-After", "soon", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", inTenMinutes}, want: 10 * time.Minute, untilReset: true},
		{name: "a reset already past is no wait", headers: []string{"X-RateLimit-Remaining", "0", "X-RateLimit-Reset", tenMinutesAgo}, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := retryAfter(respond(http.StatusForbidden, "", tc.headers...).header)
			ok := got == tc.want
			if tc.untilReset {
				ok = got <= tc.want && got > tc.want-slack
			}
			if !ok {
				t.Errorf("retryAfter = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestResetIsNotAWaitWhileAllowanceRemains(t *testing.T) {
	h := respond(http.StatusForbidden, "", rateHeaders(4990, time.Now().Add(30*time.Minute))...).header

	if got := retryAfter(h); got != 0 {
		t.Errorf("retryAfter with 4990 calls left = %s, want 0 so the caller falls back to a short backoff", got)
	}
}

func TestBackoffDoublesAndIsCapped(t *testing.T) {
	want := map[int]time.Duration{
		1: 2 * time.Second,
		2: 4 * time.Second,
		3: 8 * time.Second,
		4: 16 * time.Second,
		5: 32 * time.Second,
		6: time.Minute,
		9: time.Minute,
	}
	for attempt, d := range want {
		if got := backoff(attempt); got != d {
			t.Errorf("backoff(%d) = %s, want %s", attempt, got, d)
		}
	}
}

func TestBucketForKnownSurfaces(t *testing.T) {
	cases := map[string]limiter.Bucket{
		api("/users/octocat"):                        limiter.Core,
		api("/repos/octocat/hello-world/releases"):   limiter.Core,
		api("/graphql"):                              limiter.GraphQL,
		api("/search/users?q=target"):                limiter.Search,
		api("/search/commits?q=author%3Atarget"):     limiter.Search,
		api("/search/code?q=target"):                 limiter.CodeSearch,
		web("/advisories?query=credit%3Atarget"):     limiter.HTML,
		web("/octocat.keys"):                         limiter.HTML,
		web("/octocat/hello-world/commit/abc.patch"): limiter.HTML,
	}
	for u, want := range cases {
		if got := bucketFor(u); got != want {
			t.Errorf("bucketFor(%s) = %s, want %s", u, got, want)
		}
	}
}

func TestBucketIsChosenByEndpointNotByNamesInThePath(t *testing.T) {
	cases := map[string]limiter.Bucket{
		api("/repos/octocat/graphql-js/releases"):         limiter.Core,
		api("/users/graphql/repos"):                       limiter.Core,
		api("/orgs/graphql/public_members"):               limiter.Core,
		api("/repos/acme-corp/search/commits"):            limiter.Core,
		api("/repos/acme-corp/search/codeowners/errors"):  limiter.Core,
		web("/octocat/graphql-js/commit/abc.patch"):       limiter.HTML,
		web("/graphql.keys"):                              limiter.HTML,
		api("/search/commits?q=repo:octocat/graphql-js"):  limiter.Search,
		api("/search/code?q=repo:octocat/graphql-js+foo"): limiter.CodeSearch,
	}
	for u, want := range cases {
		if got := bucketFor(u); got != want {
			t.Errorf("bucketFor(%s) = %s, want %s", u, got, want)
		}
	}

	// What that costs a scan with no token: the call is never made.
	h := anonymousClient(t)
	u := api("/repos/octocat/graphql-js/releases?per_page=100")
	h.gh.on(http.MethodGet, u, respond(http.StatusOK, `[{"id":1}]`))
	got, err := PaginateInto[item](context.Background(), h.c, "/repos/octocat/graphql-js/releases", 1)
	if err != nil || len(got) != 1 {
		t.Errorf("anonymous releases of a repository named graphql-js = %v, %v, want one item", got, err)
	}
	assertURLs(t, h, u)
}

// ---- GraphQL -------------------------------------------------------------

type viewerData struct {
	User *struct {
		Login string `json:"login"`
		Org   *struct {
			Login string `json:"login"`
		} `json:"organization"`
	} `json:"user"`
}

func TestGraphQLPostsQueryAndVariables(t *testing.T) {
	const query = "query($u:String!){user(login:$u){login}}"
	h := tokenClient(t)
	h.gh.on(http.MethodPost, api("/graphql"), respond(http.StatusOK, `{"data":{"user":{"login":"target"}}}`))

	var out viewerData
	if err := h.c.GraphQL(context.Background(), query, map[string]any{"u": "target"}, &out); err != nil {
		t.Fatalf("GraphQL: %v", err)
	}

	if out.User == nil || out.User.Login != "target" {
		t.Errorf("decoded %+v, want user target", out)
	}
	req := h.onlyRequest()
	if req.Method != http.MethodPost || req.URL != api("/graphql") {
		t.Errorf("sent %s %s, want POST %s", req.Method, req.URL, api("/graphql"))
	}
	assertHeader(t, req, "Authorization", "Bearer "+testToken)
	assertHeader(t, req, "Content-Type", "application/json")
	assertHeader(t, req, "User-Agent", "gosint")
	var sent struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.Unmarshal([]byte(req.Body), &sent); err != nil {
		t.Fatalf("request body %q is not JSON: %v", req.Body, err)
	}
	if sent.Query != query || sent.Variables["u"] != "target" {
		t.Errorf("sent %+v, want the query and u=target", sent)
	}
}

// GraphQL reports failure inside a 200. Every one of these would look like
// an empty but successful answer to a caller that only checked the status.
func TestGraphQLErrorsInA200AreErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "errors with null data",
			body: `{"data":null,"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a User with the login of 'target'."}]}`,
			want: "Could not resolve to a User",
		},
		{
			name: "errors with no data at all",
			body: `{"errors":[{"message":"Field 'nope' doesn't exist on type 'User'"},{"message":"Variable $u is declared but not used"}]}`,
			want: "Field 'nope' doesn't exist on type 'User'; Variable $u is declared but not used",
		},
		{
			name: "neither data nor errors",
			body: `{}`,
			want: "no data",
		},
		{
			name: "not JSON",
			body: `<html>Unicorn!</html>`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := tokenClient(t)
			h.gh.on(http.MethodPost, api("/graphql"), respond(http.StatusOK, tc.body))

			var out viewerData
			err := h.c.GraphQL(context.Background(), "{user{login}}", nil, &out)

			if err == nil {
				t.Fatalf("GraphQL returned no error for %s", tc.body)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q, want it to carry %q", err, tc.want)
			}
			if out.User != nil {
				t.Errorf("a failed query still filled the output: %+v", out)
			}
		})
	}
}

const partialGraphQLBody = `{"data":{"user":{"login":"target","organization":null}},"errors":[{"type":"FORBIDDEN","path":["user","organization"],"message":"Resource protected by organization SAML enforcement."}]}`

func TestGraphQLPartialDataIsStillDecoded(t *testing.T) {
	h := tokenClient(t)
	h.gh.on(http.MethodPost, api("/graphql"), respond(http.StatusOK, partialGraphQLBody))

	// Whether an error comes back as well is the next test's subject.
	var out viewerData
	_ = h.c.GraphQL(context.Background(), "{user{login organization{login}}}", nil, &out)

	if out.User == nil || out.User.Login != "target" {
		t.Errorf("decoded %+v, want the part of the answer GitHub did give", out)
	}
}

func TestGraphQLPartialDataDoesNotHideItsErrors(t *testing.T) {
	h := tokenClient(t)
	h.gh.on(http.MethodPost, api("/graphql"), respond(http.StatusOK, partialGraphQLBody))

	var out viewerData
	err := h.c.GraphQL(context.Background(), "{user{login organization{login}}}", nil, &out)

	if err == nil || !strings.Contains(err.Error(), "SAML enforcement") {
		t.Errorf("GraphQL = %v, want the caller to be told what GitHub refused", err)
	}
}

// GraphQL has no anonymous tier at all, so the call must fail before it is
// made instead of spending a round trip on a certain 401.
func TestGraphQLWithoutATokenFailsWithoutARequest(t *testing.T) {
	h := anonymousClient(t)

	err := h.c.GraphQL(context.Background(), "{viewer{login}}", nil, nil)

	if !errors.Is(err, limiter.ErrExhausted) {
		t.Errorf("GraphQL = %v, want limiter.ErrExhausted", err)
	}
	if got := h.gh.roundTrips(); got != 0 {
		t.Errorf("an anonymous GraphQL call reached for the network %d times", got)
	}
	assertWaits(t, h)
}

func TestGraphQLHTTPErrorIsReturned(t *testing.T) {
	h := tokenClient(t)
	h.gh.on(http.MethodPost, api("/graphql"), respond(http.StatusUnauthorized, `{"message":"Bad credentials"}`))

	err := h.c.GraphQL(context.Background(), "{viewer{login}}", nil, nil)

	if err == nil || !strings.Contains(err.Error(), "Bad credentials") {
		t.Errorf("GraphQL = %v, want the 401 with GitHub's reason", err)
	}
	assertURLs(t, h, api("/graphql"))
}

// ---- construction and credentials ---------------------------------------

var tokenEnvVars = []string{"GITHUB_TOKEN", "GH_TOKEN", "GOSINT_TOKEN", "GITOSINT_TOKEN"}

func TestDiscoverTokenReadsTheEnvironmentInOrder(t *testing.T) {
	for i, name := range tokenEnvVars {
		t.Run(name, func(t *testing.T) {
			for j, k := range tokenEnvVars {
				// Everything ahead of this variable is blank, which has to
				// count as unset. Everything from it on is set, and it has
				// to win over the ones behind it.
				value := "   "
				if j >= i {
					value = "  from-" + k + "\n"
				}
				t.Setenv(k, value)
			}
			if got, want := DiscoverToken(), "from-"+name; got != want {
				t.Errorf("DiscoverToken() = %q, want %q", got, want)
			}
		})
	}
}

func TestDiscoverTokenIsEmptyWithNoEnvironmentAndNoGH(t *testing.T) {
	for _, k := range tokenEnvVars {
		t.Setenv(k, "")
	}
	// An empty directory as the whole PATH: there is no gh to run, and the
	// developer's own gh login stays out of the test.
	t.Setenv("PATH", t.TempDir())

	if got := DiscoverToken(); got != "" {
		t.Errorf("DiscoverToken() = %q, want nothing", got)
	}
}

func TestNewChoosesTheCredentialAndTheBudgets(t *testing.T) {
	coreLimit := func(c *Client) int {
		for _, s := range c.RateSnapshot() {
			if s.Bucket == limiter.Core {
				return s.Limit
			}
		}
		return -1
	}

	t.Run("an explicit token wins over the environment", func(t *testing.T) {
		t.Setenv("GITHUB_TOKEN", "from-the-environment")
		c := New(WithToken("explicit"))
		if c.Token != "explicit" || c.Anonymous() {
			t.Errorf("token %q, anonymous %v, want the explicit token", c.Token, c.Anonymous())
		}
		if got := coreLimit(c); got != 5000 {
			t.Errorf("core limit %d with a token, want 5000", got)
		}
	})

	t.Run("without an explicit token the environment is searched", func(t *testing.T) {
		t.Setenv("GITHUB_TOKEN", "from-the-environment")
		c := New()
		if c.Token != "from-the-environment" || c.Anonymous() {
			t.Errorf("token %q, anonymous %v, want the discovered token", c.Token, c.Anonymous())
		}
	})

	t.Run("anonymous ignores the environment and lowers the budgets", func(t *testing.T) {
		t.Setenv("GITHUB_TOKEN", "from-the-environment")
		c := New(WithAnonymous(true))
		if c.Token != "" || !c.Anonymous() {
			t.Errorf("token %q, anonymous %v, want no credential", c.Token, c.Anonymous())
		}
		// Told before the first call, not learned from a wall of 403s.
		if got := coreLimit(c); got != 60 {
			t.Errorf("core limit %d without a token, want 60", got)
		}
	})

	t.Run("options land on the client", func(t *testing.T) {
		store := newMemCache()
		c := New(WithToken(testToken), WithStore(store), WithVerbose(true))
		if c.Store != Cache(store) || !c.Verbose {
			t.Errorf("store %v, verbose %v, want both set", c.Store, c.Verbose)
		}
		// A connection that hangs must not hang the scan with it.
		if c.HTTP == nil || c.HTTP.Timeout <= 0 {
			t.Error("the default HTTP client has no timeout")
		}
	})
}

func TestWithAnonymousMeansNoCredentialAtAll(t *testing.T) {
	h := newHarness(t, New(WithToken(testToken), WithAnonymous(true)))
	h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusOK, `{}`))

	if !h.c.Anonymous() {
		t.Error("Anonymous() = false for a client built WithAnonymous(true)")
	}
	if err := h.c.GetJSON(context.Background(), "/users/octocat", nil); err != nil {
		t.Fatalf("GetJSON: %v", err)
	}
	assertNoHeader(t, h.onlyRequest(), "Authorization")
}

func TestWhoami(t *testing.T) {
	t.Run("the token holder's login", func(t *testing.T) {
		h := tokenClient(t)
		h.gh.on(http.MethodGet, api("/user"), respond(http.StatusOK, `{"login":"octocat"}`))
		if got := h.c.Whoami(context.Background()); got != "octocat" {
			t.Errorf("Whoami() = %q, want octocat", got)
		}
	})

	t.Run("empty when GitHub rejects the token", func(t *testing.T) {
		h := tokenClient(t)
		h.gh.on(http.MethodGet, api("/user"), respond(http.StatusUnauthorized, `{"message":"Bad credentials"}`))
		if got := h.c.Whoami(context.Background()); got != "" {
			t.Errorf("Whoami() = %q, want nothing", got)
		}
	})

	// /user without a token is a certain 401. It would spend one of the
	// sixty anonymous calls to learn nothing.
	t.Run("empty and silent without a token", func(t *testing.T) {
		h := anonymousClient(t)
		if got := h.c.Whoami(context.Background()); got != "" {
			t.Errorf("Whoami() = %q, want nothing", got)
		}
		if got := h.gh.roundTrips(); got != 0 {
			t.Errorf("an anonymous Whoami reached for the network %d times", got)
		}
	})
}

// ---- concurrency ---------------------------------------------------------

// Collectors share one client across worker goroutines. Each goroutine here
// uses a bucket of its own, so none of them has a pacing gap to sit out, and
// the limiter is not swapped per round trip, which would itself be a race.
// The test is here for the race detector.
func TestClientIsSafeForConcurrentCollectors(t *testing.T) {
	store := newMemCache()
	h := tokenClient(t, WithStore(store))
	h.gh.beforeReply = nil
	var calls atomic.Int32
	h.c.OnCall = func(limiter.Bucket, string, string, int, bool) { calls.Add(1) }
	rate := rateHeaders(100, time.Now().Add(time.Hour))
	h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusOK, `{}`, append(rate, "ETag", `"a"`)...))
	h.gh.on(http.MethodGet, api("/search/users?q=target"), respond(http.StatusOK, `{}`, rate...))
	h.gh.on(http.MethodGet, api("/search/code?q=target"), respond(http.StatusOK, `{}`, rate...))
	h.gh.on(http.MethodPost, api("/graphql"), respond(http.StatusOK, `{"data":{}}`, rate...))
	h.gh.on(http.MethodGet, web("/advisories"), respond(http.StatusOK, `<html></html>`))
	ctx := context.Background()
	work := []func() error{
		func() error { return h.c.GetJSON(ctx, "/users/octocat", nil) },
		func() error { return h.c.GetJSON(ctx, "/search/users?q=target", nil) },
		func() error { return h.c.GetJSON(ctx, "/search/code?q=target", nil) },
		func() error { return h.c.GraphQL(ctx, "{viewer{login}}", nil, nil) },
		func() error { _, err := h.c.GetHTML(ctx, "/advisories", nil); return err },
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, fn := range work {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := fn(); err != nil {
				t.Errorf("worker %d: %v", i, err)
			}
			_ = h.c.RateSnapshot()
		}()
	}
	close(start)
	wg.Wait()

	if got := len(h.gh.requests()); got != len(work) {
		t.Errorf("%d requests, want %d", got, len(work))
	}
	if got := int(calls.Load()); got != len(work) {
		t.Errorf("OnCall ran %d times, want %d", got, len(work))
	}
	assertWaits(t, h)
}

// TestOnlyGitHubAddressesAreRequested covers the shapes an address can take
// to look like GitHub's without being it. None may produce a request.
func TestOnlyGitHubAddressesAreRequested(t *testing.T) {
	for _, address := range []string{
		"http://api.github.com/user",           // not encrypted
		"https://user@api.github.com/user",     // credentials in the address
		"https://api.github.com@example.com/x", // GitHub as the user name of another host
		"https://api.github.com.example.com/x", // GitHub as a prefix of another host
		"https://example.com/api.github.com/x", // GitHub in the path
		"https://raw.githubusercontent.com/x",  // a GitHub property this client never uses
		"//api.github.com/user",                // no scheme
		"file:///etc/hostname",
		"https://",
		"not an address",
	} {
		h := tokenClient(t)
		if _, err := h.c.GetRaw(context.Background(), address); !errors.Is(err, ErrNotGitHub) {
			t.Errorf("%q: GetRaw = %v, want ErrNotGitHub", address, err)
		}
		if n := len(h.gh.requests()); n != 0 {
			t.Errorf("%q: %d request(s) were sent", address, n)
		}
	}
}

// TestNotFoundKeepsWhatGitHubSaid: a 404 covers answers that mean different
// things, and only GitHub's message tells them apart. A caller that acts on
// the difference needs it, and every caller that only wants to know there was
// nothing there must keep working.
func TestNotFoundKeepsWhatGitHubSaid(t *testing.T) {
	const path = "/repos/acme-corp/app/compare/aaa...bbb"
	h := newHarness(t, New(WithToken(testToken)))
	h.gh.on(http.MethodGet, api(path), respond(http.StatusNotFound,
		`{"message":"No common ancestor between aaa and bbb.","documentation_url":"https://docs.github.com"}`))

	err := h.c.GetJSON(context.Background(), path, &struct{}{})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("a 404 no longer matches ErrNotFound: %v", err)
	}
	msg, ok := NotFoundMessage(err)
	if !ok || msg != "No common ancestor between aaa and bbb." {
		t.Errorf("NotFoundMessage = %q, %v", msg, ok)
	}
	// The address stays in the error, so a log line still says what was
	// asked for.
	if !strings.Contains(err.Error(), "compare/aaa...bbb") {
		t.Errorf("the error does not say what was asked: %v", err)
	}
}

// TestNotFoundWithoutAUsableMessage: anything that is not GitHub's own JSON
// yields no message, rather than a line of somebody else's markup.
func TestNotFoundWithoutAUsableMessage(t *testing.T) {
	for _, body := range []string{
		`<html><body>404 not found</body></html>`,
		``,
		`null`,
		`[1,2]`,
		`{"message":null}`,
		`{"message":123}`,
		`{"documentation_url":"https://docs.github.com"}`,
	} {
		h := newHarness(t, New(WithToken(testToken)))
		h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusNotFound, body))
		err := h.c.GetJSON(context.Background(), "/users/octocat", &struct{}{})
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("body %q is no longer a 404: %v", body, err)
		}
		if msg, ok := NotFoundMessage(err); !ok || msg != "" {
			t.Errorf("body %q gave the message %q", body, msg)
		}
	}

	// A long message is cut, so an error stays one line.
	h := newHarness(t, New(WithToken(testToken)))
	h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusNotFound,
		`{"message":"`+strings.Repeat("x", 500)+`"}`))
	err := h.c.GetJSON(context.Background(), "/users/octocat", &struct{}{})
	if msg, _ := NotFoundMessage(err); len(msg) > 210 {
		t.Errorf("a 500 character message was kept whole (%d characters)", len(msg))
	}
}

// TestNotFoundMessageRefusesEverythingElse: nothing but a 404 may be read as
// one, whatever its body happens to say.
func TestNotFoundMessageRefusesEverythingElse(t *testing.T) {
	h := newHarness(t, New(WithToken(testToken)))
	h.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusForbidden,
		`{"message":"No common ancestor between aaa and bbb."}`))
	err := h.c.GetJSON(context.Background(), "/users/octocat", &struct{}{})
	if _, ok := NotFoundMessage(err); ok {
		t.Errorf("a 403 is read as a 404: %v", err)
	}
	if msg, ok := NotFoundMessage(errors.New("something else")); ok || msg != "" {
		t.Errorf("an unrelated error = %q, %v", msg, ok)
	}
	if msg, ok := NotFoundMessage(nil); ok || msg != "" {
		t.Errorf("no error at all = %q, %v", msg, ok)
	}
	// An error wrapping a 404 still answers, which is how a collector sees
	// one after a helper has added context.
	h2 := newHarness(t, New(WithToken(testToken)))
	h2.gh.on(http.MethodGet, api("/users/octocat"), respond(http.StatusNotFound, `{"message":"Not Found"}`))
	inner := h2.c.GetJSON(context.Background(), "/users/octocat", &struct{}{})
	if msg, ok := NotFoundMessage(fmt.Errorf("reading the profile: %w", inner)); !ok || msg != "Not Found" {
		t.Errorf("a wrapped 404 = %q, %v", msg, ok)
	}
}
