package collect

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/limiter"
	"github.com/sondt99/gosint/internal/model"
)

// This file is the shared harness for every *_offline_test.go in the package.
//
// A collector test has three steps:
//
//	gh := newFakeGitHub(t)
//	gh.rest("/users/target/repos").reply(http.StatusOK, `[...]`)
//	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
//	err := runCollector(task, Repos{})
//
// and then reads task.Report() and gh.requests(). A request no route covers
// fails the test and names the URL, so a collector that starts asking GitHub
// for something new cannot do it unnoticed.
//
// What a collector says about its own result is asserted with hasGap, hasNote
// and hasWithheld further down: the kind of a warning is part of the contract.

const (
	fakeAPIHost = "api.github.com"
	fakeWebHost = "github.com"
)

// fakeRequest is one request a collector made, as the fake saw it.
type fakeRequest struct {
	Method string
	URL    *url.URL
	Header http.Header
	// GraphQL and Variables are the two halves of a GraphQL payload. Both are
	// empty for REST and HTML requests.
	GraphQL   string
	Variables map[string]any
}

// param returns one query string parameter, or "" when it is absent.
func (r fakeRequest) param(name string) string { return r.URL.Query().Get(name) }

// fakeReply is the canned answer of one route.
type fakeReply struct {
	Status int
	Header http.Header
	Body   string
}

// fakeRoute matches requests and answers them. Build one with rest, web or
// graphql on the fake, narrow it with where and whereContains, and finish
// with reply, replyWith or replyFunc.
type fakeRoute struct {
	method, host, path string
	conds              []func(fakeRequest) bool
	answer             func(fakeRequest) fakeReply
}

// where narrows the route to requests whose query parameter equals value.
func (rt *fakeRoute) where(param, value string) *fakeRoute {
	rt.conds = append(rt.conds, func(r fakeRequest) bool { return r.param(param) == value })
	return rt
}

// whereContains narrows the route to requests whose query parameter contains
// the fragment, for search queries that carry several qualifiers in one q.
func (rt *fakeRoute) whereContains(param, fragment string) *fakeRoute {
	rt.conds = append(rt.conds, func(r fakeRequest) bool { return strings.Contains(r.param(param), fragment) })
	return rt
}

// reply answers every matching request with the same status and body.
func (rt *fakeRoute) reply(status int, body string) {
	rt.replyWith(status, nil, body)
}

// replyWith is reply with response headers: Link for pagination, Retry-After
// and the X-RateLimit pair for a spent allowance, ETag for revalidation.
func (rt *fakeRoute) replyWith(status int, header http.Header, body string) {
	rt.answer = func(fakeRequest) fakeReply { return fakeReply{Status: status, Header: header, Body: body} }
}

// replyFunc computes the answer from the request, for a route whose answer
// depends on a page number or on GraphQL variables.
func (rt *fakeRoute) replyFunc(fn func(fakeRequest) fakeReply) {
	rt.answer = fn
}

// fakeGitHub is an http.RoundTripper that stands in for api.github.com and
// github.com. It is safe for concurrent use, because several collectors fan
// out over worker goroutines.
type fakeGitHub struct {
	t testing.TB

	mu     sync.Mutex
	routes []*fakeRoute
	seen   []fakeRequest
}

func newFakeGitHub(t testing.TB) *fakeGitHub {
	return &fakeGitHub{t: t}
}

// rest adds a route for GET https://api.github.com<path>.
func (f *fakeGitHub) rest(path string) *fakeRoute {
	return f.add(&fakeRoute{method: http.MethodGet, host: fakeAPIHost, path: path})
}

// web adds a route for GET https://github.com<path>, the HTML surface.
func (f *fakeGitHub) web(path string) *fakeRoute {
	return f.add(&fakeRoute{method: http.MethodGet, host: fakeWebHost, path: path})
}

// graphql adds a route for the single GraphQL endpoint. Every query is a POST
// to the same URL, so the only thing that tells two of them apart is their
// text: the route matches a query containing the fragment.
func (f *fakeGitHub) graphql(queryFragment string) *fakeRoute {
	rt := &fakeRoute{method: http.MethodPost, host: fakeAPIHost, path: "/graphql"}
	rt.conds = append(rt.conds, func(r fakeRequest) bool { return strings.Contains(r.GraphQL, queryFragment) })
	return f.add(rt)
}

func (f *fakeGitHub) add(rt *fakeRoute) *fakeRoute {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes = append(f.routes, rt)
	return rt
}

// requests returns everything asked so far, in order.
func (f *fakeGitHub) requests() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeRequest(nil), f.seen...)
}

// requestsTo returns the requests made to one path, on either host.
func (f *fakeGitHub) requestsTo(path string) []fakeRequest {
	var out []fakeRequest
	for _, r := range f.requests() {
		if r.URL.Path == path {
			out = append(out, r)
		}
	}
	return out
}

