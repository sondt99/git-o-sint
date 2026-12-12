package hosted

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/pgstore"
)

// secret is what a connection string looks like, for the tests that prove one
// never reaches a visitor. It names no real host: every label here is one
// reserved for examples, and the password is a joke.
const (
	secret     = "postgresql://db_owner:hunter2@ep-made-up-pooler.c-5.example.neon.tech/db?sslmode=require"
	secretHost = "ep-made-up-pooler.c-5.example.neon.tech"
)

// fakeDB stands in for the shared database. Nothing here opens a socket.
type fakeDB struct {
	saved     []*model.Report
	published map[string]bool

	saveErr    error
	readErr    error
	headErr    error
	deleteErr  error
	listErr    error
	publishErr error

	info     pgstore.ScanInfo
	report   *model.Report
	profiles []pgstore.Profile
	scans    []pgstore.ScanInfo

	// reads counts the full reads, heads the questions answered without one,
	// and marked the reads written down. A 304 that read a report, or a read
	// counted twice, is exactly what the tests here are about.
	reads  int
	heads  int
	marked []string
}

func newFakeDB() *fakeDB {
	return &fakeDB{published: map[string]bool{}}
}

func (f *fakeDB) Save(_ context.Context, r *model.Report) (pgstore.Saved, error) {
	if f.saveErr != nil {
		return pgstore.Saved{}, f.saveErr
	}
	f.saved = append(f.saved, r)
	return pgstore.Saved{ID: 7, Keeps: 10}, nil
}

// Head answers from the same row Latest and One answer from, so a test
// cannot accidentally make the two disagree.
func (f *fakeDB) Head(_ context.Context, _ string, id int64) (pgstore.ScanHead, error) {
	f.heads++
	if f.headErr != nil {
		return pgstore.ScanHead{}, f.headErr
	}
	if f.report == nil || (id > 0 && id != f.info.ID) {
		return pgstore.ScanHead{}, pgstore.ErrNoRow
	}
	return f.info.Head(), nil
}

func (f *fakeDB) MarkRead(_ context.Context, in pgstore.ScanInfo) error {
	f.marked = append(f.marked, in.Login)
	return nil
}

func (f *fakeDB) SetPublished(_ context.Context, login string, published bool) error {
	if f.publishErr != nil {
		return f.publishErr
	}
	f.published[strings.ToLower(login)] = published
	return nil
}

func (f *fakeDB) Latest(_ context.Context, _ string) (pgstore.ScanInfo, *model.Report, error) {
	f.reads++
	if f.readErr != nil {
		return pgstore.ScanInfo{}, nil, f.readErr
	}
	return f.info, f.report, nil
}

func (f *fakeDB) One(_ context.Context, _ string, id int64) (pgstore.ScanInfo, *model.Report, error) {
	f.reads++
	if f.readErr != nil {
		return pgstore.ScanInfo{}, nil, f.readErr
	}
	if id != f.info.ID {
		return pgstore.ScanInfo{}, nil, pgstore.ErrNoRow
	}
	return f.info, f.report, nil
}

func (f *fakeDB) ListProfiles(_ context.Context, _ int, publishedOnly bool) ([]pgstore.Profile, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]pgstore.Profile, 0, len(f.profiles))
	for _, p := range f.profiles {
		if publishedOnly && !p.Published {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func (f *fakeDB) ListScans(_ context.Context, login string, limit int) ([]pgstore.ScanInfo, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]pgstore.ScanInfo, 0, len(f.scans))
	for _, in := range f.scans {
		if strings.EqualFold(in.Login, login) {
			out = append(out, in)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeDB) Delete(_ context.Context, login string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.published, strings.ToLower(login))
	return nil
}

// useStore points the handlers at a database that exists only in this test.
// A nil store with an error is how a deployment whose database is down, or
// which has none at all, is written here.
func useStore(t *testing.T, s scanStore, err error) {
	t.Helper()
	old := storeFor
	t.Cleanup(func() { storeFor = old })
	storeFor = func(context.Context) (scanStore, error) { return s, err }
}

// quiet clears every variable that decides what is stored, so a test says
// what it means and the environment of whoever runs it changes nothing.
func quiet(t *testing.T) {
	t.Helper()
	for _, k := range []string{pgstore.EnvURL, "GOSINT_PUBLISH", "GOSINT_PUBLISH_ALL", "GOSINT_ADMIN_TOKEN", "GOSINT_HOSTED_WRITE"} {
		t.Setenv(k, "")
	}
}

// finished is a small finished scan, as the last step hands one back.
func finished(login string) *model.Report {
	now := time.Now().UTC()
	return &model.Report{
		Schema: model.SchemaVersion, Tool: "gosint", Target: login,
		StartedAt: now.Add(-time.Minute), FinishedAt: now,
		Profile: &model.Profile{Login: login, Name: "A Name", ID: 7},
		Plan:    &model.Plan{Collectors: []string{"profile"}},
	}
}

func askStored(method, url string, edit ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, url, nil)
	for _, e := range edit {
		e(r)
	}
	rec := httptest.NewRecorder()
	Stored(rec, r)
	return rec
}

// body reads an answer as the page would.
func storedBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("the answer is not a JSON object: %s", rec.Body.String())
	}
	return out
}

// notesOf collects every remark a report carries from one collector.
func notesOf(r *model.Report, collector string) []string {
	var out []string
	for _, w := range r.Warnings {
		if w.Collector == collector {
			out = append(out, w.Message)
		}
	}
	return out
}

/* ------------------------------------------------------ who may publish --- */

