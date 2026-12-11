package hosted

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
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

// The tests below drive kvStore itself. The shared store is what makes the
// limit real on a deployment where every request may land on a different
// instance, and it had never been run against anything, live or fake.

// TestACounterTakesTheStoreFromTheEnvironment covers the step between finding
// a store and using one. The environment is read once, when the counter is
// built, which on a function instance is its cold start. A counter built
// without the store it was given would keep its count in the process alone and
// the limit would quietly stop holding across instances, with nothing said
// anywhere.
func TestACounterTakesTheStoreFromTheEnvironment(t *testing.T) {
	for _, k := range []string{"KV_REST_API_URL", "KV_REST_API_TOKEN", "UPSTASH_REDIS_REST_URL", "UPSTASH_REDIS_REST_TOKEN"} {
		t.Setenv(k, "")
	}
	if c := newCounter(); c.store != nil {
		t.Error("a counter found a store with nothing set")
	}
	t.Setenv("KV_REST_API_URL", "https://store.example")
	t.Setenv("KV_REST_API_TOKEN", "a-token")
	c := newCounter()
	if c.store == nil {
		t.Fatal("a store is attached and the counter did not take it")
	}
	if c.store.http == nil || c.store.http.Timeout != storeTimeout {
		t.Errorf("the store's client gives up after %v, want %v: the limit must not be what makes a scan slow",
			c.store.http.Timeout, storeTimeout)
	}
}

// storeCall is one request to the key value store, as it went on the wire.
type storeCall struct{ method, path, auth, contentType, body string }

// recordingStore is a stand in for the store that keeps every request whole,
// so the request kvStore builds can be read back field by field.
func recordingStore(t *testing.T, answer func() (int, string)) (*kvStore, *[]storeCall) {
	t.Helper()
	var calls []storeCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		calls = append(calls, storeCall{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), string(raw)})
		status, body := answer()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return &kvStore{url: srv.URL, token: "store-token", http: srv.Client()}, &calls
}

// TestStoreSendsThePipelineUpstashDocuments checks the request against the
// REST interface Upstash publishes: POST to /pipeline, a bearer token, and a
// two dimensional array of commands in the body, one row per command, each row
// the command name followed by its arguments. The answer comes back as one
// object per command, in the same order, each holding a result or an error.
//
// The arguments are sent as strings where the documentation's own example
// writes bare numbers. Both are accepted, because every argument of a Redis
// command is text on the wire, and a string is what Go's typing makes natural
// here. This test pins the exact body so that a change to it is a decision
// somebody takes, not a slip.
func TestStoreSendsThePipelineUpstashDocuments(t *testing.T) {
	store, calls := recordingStore(t, func() (int, string) { return http.StatusOK, `[{"result":42},{"result":1}]` })

	got, err := store.add(context.Background(), "gosint:runs:487000:abcdef", 3, 2*time.Hour)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if got != 42 {
		t.Errorf("add returned %d, want the new value of the counter, 42", got)
	}
	if len(*calls) != 1 {
		t.Fatalf("the store was called %d times, want once: both commands go in one request", len(*calls))
	}
	call := (*calls)[0]
	if call.method != http.MethodPost {
		t.Errorf("method = %q, want POST", call.method)
	}
	if call.path != "/pipeline" {
		t.Errorf("path = %q, want /pipeline", call.path)
	}
	if call.auth != "Bearer store-token" {
		t.Errorf("Authorization = %q, want the token as a bearer credential", call.auth)
	}
	if call.contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", call.contentType)
	}
	want := `[["INCRBY","gosint:runs:487000:abcdef","3"],["EXPIRE","gosint:runs:487000:abcdef","7200"]]`
	if call.body != want {
		t.Errorf("body  = %s\nwant  = %s", call.body, want)
	}
}

// TestStoreCountDecidesAdmissionAtTheLimit walks the boundary. The count the
// store returns is the one that counts when it is the larger, so a visitor one
// run under the limit goes on, a visitor exactly at it goes on, and the next
// run is refused.
func TestStoreCountDecidesAdmissionAtTheLimit(t *testing.T) {
	const limit = 4
	for _, shared := range []int{limit - 1, limit, limit + 1} {
		t.Run(fmt.Sprintf("the store has counted %d of %d", shared, limit), func(t *testing.T) {
			t.Setenv("GOSINT_VISITOR_RUNS", strconv.Itoa(limit))
			store, _ := fakeStore(t, func([][]string) (int, string) {
				return http.StatusOK, fmt.Sprintf(`[{"result":%d},{"result":1}]`, shared)
			})
			freshCounter(t, store)
			if got, want := refused(ask(t, 1, nil)), shared > limit; got != want {
				t.Errorf("refused = %v, want %v", got, want)
			}
		})
	}
}

