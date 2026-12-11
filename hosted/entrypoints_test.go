// The entrypoints under api/ are the only callers of this package in a
// deployment, and nothing ran them. They are one line each, which is exactly
// why a mistake in them is invisible: a route wired to the wrong function, or
// a handler that stops matching the shape Vercel's runtime wants, compiles.
//
// These tests live here and not under api/ on purpose. Vercel's Go runtime
// treats each .go file under api/ as a function entrypoint and expects one
// exported http.HandlerFunc in it; its documentation says nothing about
// _test.go files, and the file that decides it (detect-builders in the
// vercel/vercel repository) is not published at a URL that could be read, so
// whether a test file beside an entrypoint would break a deployment could not
// be measured. An external test package here reaches all four entrypoints
// without putting anything new under api/, and runs in plain `go test ./...`.
//
// This is package hosted_test, not package hosted: the entrypoints import
// hosted, so an internal test file importing them back would be a cycle.
package hosted_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	metaapi "github.com/sondt99/gosint/api/meta"
	renderapi "github.com/sondt99/gosint/api/render"
	scanapi "github.com/sondt99/gosint/api/scan"
	stepapi "github.com/sondt99/gosint/api/step"
	storedapi "github.com/sondt99/gosint/api/stored"
	"github.com/sondt99/gosint/hosted"
	"github.com/sondt99/gosint/internal/export"
	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/scan"
)

// Vercel's Go runtime wants one exported function of exactly this shape per
// entrypoint. A signature that drifts fails here instead of in a deployment.
var _ = []http.HandlerFunc{scanapi.Handler, stepapi.Handler, metaapi.Handler, renderapi.Handler, storedapi.Handler}

// routes is every entrypoint, by the path it is served at.
var routes = map[string]http.HandlerFunc{
	"/api/scan":   scanapi.Handler,
	"/api/step":   stepapi.Handler,
	"/api/meta":   metaapi.Handler,
	"/api/render": renderapi.Handler,
	"/api/stored": storedapi.Handler,
}

// offline makes sure nothing in this file can reach GitHub by accident. Every
// case here is one an entrypoint refuses before a scan starts, and a token in
// the environment of whoever runs the tests must not change that. The visitor
// limit is switched off for the same reason: it is another file's subject, and
// a refusal from it would hide the one being checked.
func offline(t *testing.T) {
	t.Helper()
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "GOSINT_TOKEN"} {
		t.Setenv(k, "")
	}
	t.Setenv("GOSINT_VISITOR_RUNS", "0")
	// The storing variables too, for the same reason: a database configured
	// in the environment of whoever runs the tests must not turn a refusal
	// these tests are about into a request to somebody's database.
	for _, k := range []string{"GOSINT_DATABASE_URL", "GOSINT_PUBLISH", "GOSINT_PUBLISH_ALL", "GOSINT_ADMIN_TOKEN"} {
		t.Setenv(k, "")
	}
}