// TestWhoMayBeStored is issue #41's decision, written out. The default is the
// safe end of it: an empty list stores nobody.
func TestWhoMayBeStored(t *testing.T) {
	cases := []struct {
		name        string
		list        string
		all         string
		login       string
		wantKeep    bool
		wantPublish bool
	}{
		{"nothing configured stores nothing", "", "", "octocat", false, false},
		{"an account the owner named", "octocat", "", "octocat", true, true},
		{"the case of the name does not matter", "OctoCat", "", "octocat", true, true},
		{"spaces around the names are not part of them", " octocat , acme-corp ", "", "acme-corp", true, true},
		{"an account nobody named", "acme-corp", "", "octocat", false, false},
		{"every scan, when the owner asked for that", "", "1", "octocat", true, false},
		{"every scan, written as a word", "", "true", "octocat", true, false},
		{"a named account is published even then", "octocat", "1", "octocat", true, true},
		{"anything else is not a yes", "", "maybe", "octocat", false, false},
		{"a name that cannot be a login is nobody", "octocat", "1", "not--valid", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			quiet(t)
			t.Setenv("GOSINT_HOSTED_WRITE", "1")
			t.Setenv("GOSINT_PUBLISH", c.list)
			t.Setenv("GOSINT_PUBLISH_ALL", c.all)
			got := publishPolicy(c.login)
			if got.keep != c.wantKeep || got.publish != c.wantPublish {
				t.Errorf("publishPolicy(%q) = %+v, want keep %v publish %v", c.login, got, c.wantKeep, c.wantPublish)
			}
		})
	}
}

func TestSavingIsOffUntilTheOwnerTurnsItOn(t *testing.T) {
	quiet(t)
	f := newFakeDB()
	useStore(t, f, nil)
	report := finished("octocat")
	keepScan(context.Background(), report)
	if len(f.saved) != 0 {
		t.Errorf("%d scan(s) were stored by a deployment that was told to store none", len(f.saved))
	}
	// Silence, not a remark: a deployment that keeps nothing is not a
	// deployment that fell short of anything.
	if notes := notesOf(report, "hosted"); len(notes) != 0 {
		t.Errorf("the report carries %v, and storing was simply off", notes)
	}
}

func TestSavingAnAccountTheOwnerNamed(t *testing.T) {
	quiet(t)
	t.Setenv("GOSINT_HOSTED_WRITE", "1")
	t.Setenv("GOSINT_PUBLISH", "octocat")
	f := newFakeDB()
	useStore(t, f, nil)
	report := finished("octocat")
	keepScan(context.Background(), report)
	if len(f.saved) != 1 || f.saved[0].Target != "octocat" {
		t.Fatalf("the scan was not stored: %+v", f.saved)
	}
	if !f.published["octocat"] {
		t.Error("an account the owner named is one the owner published, and its page is not marked as such")
	}
	if notes := notesOf(report, "hosted"); len(notes) != 0 {
		t.Errorf("a scan that was stored must say nothing about it: %v", notes)
	}
}

// TestSavingEveryScanDoesNotPublishIt. Issue #41 asks for noindex on a page
// nobody deliberately published, so the variable that stores everything does
// not also publish everything.
func TestSavingEveryScanDoesNotPublishIt(t *testing.T) {
	quiet(t)
	t.Setenv("GOSINT_HOSTED_WRITE", "1")
	t.Setenv("GOSINT_PUBLISH_ALL", "1")
	f := newFakeDB()
	useStore(t, f, nil)
	report := finished("octocat")
	keepScan(context.Background(), report)
	if len(f.saved) != 1 {
		t.Fatalf("%d scan(s) stored, want the one that finished", len(f.saved))
	}
	if f.published["octocat"] {
		t.Error("a scan stored because everything is stored is not a page anybody published")
	}
}

// TestAScanThatCouldNotBeKeptIsStillAScan is the rule the whole write path
// rests on: storing may never fail a scan.
func TestAScanThatCouldNotBeKeptIsStillAScan(t *testing.T) {
	quiet(t)
	t.Setenv("GOSINT_HOSTED_WRITE", "1")
	t.Setenv("GOSINT_PUBLISH", "octocat")
	f := newFakeDB()
	f.saveErr = errors.New("pgstore: the database could not be reached: dial tcp " + secretHost + ":443: connect: connection refused")
	useStore(t, f, nil)

	report := finished("octocat")
	keepScan(context.Background(), report)

	notes := notesOf(report, "hosted")
	if len(notes) != 1 || !strings.Contains(notes[0], "not kept") {
		t.Fatalf("the report does not say it was not kept: %v", notes)
	}
	// A failure to store is not a gap in the report. The report is whole, and
	// counting this as a gap would tell a reader the scan fell short.
	if report.Gaps() != 0 {
		t.Errorf("a scan that was not stored reads as having %d gap(s) in what it collected", report.Gaps())
	}
	if strings.Contains(notes[0], secretHost) {
		t.Errorf("the remark the visitor reads names the database host: %q", notes[0])
	}
}

func TestADeploymentWithNoDatabaseSaysNothingAtAll(t *testing.T) {
	quiet(t)
	t.Setenv("GOSINT_HOSTED_WRITE", "1")
	t.Setenv("GOSINT_PUBLISH", "octocat")
	useStore(t, nil, pgstore.ErrNotConfigured)
	report := finished("octocat")
	keepScan(context.Background(), report)
	if notes := notesOf(report, "hosted"); len(notes) != 0 {
		t.Errorf("a deployment with no database told the visitor %v, and there is nothing to tell", notes)
	}
}

// TestAFabricatedReportIsNotStoredUnderAnAccountsName. The page drives a
// hosted scan and hands its earlier parts back with every step, so the report
// that finishes a scan is partly client supplied.
func TestAFabricatedReportIsNotStoredUnderAnAccountsName(t *testing.T) {
	quiet(t)
	t.Setenv("GOSINT_HOSTED_WRITE", "1")
	t.Setenv("GOSINT_PUBLISH", "octocat")
	f := newFakeDB()
	useStore(t, f, nil)

	for _, report := range []*model.Report{
		{Schema: model.SchemaVersion, Target: "octocat", Tool: "gosint"},
		{Schema: model.SchemaVersion, Target: "octocat", Tool: "gosint", Profile: &model.Profile{Login: "someone-else"}},
	} {
		keepScan(context.Background(), report)
		if len(f.saved) != 0 {
			t.Fatalf("a report with no profile record of its own account was stored: %+v", f.saved)
		}
		if notes := notesOf(report, "hosted"); len(notes) != 1 || !strings.Contains(notes[0], "not kept") {
			t.Errorf("the visitor is not told it was not kept: %v", notes)
		}
	}
}

