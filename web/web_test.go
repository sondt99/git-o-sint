package web

import (
	"os"
	"regexp"

	"encoding/json"
	"github.com/sondt99/gosint/internal/scan"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/store"
)

// fixture is the local server over a store in a temporary directory.
type fixture struct {
	t       *testing.T
	st      *store.Store
	handler http.Handler
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	handler, err := (&server{cfg: Config{Store: st}}).routes()
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, st: st, handler: handler}
}

// stored files a finished scan holding the named repositories.
func (f *fixture) stored(target string, repos ...string) int64 {
	f.t.Helper()
	id, err := f.st.StartRun(target)
	if err != nil {
		f.t.Fatal(err)
	}
	rep := model.Report{Schema: model.SchemaVersion, Target: target, Profile: &model.Profile{Login: target, ID: 7}}
	for _, name := range repos {
		rep.Repos = append(rep.Repos, model.Repo{FullName: name, Relation: "owned"})
	}
	if err := f.st.FinishRun(id, rep); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// get sends a request the way the page on this machine would.
func (f *fixture) get(path string, edit ...func(*http.Request)) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "127.0.0.1:7788"
	req.RemoteAddr = "127.0.0.1:50000"
	for _, e := range edit {
		e(req)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("not JSON (%v): %s", err, rec.Body.String())
	}
	return v
}

func TestStoredScansCanBeListedAndOpened(t *testing.T) {
	f := newFixture(t)
	first := f.stored("octocat", "octocat/one")
	f.stored("a-friend", "a-friend/tool")

	runs := decode[[]store.RunInfo](t, f.get("/api/runs"))
	if len(runs) != 2 {
		t.Fatalf("want both stored scans listed, got %+v", runs)
	}
	// The spelling a person types is not always the one the scan was filed under.
	if runs := decode[[]store.RunInfo](t, f.get("/api/runs?target=OctoCat")); len(runs) != 1 || runs[0].ID != first {
		t.Errorf("a different spelling of the login did not find the scan: %+v", runs)
	}

	rec := f.get("/api/run?id=" + itoa(first))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	rep := decode[model.Report](t, rec)
	if rep.Target != "octocat" || len(rep.Repos) != 1 {
		t.Errorf("the stored report did not come back whole: %+v", rep)
	}
	if rep.RunID != first {
		t.Errorf("the report does not know which run it is: run_id %d, want %d", rep.RunID, first)
	}
	if rec := f.get("/api/run?id=999"); rec.Code != http.StatusNotFound {
		t.Errorf("a run that does not exist answered %d", rec.Code)
	}
	if rec := f.get("/api/run?id=abc"); rec.Code != http.StatusBadRequest {
		t.Errorf("a malformed id answered %d", rec.Code)
	}
}

