package hosted

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/scan"
)

// freshCounter swaps in a counter with a clock the test holds, and puts the
// real one back afterwards.
func freshCounter(t *testing.T, store *kvStore) *time.Time {
	t.Helper()
	at := time.Date(2026, 12, 11, 10, 20, 0, 0, time.UTC)
	old := visitors
	visitors = &counter{spent: make(map[string]int), now: func() time.Time { return at }, store: store}
	t.Cleanup(func() { visitors = old })
	return &at
}

func ask(t *testing.T, cost int, edit func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/step?target=octocat&collector=profile", nil)
	req.RemoteAddr = "203.0.113.7:40000"
	if edit != nil {
		edit(req)
	}
	rec := httptest.NewRecorder()
	if admit(rec, req, cost) && rec.Code != http.StatusOK {
		t.Fatalf("admitted, but something was written: %d %s", rec.Code, rec.Body.String())
	}
	return rec
}

func refused(rec *httptest.ResponseRecorder) bool { return rec.Code == http.StatusTooManyRequests }

func TestVisitorIsLimitedOnTheSharedAllowance(t *testing.T) {
	t.Setenv("GOSINT_VISITOR_RUNS", "5")
	clock := freshCounter(t, nil)

	for i := 1; i <= 5; i++ {
		if rec := ask(t, 1, nil); refused(rec) {
			t.Fatalf("run %d of a limit of 5 was refused", i)
		}
	}
	rec := ask(t, 1, nil)
	if !refused(rec) {
		t.Fatalf("run 6 of a limit of 5 answered %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("the refusal is not JSON: %s", rec.Body.String())
	}
	// The page stops the scan on this code: every later step would be
	// refused too. And the visitor has to be told the way out.
	if body["code"] != "visitor_limit" || !strings.Contains(body["error"], "your own GitHub token") {
		t.Errorf("refusal = %v", body)
	}
	// A limit under one whole scan is stated as it is, not as "0 scans".
	if !strings.Contains(body["error"], "5 collector run(s) an hour") || strings.Contains(body["error"], " 0 ") {
		t.Errorf("the refusal misstates the limit: %q", body["error"])
	}
	// 10:20, so the hour has forty minutes left.
	if secs, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || secs < 39*60 || secs > 41*60 {
		t.Errorf("Retry-After = %q, want about forty minutes", rec.Header().Get("Retry-After"))
	}

	// Another visitor is not affected by the first one.
	if rec := ask(t, 1, func(r *http.Request) { r.RemoteAddr = "198.51.100.9:40000" }); refused(rec) {
		t.Error("a second visitor was refused because of the first")
	}
	// The next hour starts a new count.
	*clock = clock.Add(41 * time.Minute)
	if rec := ask(t, 1, nil); refused(rec) {
		t.Error("the visitor is still refused in the next hour")
	}
}

func TestVisitorWithTheirOwnTokenIsNotLimited(t *testing.T) {
	t.Setenv("GOSINT_VISITOR_RUNS", "1")
	freshCounter(t, nil)
	for _, header := range []string{"X-GitHub-Token", "Authorization"} {
		for i := 0; i < 5; i++ {
			if rec := ask(t, 1, func(r *http.Request) { r.Header.Set(header, "a-token") }); refused(rec) {
				t.Fatalf("a visitor spending their own allowance was refused (%s)", header)
			}
		}
	}
	// The deployment's own token is not the visitor's: a scan made on it is
	// exactly what the limit is for.
	t.Setenv("GITHUB_TOKEN", "the-owners-token")
	ask(t, 1, nil)
	if rec := ask(t, 1, nil); !refused(rec) {
		t.Error("a visitor spending the owner's allowance was not limited")
	}
}

func TestVisitorLimitDefaultsAndSwitch(t *testing.T) {
	t.Setenv("GOSINT_VISITOR_RUNS", "")
	if got, want := visitorLimit(), visitorScans*len(scan.Names()); got != want {
		t.Errorf("default limit = %d, want %d: a whole number of scans", got, want)
	}
	for value, want := range map[string]int{"0": 0, "12": 12, "-3": visitorScans * len(scan.Names()), "many": visitorScans * len(scan.Names())} {
		t.Setenv("GOSINT_VISITOR_RUNS", value)
		if got := visitorLimit(); got != want {
			t.Errorf("GOSINT_VISITOR_RUNS=%q gives %d, want %d", value, got, want)
		}
	}
	// Off means off.
	t.Setenv("GOSINT_VISITOR_RUNS", "0")
	freshCounter(t, nil)
	for i := 0; i < 500; i++ {
		if rec := ask(t, 13, nil); refused(rec) {
			t.Fatal("refused with the limit switched off")
		}
	}
}

// A one request scan runs every collector, and is charged for every one.
func TestWholeScanIsChargedAsAllItsCollectors(t *testing.T) {
	n := len(scan.Names())
	t.Setenv("GOSINT_VISITOR_RUNS", strconv.Itoa(2*n))
	freshCounter(t, nil)
	if refused(ask(t, n, nil)) || refused(ask(t, n, nil)) {
		t.Fatal("two whole scans inside a limit of two were refused")
	}
	if !refused(ask(t, n, nil)) {
		t.Error("a third whole scan was let through")
	}
}

// The address headers are the platform's to write. Anywhere else a client
// could set them and be a new visitor on every request.
func TestVisitorAddressIsNotTakenFromAHeaderTheClientCanSet(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/step", nil)
	req.RemoteAddr = "203.0.113.7:40000"
	req.Header.Set("X-Real-Ip", "10.9.9.9")
	req.Header.Set("X-Forwarded-For", "10.8.8.8, 10.7.7.7")

	t.Setenv("VERCEL", "")
	if got := visitor(req); got != "203.0.113.7" {
		t.Errorf("off the platform the visitor is %q, want the address of the connection", got)
	}
	t.Setenv("VERCEL", "1")
	if got := visitor(req); got != "10.9.9.9" {
		t.Errorf("on the platform the visitor is %q, want what the proxy wrote", got)
	}
	req.Header.Del("X-Real-Ip")
	if got := visitor(req); got != "10.8.8.8" {
		t.Errorf("with only a forwarded chain the visitor is %q, want its first address", got)
	}

	// And it matters: without the platform a spoofed header changes nothing.
	t.Setenv("VERCEL", "")
	t.Setenv("GOSINT_VISITOR_RUNS", "2")
	freshCounter(t, nil)
	for i := 0; i < 2; i++ {
		ask(t, 1, nil)
	}
	rec := ask(t, 1, func(r *http.Request) {
		r.Header.Set("X-Forwarded-For", "192.0.2."+strconv.Itoa(time.Now().Nanosecond()%250))
	})
	if !refused(rec) {
		t.Error("a visitor escaped the limit by inventing an address")
	}
}

// fakeStore stands in for the key value store's REST interface: a pipeline
// of commands in, one result per command out.
func fakeStore(t *testing.T, handle func(commands [][]string) (int, string)) (*kvStore, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/pipeline" || r.Header.Get("Authorization") != "Bearer store-token" {
			t.Errorf("unexpected call to the store: %s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		raw, _ := io.ReadAll(r.Body)
		var commands [][]string
		if err := json.Unmarshal(raw, &commands); err != nil {
			t.Errorf("the store was sent something that is not a pipeline: %s", raw)
		}
		status, body := handle(commands)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return &kvStore{url: srv.URL, token: "store-token", http: srv.Client()}, &calls
}

// With a store attached the count is shared by every instance. Here the
// store says the visitor has already spent the limit somewhere else, and
// this process, which has seen them once, has to believe it.
func TestSharedStoreMakesTheLimitHoldAcrossInstances(t *testing.T) {
	t.Setenv("GOSINT_VISITOR_RUNS", "5")
	var seen [][]string
	store, calls := fakeStore(t, func(commands [][]string) (int, string) {
		seen = commands
		return http.StatusOK, `[{"result":6},{"result":1}]`
	})
	freshCounter(t, store)

	if !refused(ask(t, 1, nil)) {
		t.Fatal("the count in the store was over the limit and the request was let through")
	}
	if calls.Load() != 1 {
		t.Errorf("the store was called %d times for one request", calls.Load())
	}
	if len(seen) != 2 || seen[0][0] != "INCRBY" || seen[0][2] != "1" || seen[1][0] != "EXPIRE" || seen[0][1] != seen[1][1] {
		t.Fatalf("pipeline = %v, want the count increased and the same key given an expiry", seen)
	}
	// The key holds a hash, not the address, and is set to expire.
	if key := seen[0][1]; !strings.HasPrefix(key, "gosint:runs:") || strings.Contains(key, "203.0.113.7") {
		t.Errorf("key = %q", key)
	}
	if ttl, _ := strconv.Atoi(seen[1][2]); ttl < 3600 {
		t.Errorf("the key expires after %d seconds, want at least the hour it counts", ttl)
	}
}

// A store that is down must neither open the limit nor close the deployment:
// the count kept in the process carries on.
func TestBrokenStoreFallsBackToTheProcess(t *testing.T) {
	cases := map[string]func([][]string) (int, string){
		"the store is failing":          func([][]string) (int, string) { return http.StatusInternalServerError, `oops` },
		"the store refuses the token":   func([][]string) (int, string) { return http.StatusUnauthorized, `{"error":"unauthorized"}` },
		"the answer is not JSON":        func([][]string) (int, string) { return http.StatusOK, `<html>` },
		"the answer is empty":           func([][]string) (int, string) { return http.StatusOK, `[]` },
		"the command was refused":       func([][]string) (int, string) { return http.StatusOK, `[{"error":"ERR wrong type"},{"result":1}]` },
		"the count is not a number":     func([][]string) (int, string) { return http.StatusOK, `[{"result":"many"},{"result":1}]` },
		"the store knows of fewer runs": func([][]string) (int, string) { return http.StatusOK, `[{"result":1},{"result":1}]` },
	}
	for name, handle := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GOSINT_VISITOR_RUNS", "3")
			store, _ := fakeStore(t, handle)
			freshCounter(t, store)
			for i := 1; i <= 3; i++ {
				if refused(ask(t, 1, nil)) {
					t.Fatalf("run %d of 3 was refused: a broken store closed the deployment", i)
				}
			}
			if !refused(ask(t, 1, nil)) {
				t.Error("run 4 of 3 was let through: a broken store opened the limit")
			}
		})
	}
}