/* --------------------------------------------------------------- reading --- */

// storedFixture is a store holding one scan of one account.
func storedFixture(t *testing.T, login string, published bool) *fakeDB {
	t.Helper()
	f := newFakeDB()
	f.report = finished(login)
	f.report.AddWarning("repos", "a gap the scan recorded, which a stored scan has to carry through")
	f.info = pgstore.ScanInfo{
		ID: 7, Login: login, Kind: "scan",
		StartedAt:  f.report.StartedAt,
		FinishedAt: f.report.FinishedAt,
		CreatedAt:  f.report.FinishedAt.Add(time.Second),
		Published:  published, Gaps: f.report.Gaps(), DisplayName: "A Name",
		// The account row's revision, which the ETag is built from along
		// with the scan id and the published flag.
		Revision: 1765440000000000,
	}
	f.profiles = []pgstore.Profile{
		{Login: login, DisplayName: "A Name", ScanCount: 1, Published: published, UpdatedAt: f.info.CreatedAt},
		{Login: "kept-quiet", ScanCount: 1, Published: false, UpdatedAt: f.info.CreatedAt},
	}
	return f
}

func TestReadingTheNewestStoredScan(t *testing.T) {
	quiet(t)
	f := storedFixture(t, "octocat", true)
	useStore(t, f, nil)

	rec := askStored(http.MethodGet, "/api/stored?login=OctoCat")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	var got StoredScan
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("the answer is not a stored scan: %s", rec.Body.String())
	}
	if got.Mode != "stored" || got.Login != "octocat" || got.ID != 7 {
		t.Errorf("answer = %+v", got)
	}
	// The date is the whole difference between this and a live scan.
	if !got.ScannedAt.Equal(f.info.FinishedAt) {
		t.Errorf("scanned_at = %v, want the date of the scan itself %v", got.ScannedAt, f.info.FinishedAt)
	}
	if !got.Published {
		t.Error("the page sets its robots meta from this, and a published scan did not read as published")
	}
	// Every warning the scan recorded, carried through. A stored report that
	// drops its gaps is worse than no report.
	if got.Report.Gaps() != 1 {
		t.Errorf("the stored report came back with %d gap(s), want the one the scan recorded", got.Report.Gaps())
	}
	if got.Report.Target != "octocat" {
		t.Errorf("the report is not the one that was stored: %+v", got.Report)
	}
}

func TestReadingOneParticularStoredScan(t *testing.T) {
	quiet(t)
	useStore(t, storedFixture(t, "octocat", true), nil)

	rec := askStored(http.MethodGet, "/api/stored?login=octocat&id=7")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	// A stored scan asked for by its own id never changes again, so a
	// published one may be held at the edge.
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "max-age") {
		t.Errorf("Cache-Control = %q, want one scan by its id to be cacheable", cc)
	}

	gone := askStored(http.MethodGet, "/api/stored?login=octocat&id=8")
	if gone.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for an id that is not stored", gone.Code)
	}
}

// TestAnUnpublishedScanIsNotCachedAtTheEdge. A page that carries noindex is
// one nobody decided to publish, and it must not be held anywhere.
func TestAnUnpublishedScanIsNotCachedAtTheEdge(t *testing.T) {
	quiet(t)
	useStore(t, storedFixture(t, "octocat", false), nil)
	rec := askStored(http.MethodGet, "/api/stored?login=octocat&id=7")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store on a scan nobody published", cc)
	}
	if rec.Header().Get("X-Robots-Tag") != "noindex" {
		t.Error("a dossier served at a stable address must not be indexed by a crawler's own decision")
	}
}

// TestAnUnknownLoginIsSaidInWords is the one that matters most on the read
// side: an empty report would read as an account with nothing to find.
func TestAnUnknownLoginIsSaidInWords(t *testing.T) {
	quiet(t)
	f := newFakeDB()
	f.readErr = pgstore.ErrNoRow
	useStore(t, f, nil)

	rec := askStored(http.MethodGet, "/api/stored?login=octocat")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body: %s)", rec.Code, rec.Body.String())
	}
	got := storedBody(t, rec)
	if got["code"] != "not_scanned" || got["login"] != "octocat" {
		t.Errorf("the page branches on this: %v", got)
	}
	msg, _ := got["error"].(string)
	if !strings.Contains(msg, "has not been scanned here") {
		t.Errorf("the refusal does not say why there is nothing: %q", msg)
	}
	if _, isReport := got["report"]; isReport {
		t.Error("a login nothing is stored for came back with a report in the body")
	}
}

func TestADeploymentThatKeepsNothingSaysSoRatherThanFailing(t *testing.T) {
	quiet(t)
	useStore(t, nil, pgstore.ErrNotConfigured)

	one := askStored(http.MethodGet, "/api/stored?login=octocat")
	if one.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 (body: %s)", one.Code, one.Body.String())
	}
	// The listing is a list, and an empty one is an answer: the cover draws
	// nothing and says nothing.
	list := askStored(http.MethodGet, "/api/stored")
	if list.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", list.Code, list.Body.String())
	}
	var got StoredList
	if err := json.Unmarshal(list.Body.Bytes(), &got); err != nil {
		t.Fatalf("the listing is not JSON: %s", list.Body.String())
	}
	if got.Profiles == nil || len(got.Profiles) != 0 {
		t.Errorf("profiles = %v, want an empty list and never null", got.Profiles)
	}
}

func TestTheListingHoldsOnlyWhatWasPublished(t *testing.T) {
	quiet(t)
	useStore(t, storedFixture(t, "octocat", true), nil)
	rec := askStored(http.MethodGet, "/api/stored")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	var got StoredList
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("the listing is not JSON: %s", rec.Body.String())
	}
	if len(got.Profiles) != 1 || got.Profiles[0].Login != "octocat" {
		t.Fatalf("profiles = %+v, want only the published account", got.Profiles)
	}
	if !got.Profiles[0].Published {
		t.Error("the listing holds an account nobody published")
	}
}