// RoundTrip implements http.RoundTripper.
func (f *fakeGitHub) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := fakeRequest{Method: req.Method, URL: req.URL, Header: req.Header.Clone()}
	if req.Body != nil {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		var payload struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		// Only GraphQL sends a body, and a body that is not a GraphQL payload
		// simply leaves both fields empty.
		_ = json.Unmarshal(raw, &payload)
		rec.GraphQL, rec.Variables = payload.Query, payload.Variables
	}

	f.mu.Lock()
	f.seen = append(f.seen, rec)
	route := f.match(rec)
	f.mu.Unlock()

	reply := fakeReply{Status: http.StatusBadRequest, Body: `{"message":"fake GitHub: no route"}`}
	if route == nil || route.answer == nil {
		// Errorf and not Fatalf: collectors call from worker goroutines, and
		// FailNow is only legal on the goroutine running the test.
		f.t.Errorf("fake GitHub: no route for %s %s%s", req.Method, req.URL, graphQLHint(rec))
	} else {
		reply = route.answer(rec)
	}

	// Add canonicalises the name. A fixture written as "X-RateLimit-Reset"
	// would otherwise sit under a key that Header.Get never looks at, and the
	// client would act as if the header were absent.
	header := http.Header{}
	for name, values := range reply.Header {
		for _, v := range values {
			header.Add(name, v)
		}
	}
	return &http.Response{
		StatusCode: reply.Status,
		Status:     strconv.Itoa(reply.Status) + " " + http.StatusText(reply.Status),
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(reply.Body)),
		Request:    req,
	}, nil
}

// match picks the most specific route for a request: the one with the most
// where clauses, and the earliest registered among equals. That way a test
// can register "page 2" and "any page" in either order. The caller holds mu.
func (f *fakeGitHub) match(r fakeRequest) *fakeRoute {
	var best *fakeRoute
next:
	for _, rt := range f.routes {
		if rt.method != r.Method || rt.host != r.URL.Host || rt.path != r.URL.Path {
			continue
		}
		for _, cond := range rt.conds {
			if !cond(r) {
				continue next
			}
		}
		if best == nil || len(rt.conds) > len(best.conds) {
			best = rt
		}
	}
	return best
}

// graphQLHint adds the start of a GraphQL query to a "no route" failure,
// since the URL alone is the same for every query.
func graphQLHint(r fakeRequest) string {
	if r.GraphQL == "" {
		return ""
	}
	q := strings.Join(strings.Fields(r.GraphQL), " ")
	if len(q) > 120 {
		q = q[:120] + "..."
	}
	return " with query: " + q
}

// tokenClient returns a client that holds a token and talks only to the fake.
func tokenClient(t testing.TB, gh *fakeGitHub) *ghclient.Client {
	// WithToken matters beyond authentication: without it New goes looking
	// for a real token in the environment and through the gh CLI.
	return wireOffline(t, ghclient.New(ghclient.WithToken("t")), gh)
}

// anonymousClient returns a client with no credential, on the reduced
// allowance GitHub gives such a caller, talking only to the fake.
func anonymousClient(t testing.TB, gh *fakeGitHub) *ghclient.Client {
	return wireOffline(t, ghclient.New(ghclient.WithAnonymous(true)), gh)
}

// wireOffline points a client at the fake and takes the wall clock out of its
// rate limiter, so no test waits.
func wireOffline(t testing.TB, c *ghclient.Client, gh *fakeGitHub) *ghclient.Client {
	c.HTTP = &http.Client{Transport: gh}
	lim := c.Lim
	stopPacing(t, lim)
	// Replacing Sleep with a function that only returns is not enough. The
	// limiter reads the wall clock again after Sleep comes back, sees that no
	// time has passed, and asks to sleep again: a wait for a refill becomes a
	// busy loop that lasts exactly as long as the real wait. So this Sleep
	// also does what the passage of time would have done: any bucket whose
	// window ends inside the wait is marked as reset. A wait longer than
	// MaxWait never gets here, the limiter answers ErrExhausted first, which
	// is how a test simulates a spent allowance.
	lim.Sleep = func(ctx context.Context, d time.Duration) error {
		wake := time.Now().Add(d)
		for _, b := range lim.Snapshot() {
			if !b.ResetAt.After(wake) {
				// A reset time in the past makes the next Acquire refill the
				// bucket. -1 leaves the remaining count for that refill to set.
				lim.Observe(b.Bucket, -1, 1)
			}
		}
		return ctx.Err()
	}
	return c
}

// stopPacing zeroes the minimum gap the limiter keeps between two calls to
// the same bucket.
//
// The gap is measured against the wall clock and nothing exported changes it,
// so with a Sleep that returns at once every request after the first would
// spin for the real gap: 2.1 seconds for each search call with a token and
// 6.2 without one. Reaching into the limiter is the only way to run a
// collector offline in microseconds until the limiter takes a clock. If its
// fields are renamed this fails loudly instead of quietly slowing every test.
func stopPacing(t testing.TB, lim *limiter.Limiter) {
	t.Helper()
	buckets := reflect.ValueOf(lim).Elem().FieldByName("buckets")
	if !buckets.IsValid() || buckets.Kind() != reflect.Map {
		t.Fatalf("limiter.Limiter no longer has a buckets map: stopPacing in fake_github_test.go needs updating")
	}
	for it := buckets.MapRange(); it.Next(); {
		gap := it.Value().Elem().FieldByName("minGap")
		if !gap.IsValid() || gap.Type() != reflect.TypeOf(time.Duration(0)) {
			t.Fatalf("limiter bucket no longer has a minGap duration: stopPacing in fake_github_test.go needs updating")
		}
		*(*time.Duration)(unsafe.Pointer(gap.UnsafeAddr())) = 0
	}
}