func TestStoreIsFoundOnlyFromACompleteSecureSetting(t *testing.T) {
	clear := func() {
		for _, k := range []string{"KV_REST_API_URL", "KV_REST_API_TOKEN", "UPSTASH_REDIS_REST_URL", "UPSTASH_REDIS_REST_TOKEN"} {
			t.Setenv(k, "")
		}
	}
	clear()
	if kvFromEnv() != nil {
		t.Error("a store was found with nothing set")
	}
	t.Setenv("KV_REST_API_URL", "https://store.example/")
	if kvFromEnv() != nil {
		t.Error("a store was found with no token")
	}
	t.Setenv("KV_REST_API_TOKEN", "t")
	if s := kvFromEnv(); s == nil || s.url != "https://store.example" {
		t.Errorf("store = %+v, want it found with the trailing slash dropped", s)
	}
	clear()
	t.Setenv("UPSTASH_REDIS_REST_URL", "http://store.example")
	t.Setenv("UPSTASH_REDIS_REST_TOKEN", "t")
	if kvFromEnv() != nil {
		t.Error("the token would be sent to a store over plain http")
	}
	t.Setenv("UPSTASH_REDIS_REST_URL", "https://store.example")
	if kvFromEnv() == nil {
		t.Error("the other naming of the same setting was not recognised")
	}
}

// The handlers themselves: a refused request runs nothing, and a malformed
// one is turned away before it is counted.
func TestHandlersCountOnlyRequestsThatWouldRun(t *testing.T) {
	t.Setenv("GOSINT_VISITOR_RUNS", "1")
	freshCounter(t, nil)
	// Used up without touching the network.
	visitors.spend(context.Background(), "203.0.113.7", 1)

	bad := httptest.NewRequest(http.MethodPost, "/api/step?target=octocat&collector=no-such-collector", nil)
	bad.RemoteAddr = "203.0.113.7:40000"
	rec := httptest.NewRecorder()
	Step(rec, bad)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("a malformed step answered %d, want it refused as malformed before the limit is looked at", rec.Code)
	}

	for name, handler := range map[string]http.HandlerFunc{"step": Step, "scan": Scan} {
		req := httptest.NewRequest(http.MethodPost, "/api/"+name+"?target=octocat&collector=profile", nil)
		req.RemoteAddr = "203.0.113.7:40000"
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "visitor_limit") {
			t.Errorf("%s over the limit answered %d: %s", name, rec.Code, rec.Body.String())
		}
	}
}