// call runs one entrypoint as an http.Handler.
func call(h http.HandlerFunc, method, url string, body *bytes.Buffer, edit func(*http.Request)) *httptest.ResponseRecorder {
	var r *http.Request
	if body == nil {
		r = httptest.NewRequest(method, url, nil)
	} else {
		r = httptest.NewRequest(method, url, body)
	}
	if edit != nil {
		edit(r)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

// safeHeaders are the headers hosted sets on every answer. They are checked on
// the way out of the entrypoint because that is the only place that proves the
// entrypoint handed back the ResponseWriter hosted wrote to, rather than
// answering something of its own.
func safeHeaders(t *testing.T, route string, rec *httptest.ResponseRecorder) {
	t.Helper()
	for k, want := range map[string]string{
		"Cache-Control":          "no-store",
		"X-Content-Type-Options": "nosniff",
		"Referrer-Policy":        "no-referrer",
	} {
		if got := rec.Header().Get(k); got != want {
			t.Errorf("%s: %s = %q, want %q", route, k, got, want)
		}
	}
}

// refusal checks the shape every refusal has: JSON, an object, one error
// message in it, and nothing else that a page would have to guess at.
func refusal(t *testing.T, route string, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("%s: Content-Type = %q, want JSON", route, ct)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: the refusal is not a JSON object: %s", route, rec.Body.String())
	}
	if strings.TrimSpace(body["error"]) == "" {
		t.Errorf("%s: the refusal carries no error to show: %s", route, rec.Body.String())
	}
	return body["error"]
}

func gzipBody(t *testing.T, plain []byte) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func encode(t *testing.T, v any) *bytes.Buffer {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewBuffer(raw)
}

// TestEntrypointsRefuseWhatTheyMust walks every route through the refusals it
// can answer without a GitHub request. A route wired to the wrong hosted
// function would answer one of these differently.
func TestEntrypointsRefuseWhatTheyMust(t *testing.T) {
	offline(t)
	// Never the first collector: a first step with no report is a step that
	// would run, and a test must not reach the network.
	later := scan.Names()[1]
	other := encode(t, map[string]any{"report": model.Report{Target: "someone-else"}})

	cases := []struct {
		name   string
		route  string
		method string
		url    string
		body   *bytes.Buffer
		want   int
		says   string
	}{
		{"scan refuses a method it does not serve", "/api/scan", http.MethodDelete, "/api/scan?target=octocat", nil, http.StatusMethodNotAllowed, "GET or POST"},
		{"scan refuses a request with no target", "/api/scan", http.MethodPost, "/api/scan", nil, http.StatusBadRequest, "valid GitHub username"},
		{"scan refuses a target GitHub could not have", "/api/scan", http.MethodPost, "/api/scan?target=not--valid", nil, http.StatusBadRequest, "valid GitHub username"},
		{"scan refuses a target with a path in it", "/api/scan", http.MethodPost, "/api/scan?target=octocat%2F..%2Fadmin", nil, http.StatusBadRequest, "valid GitHub username"},
		{"step refuses a method it does not serve", "/api/step", http.MethodGet, "/api/step?target=octocat&collector=" + later, nil, http.StatusMethodNotAllowed, "POST"},
		{"step refuses a target GitHub could not have", "/api/step", http.MethodPost, "/api/step?target=not--valid&collector=" + later, nil, http.StatusBadRequest, "valid GitHub username"},
		{"step refuses a collector it does not have", "/api/step", http.MethodPost, "/api/step?target=octocat&collector=no-such-collector", nil, http.StatusBadRequest, "collector must be one of"},
		{"step refuses a later step with no report", "/api/step", http.MethodPost, "/api/step?target=octocat&collector=" + later, nil, http.StatusBadRequest, "report from the steps before it"},
		{"step refuses a report for another account", "/api/step", http.MethodPost, "/api/step?target=octocat&collector=" + later, other, http.StatusBadRequest, "different account"},
		{"render refuses a method it does not serve", "/api/render", http.MethodGet, "/api/render", nil, http.StatusMethodNotAllowed, "post a report"},
		{"render refuses a format it cannot write", "/api/render", http.MethodPost, "/api/render?format=xml", encode(t, model.Report{Target: "octocat"}), http.StatusBadRequest, "md or csv"},
		{"render refuses a table it does not have", "/api/render", http.MethodPost, "/api/render?format=csv&section=nothing", encode(t, model.Report{Target: "octocat"}), http.StatusBadRequest, "unknown table"},
		{"render refuses a body that is not a report", "/api/render", http.MethodPost, "/api/render", bytes.NewBufferString("<html>"), http.StatusBadRequest, "could not be read"},
		{"stored refuses a method it does not serve", "/api/stored", http.MethodPut, "/api/stored?login=octocat", nil, http.StatusMethodNotAllowed, "GET to read"},
		{"stored refuses a login GitHub could not have", "/api/stored", http.MethodGet, "/api/stored?login=not--valid", nil, http.StatusBadRequest, "valid GitHub username"},
		{"stored refuses an id that is not one", "/api/stored", http.MethodGet, "/api/stored?login=octocat&id=seven", nil, http.StatusBadRequest, "number of a stored scan"},
		// Never an empty report: a reader handed one would take it for an
		// account with nothing to find.
		{"stored says so when it holds nothing", "/api/stored", http.MethodGet, "/api/stored?login=octocat", nil, http.StatusNotFound, "has not been scanned here"},
		{"removal refuses when no token is configured", "/api/stored", http.MethodDelete, "/api/stored?login=octocat", nil, http.StatusForbidden, "not configured"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := call(routes[c.route], c.method, c.url, c.body, nil)
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, c.want, rec.Body.String())
			}
			if msg := refusal(t, c.route, rec); !strings.Contains(msg, c.says) {
				t.Errorf("the refusal reads %q, want it to say %q", msg, c.says)
			}
			safeHeaders(t, c.route, rec)
		})
	}
}