// TestStoreAnswerIsReadOrTheCountIsTheProcessesOwn runs every answer shape the
// store could give past add, because the two outcomes are not the same kind of
// thing: a number is a shared count that may refuse a visitor, and an error
// means the process falls back to its own count and nobody is refused on the
// strength of an answer that was not understood.
func TestStoreAnswerIsReadOrTheCountIsTheProcessesOwn(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		want    int
		wantErr bool
	}{
		{"one result per command, in order", http.StatusOK, `[{"result":9},{"result":1}]`, 9, false},
		// Redis answers a command that set no value with a null, and nothing
		// was counted then, so zero spent is the reading that cannot refuse
		// anybody on a misunderstanding.
		{"a result of null", http.StatusOK, `[{"result":null},{"result":1}]`, 0, false},
		// Only the first result is the count. A shorter answer than the
		// pipeline sent means the expiry is unknown, which costs at most a key
		// that lingers in the store, and the key already names its hour.
		{"fewer results than commands", http.StatusOK, `[{"result":9}]`, 9, false},
		{"more results than commands", http.StatusOK, `[{"result":9},{"result":1},{"result":1}]`, 9, false},
		{"the counting command failed", http.StatusOK, `[{"error":"ERR value is not an integer or out of range"},{"result":1}]`, 0, true},
		{"no results at all", http.StatusOK, `[]`, 0, true},
		{"an object where an array belongs", http.StatusOK, `{"result":9}`, 0, true},
		{"a count that is not a number", http.StatusOK, `[{"result":"many"},{"result":1}]`, 0, true},
		{"a count no int can hold", http.StatusOK, `[{"result":99999999999999999999},{"result":1}]`, 0, true},
		{"a count with a fraction", http.StatusOK, `[{"result":9.5},{"result":1}]`, 0, true},
		{"a page where JSON belongs", http.StatusOK, `<!doctype html>`, 0, true},
		{"an answer that stops half way", http.StatusOK, `[{"result":9},`, 0, true},
		{"nothing at all", http.StatusOK, ``, 0, true},
		{"the store is failing", http.StatusInternalServerError, `{"error":"internal"}`, 0, true},
		{"the store refuses the token", http.StatusUnauthorized, `{"error":"WRONGPASS invalid password"}`, 0, true},
		{"the store is itself rate limited", http.StatusTooManyRequests, `{"error":"max daily request limit exceeded"}`, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store, _ := recordingStore(t, func() (int, string) { return c.status, c.body })
			got, err := store.add(context.Background(), "gosint:runs:1:a", 1, time.Hour)
			if (err != nil) != c.wantErr {
				t.Fatalf("add returned (%d, %v), want an error: %v", got, err, c.wantErr)
			}
			if !c.wantErr && got != c.want {
				t.Errorf("add returned %d, want %d", got, c.want)
			}
			if err != nil && strings.Contains(err.Error(), "store-token") {
				t.Errorf("the error carries the store's token: %v", err)
			}
		})
	}
}

// TestStoreThatIsNotThereFailsOpen is the property the limit must have. A
// visitor must not be refused because the store is down: the limit exists to
// protect a shared GitHub allowance, and refusing everybody protects nothing.
//
// Nothing here waits for a real timeout. The store that never answers is
// reached with a client whose own patience is a few milliseconds, and the
// request that is cut off is cut off before it is made.
func TestStoreThatIsNotThereFailsOpen(t *testing.T) {
	t.Run("the store cannot be reached", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		store := &kvStore{url: srv.URL, token: "store-token", http: srv.Client()}
		srv.Close()

		if _, err := store.add(context.Background(), "gosint:runs:1:a", 1, time.Hour); err == nil {
			t.Fatal("a store that is not listening answered")
		} else if strings.Contains(err.Error(), "store-token") {
			t.Errorf("the error carries the store's token: %v", err)
		}

		t.Setenv("GOSINT_VISITOR_RUNS", "3")
		freshCounter(t, store)
		for i := 1; i <= 3; i++ {
			if refused(ask(t, 1, nil)) {
				t.Fatalf("run %d of 3 was refused while the store was unreachable", i)
			}
		}
		if !refused(ask(t, 1, nil)) {
			t.Error("run 4 of 3 was let through: the process stopped counting when the store went away")
		}
	})

	t.Run("the store never answers", func(t *testing.T) {
		held := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-held:
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(srv.Close)
		// Registered after the close above, so it runs before it: cleanups run
		// in reverse, and closing the server waits for the handler to return.
		// A client that gives up does not end the handler by itself, which is
		// what a store that never answers means here.
		t.Cleanup(func() { close(held) })
		// Standing in for storeTimeout, which is two seconds on a deployment
		// and is the whole point: a store that does not answer must not be
		// what makes a scan slow.
		store := &kvStore{url: srv.URL, token: "store-token", http: &http.Client{Timeout: 20 * time.Millisecond}}

		if _, err := store.add(context.Background(), "gosint:runs:1:a", 1, time.Hour); err == nil {
			t.Fatal("a store that never answered was read anyway")
		}
		t.Setenv("GOSINT_VISITOR_RUNS", "2")
		freshCounter(t, store)
		if refused(ask(t, 1, nil)) {
			t.Error("a visitor was refused because the store was slow")
		}
	})

	t.Run("the request was cut off", func(t *testing.T) {
		store, calls := recordingStore(t, func() (int, string) { return http.StatusOK, `[{"result":1},{"result":1}]` })
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := store.add(ctx, "gosint:runs:1:a", 1, time.Hour); err == nil {
			t.Error("the store was read with the request already gone")
		}
		if len(*calls) != 0 {
			t.Errorf("the store was called %d times after the visitor had gone", len(*calls))
		}
	})
}