/* -------------------------------------------------------------- removal --- */

func TestRemovalNeedsTheDeploymentsOwnToken(t *testing.T) {
	quiet(t)
	t.Setenv("GOSINT_ADMIN_TOKEN", "the-owners-token")
	f := storedFixture(t, "octocat", true)
	f.published["octocat"] = true
	useStore(t, f, nil)

	bearer := func(v string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Authorization", v) }
	}
	for _, c := range []struct {
		name string
		edit func(*http.Request)
		want int
	}{
		{"no token at all", func(*http.Request) {}, http.StatusUnauthorized},
		{"the wrong token", bearer("Bearer not-the-token"), http.StatusUnauthorized},
		{"a prefix of the token", bearer("Bearer the-owners"), http.StatusUnauthorized},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := askStored(http.MethodDelete, "/api/stored?login=octocat", c.edit)
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, c.want, rec.Body.String())
			}
			if !f.published["octocat"] {
				t.Error("the account was removed by a request that carried no working token")
			}
		})
	}

	rec := askStored(http.MethodDelete, "/api/stored?login=octocat", bearer("Bearer the-owners-token"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if f.published["octocat"] {
		t.Error("removal has to really remove, and the account is still there")
	}
	if got := storedBody(t, rec); got["removed"] != "octocat" {
		t.Errorf("the answer does not say what was removed: %v", got)
	}
}

func TestRemovalRefusesWhenNoTokenIsConfigured(t *testing.T) {
	quiet(t)
	f := storedFixture(t, "octocat", true)
	useStore(t, f, nil)
	rec := askStored(http.MethodDelete, "/api/stored?login=octocat",
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer anything") })
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (body: %s)", rec.Code, rec.Body.String())
	}
	if got := storedBody(t, rec); !strings.Contains(got["error"].(string), "not configured") {
		t.Errorf("the refusal does not say why: %v", got)
	}
}

func TestRemovingAnAccountThatIsNotThere(t *testing.T) {
	quiet(t)
	t.Setenv("GOSINT_ADMIN_TOKEN", "the-owners-token")
	f := newFakeDB()
	f.deleteErr = pgstore.ErrNoRow
	useStore(t, f, nil)
	rec := askStored(http.MethodDelete, "/api/stored?login=octocat",
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer the-owners-token") })
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body: %s)", rec.Code, rec.Body.String())
	}
}

/* ---------------------------------------------- a database that is down --- */

// TestNoDatabaseErrorReachingAVisitorCarriesAHost is the credential rule, on
// every route that can answer with a database error. The transport writes the
// address it was asking into its own error text, and those errors reach a
// visitor, so everything built from one goes through pgstore.Safe.
func TestNoDatabaseErrorReachingAVisitorCarriesAHost(t *testing.T) {
	quiet(t)
	t.Setenv("GOSINT_ADMIN_TOKEN", "the-owners-token")
	// What a real failure looks like when nothing cleans it: the driver puts
	// the address in, and the database quotes the whole string back.
	down := errors.New("pgstore: the database could not be reached: Post \"https://" + secretHost +
		"/sql\": dial tcp: lookup " + secretHost + ": no such host, using " + secret)

	f := newFakeDB()
	f.readErr, f.listErr, f.deleteErr, f.saveErr, f.publishErr = down, down, down, down, down

	for _, c := range []struct {
		name  string
		store scanStore
		err   error
	}{
		{"the database answers with its own address", f, nil},
		{"the database could not be opened at all", nil, down},
	} {
		t.Run(c.name, func(t *testing.T) {
			useStore(t, c.store, c.err)
			for _, call := range []struct {
				method, url string
			}{
				{http.MethodGet, "/api/stored"},
				{http.MethodGet, "/api/stored?login=octocat"},
				{http.MethodGet, "/api/stored?login=octocat&id=7"},
				{http.MethodDelete, "/api/stored?login=octocat"},
			} {
				rec := askStored(call.method, call.url,
					func(r *http.Request) { r.Header.Set("Authorization", "Bearer the-owners-token") })
				for _, part := range []string{secret, secretHost, "hunter2", "db_owner", "neon.tech", "sslmode"} {
					if strings.Contains(rec.Body.String(), part) {
						t.Errorf("%s %s answered with %q in the body: %s", call.method, call.url, part, rec.Body.String())
					}
				}
				if rec.Code == http.StatusOK && call.method == http.MethodDelete {
					t.Errorf("%s %s reported success while the database was down", call.method, call.url)
				}
			}
		})
	}

	// And the same on the write path, where the message is carried in the
	// report rather than in a status.
	t.Setenv("GOSINT_HOSTED_WRITE", "1")
	t.Setenv("GOSINT_PUBLISH", "octocat")
	useStore(t, f, nil)
	report := finished("octocat")
	keepScan(context.Background(), report)
	for _, note := range notesOf(report, "hosted") {
		for _, part := range []string{secret, secretHost, "hunter2", "db_owner", "neon.tech"} {
			if strings.Contains(note, part) {
				t.Errorf("a remark the visitor reads carries %q: %q", part, note)
			}
		}
	}
}

// TestASaveThatCannotBePublishedIsStillSaved. The page carries noindex until
// a page is published, so a failed publish leaves things the safe way round.
func TestASaveThatCannotBePublishedIsStillSaved(t *testing.T) {
	quiet(t)
	t.Setenv("GOSINT_HOSTED_WRITE", "1")
	t.Setenv("GOSINT_PUBLISH", "octocat")
	f := newFakeDB()
	f.publishErr = errors.New("pgstore: the database answered 500")
	useStore(t, f, nil)

	report := finished("octocat")
	keepScan(context.Background(), report)
	if len(f.saved) != 1 {
		t.Fatalf("%d scan(s) stored, want the one that finished", len(f.saved))
	}
	notes := notesOf(report, "hosted")
	if len(notes) != 1 || !strings.Contains(notes[0], "noindex") {
		t.Errorf("the visitor is not told the page was not published: %v", notes)
	}
}