// TestStepEntrypointReadsACompressedReport proves the entrypoint hands the
// request body to hosted untouched, compression and all. The page gzips the
// report it posts back with every step, so an entrypoint that read the body
// itself, or passed a drained one on, would break every scan past the first
// collector while every test of hosted still passed.
//
// The report names a different account, so the refusal can only come from
// having inflated and read it. Nothing is asked of GitHub.
func TestStepEntrypointReadsACompressedReport(t *testing.T) {
	offline(t)
	doc, err := json.Marshal(map[string]any{"report": model.Report{Target: "someone-else"}})
	if err != nil {
		t.Fatal(err)
	}
	rec := call(stepapi.Handler, http.MethodPost, "/api/step?target=octocat&collector="+scan.Names()[1],
		gzipBody(t, doc), func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") })
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body: %s)", rec.Code, rec.Body.String())
	}
	if msg := refusal(t, "/api/step", rec); !strings.Contains(msg, "different account") {
		t.Errorf("the compressed report was not read: %q", msg)
	}
}

// TestStepEntrypointRefusesABodyTooLargeForThePlatform posts more than the
// step route accepts off the wire. The platform refuses a body over a few
// megabytes itself, so the answer has to say what to do instead: retrying
// cannot help, and the command line has no such limit.
func TestStepEntrypointRefusesABodyTooLargeForThePlatform(t *testing.T) {
	offline(t)
	var doc bytes.Buffer
	doc.WriteString(`{"report":{"target":"octocat","tool":"`)
	doc.Write(bytes.Repeat([]byte("a"), 5<<20))
	doc.WriteString(`"}}`)
	rec := call(stepapi.Handler, http.MethodPost, "/api/step?target=octocat&collector="+scan.Names()[1], &doc, nil)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413 (body: %s)", rec.Code, rec.Body.String())
	}
	if msg := refusal(t, "/api/step", rec); !strings.Contains(msg, "command line") {
		t.Errorf("the refusal does not say what to do instead: %q", msg)
	}
}

// TestMetaEntrypointAnswersTheShapeThePageBranchesOn pins the body the front
// end reads before it does anything else. A missing field here is a page that
// runs the wrong mode, not an error anyone sees.
func TestMetaEntrypointAnswersTheShapeThePageBranchesOn(t *testing.T) {
	offline(t)
	rec := call(metaapi.Handler, http.MethodGet, "/api/meta", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want JSON", ct)
	}
	safeHeaders(t, "/api/meta", rec)

	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("meta is not JSON: %s", rec.Body.String())
	}
	if body["mode"] != "hosted" || body["steps"] != true || body["anonymous_ok"] != true || body["deep"] != false {
		t.Errorf("meta = %v, want the hosted mode the page expects", body)
	}
	if body["server_token"] != false {
		t.Error("meta claims the deployment holds a token, and the test cleared every variable one could come from")
	}
	collectors, _ := body["collectors"].([]any)
	if len(collectors) != len(scan.Names()) {
		t.Errorf("meta names %d collectors, the scan has %d: the page draws one line per collector and drives a step for each",
			len(collectors), len(scan.Names()))
	}
	// The page shows this as the time a scan may take, and it is also what
	// Budget leaves headroom under.
	if secs, ok := body["max_duration_s"].(float64); !ok || int(secs) != int(hosted.PlatformLimit().Seconds()) {
		t.Errorf("max_duration_s = %v, want %v", body["max_duration_s"], hosted.PlatformLimit().Seconds())
	}
}

// TestRenderEntrypointWritesAFileTheBrowserWillSave covers what a download
// needs: the right media type, a file name, and a body that is the rendered
// report rather than JSON.
func TestRenderEntrypointWritesAFileTheBrowserWillSave(t *testing.T) {
	offline(t)
	report := model.Report{Target: "octocat", Profile: &model.Profile{Login: "octocat"}}
	section := string(export.Sections()[0])

	cases := []struct {
		name     string
		url      string
		gzip     bool
		wantType string
		wantFile string
	}{
		{"markdown by default", "/api/render", false, "text/markdown", "gosint-octocat.md"},
		{"markdown asked for", "/api/render?format=md", false, "text/markdown", "gosint-octocat.md"},
		{"a compressed report", "/api/render", true, "text/markdown", "gosint-octocat.md"},
		{"one table as csv", "/api/render?format=csv&section=" + section, false, "text/csv", "gosint-octocat-" + section + ".csv"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			body, edit := bytes.NewBuffer(raw), func(*http.Request) {}
			if c.gzip {
				body = gzipBody(t, raw)
				edit = func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }
			}
			rec := call(renderapi.Handler, http.MethodPost, c.url, body, edit)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, c.wantType) {
				t.Errorf("Content-Type = %q, want %q", ct, c.wantType)
			}
			if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, `filename="`+c.wantFile+`"`) {
				t.Errorf("Content-Disposition = %q, want the file named %q", cd, c.wantFile)
			}
			if rec.Body.Len() == 0 {
				t.Error("the rendered file is empty")
			}
			safeHeaders(t, "/api/render", rec)
		})
	}
}