// storedHistory files a finished repository history, as `gosint repo` does.
func (f *fixture) storedHistory(repo, author string) int64 {
	f.t.Helper()
	id, err := f.st.StartRunKind(repo, store.KindRepoHistory)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.st.FinishRun(id, model.RepoHistory{
		Schema: model.SchemaVersion, Tool: "gosint", Repo: repo, Author: author, CommitsRead: 2, Complete: true,
	}); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// TestRepositoryHistoriesShareTheRunHistory covers what the shared store
// means for the page: a history is listed as what it is, and the handler that
// opens a scan refuses one rather than decoding it into an empty report.
func TestRepositoryHistoriesShareTheRunHistory(t *testing.T) {
	f := newFixture(t)
	scanID := f.stored("octocat", "octocat/one")
	historyID := f.storedHistory("acme-corp/engine", "octocat")

	runs := decode[[]store.RunInfo](t, f.get("/api/runs"))
	if len(runs) != 2 {
		t.Fatalf("want both runs listed, got %+v", runs)
	}
	for _, r := range runs {
		want := store.KindScan
		if r.ID == historyID {
			want = store.KindRepoHistory
		}
		if r.Kind != want {
			t.Errorf("run %d is listed as kind %q, want %q", r.ID, r.Kind, want)
		}
	}

	rec := f.get("/api/run?id=" + itoa(historyID))
	if rec.Code == http.StatusOK {
		t.Errorf("a repository history was served as a scan: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "commit history") {
		t.Errorf("the refusal does not say what the run is: %s", rec.Body.String())
	}
	if rec := f.get("/api/run?id=" + itoa(scanID)); rec.Code != http.StatusOK {
		t.Errorf("the scan beside it did not open: %d %s", rec.Code, rec.Body.String())
	}
}

// TestRepoHistoryEndpointRefusesBadArguments: the names go into a request
// path, so a name that is not a name is turned away before anything is read.
// The fixture has no GitHub client, so a request that got past these checks
// would fail the test loudly rather than quietly reach the network.
func TestRepoHistoryEndpointRefusesBadArguments(t *testing.T) {
	f := newFixture(t)
	for _, query := range []string{
		"",
		"?repo=octocat",
		"?repo=acme-corp%2F..%2F..%2Fusers%2Ftarget",
		"?repo=acme-corp%2Fengine%3Fper_page%3D1",
		"?repo=acme-corp%2Fengine&author=not--valid",
	} {
		if rec := f.get("/api/repo" + query); rec.Code != http.StatusBadRequest {
			t.Errorf("/api/repo%s answered %d, want 400", query, rec.Code)
		}
	}
	// Nothing was stored for a request that never ran.
	if runs := decode[[]store.RunInfo](t, f.get("/api/runs")); len(runs) != 0 {
		t.Errorf("a refused request left %d run(s) behind", len(runs))
	}
}

func TestDiffAgainstTheScanBefore(t *testing.T) {
	f := newFixture(t)
	older := f.stored("octocat", "octocat/one")
	f.stored("a-friend", "a-friend/tool") // another account in between must be ignored
	newer := f.stored("OctoCat", "octocat/one", "octocat/two")

	type answer struct {
		Previous *store.RunInfo `json:"previous"`
		Diff     struct {
			From struct {
				ID int64 `json:"run_id"`
			} `json:"from"`
			To struct {
				ID int64 `json:"run_id"`
			} `json:"to"`
			Repositories struct {
				Added []struct {
					FullName string `json:"full_name"`
				} `json:"added"`
			} `json:"repositories"`
		} `json:"diff"`
	}

	got := decode[answer](t, f.get("/api/diff?to="+itoa(newer)))
	if got.Previous == nil || got.Previous.ID != older {
		t.Fatalf("the scan before was not found: %+v", got.Previous)
	}
	if got.Diff.From.ID != older || got.Diff.To.ID != newer {
		t.Errorf("the comparison is not labelled with the two runs: %+v", got.Diff)
	}
	if len(got.Diff.Repositories.Added) != 1 || got.Diff.Repositories.Added[0].FullName != "octocat/two" {
		t.Errorf("the new repository was not reported: %+v", got.Diff.Repositories)
	}

	// An account scanned once has nothing before it, and that is not an error.
	rec := f.get("/api/diff?to=" + itoa(older))
	if first := decode[answer](t, rec); rec.Code != http.StatusOK || first.Previous != nil {
		t.Errorf("the first scan of an account should answer 200 with no previous scan: %d %s", rec.Code, rec.Body.String())
	}

	// Two named runs, and a pair that cannot be compared.
	if rec := f.get("/api/diff?from=" + itoa(older) + "&to=" + itoa(newer)); rec.Code != http.StatusOK {
		t.Errorf("two named runs answered %d: %s", rec.Code, rec.Body.String())
	}
	if rec := f.get("/api/diff?from=" + itoa(newer) + "&to=" + itoa(older)); rec.Code != http.StatusBadRequest {
		t.Errorf("runs given the wrong way round answered %d", rec.Code)
	}
	if rec := f.get("/api/diff?to=999"); rec.Code != http.StatusNotFound {
		t.Errorf("a run that does not exist answered %d", rec.Code)
	}
	if rec := f.get("/api/diff"); rec.Code != http.StatusBadRequest {
		t.Errorf("no run id answered %d", rec.Code)
	}
}

func TestExportRefusesAnUnknownTable(t *testing.T) {
	f := newFixture(t)
	id := f.stored("octocat", "octocat/one")
	f.get("/api/run?id=" + itoa(id)) // makes it the report the server holds

	if rec := f.get("/api/export?format=csv&section=repos"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "octocat/one") {
		t.Errorf("a known table answered %d: %s", rec.Code, rec.Body.String())
	}
	rec := f.get(`/api/export?format=csv&section=nope"x`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("an unknown table answered %d with %q, which reads as an empty section", rec.Code, rec.Body.String())
	}
	if d := rec.Header().Get("Content-Disposition"); d != "" {
		t.Errorf("the requested name reached a response header: %q", d)
	}
}

// TestOnlyThisMachineIsServed covers the three ways a request can be from
// somewhere it should not be. Each of the refused cases arrives over
// loopback, which is why the address of the connection is not enough.
func TestOnlyThisMachineIsServed(t *testing.T) {
	f := newFixture(t)
	f.stored("octocat", "octocat/one")

	cases := []struct {
		name string
		path string
		edit func(*http.Request)
		want int
	}{
		{"the page on this machine", "/api/runs", func(r *http.Request) {}, http.StatusOK},
		{"localhost by name, on a forwarded port", "/api/runs", func(r *http.Request) { r.Host = "localhost:9000" }, http.StatusOK},
		{"the IPv6 loopback", "/api/runs", func(r *http.Request) { r.Host = "[::1]:7788" }, http.StatusOK},
		{"a script with no browser headers", "/api/runs", func(r *http.Request) {}, http.StatusOK},
		{"the page's own fetch", "/api/runs", func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			r.Header.Set("Origin", "http://127.0.0.1:7788")
		}, http.StatusOK},
		{"an address typed into the browser", "/api/runs", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "none") }, http.StatusOK},

		{"a connection from another machine", "/api/runs", func(r *http.Request) { r.RemoteAddr = "192.0.2.10:40000" }, http.StatusForbidden},
		// DNS rebinding: a domain the attacker controls, pointed at loopback.
		{"a foreign name pointed at this machine", "/api/runs", func(r *http.Request) { r.Host = "evil.example:7788" }, http.StatusForbidden},
		{"a foreign name for the page itself", "/", func(r *http.Request) { r.Host = "evil.example:7788" }, http.StatusForbidden},
		{"a page on another site", "/api/runs", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden},
		{"another server on this machine", "/api/runs", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }, http.StatusForbidden},
		{"an origin that is not this server", "/api/runs", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, http.StatusForbidden},
		{"an origin that cannot be read", "/api/runs", func(r *http.Request) { r.Header.Set("Origin", "null") }, http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if rec := f.get(c.path, c.edit); rec.Code != c.want {
				t.Errorf("answered %d, want %d: %s", rec.Code, c.want, strings.TrimSpace(rec.Body.String()))
			}
		})
	}

	// A link to the page from another site still opens it: only the API is
	// closed to other sites, and the page holds nothing until it asks.
	if rec := f.get("/", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }); rec.Code != http.StatusOK {
		t.Errorf("following a link to the page answered %d", rec.Code)
	}
}