// TestThePageCannotWriteUnlessItIsTurnedOn is the gate that matters most
// here. A scan on this deployment runs a collector at a time and the page
// hands the report back between steps, so nothing on this side can tell a
// report a scan produced from one a visitor wrote. An address like /{login}
// reads as what this tool found, so the page may not fill it by default.
func TestThePageCannotWriteUnlessItIsTurnedOn(t *testing.T) {
	for _, tc := range []struct {
		name, hostedWrite string
		wantStored        int
	}{
		{"unset", "", 0},
		{"off", "0", 0},
		{"no", "no", 0},
		{"nonsense", "maybe", 0},
		{"on", "1", 1},
		{"true", "true", 1},
		{"yes, in capitals", "YES", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quiet(t)
			t.Setenv("GOSINT_PUBLISH", "octocat")
			t.Setenv("GOSINT_HOSTED_WRITE", tc.hostedWrite)
			fake := newFakeDB()
			useStore(t, fake, nil)
			report := finished("octocat")
			keepScan(context.Background(), report)
			if got := len(fake.saved); got != tc.wantStored {
				t.Fatalf("%d scan(s) stored, want %d", got, tc.wantStored)
			}
			if tc.wantStored == 0 {
				// The owner named this account and has a database, so the
				// report has to say why nothing was kept.
				said := strings.Join(notesOf(report, "hosted"), " ")
				if !strings.Contains(said, "gosint publish") {
					t.Errorf("nothing says why the scan was not kept: %v", report.Warnings)
				}
				if report.Gaps() != 0 {
					t.Errorf("not keeping a copy was recorded as a gap in the report itself")
				}
			}
		})
	}
}

// TestADeploymentWithNoDatabaseIsSilentWhicheverWayTheGateIsSet: an off
// switch is not news. A deployment with no database says nothing about
// storing to anybody, whatever else is configured.
func TestADeploymentWithNoDatabaseIsSilentWhicheverWayTheGateIsSet(t *testing.T) {
	for _, hostedWrite := range []string{"", "1"} {
		quiet(t)
		t.Setenv("GOSINT_PUBLISH", "octocat")
		t.Setenv("GOSINT_HOSTED_WRITE", hostedWrite)
		useStore(t, nil, pgstore.ErrNotConfigured)
		report := finished("octocat")
		keepScan(context.Background(), report)
		if len(report.Warnings) != 0 {
			t.Errorf("GOSINT_HOSTED_WRITE=%q: a deployment with no database said %v", hostedWrite, report.Warnings)
		}
	}
}

/* ------------------------------------------- which scans are kept here --- */

// TestListingTheScansKeptForAnAccount: a reader can open the newest scan and
// one whose number they already know. Without this they have no way to learn
// that number, so the older scans are there and unreachable, and the page
// shows one photograph with no sign that others exist.
func TestListingTheScansKeptForAnAccount(t *testing.T) {
	quiet(t)
	f := newFakeDB()
	now := time.Now().UTC()
	f.scans = []pgstore.ScanInfo{
		{ID: 9, Login: "octocat", CreatedAt: now, FinishedAt: now},
		{ID: 4, Login: "octocat", CreatedAt: now.Add(-48 * time.Hour)},
		{ID: 2, Login: "someone-else", CreatedAt: now},
	}
	useStore(t, f, nil)

	rec := askStored(http.MethodGet, "/api/stored?login=octocat&scans=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var out StoredScans
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("the answer is not the list: %s", rec.Body.String())
	}
	if out.Login != "octocat" || len(out.Scans) != 2 {
		t.Fatalf("list = %+v, want the two scans of this account", out)
	}
	if out.Scans[0].ID != 9 || out.Scans[1].ID != 4 {
		t.Errorf("ids = %d, %d, want the newest first", out.Scans[0].ID, out.Scans[1].ID)
	}
	// A listing must never carry a report: that is the whole reason the
	// counts are kept in their own columns.
	if strings.Contains(rec.Body.String(), `"repositories"`) || len(rec.Body.Bytes()) > 4096 {
		t.Errorf("the listing carries a report: %d bytes", len(rec.Body.Bytes()))
	}
	// A crawler must not index it, as with every other answer here.
	if rec.Header().Get("X-Robots-Tag") != "noindex" {
		t.Errorf("the listing may be indexed")
	}
}

// TestListingScansOfAnAccountWithNoneKept: an empty list is a true answer
// and must not read as a failure, whether the account has no scans or the
// deployment keeps nothing at all.
func TestListingScansOfAnAccountWithNoneKept(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T)
	}{
		{"an account with nothing kept", func(t *testing.T) { useStore(t, newFakeDB(), nil) }},
		{"a deployment that keeps nothing", func(t *testing.T) { useStore(t, nil, pgstore.ErrNotConfigured) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quiet(t)
			tc.setup(t)
			rec := askStored(http.MethodGet, "/api/stored?login=octocat&scans=1")
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			var out StoredScans
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("not the list: %s", rec.Body.String())
			}
			if out.Scans == nil {
				t.Errorf("the list is null rather than empty, which a reader cannot loop over")
			}
			if len(out.Scans) != 0 {
				t.Errorf("scans = %+v, want none", out.Scans)
			}
		})
	}
}

// TestListingScansWhenTheDatabaseIsDown: down is not the same as empty, and
// the difference must reach the reader without naming the database.
func TestListingScansWhenTheDatabaseIsDown(t *testing.T) {
	quiet(t)
	f := newFakeDB()
	f.listErr = errors.New("dial tcp: " + secretHost + ":5432: connect: connection refused")
	useStore(t, f, nil)
	rec := askStored(http.MethodGet, "/api/stored?login=octocat&scans=1")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503: %s", rec.Code, rec.Body.String())
	}
	for _, part := range []string{secret, secretHost, "hunter2", "neon.tech"} {
		if strings.Contains(rec.Body.String(), part) {
			t.Errorf("the answer carries %q: %s", part, rec.Body.String())
		}
	}
}