// runCollector runs one collector the way the scan runner does: the collector
// is named first, and an error it returns becomes a warning under its name.
// A test that reads warnings therefore sees what a user would see.
func runCollector(task *Task, c Collector) error {
	task.Begin(c.Name())
	err := c.Collect(context.Background(), task)
	if err != nil {
		task.Warn(c.Name(), "collector failed: %v", err)
	}
	return err
}

// linkNext builds the Link header GitHub sends when a list has another page.
func linkNext(nextURL string) http.Header {
	return http.Header{"Link": {`<` + nextURL + `>; rel="next"`}}
}

// spentAllowance is the header set of a 403 for a used up rate limit: the
// allowance comes back in an hour, which is past the limiter's MaxWait, so
// the bucket is closed for the rest of the test.
func spentAllowance() http.Header {
	return http.Header{
		"X-RateLimit-Remaining": {"0"},
		"X-RateLimit-Reset":     {strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)},
	}
}

// toJSON renders a fixture built from maps and slices.
func toJSON(t testing.TB, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("fixture does not marshal: %v", err)
	}
	return string(raw)
}

// A warning carries a kind, and the kind is part of what a collector
// promises: a gap means the section may be missing data, a note explains a
// result that is complete, withheld means something was found and left out on
// purpose. A test about one of those outcomes asserts the kind with hasGap,
// hasNote or hasWithheld, because a failure filed as a note would tell the
// reader to trust an empty section.

// warningsOf returns every message one collector left, whatever its kind.
func warningsOf(report model.Report, collector string) []string {
	var out []string
	for _, w := range report.Warnings {
		if w.Collector == collector {
			out = append(out, w.Message)
		}
	}
	return out
}

// gapsOf returns the messages of one collector that mark its section as
// possibly incomplete, by the model's own definition of a gap.
func gapsOf(report model.Report, collector string) []string {
	var out []string
	for _, w := range report.Warnings {
		if w.Collector == collector && w.IsGap() {
			out = append(out, w.Message)
		}
	}
	return out
}

// hasWarning reports whether the collector left a message of any kind
// containing needle. It is for asserting that something was NOT said.
func hasWarning(report model.Report, collector, needle string) bool {
	return hasKind(report, "", collector, needle)
}

func hasGap(report model.Report, collector, needle string) bool {
	return hasKind(report, model.KindGap, collector, needle)
}

func hasNote(report model.Report, collector, needle string) bool {
	return hasKind(report, model.KindNote, collector, needle)
}

func hasWithheld(report model.Report, collector, needle string) bool {
	return hasKind(report, model.KindWithheld, collector, needle)
}

// hasKind matches on collector, kind and text. An empty kind matches any.
func hasKind(report model.Report, kind model.WarningKind, collector, needle string) bool {
	for _, w := range report.Warnings {
		if w.Collector == collector && (kind == "" || w.Kind == kind) && strings.Contains(w.Message, needle) {
			return true
		}
	}
	return false
}

// statOf finds a counter by label. Labels are not unique across collectors,
// so the first match is returned and tests run one collector at a time.
func statOf(report model.Report, label string) (model.Stat, bool) {
	for _, s := range report.Stats {
		if s.Label == label {
			return s, true
		}
	}
	return model.Stat{}, false
}

// reportText is the whole report as JSON, for asserting that a name appears
// nowhere in it: not in a record, a counter or a warning.
func reportText(t testing.TB, report model.Report) string {
	t.Helper()
	return toJSON(t, report)
}

// repoFixture is one entry of a repository listing, as GET /users/{u}/repos
// and GET /orgs/{o}/repos return it, cut down to the fields the collectors
// read. over replaces or adds fields.
func repoFixture(fullName string, over map[string]any) map[string]any {
	owner, name, _ := strings.Cut(fullName, "/")
	repo := map[string]any{
		"full_name":         fullName,
		"name":              name,
		"owner":             map[string]any{"login": owner},
		"private":           false,
		"fork":              false,
		"archived":          false,
		"disabled":          false,
		"stargazers_count":  0,
		"watchers_count":    0,
		"forks_count":       0,
		"open_issues_count": 0,
		"size":              120,
		"language":          nil,
		"topics":            []string{},
		"license":           nil,
		"default_branch":    "main",
		"created_at":        "2024-03-01T10:00:00Z",
		"updated_at":        "2026-10-01T10:00:00Z",
		"pushed_at":         "2026-11-01T10:00:00Z",
	}
	for k, v := range over {
		repo[k] = v
	}
	return repo
}

// repoNames lists the full names in a report's inventory, in report order.
func repoNames(report model.Report) []string {
	out := make([]string, 0, len(report.Repos))
	for _, r := range report.Repos {
		out = append(out, r.FullName)
	}
	return out
}
