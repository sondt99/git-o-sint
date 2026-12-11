package outside

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// roundTrip serves canned answers and records what was asked.
type roundTrip struct {
	answer func(r *http.Request) *http.Response
	seen   []*http.Request
}

func (rt *roundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	rt.seen = append(rt.seen, r)
	res := rt.answer(r)
	res.Request = r
	return res, nil
}

func answer(status int, body string, header ...string) *http.Response {
	h := http.Header{}
	for i := 0; i+1 < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

func testClient(fn func(r *http.Request) *http.Response) (*Client, *roundTrip, *[]time.Duration) {
	c := New()
	rt := &roundTrip{answer: fn}
	c.HTTP.Transport = rt
	var waits []time.Duration
	c.Sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	return c, rt, &waits
}

func TestGetRefusesEverythingOutsideTheList(t *testing.T) {
	c, rt, _ := testClient(func(*http.Request) *http.Response { return answer(200, "{}") })
	for _, u := range []string{
		"https://example.com/x",
		"http://crates.io/api/v1/users/target",     // not https
		"https://crates.io:8443/api/v1/users/x",    // another port is another service
		"https://user:pw@crates.io/api/v1/users/x", // credentials in the URL
		"https://crates.io.example.com/x",          // a listed name as a prefix
		"https://evil.example/crates.io",
		"https://127.0.0.1/x",
		"https://localhost/x",
		"https://api.github.com/users/target", // GitHub has its own client
		"https://github.com/target",
		"file:///etc/passwd",
		"://nonsense",
	} {
		if _, err := c.Get(context.Background(), u); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("Get(%q) = %v, want ErrNotAllowed", u, err)
		}
	}
	if len(rt.seen) != 0 {
		t.Errorf("%d requests left the client for addresses it refuses", len(rt.seen))
	}
}

func TestGetSendsNoCredentialAndNamesOnlyTheTool(t *testing.T) {
	c, rt, _ := testClient(func(*http.Request) *http.Response { return answer(200, `{"ok":true}`) })
	if _, err := c.Get(context.Background(), "https://crates.io/api/v1/users/target"); err != nil {
		t.Fatal(err)
	}
	r := rt.seen[0]
	if got := r.Header.Get("User-Agent"); got != "gosint" {
		t.Errorf("User-Agent = %q, want the tool's name and nothing more", got)
	}
	for _, h := range []string{"Authorization", "Cookie", "X-GitHub-Api-Version"} {
		if v := r.Header.Get(h); v != "" {
			t.Errorf("header %s = %q was sent to an outside service", h, v)
		}
	}
}

func TestGetTellsNothingThereFromAFailure(t *testing.T) {
	status := 404
	c, _, _ := testClient(func(*http.Request) *http.Response { return answer(status, "no") })
	if _, err := c.Get(context.Background(), "https://pypi.org/pypi/nothing/json"); !errors.Is(err, ErrNotFound) {
		t.Errorf("404 = %v, want ErrNotFound", err)
	}
	status = 410
	if _, err := c.Get(context.Background(), "https://pypi.org/pypi/nothing/json"); !errors.Is(err, ErrNotFound) {
		t.Errorf("410 = %v, want ErrNotFound", err)
	}
	for _, code := range []int{429, 500, 503, 403, 301} {
		status = code
		_, err := c.Get(context.Background(), "https://pypi.org/pypi/x/json")
		var se *StatusError
		if !errors.As(err, &se) || se.Code != code || se.Host != "pypi.org" {
			t.Errorf("%d = %v, want a StatusError for pypi.org", code, err)
		}
		if errors.Is(err, ErrNotFound) {
			t.Errorf("%d is read as nothing there", code)
		}
	}
}

func TestGetJSONReadsAnEmptyAnswerAsNothingThere(t *testing.T) {
	body := ""
	c, _, _ := testClient(func(*http.Request) *http.Response { return answer(200, body) })
	var out map[string]any
	if err := c.GetJSON(context.Background(), "https://gravatar.com/abc.json", &out); !errors.Is(err, ErrNotFound) {
		t.Errorf("empty body = %v, want ErrNotFound", err)
	}
	body = "<html>not json</html>"
	err := c.GetJSON(context.Background(), "https://gravatar.com/abc.json", &out)
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("a body that is not JSON = %v, want a failure that is not ErrNotFound", err)
	}
	if strings.Contains(err.Error(), "abc") {
		t.Errorf("the error repeats what was asked: %v", err)
	}
}

func TestGetStopsAtTheSizeLimit(t *testing.T) {
	c, _, _ := testClient(func(*http.Request) *http.Response { return answer(200, strings.Repeat("x", 101)) })
	c.MaxBody = 100
	if _, err := c.Get(context.Background(), "https://pypi.org/pypi/x/json"); err == nil {
		t.Error("a body over the limit was returned")
	}
	c.MaxBody = 101
	if b, err := c.Get(context.Background(), "https://pypi.org/pypi/x/json"); err != nil || len(b) != 101 {
		t.Errorf("a body at the limit: %d bytes, %v", len(b), err)
	}
}

func TestGetPacesEachHostApart(t *testing.T) {
	c, _, waits := testClient(func(*http.Request) *http.Response { return answer(200, "{}") })
	ctx := context.Background()
	c.Get(ctx, "https://crates.io/a")
	c.Get(ctx, "https://pypi.org/a") // another host: no wait
	if len(*waits) != 0 {
		t.Fatalf("waited %v before the first request to each host", *waits)
	}
	c.Get(ctx, "https://crates.io/b")
	if len(*waits) != 1 || (*waits)[0] <= 0 || (*waits)[0] > c.Gap {
		t.Errorf("waits = %v, want one wait of at most %v before the second request to a host", *waits, c.Gap)
	}
	if got := c.Asked(); got["crates.io"] != 2 || got["pypi.org"] != 1 {
		t.Errorf("Asked() = %v", got)
	}
}

func TestRedirectsStayInsideTheList(t *testing.T) {
	c := New()
	check := c.HTTP.CheckRedirect
	req := func(u string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, u, nil)
		return r
	}
	if err := check(req("https://hub.docker.com/v2/users/x/"), nil); err != nil {
		t.Errorf("a redirect to a listed host is refused: %v", err)
	}
	for _, u := range []string{"https://example.com/", "http://crates.io/", "https://169.254.169.254/latest/meta-data"} {
		if err := check(req(u), nil); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("redirect to %s = %v, want ErrNotAllowed", u, err)
		}
	}
	if err := check(req("https://crates.io/"), make([]*http.Request, 5)); err == nil {
		t.Error("a sixth redirect is followed")
	}
}

func TestACancelledContextIsReportedAsThat(t *testing.T) {
	c, _, _ := testClient(func(*http.Request) *http.Response { return answer(200, "{}") })
	c.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	ctx, cancel := context.WithCancel(context.Background())
	c.Get(ctx, "https://crates.io/a")
	cancel()
	if _, err := c.Get(ctx, "https://crates.io/b"); !errors.Is(err, context.Canceled) {
		t.Errorf("after cancel = %v", err)
	}
}