// TestListingScansRefusesANameThatCannotBeOne: the same check the rest of
// the route makes, so a listing is not a way around it.
func TestListingScansRefusesANameThatCannotBeOne(t *testing.T) {
	quiet(t)
	useStore(t, newFakeDB(), nil)
	for _, bad := range []string{"not a login", "a--b", "-x", "x/y", "'; DROP TABLE scans; --"} {
		rec := askStored(http.MethodGet, "/api/stored?login="+neturl.QueryEscape(bad)+"&scans=1")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("login %q gave status %d, want 400", bad, rec.Code)
		}
	}
}

/* ------------------------------------------- what may be held, and where --- */

// scansFixture gives the fixture a list of kept scans of the same account,
// so the ?scans=1 route can be asked about the same published page.
func scansFixture(t *testing.T, login string, published bool) *fakeDB {
	t.Helper()
	f := storedFixture(t, login, published)
	f.scans = []pgstore.ScanInfo{
		f.info,
		{ID: 4, Login: login, Published: published, CreatedAt: f.info.CreatedAt.Add(-48 * time.Hour)},
	}
	return f
}

// TestEveryHeaderOnEveryRoute is issue #45 written out. The difference
// between a public document and one nobody published has to be in the
// headers, not only in the robots meta, so every route is asked twice.
func TestEveryHeaderOnEveryRoute(t *testing.T) {
	for _, c := range []struct {
		name      string
		url       string
		published bool
		want      string
		etag      bool
	}{
		{"the newest scan of a published account", "/api/stored?login=octocat", true, "public, max-age=60, stale-while-revalidate=600", true},
		{"the newest scan of an account nobody published", "/api/stored?login=octocat", false, "no-store", false},
		{"one scan by its id, published", "/api/stored?login=octocat&id=7", true, "public, max-age=600", true},
		{"one scan by its id, unpublished", "/api/stored?login=octocat&id=7", false, "no-store", false},
		{"the scans kept of a published account", "/api/stored?login=octocat&scans=1", true, "public, max-age=60, stale-while-revalidate=600", false},
		{"the scans kept of an account nobody published", "/api/stored?login=octocat&scans=1", false, "no-store", false},
		{"the published listing", "/api/stored", true, "public, max-age=60, stale-while-revalidate=600", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			quiet(t)
			useStore(t, scansFixture(t, "octocat", c.published), nil)
			rec := askStored(http.MethodGet, c.url)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Cache-Control"); got != c.want {
				t.Errorf("Cache-Control = %q, want %q", got, c.want)
			}
			if got := rec.Header().Get("ETag"); (got != "") != c.etag {
				t.Errorf("ETag = %q, want one: %v", got, c.etag)
			}
			// A dossier at a stable address is not something a crawler
			// should index on its own initiative, published or not.
			if got := rec.Header().Get("X-Robots-Tag"); got != "noindex" {
				t.Errorf("X-Robots-Tag = %q, want noindex", got)
			}
			// Nothing here may vary on anything a visitor controls: it would
			// give nearly every request its own cache entry and undo the lot.
			if got := rec.Header().Get("Vary"); got != "" {
				t.Errorf("Vary = %q, want nothing", got)
			}
		})
	}
}

// TestNothingThatIsNotAnAnswerIsCached: a refusal, a 404 and a removal are
// no-store, so a mistake is never held at the edge.
func TestNothingThatIsNotAnAnswerIsCached(t *testing.T) {
	down := errors.New("pgstore: the database answered 500")

	for _, c := range []struct {
		name   string
		method string
		url    string
		setup  func(t *testing.T)
		want   int
	}{
		{"a login nothing is stored for", http.MethodGet, "/api/stored?login=octocat",
			func(t *testing.T) { f := newFakeDB(); f.readErr = pgstore.ErrNoRow; useStore(t, f, nil) }, http.StatusNotFound},
		{"a name that cannot be a login", http.MethodGet, "/api/stored?login=not--valid",
			func(t *testing.T) { useStore(t, newFakeDB(), nil) }, http.StatusBadRequest},
		{"an id that is not one", http.MethodGet, "/api/stored?login=octocat&id=seven",
			func(t *testing.T) { useStore(t, newFakeDB(), nil) }, http.StatusBadRequest},
		{"a database that is down", http.MethodGet, "/api/stored?login=octocat",
			func(t *testing.T) { f := newFakeDB(); f.readErr = down; useStore(t, f, nil) }, http.StatusServiceUnavailable},
		{"a listing that could not be read", http.MethodGet, "/api/stored",
			func(t *testing.T) { f := newFakeDB(); f.listErr = down; useStore(t, f, nil) }, http.StatusServiceUnavailable},
		{"the scans of an account, with the database down", http.MethodGet, "/api/stored?login=octocat&scans=1",
			func(t *testing.T) { f := newFakeDB(); f.listErr = down; useStore(t, f, nil) }, http.StatusServiceUnavailable},
		{"a method this route does not serve", http.MethodPut, "/api/stored?login=octocat",
			func(t *testing.T) { useStore(t, newFakeDB(), nil) }, http.StatusMethodNotAllowed},
		{"a removal that worked", http.MethodDelete, "/api/stored?login=octocat",
			func(t *testing.T) { useStore(t, storedFixture(t, "octocat", true), nil) }, http.StatusOK},
		{"a removal of an account that is not there", http.MethodDelete, "/api/stored?login=octocat",
			func(t *testing.T) { f := newFakeDB(); f.deleteErr = pgstore.ErrNoRow; useStore(t, f, nil) }, http.StatusNotFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			quiet(t)
			t.Setenv("GOSINT_ADMIN_TOKEN", "the-owners-token")
			c.setup(t)
			rec := askStored(c.method, c.url, func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer the-owners-token")
			})
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, c.want, rec.Body.String())
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			if got := rec.Header().Get("ETag"); got != "" {
				t.Errorf("ETag = %q, want none: there is nothing here to hold", got)
			}
			if got := rec.Header().Get("X-Robots-Tag"); got != "noindex" {
				t.Errorf("X-Robots-Tag = %q, want noindex", got)
			}
		})
	}
}

/* ------------------------------------------ a copy the reader already has --- */

