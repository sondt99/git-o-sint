package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// fakeDB stands in for the database's endpoint. Nothing here opens a socket
// to anything real.
type fakeDB struct {
	t      *testing.T
	server *httptest.Server
	seen   []map[string]any
	answer func(body map[string]any) (int, string)
}

func newFakeDB(t *testing.T) *fakeDB {
	t.Helper()
	f := &fakeDB{t: t}
	f.answer = func(map[string]any) (int, string) { return http.StatusOK, `{"rows":[],"rowCount":0}` }
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		body["__header_auth"] = r.Header.Get("Neon-Connection-String")
		body["__header_batch"] = r.Header.Get("Neon-Batch-Isolation-Level")
		body["__header_text"] = r.Header.Get("Neon-Raw-Text-Output")
		f.seen = append(f.seen, body)
		status, answer := f.answer(body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(f.server.Close)
	return f
}

// store points a Store at the fake, keeping the credential this test uses.
func (f *fakeDB) store(secret string) *Store {
	return &Store{c: &conn{
		client:   f.server.Client(),
		endpoint: f.server.URL,
		secret:   secret,
		host:     "db.example.com",
	}}
}

// madeUp is a connection string for the tests that are not about the
// credential. It names nothing real.
const madeUp = "postgresql://u:p@h.example.neon.tech/db"

// rule answers every request whose first statement contains has: with body,
// or with what reply makes of the request when the answer depends on it.
type rule struct {
	has    string
	status int
	body   string
	reply  func(body map[string]any) string
}

// route answers each request by the first rule that matches it. A request no
// rule matches fails the test: a statement nobody expected is exactly what
// these tests exist to catch.
func (f *fakeDB) route(rules ...rule) {
	f.answer = func(body map[string]any) (int, string) {
		stmts := statements(body)
		first := ""
		if len(stmts) > 0 {
			first = stmts[0]
		}
		for _, r := range rules {
			if strings.Contains(first, r.has) {
				status := r.status
				if status == 0 {
					status = http.StatusOK
				}
				if r.reply != nil {
					return status, r.reply(body)
				}
				return status, r.body
			}
		}
		f.t.Errorf("a statement nothing expected was sent: %s", first)
		return http.StatusBadRequest, `{"message":"unexpected statement in a test","code":"XX000"}`
	}
}

// statements returns the text of every statement in one request: the one of
// a plain query, or each of a batch in the order it was sent.
func statements(body map[string]any) []string {
	if q, ok := body["query"].(string); ok {
		return []string{q}
	}
	var out []string
	queries, _ := body["queries"].([]any)
	for _, raw := range queries {
		if m, ok := raw.(map[string]any); ok {
			q, _ := m["query"].(string)
			out = append(out, q)
		}
	}
	return out
}

// paramsOf returns the parameters of statement i of a request.
func paramsOf(body map[string]any, i int) []any {
	if _, ok := body["query"]; ok {
		params, _ := body["params"].([]any)
		return params
	}
	queries, _ := body["queries"].([]any)
	if i >= len(queries) {
		return nil
	}
	m, _ := queries[i].(map[string]any)
	params, _ := m["params"].([]any)
	return params
}

// isBatch reports whether a request was a transaction.
func isBatch(body map[string]any) bool {
	_, ok := body["queries"]
	return ok
}

// sent returns the requests whose first statement contains has.
func (f *fakeDB) sent(has string) []map[string]any {
	var out []map[string]any
	for _, body := range f.seen {
		if stmts := statements(body); len(stmts) > 0 && strings.Contains(stmts[0], has) {
			out = append(out, body)
		}
	}
	return out
}

// someRows is the answer to a statement that returns these rows, every value
// as the text the database would send. A nil value is a null.
func someRows(rows ...map[string]any) string {
	out := struct {
		Rows     []map[string]any `json:"rows"`
		RowCount int              `json:"rowCount"`
	}{Rows: rows, RowCount: len(rows)}
	if out.Rows == nil {
		out.Rows = []map[string]any{}
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// touched is the answer to a statement that changed n rows and returned none.
func touched(n int) string {
	return fmt.Sprintf(`{"rows":[],"rowCount":%d}`, n)
}

// saved is the answer to the write Save sends: the account row, the scan
// with its new id, and the trim with how many older scans it removed.
func saved(id string, dropped int) string {
	return fmt.Sprintf(`{"results":[{"rows":[],"rowCount":1},{"rows":[{"id":%q}],"rowCount":1},{"rows":[],"rowCount":%d}]}`, id, dropped)
}

// applied is the answer to a batch of n statements that all went through.
func applied(n int) string {
	return `{"results":[` + strings.TrimSuffix(strings.Repeat(`{"rows":[],"rowCount":0},`, n), ",") + `]}`
}

// aScan is a small finished report of one account.
func aScan(login string) *model.Report {
	now := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	return &model.Report{
		Schema: model.SchemaVersion, Target: login, Tool: "gosint",
		StartedAt: now, FinishedAt: now.Add(2 * time.Minute),
		Profile: &model.Profile{Login: login, Name: "A Name", ID: 7},
		Plan:    &model.Plan{Collectors: []string{"profile"}},
	}
}

func TestValidLoginMatchesGitHubsOwnRule(t *testing.T) {
	for _, ok := range []string{"a", "A9", "a-b", "a-b-c", "octocat", strings.Repeat("a", 39)} {
		if !ValidLogin(ok) {
			t.Errorf("ValidLogin(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{
		"", "-a", "a-", "a--b", strings.Repeat("a", 40),
		"a b", "a_b", "a.b", "a/b", "a;b", "a'b", "'; DROP TABLE scans; --",
		"ünicode", "a\nb", "a\x00b",
	} {
		if ValidLogin(bad) {
			t.Errorf("ValidLogin(%q) = true, want false", bad)
		}
	}
}

func TestSafeURLNeverGivesBackTheCredential(t *testing.T) {
	const secret = "postgresql://user:hunter2@ep-something-pooler.c-5.example.neon.tech/db?sslmode=require"
	out, ok := SafeURL(secret)
	if !ok {
		t.Fatal("a postgres connection string was refused")
	}
	for _, part := range []string{"user", "hunter2", "ep-something", "sslmode"} {
		if strings.Contains(out, part) {
			t.Errorf("SafeURL kept %q: %q", part, out)
		}
	}
	for _, bad := range []string{"", "   ", "http://example.com", "mysql://a:b@c/d", "not a url at all ::::"} {
		if _, ok := SafeURL(bad); ok {
			t.Errorf("SafeURL(%q) accepted it", bad)
		}
	}
}

func TestOpenRefusesWhatItCannotUse(t *testing.T) {
	ctx := context.Background()
	for _, bad := range []string{"", "   "} {
		if _, err := Open(ctx, bad); !errors.Is(err, ErrNotConfigured) {
			t.Errorf("Open(%q) = %v, want ErrNotConfigured", bad, err)
		}
	}
	for _, bad := range []string{"http://example.com/db", "mysql://u:p@h/db", "postgres:///nohost"} {
		_, err := Open(ctx, bad)
		if err == nil || errors.Is(err, ErrNotConfigured) {
			t.Errorf("Open(%q) = %v, want a refusal", bad, err)
		}
	}
}

// TestErrorsNeverCarryTheCredential is the one that matters most here. The
// transport writes the address it was asking into its own errors, and those
// errors reach a visitor.
func TestErrorsNeverCarryTheCredential(t *testing.T) {
	const secret = "postgresql://db-user:hunter2@db-host.example.neon.tech/the-db"
	f := newFakeDB(t)
	// The database quotes its own host and the credential in its answer,
	// which is what a real one does in some of its messages.
	f.answer = func(map[string]any) (int, string) {
		return http.StatusBadRequest,
			`{"message":"could not connect to db-host.example.neon.tech using ` + secret + `","code":"08006"}`
	}
	s := f.store(secret)
	_, err := s.c.Query(context.Background(), `SELECT 1`)
	if err == nil {
		t.Fatal("the failure was not reported")
	}
	for _, part := range []string{secret, "hunter2", "db-user", "db-host", "neon.tech"} {
		if strings.Contains(err.Error(), part) {
			t.Errorf("the error carries %q: %s", part, err)
		}
	}
	if !strings.Contains(err.Error(), "the database") {
		t.Errorf("the error says nothing useful: %s", err)
	}
}

// TestSafeIsTheSamePathForCallersOutsideThisPackage. Everything that puts a
// database error in front of a visitor, wherever it lives, goes through Safe,
// so the rule above holds past the edge of this package too.
func TestSafeIsTheSamePathForCallersOutsideThisPackage(t *testing.T) {
	const secret = "postgresql://db-user:hunter2@db-host.example.neon.tech/the-db"
	out := Safe(errors.New(`Post "https://db-host.example.neon.tech/sql": dial tcp: no such host, using ` + secret))
	for _, part := range []string{secret, "hunter2", "db-user", "db-host", "neon.tech"} {
		if strings.Contains(out, part) {
			t.Errorf("Safe kept %q: %s", part, out)
		}
	}
	if !strings.Contains(out, "the database") {
		t.Errorf("Safe says nothing useful: %s", out)
	}
	if Safe(nil) != "" {
		t.Errorf("Safe(nil) = %q, want nothing to say", Safe(nil))
	}
}

func TestTheCredentialGoesInOneHeaderAndNowhereElse(t *testing.T) {
	const secret = "postgresql://u:p@h.example.neon.tech/db"
	f := newFakeDB(t)
	f.answer = func(map[string]any) (int, string) { return http.StatusOK, `{"rows":[],"rowCount":0}` }
	s := f.store(secret)
	if _, err := s.c.Query(context.Background(), `SELECT $1::text`, "a value"); err != nil {
		t.Fatal(err)
	}
	seen := f.seen[0]
	if seen["__header_auth"] != secret {
		t.Errorf("the credential did not reach the one header it belongs in")
	}
	if seen["__header_text"] != "true" {
		t.Errorf("raw text output was not asked for: every value's type would then be the server's choice")
	}
	if q, _ := seen["query"].(string); strings.Contains(q, secret) {
		t.Errorf("the credential reached the query text")
	}
	// A plain query is not sent as a batch.
	if seen["__header_batch"] != "" {
		t.Errorf("a single statement was sent with a batch header")
	}
}

func TestParametersAreSentApartFromTheStatement(t *testing.T) {
	f := newFakeDB(t)
	s := f.store("postgresql://u:p@h.example.neon.tech/db")
	hostile := "'; DROP TABLE scans; --"
	if _, err := s.c.Query(context.Background(), `SELECT * FROM scans WHERE login = $1`, hostile); err != nil {
		t.Fatal(err)
	}
	q, _ := f.seen[0]["query"].(string)
	if strings.Contains(q, "DROP TABLE") {
		t.Errorf("a parameter was put into the statement: %q", q)
	}
	params, _ := f.seen[0]["params"].([]any)
	if len(params) != 1 || params[0] != hostile {
		t.Errorf("params = %v, want the value apart from the statement", params)
	}
}

func TestSaveRefusesAReportThatCannotBeAddressed(t *testing.T) {
	f := newFakeDB(t)
	s := f.store("postgresql://u:p@h.example.neon.tech/db")
	for _, target := range []string{"", "a b", "-x", "x-", "a--b", "a/b", "'; DROP TABLE scans; --"} {
		if _, err := s.Save(context.Background(), &model.Report{Target: target}); err == nil {
			t.Errorf("a report targeting %q was accepted", target)
		}
	}
	if len(f.seen) != 0 {
		t.Errorf("%d requests were made for reports that were refused", len(f.seen))
	}
}

func TestSaveSendsOneTransaction(t *testing.T) {
	f := newFakeDB(t)
	f.answer = func(map[string]any) (int, string) {
		return http.StatusOK, `{"results":[{"rows":[],"rowCount":1},{"rows":[{"id":"42"}],"rowCount":1},{"rows":[],"rowCount":0}]}`
	}
	s := f.store("postgresql://u:p@h.example.neon.tech/db")
	wrote, err := s.Save(context.Background(), &model.Report{
		Schema: model.SchemaVersion, Target: "octocat", Tool: "gosint",
		StartedAt: time.Now().UTC(), FinishedAt: time.Now().UTC(),
		Plan: &model.Plan{Collectors: []string{"profile"}},
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if wrote.ID != 42 {
		t.Errorf("id = %d, want the one the database returned", wrote.ID)
	}
	seen := f.seen[0]
	if seen["__header_batch"] == "" {
		t.Error("the write was not sent as a transaction")
	}
	queries, _ := seen["queries"].([]any)
	if len(queries) != 3 {
		t.Fatalf("%d statements in the write, want the account row, the scan and the trim", len(queries))
	}
}

func TestSaveSaysSoWhenNoDatabaseIsConfigured(t *testing.T) {
	var s *Store
	if _, err := s.Save(context.Background(), &model.Report{Target: "octocat"}); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("Save on no store = %v, want ErrNotConfigured", err)
	}
	if _, _, err := s.Latest(context.Background(), "octocat"); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("Latest on no store = %v, want ErrNotConfigured", err)
	}
	if err := s.Migrate(context.Background()); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("Migrate on no store = %v, want ErrNotConfigured", err)
	}
	// Closing twice, and closing nothing, must not panic.
	s.Close()
	(&Store{}).Close()
}

func TestAnUnknownLoginIsAnAnswerAndNotAFailure(t *testing.T) {
	f := newFakeDB(t)
	s := f.store("postgresql://u:p@h.example.neon.tech/db")
	if _, _, err := s.Latest(context.Background(), "nobody"); !errors.Is(err, ErrNoRow) {
		t.Errorf("Latest of an unknown login = %v, want ErrNoRow", err)
	}
	// A login that cannot be one is refused without a request.
	before := len(f.seen)
	if _, _, err := s.Latest(context.Background(), "not a login"); !errors.Is(err, ErrNoRow) {
		t.Errorf("Latest of a bad login = %v, want ErrNoRow", err)
	}
	if len(f.seen) != before {
		t.Error("a request was made for a name that cannot be a login")
	}
}

func TestReadingPostgresTextForms(t *testing.T) {
	v := func(s string) *string { return &s }
	r := row{
		"n": v("42"), "big": v("9007199254740993"), "yes": v("t"), "no": v("f"),
		"when": v("2026-12-11 08:00:00.123456+00"), "arr": v(`{profile,repos,"odd,name"}`),
		"empty": v("{}"), "null": nil, "text": v("hello"),
	}
	if r.num("n") != 42 || r.int64("big") != 9007199254740993 {
		t.Errorf("numbers: %d %d", r.num("n"), r.int64("big"))
	}
	if !r.boolean("yes") || r.boolean("no") || r.boolean("missing") {
		t.Error("booleans")
	}
	if got := r.stamp("when"); got.Year() != 2026 || got.Hour() != 8 {
		t.Errorf("stamp = %v", got)
	}
	if got := r.textArray("arr"); len(got) != 3 || got[0] != "profile" || got[2] != "odd,name" {
		t.Errorf("array = %#v", got)
	}
	if got := r.textArray("empty"); got != nil {
		t.Errorf("an empty array came back as %#v", got)
	}
	// A null and a missing column are both the empty value, never a panic.
	if r.text("null") != "" || r.text("missing") != "" || r.num("null") != 0 {
		t.Error("nulls")
	}
	if !r.stamp("missing").IsZero() || r.textArray("text") != nil {
		t.Error("a value that cannot be read must be the zero value")
	}
}

func TestArrayLiteralQuotesEveryElement(t *testing.T) {
	got := pgArray([]string{`a`, `b,c`, `d"e`, `f\g`, `}`, ``})
	want := `{"a","b,c","d\"e","f\\g","}",""}`
	if got != want {
		t.Errorf("pgArray = %s, want %s", got, want)
	}
	if pgArray(nil) != "{}" {
		t.Errorf("an empty array = %s", pgArray(nil))
	}
}

func TestSummaryIsReadFromTheReport(t *testing.T) {
	r := &model.Report{
		Target:  "octocat",
		Profile: &model.Profile{Login: "octocat", Name: "The Octocat", CreatedAt: time.Date(2011, 1, 25, 0, 0, 0, 0, time.UTC)},
		Repos:   make([]model.Repo, 3),
		Commits: make([]model.Commit, 7),
		Issues:  make([]model.Issue, 2),
		Plan:    &model.Plan{Collectors: []string{"a", "b"}},
	}
	r.AddWarning("repos", "a gap")
	r.AddNotice(model.KindNote, "repos", "a note, which is not a gap")
	s := summarise(r)
	if s.Name != "The Octocat" || s.Repos != 3 || s.Commits != 7 || s.Issues != 2 || s.Collectors != 2 {
		t.Errorf("summary = %+v", s)
	}
	if s.Gaps != 1 {
		t.Errorf("gaps = %d, want only the gap and not the note", s.Gaps)
	}
	if s.AccountSince != "2011-01-25" {
		t.Errorf("account since = %q", s.AccountSince)
	}
	// A report with no profile must not panic or invent a name.
	if got := summarise(&model.Report{Target: "x"}); got.Name != "" || got.AccountSince != "" {
		t.Errorf("summary of a report with no profile = %+v", got)
	}
}

func TestInflateRefusesWhatIsNotAStoredReport(t *testing.T) {
	for _, bad := range [][]byte{nil, []byte("not gzip"), []byte{0x1f, 0x8b, 0x00}} {
		if _, err := inflate(bad); err == nil {
			t.Errorf("inflate accepted %q", bad)
		}
	}
}

func TestMigrationsAreNumberedAndOrdered(t *testing.T) {
	seen := map[int]bool{}
	last := 0
	for _, m := range migrations {
		if m.version <= last {
			t.Errorf("step %d comes after step %d", m.version, last)
		}
		if seen[m.version] {
			t.Errorf("step %d is defined twice", m.version)
		}
		if m.note == "" || len(m.stmts) == 0 {
			t.Errorf("step %d has no note or no statements", m.version)
		}
		seen[m.version] = true
		last = m.version
	}
	if Newest() != last {
		t.Errorf("Newest() = %d, want %d", Newest(), last)
	}
}
