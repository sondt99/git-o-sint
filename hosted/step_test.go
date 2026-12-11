package hosted

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/scan"
)

func postStep(t *testing.T, url string, report *model.Report) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	if report != nil {
		if err := json.NewEncoder(&body).Encode(map[string]any{"report": report}); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	Step(rec, httptest.NewRequest(http.MethodPost, url, &body))
	return rec
}

// TestStepRefusesBadRequests covers the refusals that must happen before any
// GitHub request is made.
func TestStepRefusesBadRequests(t *testing.T) {
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "GOSINT_TOKEN"} {
		t.Setenv(k, "")
	}
	other := &model.Report{Target: "someone-else"}
	cases := []struct {
		name   string
		url    string
		report *model.Report
		want   int
	}{
		{"malformed target", "/api/step?target=not--valid&collector=profile", nil, http.StatusBadRequest},
		{"unknown collector", "/api/step?target=octocat&collector=nope", nil, http.StatusBadRequest},
		{"later step with no report", "/api/step?target=octocat&collector=repos", nil, http.StatusBadRequest},
		{"report for another account", "/api/step?target=octocat&collector=repos", other, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := postStep(t, c.url, c.report)
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, c.want, rec.Body.String())
			}
		})
	}

	rec := httptest.NewRecorder()
	Step(rec, httptest.NewRequest(http.MethodGet, "/api/step?target=octocat&collector=profile", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", rec.Code)
	}
}

// TestCleanDropsWhatCouldSteerARequest is the confused deputy guard.
//
// Collectors build request paths from repository names and logins held in the
// report. A step is handed its report by the client, and when the deployment
// has its own token those requests carry it. A name such as "../../user" would
// turn "list this repository's contributors" into a request for something
// else entirely, made with the deployment's credential.
func TestCleanDropsWhatCouldSteerARequest(t *testing.T) {
	sha := strings.Repeat("a", 40)
	rep := &model.Report{
		Target:  "octocat",
		Profile: &model.Profile{Login: "octocat"},
		Repos: []model.Repo{
			{FullName: "octocat/Hello-World"},
			{FullName: "../../user"},
			{FullName: "octocat/.."},
			{FullName: "octocat/repo?x=1"},
			{FullName: "octocat/repo/extra"},
			{FullName: "octocat/secret", Private: true},
		},
		RepoContribs: []model.RepoContribution{{Repo: "acme-corp/tool"}, {Repo: "acme corp/tool"}},
		Orgs:         []model.Org{{Login: "acme-corp"}, {Login: "acme/../x"}},
		Commits: []model.Commit{
			{Repo: "octocat/Hello-World", SHA: sha},
			{Repo: "octocat/Hello-World", SHA: "not-a-hash"},
			{Repo: "octocat/%2e%2e", SHA: sha},
		},
		PRs:      []model.PullRequest{{Repo: "octocat/Hello-World"}, {Repo: "x"}},
		Releases: []model.Release{{Repo: "octocat/Hello-World"}, {Repo: "/etc/passwd"}},
		Starred:  []model.Star{{Repo: "acme-corp/tool", Owner: "acme-corp"}, {Repo: "acme-corp/tool", Owner: "a b"}},
	}
	dropped := Clean(rep)

	if len(rep.Repos) != 1 || rep.Repos[0].FullName != "octocat/Hello-World" {
		t.Errorf("repos after cleaning: %+v", rep.Repos)
	}
	if len(rep.RepoContribs) != 1 || len(rep.Orgs) != 1 || len(rep.Commits) != 1 ||
		len(rep.PRs) != 1 || len(rep.Releases) != 1 || len(rep.Starred) != 1 {
		t.Errorf("a malformed record survived: contribs=%d orgs=%d commits=%d prs=%d releases=%d starred=%d",
			len(rep.RepoContribs), len(rep.Orgs), len(rep.Commits), len(rep.PRs), len(rep.Releases), len(rep.Starred))
	}
	if rep.Profile == nil {
		t.Error("a profile that matches the target must be kept")
	}
	if want := 5 + 1 + 1 + 2 + 1 + 1 + 1; dropped != want {
		t.Errorf("dropped = %d, want %d", dropped, want)
	}

	// A profile for a different login is not this account's profile.
	swapped := &model.Report{Target: "octocat", Profile: &model.Profile{Login: "someone-else"}}
	Clean(swapped)
	if swapped.Profile != nil {
		t.Error("a profile whose login is not the target must be dropped")
	}
}

