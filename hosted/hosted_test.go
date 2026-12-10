package hosted

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestValidTarget(t *testing.T) {
	good := []string{"octocat", "a", "a-b", "sondt99", "A1-b2"}
	bad := []string{"", "-lead", "trail-", "doub--le", "has space", "has/slash",
		"has@at", "thisloginisfarmorethanthirtyninecharacterslong"}
	for _, s := range good {
		if !ValidTarget(s) {
			t.Errorf("ValidTarget(%q) = false, want true", s)
		}
	}
	for _, s := range bad {
		if ValidTarget(s) {
			t.Errorf("ValidTarget(%q) = true, want false", s)
		}
	}
}

// TestScanRejectsBadRequests checks the cheap refusals happen before any
// GitHub quota is spent.
func TestScanRejectsBadRequests(t *testing.T) {
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "GOSINT_TOKEN"} {
		t.Setenv(k, "")
	}
	cases := []struct {
		name   string
		method string
		url    string
		want   int
	}{
		{"bad method", http.MethodDelete, "/api/scan?target=octocat", http.StatusMethodNotAllowed},
		{"missing target", http.MethodPost, "/api/scan", http.StatusBadRequest},
		{"malformed target", http.MethodPost, "/api/scan?target=not--valid", http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			Scan(rec, httptest.NewRequest(c.method, c.url, nil))
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, c.want, rec.Body.String())
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("a response carrying reconnaissance data must not be cacheable")
			}
		})
	}
}

func TestMetaDeclaresHostedMode(t *testing.T) {
	rec := httptest.NewRecorder()
	Meta(rec, httptest.NewRequest(http.MethodGet, "/api/meta", nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("meta is not JSON: %v", err)
	}
	if body["mode"] != "hosted" {
		t.Errorf("mode = %v, want hosted: the front end branches on this", body["mode"])
	}
	if body["deep"] != false {
		t.Errorf("hosted mode must declare deep = false")
	}
	if body["anonymous_ok"] != true {
		t.Errorf("hosted mode must declare that it runs without a token: the front end tells the visitor so")
	}
}

// TestAnonymousPlanFitsTheBudget pins the reason the anonymous plan exists.
// GitHub allows an anonymous caller 60 core requests an hour, so every cap
// that maps to one request each has to stay small enough to leave room for the
// profile, the repository page and the organization list.
func TestAnonymousPlanFitsTheBudget(t *testing.T) {
	o := AnonymousOptions().Collect
	if o.Deep || o.Pivot || o.FetchLanguages || o.OrgRepos {
		t.Errorf("the anonymous plan must not enable collectors that spend one request per item: %+v", o)
	}
	perItem := o.AdvisoryDetailCap + o.CommitRepos + o.ContributorRepos +
		o.StargazerRepos*o.StargazerPages + o.FollowPages*2
	if perItem > 30 {
		t.Errorf("per item request caps add up to %d, which leaves too little of the 60 an hour for everything else", perItem)
	}
	if o.AdvisoryDetailCap == 0 {
		t.Errorf("an uncapped advisory fetch costs one request per advisory, and a prolific account has dozens")
	}
}

// TestScanLive hits the real API. It is skipped unless a token is present,
// because a test that silently needs credentials is a test that silently
// stops testing anything.
func TestScanLive(t *testing.T) {
	if os.Getenv("GOSINT_LIVE_TEST") == "" {
		t.Skip("set GOSINT_LIVE_TEST=1 and a GitHub token to run the live hosted scan test")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/scan?target=sondt99", nil)
	Scan(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var env Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("response is not an Envelope: %v", err)
	}
	if env.Mode != "hosted" {
		t.Errorf("mode = %q, want hosted", env.Mode)
	}
	if env.Report.Profile == nil || env.Report.Profile.Login == "" {
		t.Fatal("hosted scan returned no profile")
	}
	if len(env.Report.Repos) == 0 {
		t.Error("hosted scan returned no repositories")
	}
	var saidBounded bool
	for _, w := range env.Report.Warnings {
		if w.Collector == "hosted" {
			saidBounded = true
		}
	}
	if !saidBounded {
		t.Error("a bounded hosted scan must warn that it was bounded")
	}
	t.Logf("live hosted scan: %d repos, %d orgs, %d relations, %d warnings",
		len(env.Report.Repos), len(env.Report.Orgs), len(env.Report.Relations), len(env.Report.Warnings))
}