// TestRenderEntrypointKeepsAPostedTargetOutOfTheFileName. The report is posted
// by the client, and its target ends up in a response header.
func TestRenderEntrypointKeepsAPostedTargetOutOfTheFileName(t *testing.T) {
	offline(t)
	rec := call(renderapi.Handler, http.MethodPost, "/api/render",
		encode(t, model.Report{Target: "octocat\"; rm -rf /\r\nX-Injected: yes"}), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	// Nothing in the name but the characters a GitHub login may hold, so the
	// quote cannot end the header value and the line break cannot start a
	// header of its own.
	safeName := regexp.MustCompile(`^attachment; filename="gosint-[A-Za-z0-9-]+\.md"$`)
	if cd := rec.Header().Get("Content-Disposition"); !safeName.MatchString(cd) {
		t.Errorf("Content-Disposition = %q, want a name with nothing in it but what a login may hold", cd)
	}
	if rec.Header().Get("X-Injected") != "" {
		t.Error("a posted report wrote a header of its own")
	}
}

// The checks below read the entrypoints as source rather than running them.
// That is weaker, and it is here for the two things running them cannot see.
//
// First, the Vercel runtime compiles each entrypoint in a SYNTHETIC module, so
// Go's internal rule is evaluated against a path outside this module and an
// entrypoint may not import anything under internal/. Inside this module that
// same import is legal, so a test that only calls the handler would pass while
// the deployment failed to build.
//
// Second, that runtime wants exactly one exported handler per file, and an
// entrypoint that did any work of its own (reading the body, setting a header)
// would answer correctly here and still be wrong: hosted owns those, and the
// local server and the CLI reach them by another road.

// entrypointFile is one route's file and the hosted function it must call.
type entrypointFile struct {
	dir  string
	call string
}

var entrypointFiles = []entrypointFile{
	{"scan", "Scan"},
	{"step", "Step"},
	{"meta", "Meta"},
	{"render", "Render"},
	{"repo", "RepoHistory"},
	{"stored", "Stored"},
}

func TestEntrypointSourceKeepsWhatTheRuntimeNeeds(t *testing.T) {
	for _, e := range entrypointFiles {
		t.Run(e.dir, func(t *testing.T) {
			path := filepath.Join("..", "api", e.dir, "index.go")
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments)
			if err != nil {
				t.Fatalf("%s does not parse: %v", path, err)
			}
			// Not package main: the runtime refuses that outright.
			if f.Name.Name != "handler" {
				t.Errorf("%s is package %q, want package handler", path, f.Name.Name)
			}
			for _, imp := range f.Imports {
				if strings.Contains(imp.Path.Value, "/internal/") {
					t.Errorf("%s imports %s, which the synthetic module the runtime builds cannot reach",
						path, imp.Path.Value)
				}
			}

			var exported []*ast.FuncDecl
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.IsExported() {
					exported = append(exported, fn)
				}
			}
			if len(exported) != 1 || exported[0].Name.Name != "Handler" {
				t.Fatalf("%s exports %d function(s), want exactly one named Handler", path, len(exported))
			}
			// One statement, and it is the call this route is for. Anything
			// else is work that belongs in hosted, where every surface shares
			// it and where it is tested.
			body := exported[0].Body.List
			if len(body) != 1 {
				t.Fatalf("%s: Handler has %d statements, want one call to hosted.%s", path, len(body), e.call)
			}
			stmt, ok := body[0].(*ast.ExprStmt)
			if !ok {
				t.Fatalf("%s: Handler does not call anything", path)
			}
			got := called(stmt.X)
			if got != "hosted."+e.call {
				t.Errorf("%s: Handler calls %s, want hosted.%s", path, got, e.call)
			}
		})
	}
}