// TestACopyThatIsStillCurrentCostsNoReport is the point of the whole thing:
// a 1.8 MB row is not read to tell a reader that what they hold is current.
func TestACopyThatIsStillCurrentCostsNoReport(t *testing.T) {
	quiet(t)
	f := storedFixture(t, "octocat", true)
	useStore(t, f, nil)

	first := askStored(http.MethodGet, "/api/stored?login=octocat")
	tag := first.Header().Get("ETag")
	if tag == "" {
		t.Fatal("the answer carries no ETag, so a reader has nothing to come back with")
	}
	if f.reads != 1 {
		t.Fatalf("the first read made %d reads of the report, want one", f.reads)
	}

	again := askStored(http.MethodGet, "/api/stored?login=octocat",
		func(r *http.Request) { r.Header.Set("If-None-Match", tag) })
	if again.Code != http.StatusNotModified {
		t.Fatalf("status = %d, want 304 (body: %s)", again.Code, again.Body.String())
	}
	if f.reads != 1 {
		t.Errorf("the report was read %d times, want the 304 to have read none of it", f.reads)
	}
	if f.heads != 1 {
		t.Errorf("%d heads were asked for, want the one that answered the 304", f.heads)
	}
	if again.Body.Len() != 0 {
		t.Errorf("the 304 carries a body of %d bytes", again.Body.Len())
	}
	// A 304 stands in for the answer it would have sent, so it carries the
	// same headers: a reader must not be told to stop caching by it.
	if got := again.Header().Get("Cache-Control"); got != "public, max-age=60, stale-while-revalidate=600" {
		t.Errorf("Cache-Control on the 304 = %q", got)
	}
	if got := again.Header().Get("ETag"); got != tag {
		t.Errorf("ETag on the 304 = %q, want %q", got, tag)
	}
	if got := again.Header().Get("X-Robots-Tag"); got != "noindex" {
		t.Errorf("X-Robots-Tag on the 304 = %q", got)
	}
	// And nothing is written down about a read that never reached a report.
	if len(f.marked) != 1 {
		t.Errorf("reads written down: %v, want only the one that sent a report", f.marked)
	}
}

func TestOneScanByItsIDIsAnsweredTheSameWay(t *testing.T) {
	quiet(t)
	f := storedFixture(t, "octocat", true)
	useStore(t, f, nil)

	first := askStored(http.MethodGet, "/api/stored?login=octocat&id=7")
	tag := first.Header().Get("ETag")
	again := askStored(http.MethodGet, "/api/stored?login=octocat&id=7",
		func(r *http.Request) { r.Header.Set("If-None-Match", tag) })
	if again.Code != http.StatusNotModified {
		t.Fatalf("status = %d, want 304", again.Code)
	}
	if got := again.Header().Get("Cache-Control"); got != "public, max-age=600" {
		t.Errorf("Cache-Control on the 304 = %q, want the long life a scan by its id has", got)
	}
	if f.reads != 1 {
		t.Errorf("the report was read %d times", f.reads)
	}
}