// TestStoreKeyNamesTheVisitorAndTheVisitorCannotChooseIt. The key is what ties
// a count to one visitor. It holds a hash of the address and nothing else, so
// a visitor whose address the platform writes into a header cannot shape it
// into another visitor's key and spend their allowance, or into a key of their
// own for every request and never be counted at all.
func TestStoreKeyNamesTheVisitorAndTheVisitorCannotChooseIt(t *testing.T) {
	t.Setenv("GOSINT_VISITOR_RUNS", "100")
	t.Setenv("VERCEL", "1")
	var keys []string
	store, _ := fakeStore(t, func(commands [][]string) (int, string) {
		keys = append(keys, commands[0][1])
		return http.StatusOK, `[{"result":1},{"result":1}]`
	})
	freshCounter(t, store)

	from := func(address string) string {
		ask(t, 1, func(r *http.Request) { r.Header.Set("X-Real-Ip", address) })
		if len(keys) == 0 {
			t.Fatal("the store was not asked")
		}
		return keys[len(keys)-1]
	}
	one, two, again := from("203.0.113.7"), from("198.51.100.9"), from("203.0.113.7")

	shape := regexp.MustCompile(`^gosint:runs:[0-9]+:[0-9a-f]{32}$`)
	if one == two {
		t.Error("two visitors share a key, so one spends the other's allowance")
	}
	if one != again {
		t.Error("the same visitor got a new key, so the count never reaches the limit")
	}
	// An address that is already shaped like a key, and one shaped like a
	// command of its own, are both just text to hash.
	for _, crafted := range []string{two, "198.51.100.9 203.0.113.7", "*2\r\n$3\r\nDEL\r\n", strings.Repeat("a", 4096)} {
		got := from(crafted)
		if got == two {
			t.Errorf("an address of %q collided with another visitor's key", crafted)
		}
		if !shape.MatchString(got) {
			t.Errorf("an address of %q made the key %q", crafted, got)
		}
	}
	for _, key := range keys {
		if !shape.MatchString(key) {
			t.Errorf("key = %q, want the window and a hash and nothing else", key)
		}
		if strings.Contains(key, "203.0.113.7") || strings.Contains(key, "198.51.100.9") {
			t.Errorf("key = %q, and the store holds a list of who visited", key)
		}
	}
}

// TestNothingAboutTheStoreReachesTheVisitor. The store's address and token
// come from the deployment's environment. The visitor is a stranger, and a
// store that is misconfigured or down must not tell them where it is or what
// it is called.
func TestNothingAboutTheStoreReachesTheVisitor(t *testing.T) {
	const token = "upstash-token-that-must-not-be-seen"
	answers := map[string]func(*httptest.Server) *kvStore{
		"the store answers with its own error": func(srv *httptest.Server) *kvStore {
			return &kvStore{url: srv.URL, token: token, http: srv.Client()}
		},
		"the store cannot be reached": func(srv *httptest.Server) *kvStore {
			srv.Close()
			return &kvStore{url: srv.URL, token: token, http: srv.Client()}
		},
	}
	for name, build := range answers {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				// A real store says what went wrong, and what it says may
				// quote the credential it was given.
				_, _ = io.WriteString(w, `{"error":"WRONGPASS invalid password `+token+`"}`)
			}))
			t.Cleanup(srv.Close)
			store := build(srv)

			t.Setenv("GOSINT_VISITOR_RUNS", "1")
			freshCounter(t, store)
			ask(t, 1, nil)
			rec := ask(t, 1, nil)
			if !refused(rec) {
				t.Fatalf("the second of a limit of one answered %d", rec.Code)
			}
			said := rec.Body.String()
			for k, v := range rec.Header() {
				said += "\n" + k + ": " + strings.Join(v, ", ")
			}
			for what, secret := range map[string]string{"the store's token": token, "the store's address": srv.URL} {
				if strings.Contains(said, secret) {
					t.Errorf("the visitor was told %s:\n%s", what, said)
				}
			}
		})
	}
}