func TestMetaAnnouncesSteps(t *testing.T) {
	rec := httptest.NewRecorder()
	Meta(rec, httptest.NewRequest(http.MethodGet, "/api/meta", nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["steps"] != true {
		t.Error("the page only runs a scan step by step when meta says the server can")
	}
}

// TestStepsLive walks a whole scan one step at a time against the real API,
// exactly as the page does. Skipped without GOSINT_LIVE_TEST.
func TestStepsLive(t *testing.T) {
	if os.Getenv("GOSINT_LIVE_TEST") == "" {
		t.Skip("set GOSINT_LIVE_TEST=1 and a GitHub token to run the live step test")
	}
	const target = "octocat"
	var report *model.Report
	names := scan.Names()
	for i, name := range names {
		rec := postStep(t, "/api/step?target="+target+"&collector="+name, report)
		if rec.Code != http.StatusOK {
			t.Fatalf("step %s: status %d, body %s", name, rec.Code, rec.Body.String())
		}
		var res StepResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("step %s: %v", name, err)
		}
		wantNext := ""
		if i+1 < len(names) {
			wantNext = names[i+1]
		}
		if res.Next != wantNext {
			t.Errorf("step %s: next = %q, want %q", name, res.Next, wantNext)
		}
		report = &res.Report
		t.Logf("%-10s %5d ms  repos=%d commits=%d relations=%d warnings=%d", name, res.TookMS,
			len(report.Repos), len(report.Commits), len(report.Relations), len(report.Warnings))
	}
	if report.Profile == nil || len(report.Repos) == 0 {
		t.Fatal("the stepped scan lost the profile or the repositories along the way")
	}
	bounded := 0
	for _, w := range report.Warnings {
		if w.Collector == "hosted" && w.Message == boundedNotice {
			bounded++
		}
	}
	if bounded != 1 {
		t.Errorf("the bounded notice appears %d times across the whole scan, want exactly 1", bounded)
	}
	// Every collector ran, one per step, so none may be reported as left out.
	// The first version of stepping told the reader eleven collectors had
	// not run, and this test passed anyway because it never looked.
	seen := map[string]int{}
	for _, w := range report.Warnings {
		if strings.Contains(w.Message, "not run in this scan") {
			t.Errorf("collector %q is reported as not run, but every collector ran: %q", w.Collector, w.Message)
		}
		seen[w.Collector+"|"+w.Message]++
	}
	for key, n := range seen {
		if n > 1 {
			t.Errorf("the same gap is recorded %d times: %q", n, key)
		}
	}
}

// gzipped compresses a body the way the page does before posting it.
func gzipped(t *testing.T, plain []byte) *bytes.Buffer {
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

// TestStepReadsACompressedReport proves a gzipped report is inflated and
// understood, without running a collector: the report names a different
// account, and that refusal can only come from having read it.
func TestStepReadsACompressedReport(t *testing.T) {
	doc, err := json.Marshal(map[string]any{"report": model.Report{Target: "someone-else"}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/step?target=octocat&collector=orgs", gzipped(t, doc))
	req.Header.Set("Content-Encoding", "gzip")
	rec := httptest.NewRecorder()
	Step(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "different account") {
		t.Fatalf("the compressed report was not read: status %d, body %s", rec.Code, rec.Body.String())
	}
}

// TestStepRefusesAReportThatInflatesTooFar posts a body that is small on the
// wire and enormous once inflated. It has to be refused on its inflated size,
// and the answer has to say what to do instead, because retrying cannot help.
func TestStepRefusesAReportThatInflatesTooFar(t *testing.T) {
	var doc bytes.Buffer
	doc.WriteString(`{"report":{"target":"octocat","tool":"`)
	doc.Write(bytes.Repeat([]byte("a"), maxStepReport+1024))
	doc.WriteString(`"}}`)
	body := gzipped(t, doc.Bytes())
	if body.Len() > maxStepWire/8 {
		t.Fatalf("the fixture should be small on the wire, it is %d bytes", body.Len())
	}
	req := httptest.NewRequest(http.MethodPost, "/api/step?target=octocat&collector=orgs", body)
	req.Header.Set("Content-Encoding", "gzip")
	rec := httptest.NewRecorder()
	Step(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "command line") {
		t.Errorf("the refusal does not say what to do instead: %s", rec.Body.String())
	}
}