// called names what an expression calls, as "pkg.Func", or "" when it is not
// that shape.
func called(x ast.Expr) string {
	call, ok := x.(*ast.CallExpr)
	if !ok {
		return ""
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return pkg.Name + "." + sel.Sel.Name
}

// TestEveryEntrypointIsConfiguredForTheDeployment. A function the platform
// configuration does not name runs on the defaults, which on the plan this is
// written for is ten seconds. A scan step takes minutes, so it would be killed
// mid flight and the visitor would see nothing at all.
func TestEveryEntrypointIsConfiguredForTheDeployment(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "vercel.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Functions map[string]struct {
			MaxDuration int `json:"maxDuration"`
			Memory      int `json:"memory"`
		} `json:"functions"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatalf("vercel.json is not JSON: %v", err)
	}

	for _, e := range entrypointFiles {
		name := "api/" + e.dir + "/index.go"
		fn, ok := config.Functions[name]
		if !ok {
			t.Errorf("vercel.json does not name %s, so it would run on the platform's default limits", name)
			continue
		}
		if fn.MaxDuration <= 0 {
			t.Errorf("%s has no maxDuration", name)
		}
		if fn.Memory < 128 {
			t.Errorf("%s asks for %d MB of memory", name, fn.Memory)
		}
		// The two routes that run collectors are what hosted budgets against:
		// Budget leaves headroom under PlatformLimit, and a smaller wall clock
		// here would end the function before the partial report is written.
		if e.dir == "scan" || e.dir == "step" {
			if want := int(hosted.PlatformLimit().Seconds()); fn.MaxDuration != want {
				t.Errorf("%s may run for %d seconds, while hosted budgets against %d", name, fn.MaxDuration, want)
			}
		}
	}

	for name := range config.Functions {
		if _, err := os.Stat(filepath.Join("..", name)); err != nil {
			t.Errorf("vercel.json configures %s, which is not in the repository", name)
		}
	}

	// A file under api/ that is not an entrypoint is still built as one, and
	// one with no exported handler fails the deployment.
	found, err := filepath.Glob(filepath.Join("..", "api", "*", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != len(entrypointFiles) {
		t.Errorf("api/ holds %d Go files, and %d entrypoints are known here: %v", len(found), len(entrypointFiles), found)
	}
}

// TestThePageRouteCannotSwallowTheApiOrTheAssets reads the rewrite that serves
// the page at /{login} (issue #42).
//
// The platform applies a rewrite only after it has looked for a file and a
// function, so /api/scan and /static/... are served before this is consulted.
// That ordering is the platform's and cannot be tested here, so what is
// tested is the other half: the pattern itself matches a login and nothing
// else. A pattern that matched a path with a slash or a dot in it would take
// the API and the assets with it the day the ordering changed.
func TestThePageRouteCannotSwallowTheApiOrTheAssets(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "vercel.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Rewrites []struct {
			Source      string `json:"source"`
			Destination string `json:"destination"`
		} `json:"rewrites"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatalf("vercel.json is not JSON: %v", err)
	}
	if len(config.Rewrites) == 0 {
		t.Fatal("vercel.json has no rewrite, so /{login} would be a 404 on the deployment")
	}

	// The platform's pattern language puts the path segment's own rule in
	// parentheses after the parameter. Read it out and ask Go the same
	// questions, anchored the way one path segment is.
	// One segment, so nothing with a slash in it: the rewrite that serves a
	// particular stored scan at /{login}/{id} is a different pattern.
	param := regexp.MustCompile(`^/:[a-z]+\(([^/]*)\)$`)
	var page *regexp.Regexp
	for _, rw := range config.Rewrites {
		if rw.Destination != "/index.html" {
			continue
		}
		m := param.FindStringSubmatch(rw.Source)
		if m == nil {
			continue
		}
		compiled, err := regexp.Compile("^" + m[1] + "$")
		if err != nil {
			t.Fatalf("the page route %q does not compile: %v", rw.Source, err)
		}
		page = compiled
	}
	if page == nil {
		t.Fatal("no rewrite of a single path segment to the page: /{login} would not render")
	}

	for _, login := range []string{"octocat", "a", "sondt99", "a-b-c", strings.Repeat("a", 39)} {
		if !page.MatchString(login) {
			t.Errorf("the page route does not match the login %q", login)
		}
	}
	for _, other := range []string{
		"", "api/scan", "api/stored", "static/main.js", "index.html", "favicon.ico",
		"-leading", "trailing-", "doub--le", strings.Repeat("a", 40), "has space", ".well-known",
	} {
		if page.MatchString(other) {
			t.Errorf("the page route swallows %q, which is not a login", other)
		}
	}
}