func TestEveryAnswerCarriesTheSecurityHeaders(t *testing.T) {
	f := newFixture(t)
	// /api/meta is left out: it asks GitHub who the token belongs to.
	for _, path := range []string{"/", "/api/runs", "/api/report", "/api/no-such-route"} {
		h := f.get(path).Header()
		if h.Get("Content-Security-Policy") == "" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s is missing a security header: %v", path, h)
		}
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// TestTheAddressOfAStoredScanIsReadTheSameWayEverywhere pins the rule three
// places apply to the same path: the rewrite on the deployment, this server,
// and the page in the browser. A login is one path segment, GitHub's own
// shape, optionally followed by the number of one stored scan.
func TestTheAddressOfAStoredScanIsReadTheSameWayEverywhere(t *testing.T) {
	cases := []struct {
		path  string
		login string
		id    int64
		ok    bool
	}{
		{"/octocat", "octocat", 0, true},
		{"/octocat/", "octocat", 0, true},
		{"/a-b-c", "a-b-c", 0, true},
		{"/octocat/42", "octocat", 42, true},
		// Not a login, or not an address this page serves.
		{"/", "", 0, false},
		{"/api/stored", "", 0, false},
		{"/static/main.js", "", 0, false},
		{"/index.html", "", 0, false},
		{"/favicon.ico", "", 0, false},
		{"/not--valid", "", 0, false},
		{"/-leading", "", 0, false},
		{"/octocat/not-a-number", "", 0, false},
		{"/octocat/0", "", 0, false},
		{"/octocat/-1", "", 0, false},
		{"/octocat/42/more", "", 0, false},
	}
	for _, c := range cases {
		login, id, ok := loginPath(c.path)
		if ok != c.ok || login != c.login || id != c.id {
			t.Errorf("loginPath(%q) = %q, %d, %v, want %q, %d, %v", c.path, login, id, ok, c.login, c.id, c.ok)
		}
	}
}

// TestTheHostedServerServesThePageAtALogin walks the route this server has
// so the deployment's rewrite can be exercised without deploying anything.
// What matters is what it must NOT swallow: the API and the built assets.
func TestTheHostedServerServesThePageAtALogin(t *testing.T) {
	// No database, whatever is in the environment of whoever runs the tests:
	// a test must never reach somebody's real one.
	t.Setenv("GOSINT_DATABASE_URL", "")
	handler, err := (&server{cfg: Config{Hosted: true}}).routes()
	if err != nil {
		t.Fatal(err)
	}
	ask := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "127.0.0.1:7788"
		req.RemoteAddr = "127.0.0.1:50000"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	page := ask("/")
	if page.Code != http.StatusOK {
		t.Fatalf("the page itself answered %d", page.Code)
	}
	for _, path := range []string{"/octocat", "/octocat/42"} {
		rec := ask(path)
		if rec.Code != http.StatusOK {
			t.Errorf("%s answered %d, want the page", path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("%s answered %q, want HTML", path, ct)
		}
		if rec.Body.String() != page.Body.String() {
			t.Errorf("%s is not the same page the root serves, and there is only one renderer", path)
		}
	}

	// The API keeps its own routes. /api/stored is the one the page asks.
	stored := ask("/api/stored?login=octocat")
	if ct := stored.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("/api/stored answered %q, so the page route swallowed it", ct)
	}
	if stored.Code == http.StatusOK {
		t.Errorf("a server with no database answered %d for a stored scan, want a refusal in words", stored.Code)
	}

	// A path that is not a possible login falls through as it always did.
	if rec := ask("/not--valid"); rec.Code != http.StatusNotFound {
		t.Errorf("/not--valid answered %d, want the 404 the file server gives", rec.Code)
	}
}

// TestThePageKnowsEveryCollectorTheServerRuns reads the page's own test
// fixture and holds it to the pipeline.
//
// The page turns a collector's name into a line of its scan log, and the
// page's test pins that list by hand. The copy drifted: six collectors were
// registered in the pipeline while the list sat unchanged, so the test meant
// to catch a collector with no line could not, and a visitor watching a scan
// would have seen "done" where a sentence belonged.
//
// It is checked from here because only this side knows the pipeline. The
// page's list is spread over several blocks, for collectors added at
// different times, and all of them count: what matters is that their union
// holds everything the server runs.
func TestThePageKnowsEveryCollectorTheServerRuns(t *testing.T) {
	const fixture = "ui/src/scan.test.ts"
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatalf("the page's test fixture could not be read: %v", err)
	}
	// A collector name quoted at the start of a row of one of those lists:
	// `"name",` on its own line, or `["name", ...`. Nothing else in the
	// file has that shape.
	named := map[string]bool{}
	// Two shapes, because the page's test exercises a collector either as a
	// row of one of its lists or by calling found() for it directly, and
	// both are a line that was written and checked.
	for _, pattern := range []string{
		`(?m)^\s*(?:\[\s*)?"([a-z_]+)"\s*[,\]]`,
		`found\(\s*"([a-z_]+)"`,
	} {
		for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(string(raw), -1) {
			named[m[1]] = true
		}
	}
	// If the shape of the file changes under this, the check would pass by
	// finding nothing. These are the collectors that have been there from
	// the start.
	for _, anchor := range []string{"profile", "orgs", "repos", "commits", "relations"} {
		if !named[anchor] {
			t.Fatalf("%s no longer looks like the page's collector list: %q is not in it, so this test cannot check anything", fixture, anchor)
		}
	}

	var missing []string
	for _, name := range scan.Names() {
		if !named[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("the page has no scan log line for %v: add each to the collector lists in %s, with the sentence its step should show", missing, fixture)
	}
}
