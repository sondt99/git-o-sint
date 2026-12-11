package collect

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/outside"
)

// fakeOutside stands in for every service that is not GitHub. A request that
// no route answers fails the test: a collector must not ask for something
// the test did not expect.
//
//	out := newFakeOutside(t)
//	out.on("crates.io", "/api/v1/users/target").reply(200, `{"user":{...}}`)
//	out.on("pypi.org", "/pypi/").reply(404, "")          // a path ending in / is a prefix
//	out.attach(task)
type fakeOutside struct {
	t      testing.TB
	mu     sync.Mutex
	routes []*outsideRoute
	asked  []outsideRequest
	// lenient makes an unrouted request answer 404 and not fail the test.
	lenient bool
}

type outsideRequest struct {
	Host   string
	Path   string
	Query  string
	Header http.Header
}

// param returns one query parameter of the request.
func (r outsideRequest) param(name string) string {
	for _, kv := range strings.Split(r.Query, "&") {
		k, v, _ := strings.Cut(kv, "=")
		if k == name {
			return v
		}
	}
	return ""
}

type outsideRoute struct {
	host, path string
	contains   string
	status     int
	body       string
	fn         func(r outsideRequest) (int, string)
	hits       int
}

func newFakeOutside(t testing.TB) *fakeOutside { return &fakeOutside{t: t} }

// on adds a route for GET https://<host><path>. A path ending in "/" matches
// every path under it. A later route for the same request wins, so a test can
// lay down defaults and then override one.
func (f *fakeOutside) on(host, path string) *outsideRoute {
	rt := &outsideRoute{host: host, path: path, status: http.StatusNotFound}
	f.mu.Lock()
	f.routes = append(f.routes, rt)
	f.mu.Unlock()
	return rt
}

// whereQuery narrows the route to requests whose raw query contains s.
func (rt *outsideRoute) whereQuery(s string) *outsideRoute { rt.contains = s; return rt }

func (rt *outsideRoute) reply(status int, body string) *outsideRoute {
	rt.status, rt.body = status, body
	return rt
}

func (rt *outsideRoute) replyFunc(fn func(r outsideRequest) (int, string)) *outsideRoute {
	rt.fn = fn
	return rt
}

// attach points the task at the fake, with pacing that never really waits.
func (f *fakeOutside) attach(task *Task) {
	c := outside.New()
	c.HTTP = &http.Client{Transport: f}
	c.Sleep = func(context.Context, time.Duration) error { return nil }
	task.Outside = c
}

// requestsTo returns what was asked of one host, in order.
func (f *fakeOutside) requestsTo(host string) []outsideRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []outsideRequest
	for _, r := range f.asked {
		if r.Host == host {
			out = append(out, r)
		}
	}
	return out
}

// total is how many requests left the collector for any outside service.
func (f *fakeOutside) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.asked)
}

// RoundTrip implements http.RoundTripper.
func (f *fakeOutside) RoundTrip(r *http.Request) (*http.Response, error) {
	req := outsideRequest{Host: r.URL.Hostname(), Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Header: r.Header.Clone()}
	f.mu.Lock()
	f.asked = append(f.asked, req)
	var hit *outsideRoute
	for i := len(f.routes) - 1; i >= 0; i-- {
		rt := f.routes[i]
		if rt.host != req.Host {
			continue
		}
		if rt.path != req.Path && !(strings.HasSuffix(rt.path, "/") && strings.HasPrefix(req.Path, rt.path)) {
			continue
		}
		if rt.contains != "" && !strings.Contains(req.Query, rt.contains) {
			continue
		}
		hit = rt
		break
	}
	lenient := f.lenient
	f.mu.Unlock()

	status, body := http.StatusNotFound, ""
	switch {
	case hit != nil && hit.fn != nil:
		status, body = hit.fn(req)
	case hit != nil:
		status, body = hit.status, hit.body
	case !lenient:
		f.t.Errorf("unexpected request to an outside service: https://%s%s?%s", req.Host, req.Path, req.Query)
	}
	if hit != nil {
		f.mu.Lock()
		hit.hits++
		f.mu.Unlock()
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}, nil
}