// TestATagThatDoesNotMatchGetsTheWholeScan covers a reader holding an older
// scan, a reader holding a copy from before the page was published, and a
// header that is not a list of tags at all. None of them is an error: the
// answer is simply the whole thing.
func TestATagThatDoesNotMatchGetsTheWholeScan(t *testing.T) {
	quiet(t)
	f := storedFixture(t, "octocat", true)
	useStore(t, f, nil)
	current := askStored(http.MethodGet, "/api/stored?login=octocat").Header().Get("ETag")

	for _, c := range []struct {
		name string
		tag  string
	}{
		{"a copy of an older scan", `"6-p-1765440000000000"`},
		{"a copy from before the page was published", `"7-u-1765440000000000"`},
		{"a copy from before the display name changed", `"7-p-1765430000000000"`},
		{"a tag somebody made up", `"nonsense"`},
		{"a tag that is not quoted", "7-p-1765440000000000"},
		{"an empty header value", "   "},
		{"a header that is not tags at all", "<<<>>>, ,,"},
		{"a tag with the wrong shape of weakness", `WW/` + current},
		{"a list of tags, none of them ours", `"a", W/"b", "c"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := f.reads
			rec := askStored(http.MethodGet, "/api/stored?login=octocat",
				func(r *http.Request) { r.Header.Set("If-None-Match", c.tag) })
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 and the whole scan (body: %s)", rec.Code, rec.Body.String())
			}
			if f.reads != before+1 {
				t.Errorf("the report was not read for a tag that does not match")
			}
			if rec.Header().Get("ETag") != current {
				t.Errorf("the answer carries %q, want the tag it is current at, %q", rec.Header().Get("ETag"), current)
			}
		})
	}
}

// TestACopyIsAcceptedHoweverACacheSpellsItBack. A cache may send the tag back
// weak, or send several, or ask about whatever is there.
func TestACopyIsAcceptedHoweverACacheSpellsItBack(t *testing.T) {
	quiet(t)
	f := storedFixture(t, "octocat", true)
	useStore(t, f, nil)
	tag := askStored(http.MethodGet, "/api/stored?login=octocat").Header().Get("ETag")

	for _, header := range []string{tag, "W/" + tag, `"other", ` + tag, tag + ` , "other"`, "*"} {
		rec := askStored(http.MethodGet, "/api/stored?login=octocat",
			func(r *http.Request) { r.Header.Set("If-None-Match", header) })
		if rec.Code != http.StatusNotModified {
			t.Errorf("If-None-Match %q gave %d, want 304", header, rec.Code)
		}
	}
}

// TestAnUnpublishedPageAnswersNoConditionalRequest. It is no-store, so a
// reader has no copy to hold, and it must never be told one is current.
func TestAnUnpublishedPageAnswersNoConditionalRequest(t *testing.T) {
	quiet(t)
	f := storedFixture(t, "octocat", false)
	useStore(t, f, nil)

	for _, header := range []string{`"7-u-1765440000000000"`, `"7-p-1765440000000000"`, "*"} {
		rec := askStored(http.MethodGet, "/api/stored?login=octocat",
			func(r *http.Request) { r.Header.Set("If-None-Match", header) })
		if rec.Code != http.StatusOK {
			t.Errorf("If-None-Match %q on an unpublished page gave %d, want the whole answer", header, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
		if got := rec.Header().Get("ETag"); got != "" {
			t.Errorf("an unpublished page handed out the tag %q", got)
		}
	}
}

// TestAConditionalRequestForSomethingThatIsNotThere: the 404 is the answer,
// and it says so in words rather than answering 304 about a copy of nothing.
func TestAConditionalRequestForSomethingThatIsNotThere(t *testing.T) {
	quiet(t)
	f := newFakeDB()
	f.readErr = pgstore.ErrNoRow
	useStore(t, f, nil)

	rec := askStored(http.MethodGet, "/api/stored?login=octocat",
		func(r *http.Request) { r.Header.Set("If-None-Match", `"7-p-1"`) })
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body: %s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

// TestAHeadThatFailsFallsBackToTheWholeAnswer. The cheap question is an
// optimisation, and one that cannot be made is not a failure the reader
// needs to hear about.
func TestAHeadThatFailsFallsBackToTheWholeAnswer(t *testing.T) {
	quiet(t)
	f := storedFixture(t, "octocat", true)
	f.headErr = errors.New("pgstore: the database answered 500")
	useStore(t, f, nil)

	rec := askStored(http.MethodGet, "/api/stored?login=octocat",
		func(r *http.Request) { r.Header.Set("If-None-Match", `"7-p-1765440000000000"`) })
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want the whole scan (body: %s)", rec.Code, rec.Body.String())
	}
	if f.reads != 1 {
		t.Errorf("the report was read %d times", f.reads)
	}
}

/* ------------------------------------------------- when a page was read --- */

func TestAReadIsWrittenDownAndA304IsNot(t *testing.T) {
	quiet(t)
	f := scansFixture(t, "octocat", true)
	useStore(t, f, nil)

	askStored(http.MethodGet, "/api/stored?login=octocat")
	askStored(http.MethodGet, "/api/stored?login=octocat&id=7")
	if len(f.marked) != 2 {
		t.Errorf("reads written down: %v, want both reads that sent a report", f.marked)
	}
	tag := askStored(http.MethodGet, "/api/stored?login=octocat").Header().Get("ETag")
	before := len(f.marked)
	askStored(http.MethodGet, "/api/stored?login=octocat",
		func(r *http.Request) { r.Header.Set("If-None-Match", tag) })
	if len(f.marked) != before {
		t.Errorf("a 304 was written down as a read: %v", f.marked)
	}
	// Listing the kept scans is not reading one either.
	askStored(http.MethodGet, "/api/stored?login=octocat&scans=1")
	askStored(http.MethodGet, "/api/stored")
	if len(f.marked) != before {
		t.Errorf("a listing was written down as a read of the account: %v", f.marked)
	}
}

func TestAnUnpublishedPageIsStillARead(t *testing.T) {
	quiet(t)
	f := storedFixture(t, "octocat", false)
	useStore(t, f, nil)
	askStored(http.MethodGet, "/api/stored?login=octocat")
	// Being unpublished is about who may link to it, not about whether
	// anybody opened it: the store orders what it would drop by both.
	if len(f.marked) != 1 {
		t.Errorf("reads written down: %v, want the one that was made", f.marked)
	}
}

/* --------------------------------------------------- a store that is full --- */

// TestAScanThatDoesNotFitIsSaidInWords. The full store is the one failure on
// this path somebody can do something about, and nothing was lost.
func TestAScanThatDoesNotFitIsSaidInWords(t *testing.T) {
	quiet(t)
	t.Setenv("GOSINT_HOSTED_WRITE", "1")
	t.Setenv("GOSINT_PUBLISH", "octocat")
	f := newFakeDB()
	f.saveErr = &pgstore.FullError{Held: 400 << 20, Ceiling: 384 << 20, Asked: 370362}
	useStore(t, f, nil)

	report := finished("octocat")
	keepScan(context.Background(), report)

	notes := notesOf(report, "hosted")
	if len(notes) != 1 {
		t.Fatalf("the report says %v", notes)
	}
	for _, want := range []string{"full", "Nothing was removed", "--prune", pgstore.EnvMaxMB} {
		if !strings.Contains(notes[0], want) {
			t.Errorf("the remark does not say %q: %q", want, notes[0])
		}
	}
	// A store that is full is not a gap in the report: nothing is missing
	// from what the scan collected.
	if report.Gaps() != 0 {
		t.Errorf("a scan that was not kept reads as having %d gap(s)", report.Gaps())
	}
	if f.published["octocat"] {
		t.Error("a scan that was not stored was published anyway")
	}
}

// TestNoConditionalPathLeaksTheCredential: the same rule as everywhere else,
// on the routes this change added.
func TestNoConditionalPathLeaksTheCredential(t *testing.T) {
	quiet(t)
	down := errors.New("pgstore: the database could not be reached: Post \"https://" + secretHost +
		"/sql\": dial tcp: lookup " + secretHost + ": no such host, using " + secret)
	f := storedFixture(t, "octocat", true)
	f.headErr, f.readErr, f.listErr = down, down, down
	useStore(t, f, nil)

	for _, url := range []string{
		"/api/stored?login=octocat",
		"/api/stored?login=octocat&id=7",
		"/api/stored?login=octocat&scans=1",
		"/api/stored",
	} {
		rec := askStored(http.MethodGet, url, func(r *http.Request) {
			r.Header.Set("If-None-Match", `"7-p-1765440000000000"`)
		})
		for _, part := range []string{secret, secretHost, "hunter2", "db_owner", "neon.tech", "sslmode"} {
			if strings.Contains(rec.Body.String(), part) {
				t.Errorf("%s answered with %q in the body: %s", url, part, rec.Body.String())
			}
			for _, values := range rec.Header() {
				for _, v := range values {
					if strings.Contains(v, part) {
						t.Errorf("%s answered with %q in a header: %q", url, part, v)
					}
				}
			}
		}
	}
}
