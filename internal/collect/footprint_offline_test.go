package collect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

func pagesPath(repo string) string       { return "/repos/" + repo + "/pages" }
func deploymentsPath(repo string) string { return "/repos/" + repo + "/deployments" }
func statusesPath(repo string, id int) string {
	return fmt.Sprintf("/repos/%s/deployments/%d/statuses", repo, id)
}

// pagesFixture is a repository's Pages record as GitHub returns it to a
// token, measured: a project site under github.io with no custom domain.
// over replaces or adds fields.
func pagesFixture(t testing.TB, over map[string]any) string {
	rec := map[string]any{
		"url":                          "https://api.github.com/repos/target/app/pages",
		"status":                       "built",
		"cname":                        nil,
		"custom_404":                   false,
		"html_url":                     "https://target.github.io/app/",
		"build_type":                   "legacy",
		"source":                       map[string]any{"branch": "gh-pages", "path": "/"},
		"public":                       true,
		"protected_domain_state":       nil,
		"pending_domain_unverified_at": nil,
		"https_enforced":               true,
	}
	for k, v := range over {
		rec[k] = v
	}
	return toJSON(t, rec)
}

// deploymentFixture is one entry of a repository's deployment list, as
// measured. The two environment flags are false, as they were on every row
// read, a hosting app's production ones included.
func deploymentFixture(id int, environment, by, kind, at string) map[string]any {
	return map[string]any{
		"id": id, "sha": "0123456789abcdef0123456789abcdef01234567", "ref": "feature/secret-branch", "task": "deploy",
		"environment": environment, "original_environment": environment,
		"created_at": at, "updated_at": at,
		"creator":               map[string]any{"login": by, "type": kind},
		"transient_environment": false, "production_environment": false,
		"payload": map[string]any{}, "description": nil,
	}
}

// statusFixture is one status of a deployment.
func statusFixture(state, environmentURL, targetURL string) map[string]any {
	return map[string]any{
		"id": 1, "state": state, "environment": "",
		"environment_url": environmentURL, "target_url": targetURL, "log_url": targetURL,
		"description": "", "created_at": "2026-11-05T10:01:00Z",
	}
}

func footprintNoSite(gh *fakeGitHub, repos ...string) {
	for _, repo := range repos {
		gh.rest(pagesPath(repo)).reply(http.StatusNotFound, `{"message":"Not Found","status":"404"}`)
	}
}

func footprintNoDeployments(gh *fakeGitHub, repos ...string) {
	for _, repo := range repos {
		gh.rest(deploymentsPath(repo)).reply(http.StatusOK, `[]`)
	}
}

// footprintPlainSite gives repositories a site under github.io and no
// deployment: something to count, and nothing to record.
func footprintPlainSite(t testing.TB, gh *fakeGitHub, repos ...string) {
	for _, repo := range repos {
		gh.rest(pagesPath(repo)).reply(http.StatusOK, pagesFixture(t, nil))
	}
	footprintNoDeployments(gh, repos...)
}

// footprintTask is a scan with a token in which the repository list was read.
func footprintTask(t *testing.T, gh *fakeGitHub, repos ...model.Repo) *Task {
	t.Helper()
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.Ran(Repos{}.Name())
	task.SetRepos(repos)
	return task
}

// deploymentsBy indexes the rows by "repository environment".
func deploymentsBy(report model.Report) map[string]model.Deployment {
	out := make(map[string]model.Deployment, len(report.Deployments))
	for _, d := range report.Deployments {
		out[d.Repo+" "+d.Environment] = d
	}
	return out
}

// onlyGitHubWasAsked fails the test when a request went anywhere but the
// API. An address read out of a record is recorded, never opened.
func onlyGitHubWasAsked(t *testing.T, gh *fakeGitHub, out *fakeOutside) {
	t.Helper()
	for _, r := range gh.requests() {
		if r.URL.Host != fakeAPIHost {
			t.Errorf("a request was made to %s", r.URL)
		}
	}
	if out.total() != 0 {
		t.Errorf("%d request(s) left for something that is not GitHub", out.total())
	}
}

// TestFootprintCustomDomainBecomesAWebsite: the name a Pages site is served
// at is a place the account publishes at, and goes with the other links it
// declares.
func TestFootprintCustomDomainBecomesAWebsite(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(pagesPath("target/app")).reply(http.StatusOK, pagesFixture(t, map[string]any{
		"cname": "WWW.Example.com", "html_url": "https://www.example.com/",
		"https_certificate": map[string]any{"state": "approved", "description": "The certificate has been approved.",
			"domains": []string{"www.example.com"}, "expires_at": "2027-02-18"},
	}))
	footprintNoDeployments(gh, "target/app")
	out := newFakeOutside(t)

	task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
	out.attach(task)
	if err := runCollector(task, Footprint{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Presence) != 1 {
		t.Fatalf("rows = %+v, want the one site", report.Presence)
	}
	p := report.Presence[0]
	if p.Platform != "website" || p.Handle != "example.com" || p.URL != "https://www.example.com/" {
		t.Errorf("row = %+v", p)
	}
	if p.Basis != model.BasisDeclared || p.Via != "pages of target/app" || p.Prov.Confidence != model.Verified {
		t.Errorf("recorded as %q via %q, %q", p.Basis, p.Via, p.Prov.Confidence)
	}
	if p.Detail != "custom domain of the GitHub Pages site of target/app" {
		t.Errorf("detail = %q", p.Detail)
	}
	for _, want := range []string{"GitHub serves the site at that name", "approved certificate", "was not opened"} {
		if !strings.Contains(p.Prov.Note, want) {
			t.Errorf("the note does not say %q: %q", want, p.Prov.Note)
		}
	}
	for label, want := range map[string]int{
		"Repositories with a Pages site":        1,
		"Custom domains served by GitHub Pages": 1,
		"Deployment environments":               0,
	} {
		if s, ok := statOf(report, label); !ok || s.Value != want {
			t.Errorf("%s = %+v (found %v), want %d", label, s, ok, want)
		}
	}
	if s, _ := statOf(report, "Repositories with a Pages site"); !strings.Contains(s.Note, "target/app") {
		t.Errorf("the counter does not name the repository: %q", s.Note)
	}
	if w := warningsOf(report, "footprint"); len(w) != 0 {
		t.Errorf("everything was read, but something was said: %v", w)
	}
	if got, want := requestPaths(gh), []string{pagesPath("target/app"), deploymentsPath("target/app")}; !reflect.DeepEqual(got, want) {
		t.Errorf("asked for %v, want %v", got, want)
	}
	onlyGitHubWasAsked(t, gh, out)
}

// TestFootprintVerifiedDomainIsAProof: a domain GitHub marks as verified is
// one the account proved it controls, which is more than a setting.
func TestFootprintVerifiedDomainIsAProof(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(pagesPath("target/app")).reply(http.StatusOK, pagesFixture(t, map[string]any{
		"cname": "example.com", "html_url": "http://example.com/", "protected_domain_state": "verified",
	}))
	footprintNoDeployments(gh, "target/app")
	task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
	if err := runCollector(task, Footprint{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	p := presenceBy(task.Report())["website example.com"]
	if p.Basis != model.BasisProof || !strings.Contains(p.Detail, "verified with GitHub by the account") {
		t.Errorf("a verified domain is recorded as %q: %q", p.Basis, p.Detail)
	}
	if !strings.Contains(p.Prov.Note, "GitHub made that check, this tool did not") {
		t.Errorf("the note does not say who checked: %q", p.Prov.Note)
	}
	if p.URL != "http://example.com/" {
		t.Errorf("address = %q, want the one GitHub gives for the site", p.URL)
	}
}

// TestFootprintRowIsOneWithWhatTheAccountDeclares: the declared collector
// files a link to the same site under the same name, so that the two are one
// row in the report whichever of them ran first.
func TestFootprintRowIsOneWithWhatTheAccountDeclares(t *testing.T) {
	declared := func() model.Presence {
		return classifyLink("https://www.example.com/about").presence("homepage of target/app",
			Prov("GET /users/target/repos", model.Verified, "the homepage field of the repository"))
	}
	run := func(t *testing.T, state any, before bool) model.Presence {
		t.Helper()
		gh := newFakeGitHub(t)
		gh.rest(pagesPath("target/app")).reply(http.StatusOK, pagesFixture(t, map[string]any{
			"cname": "example.com", "html_url": "https://example.com/", "protected_domain_state": state,
		}))
		footprintNoDeployments(gh, "target/app")
		task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
		if before {
			task.AddPresence(declared())
		}
		if err := runCollector(task, Footprint{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if !before {
			task.AddPresence(declared())
		}
		report := task.Report()
		if len(report.Presence) != 1 {
			t.Fatalf("rows = %+v, want one for the one site", report.Presence)
		}
		return report.Presence[0]
	}

	t.Run("declared first", func(t *testing.T) {
		p := run(t, nil, true)
		// The row that was there stays, and learns what the Pages record said.
		if p.Via != "homepage of target/app" || p.URL != "https://www.example.com/about" {
			t.Errorf("row = %+v", p)
		}
		if p.Detail != "custom domain of the GitHub Pages site of target/app" {
			t.Errorf("what the Pages record said was lost in the merge: %q", p.Detail)
		}
	})
	t.Run("pages first", func(t *testing.T) {
		if p := run(t, nil, false); p.Via != "pages of target/app" || p.Handle != "example.com" {
			t.Errorf("row = %+v", p)
		}
	})
	t.Run("a proof outranks a link", func(t *testing.T) {
		if p := run(t, "verified", true); p.Basis != model.BasisProof || p.Via != "pages of target/app" {
			t.Errorf("row = %+v, want the verified domain to be the row kept", p)
		}
	})

	// The two collectors have to agree on the name a site is filed under.
	for _, host := range []string{"example.com", "www.example.com", "WWW.Example.COM.", "blog.example.co.uk", "xn--bcher-kva.example"} {
		handle, ok := footprintDomainName(host)
		if want := classifyLink("https://" + host).handle; !ok || handle != want {
			t.Errorf("%q is filed as %q (ok %v) here and as %q by the declared collector", host, handle, ok, want)
		}
	}
}

// TestFootprintSiteWithoutADomainOfItsOwn: a site under github.io is counted
// and is not a place elsewhere. A project site served under the domain of
// the account's own site says what that domain is.
func TestFootprintSiteWithoutADomainOfItsOwn(t *testing.T) {
	t.Run("under github.io", func(t *testing.T) {
		gh := newFakeGitHub(t)
		footprintPlainSite(t, gh, "target/app")
		task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
		if err := runCollector(task, Footprint{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if len(report.Presence) != 0 {
			t.Errorf("rows = %+v, want none: the site is at GitHub's own name", report.Presence)
		}
		if s, ok := statOf(report, "Repositories with a Pages site"); !ok || s.Value != 1 || !strings.Contains(s.Note, "target/app") {
			t.Errorf("counter = %+v (found %v)", s, ok)
		}
		if s, ok := statOf(report, "Custom domains served by GitHub Pages"); !ok || s.Value != 0 {
			t.Errorf("counter = %+v (found %v), want a measured zero", s, ok)
		}
		if w := warningsOf(report, "footprint"); len(w) != 0 {
			t.Errorf("warnings = %v", w)
		}
	})
	t.Run("under the domain of the account's own site", func(t *testing.T) {
		gh := newFakeGitHub(t)
		for _, repo := range []string{"target/app", "target/lib"} {
			_, name, _ := strings.Cut(repo, "/")
			gh.rest(pagesPath(repo)).reply(http.StatusOK, pagesFixture(t, map[string]any{"html_url": "http://example.org/" + name + "/"}))
		}
		footprintNoDeployments(gh, "target/app", "target/lib")
		task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-02T10:00:00Z"), ownedRepo("target/lib", "2026-11-01T10:00:00Z"))
		if err := runCollector(task, Footprint{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if len(report.Presence) != 1 {
			t.Fatalf("rows = %+v, want one row for the one domain", report.Presence)
		}
		p := report.Presence[0]
		if p.Handle != "example.org" || p.Via != "pages of target/app" || p.URL != "http://example.org/app/" || p.Basis != model.BasisDeclared {
			t.Errorf("row = %+v", p)
		}
		if !strings.Contains(p.Detail, "2 of the account's repositories are served under it") || !strings.Contains(p.Prov.Note, "not under github.io") {
			t.Errorf("detail = %q, note = %q", p.Detail, p.Prov.Note)
		}
		if s, _ := statOf(report, "Custom domains served by GitHub Pages"); s.Value != 1 {
			t.Errorf("custom domains = %d, want 1", s.Value)
		}
	})
	t.Run("the repository that names the domain is the one the row is filed under", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest(pagesPath("target/app")).reply(http.StatusOK, pagesFixture(t, map[string]any{"html_url": "https://example.org/app/"}))
		gh.rest(pagesPath("target/landing")).reply(http.StatusOK, pagesFixture(t, map[string]any{"cname": "example.org", "html_url": "https://example.org/"}))
		footprintNoDeployments(gh, "target/app", "target/landing")
		// The one that only sits under the domain is asked first, being the
		// more recently pushed. The row still goes to the one that names it.
		task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-02T10:00:00Z"), ownedRepo("target/landing", "2026-11-01T10:00:00Z"))
		if err := runCollector(task, Footprint{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if got, want := requestPaths(gh)[0], pagesPath("target/app"); got != want {
			t.Fatalf("the first repository asked was %s, want %s", got, want)
		}
		report := task.Report()
		if len(report.Presence) != 1 {
			t.Fatalf("rows = %+v, want one row for the one domain", report.Presence)
		}
		p := report.Presence[0]
		if p.Via != "pages of target/landing" || p.URL != "https://example.org/" ||
			!strings.Contains(p.Detail, "custom domain of the GitHub Pages site of target/landing; 2 of the account's repositories are served under it") {
			t.Errorf("row = %+v", p)
		}
	})
}

// TestFootprintNamesThatAreNotASiteOfTheAccounts: a custom domain is whatever
// was typed into the repository's settings. What cannot be a site of the
// account's own is not recorded as one, and is said not to have been.
func TestFootprintNamesThatAreNotASiteOfTheAccounts(t *testing.T) {
	for name, cname := range map[string]string{
		"an address":              "192.0.2.10",
		"an address, version 6":   "2001:db8::1",
		"numbers and dots":        "999.888.777.666",
		"one word":                "localhost",
		"words":                   "not a host",
		"a web address":           "https://example.com/path",
		"a name and a path":       "example.com/path",
		"markup":                  "<script>alert(1)</script>.example.com",
		"GitHub's own":            "target.github.io",
		"GitHub itself":           "gist.github.com",
		"a service's own name":    "twitter.com",
		"an account on a service": "target.substack.com",
		"somebody's mailbox":      "user@example.com",
		"far too long":            strings.Repeat("a", 250) + ".example.com",
	} {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(pagesPath("target/app")).reply(http.StatusOK, pagesFixture(t, map[string]any{"cname": cname, "html_url": "http://" + cname + "/"}))
			footprintNoDeployments(gh, "target/app")
			task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
			if err := runCollector(task, Footprint{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if len(report.Presence) != 0 {
				t.Errorf("%q was recorded as a site of the account's: %+v", cname, report.Presence)
			}
			if gaps := gapsOf(report, "footprint"); len(gaps) != 1 || !strings.Contains(gaps[0], "the Pages record of target/app names a custom domain that could not be taken for a site of the account's") {
				t.Errorf("gaps = %v", gaps)
			}
			// The site is still a site, and what it claimed is not repeated.
			if s, _ := statOf(report, "Repositories with a Pages site"); s.Value != 1 {
				t.Errorf("sites = %d, want 1", s.Value)
			}
			if s, _ := statOf(report, "Custom domains served by GitHub Pages"); s.Value != 0 {
				t.Errorf("custom domains = %d, want 0", s.Value)
			}
			if strings.Contains(reportText(t, report), "alert(1)") {
				t.Error("what the record claimed was copied into the report")
			}
		})
	}
	// An empty name is no name: the site is where GitHub says it is.
	t.Run("empty", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest(pagesPath("target/app")).reply(http.StatusOK, pagesFixture(t, map[string]any{"cname": "  "}))
		footprintNoDeployments(gh, "target/app")
		task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
		if err := runCollector(task, Footprint{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if report := task.Report(); len(report.Presence) != 0 || len(warningsOf(report, "footprint")) != 0 {
			t.Errorf("rows = %+v, warnings = %v", report.Presence, report.Warnings)
		}
	})
}

// TestFootprintWhatIsNotPublicStaysOut: a token can be shown a repository or
// a site the public is not. Neither is asked about or recorded.
func TestFootprintWhatIsNotPublicStaysOut(t *testing.T) {
	t.Run("a private repository in the list", func(t *testing.T) {
		gh := newFakeGitHub(t)
		footprintPlainSite(t, gh, "target/app")
		private := ownedRepo("target/secret-plans", "2026-12-01T10:00:00Z")
		private.Private = true
		task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
		// A saved report is taken as it is, which is the one way a private
		// repository can be in the list at all.
		task.Restore(model.Report{Repos: []model.Repo{private, ownedRepo("target/app", "2026-11-01T10:00:00Z")}})
		task.Ran(Repos{}.Name())
		if err := runCollector(task, Footprint{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		// No route exists for it: a request would have failed the test.
		if got, want := requestPaths(gh), []string{pagesPath("target/app"), deploymentsPath("target/app")}; !reflect.DeepEqual(got, want) {
			t.Errorf("asked for %v, want %v", got, want)
		}
		if !hasWithheld(report, "footprint", "1 private repository/repositories were not asked") {
			t.Errorf("the private repository was passed over without a word: %v", report.Warnings)
		}
		for _, w := range warningsOf(report, "footprint") {
			if strings.Contains(w, "secret-plans") {
				t.Errorf("a warning names the private repository: %q", w)
			}
		}
	})
	for name, record := range map[string]string{
		"a site only those with access can open": pagesFixture(t, map[string]any{"cname": "internal.example.com", "html_url": "https://internal.example.com/", "public": false}),
		"a record that does not say":             `{"status":"built","cname":"internal.example.com","html_url":"https://internal.example.com/"}`,
	} {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(pagesPath("target/app")).reply(http.StatusOK, record)
			footprintPlainSite(t, gh, "target/lib")
			footprintNoDeployments(gh, "target/app")
			task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-02T10:00:00Z"), ownedRepo("target/lib", "2026-11-01T10:00:00Z"))
			if err := runCollector(task, Footprint{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if strings.Contains(reportText(t, report), "internal.example.com") {
				t.Error("the domain of a site that is not public is in the report")
			}
			if !hasWithheld(report, "footprint", "the Pages site of 1 repository/repositories was left out") {
				t.Errorf("the site was dropped without a word: %v", report.Warnings)
			}
			if s, ok := statOf(report, "Repositories with a Pages site"); !ok || s.Value != 1 || !strings.Contains(s.Note, "of the 2 repositories asked") {
				t.Errorf("counter = %+v (found %v), want the one public site of the two asked", s, ok)
			}
			if len(gapsOf(report, "footprint")) != 0 {
				t.Errorf("gaps = %v", gapsOf(report, "footprint"))
			}
		})
	}
}

// TestFootprintNoSiteAtAllIsCheckedAgainstAKnownOne: GitHub answers 404 both
// for a repository with no site and for a caller it does not show Pages
// records to. When not one record came back, a repository known to have a
// site is asked, so that a token's blindness is never counted as a zero.
func TestFootprintNoSiteAtAllIsCheckedAgainstAKnownOne(t *testing.T) {
	cases := map[string]struct {
		control fakeReply
		gap     string
		counted bool
	}{
		"the token reads Pages records": {fakeReply{Status: http.StatusOK, Body: `{"status":"built","cname":null,"html_url":"http://octocat.github.io/","public":true}`}, "", true},
		"the token is not shown them":   {fakeReply{Status: http.StatusNotFound, Body: `{"message":"Not Found"}`}, "this token is not shown Pages records", false},
		"the check itself fails":        {fakeReply{Status: http.StatusInternalServerError, Body: `{"message":"Server Error"}`}, "could not be checked", false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			footprintNoSite(gh, "target/app", "target/lib")
			footprintNoDeployments(gh, "target/app", "target/lib")
			gh.rest(footprintControl).replyFunc(func(fakeRequest) fakeReply { return c.control })
			task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-02T10:00:00Z"), ownedRepo("target/lib", "2026-11-01T10:00:00Z"))
			if err := runCollector(task, Footprint{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			gaps := gapsOf(report, "footprint")
			switch {
			case c.gap == "" && len(gaps) != 0:
				t.Errorf("an account with no site was recorded as a gap: %v", gaps)
			case c.gap != "" && (len(gaps) != 1 || !strings.Contains(gaps[0], c.gap) || !strings.Contains(gaps[0], "all 2 repositories asked")):
				t.Errorf("gaps = %v, want one containing %q", gaps, c.gap)
			}
			s, ok := statOf(report, "Repositories with a Pages site")
			if ok != c.counted {
				t.Fatalf("counter published = %v, want %v", ok, c.counted)
			}
			if c.counted && (s.Value != 0 || !strings.Contains(s.Note, "this zero is an answer")) {
				t.Errorf("counter = %+v", s)
			}
			if _, ok := statOf(report, "Custom domains served by GitHub Pages"); ok != c.counted {
				t.Errorf("the domain counter was published = %v, want %v", ok, c.counted)
			}
			// What was read of the deployments does not depend on any of it.
			if _, ok := statOf(report, "Deployment environments"); !ok {
				t.Error("the deployments were read and their counter is missing")
			}
			// The control is asked for last, when the repositories have
			// answered. A failing one is tried again by the client.
			paths := requestPaths(gh)
			if n := len(gh.requestsTo(footprintControl)); n == 0 || paths[len(paths)-1] != footprintControl || paths[4] != footprintControl {
				t.Errorf("the control was asked %d time(s), in %v", n, paths)
			}
		})
	}
}

// TestFootprintDeploymentsByAnAppAndByPeople: every way an environment can
// say, or not say, where it is served.
func TestFootprintDeploymentsByAnAppAndByPeople(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(pagesPath("target/app")).reply(http.StatusOK, pagesFixture(t, nil))
	gh.rest(deploymentsPath("target/app")).reply(http.StatusOK, toJSON(t, []any{
		deploymentFixture(60, "broken", "target", "User", "2026-11-06T10:00:00Z"),
		deploymentFixture(50, "Production", "deploy-app[bot]", "Bot", "2026-11-05T10:00:00Z"),
		deploymentFixture(49, "Preview", "deploy-app[bot]", "Bot", "2026-11-04T12:00:00Z"),
		deploymentFixture(48, "Production", "deploy-app[bot]", "Bot", "2026-11-04T10:00:00Z"),
		deploymentFixture(47, "staging", "target", "User", "2026-11-03T10:00:00Z"),
		deploymentFixture(46, "staging", "a-friend", "User", "2026-11-02T10:00:00Z"),
		deploymentFixture(45, "staging", "a-friend", "User", "2026-11-01T10:00:00Z"),
		deploymentFixture(44, "Preview", "deploy-app[bot]", "Bot", "2026-10-30T10:00:00Z"),
		deploymentFixture(43, "docs", "target", "User", "2026-10-29T10:00:00Z"),
		deploymentFixture(42, "legacy", "target", "User", "2026-10-28T10:00:00Z"),
		deploymentFixture(41, "Production", "deploy-app[bot]", "Bot", "2026-10-27T10:00:00Z"),
	}))
	site := "https://App.Example.com:8443/some/path?token=abc"
	gh.rest(statusesPath("target/app", 50)).reply(http.StatusOK, toJSON(t, []any{statusFixture("success", site, site)}))
	preview := "https://app-git-feature-x-1a2b3c.hosting.example/"
	gh.rest(statusesPath("target/app", 49)).reply(http.StatusOK, toJSON(t, []any{statusFixture("failure", preview, preview)}))
	gh.rest(statusesPath("target/app", 47)).reply(http.StatusOK, `[]`)
	gh.rest(statusesPath("target/app", 43)).reply(http.StatusOK, toJSON(t, []any{statusFixture("success", "", "https://github.com/target/app/actions/runs/123/job/456")}))
	gh.rest(statusesPath("target/app", 42)).reply(http.StatusOK, toJSON(t, []any{statusFixture("success", "", "https://dashboard.hosting.example/apps/app/activity")}))
	gh.rest(statusesPath("target/app", 60)).reply(http.StatusOK, toJSON(t, []any{statusFixture("success", "not a url", "")}))
	out := newFakeOutside(t)

	task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
	out.attach(task)
	if err := runCollector(task, Footprint{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	got := deploymentsBy(report)
	if len(report.Deployments) != 6 {
		t.Fatalf("rows = %+v, want one for each of the six environments", report.Deployments)
	}

	// An app: what puts the repository online, and where.
	production := got["target/app Production"]
	if production.Count != 3 || production.By != "deploy-app[bot]" || production.Host != "app.example.com" {
		t.Errorf("production = %+v", production)
	}
	if want := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC); !production.LastAt.Equal(want) {
		t.Errorf("last deployed at %v, want %v", production.LastAt, want)
	}
	if production.Prov.Confidence != model.Verified || !strings.Contains(production.Prov.Note, "made by an app") || !strings.Contains(production.Prov.Note, "success") {
		t.Errorf("production is recorded as %q: %q", production.Prov.Confidence, production.Prov.Note)
	}
	// A deployment that failed names an address that may never have served.
	if p := got["target/app Preview"]; p.Count != 2 || p.Host != "app-git-feature-x-1a2b3c.hosting.example" ||
		!strings.Contains(p.Prov.Note, "failure") || !strings.Contains(p.Prov.Note, "may never have served anything") {
		t.Errorf("preview = %+v", p)
	}
	// People: the one who made the most of them is named, not the one who
	// made the latest, and it is said that there were others. No status, so
	// no host.
	staging := got["target/app staging"]
	if staging.Count != 3 || staging.By != "a-friend" || staging.Host != "" {
		t.Errorf("staging = %+v", staging)
	}
	for _, want := range []string{"made by an account and not by an app", "2 accounts or apps made them, and the one named made 2 of the 3", "carries no status"} {
		if !strings.Contains(staging.Prov.Note, want) {
			t.Errorf("the note on staging does not say %q: %q", want, staging.Prov.Note)
		}
	}
	// A build log on GitHub says nothing about where the site is.
	if d := got["target/app docs"]; d.Host != "" || d.Prov.Confidence != model.Verified || !strings.Contains(d.Prov.Note, "names no address for the environment") {
		t.Errorf("docs = %+v", d)
	}
	// A log somewhere else says which service was used, and is a lead.
	if l := got["target/app legacy"]; l.Host != "dashboard.hosting.example" || l.Prov.Confidence != model.Inferred || !strings.Contains(l.Prov.Note, "may be a build log and not the site") {
		t.Errorf("legacy = %+v", l)
	}
	if b := got["target/app broken"]; b.Host != "" || b.Count != 1 || !strings.Contains(b.Prov.Note, "is not a web address") {
		t.Errorf("broken = %+v", b)
	}
	if gaps := gapsOf(report, "footprint"); len(gaps) != 1 || !strings.Contains(gaps[0], "the latest status of 1 deployment environment(s) names something that is not a web address") {
		t.Errorf("gaps = %v, want the one about the address that is not one", gaps)
	}
	if s, ok := statOf(report, "Deployment environments"); !ok || s.Value != 6 {
		t.Errorf("counter = %+v (found %v), want 6", s, ok)
	}

	// Only the host is kept: not the port, the path, a query that may hold a
	// secret, the branch a deployment was made from, or a log's address.
	text := reportText(t, report)
	for _, never := range []string{":8443", "some/path", "token=abc", "secret-branch", "actions/runs", "apps/app/activity", "not a url"} {
		if strings.Contains(text, never) {
			t.Errorf("%q reached the report", never)
		}
	}

	// One request for each environment, for its newest deployment alone and
	// for its latest status alone.
	asked := 0
	for _, r := range gh.requests() {
		if strings.HasSuffix(r.URL.Path, "/statuses") {
			asked++
			if r.param("per_page") != "1" {
				t.Errorf("statuses were asked as %q, want the latest only", r.URL.RawQuery)
			}
		}
	}
	if asked != 6 {
		t.Errorf("%d status requests, want 6", asked)
	}
	onlyGitHubWasAsked(t, gh, out)
}

// TestFootprintEnvironmentNameIsKeptAsWritten: a hosting app names its
// environments with the project after a dash that is not a hyphen (measured).
// The name is GitHub's record and is not rewritten.
func TestFootprintEnvironmentNameIsKeptAsWritten(t *testing.T) {
	name := "Production " + string(rune(0x2013)) + " app"
	gh := newFakeGitHub(t)
	footprintNoSite(gh, "target/app")
	gh.rest(footprintControl).reply(http.StatusOK, `{"public":true}`)
	gh.rest(deploymentsPath("target/app")).reply(http.StatusOK, toJSON(t, []any{
		deploymentFixture(9, "Preview", "deploy-app[bot]", "Bot", "2026-11-06T10:00:00Z"),
		deploymentFixture(8, name, "deploy-app[bot]", "Bot", "2026-11-05T10:00:00Z"),
	}))
	gh.rest(statusesPath("target/app", 8)).reply(http.StatusOK, toJSON(t, []any{statusFixture("success", "https://app.example.com/", "")}))
	task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
	// One lookup: the environment the public is served from gets it, though
	// the preview was deployed to later.
	task.Opts.FootprintRepos = 1
	if err := runCollector(task, Footprint{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	got := deploymentsBy(task.Report())
	if d, ok := got["target/app "+name]; !ok || d.Host != "app.example.com" {
		t.Errorf("rows = %+v, want the environment under the name GitHub gives it, with its host", task.Report().Deployments)
	}
	if got["target/app Preview"].Host != "" {
		t.Errorf("the preview was looked up before the environment the public is served from")
	}
}

// TestFootprintStatusLookupsAreBounded: a repository with an environment for
// every pull request would spend a request on each. The lookups are capped,
// every repository gets one before any gets a second, and the report says
// how many environments were left without one.
func TestFootprintStatusLookupsAreBounded(t *testing.T) {
	gh := newFakeGitHub(t)
	footprintNoSite(gh, "target/app")
	gh.rest(pagesPath("target/site")).reply(http.StatusOK, pagesFixture(t, nil))
	gh.rest(deploymentsPath("target/app")).reply(http.StatusOK, toJSON(t, []any{
		deploymentFixture(30, "pr-12", "deploy-app[bot]", "Bot", "2026-11-06T10:00:00Z"),
		deploymentFixture(29, "Preview", "deploy-app[bot]", "Bot", "2026-11-05T10:00:00Z"),
		deploymentFixture(28, "Production", "deploy-app[bot]", "Bot", "2026-11-04T10:00:00Z"),
	}))
	gh.rest(deploymentsPath("target/site")).reply(http.StatusOK, toJSON(t, []any{
		deploymentFixture(7, "github-pages", "github-pages[bot]", "Bot", "2026-10-01T10:00:00Z"),
	}))
	gh.rest(statusesPath("target/app", 28)).reply(http.StatusOK, toJSON(t, []any{statusFixture("success", "https://app.example.com/", "")}))
	gh.rest(statusesPath("target/site", 7)).reply(http.StatusOK, toJSON(t, []any{statusFixture("success", "https://target.github.io/site/", "https://github.com/target/site/actions/runs/1")}))

	task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-02T10:00:00Z"), ownedRepo("target/site", "2026-11-01T10:00:00Z"))
	task.Opts.FootprintRepos = 2
	if err := runCollector(task, Footprint{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	got := deploymentsBy(report)
	if got["target/app Production"].Host != "app.example.com" || got["target/site github-pages"].Host != "target.github.io" {
		t.Errorf("rows = %+v", report.Deployments)
	}
	for _, key := range []string{"target/app pr-12", "target/app Preview"} {
		if d, ok := got[key]; !ok || d.Host != "" || !strings.Contains(d.Prov.Note, "Where it is served was not read") {
			t.Errorf("%s = %+v (found %v), want a row that says its address was not read", key, d, ok)
		}
	}
	if !hasGap(report, "footprint", "where 2 deployment environment(s) are served was not looked up: each costs one request, and this scan spends at most 2 on them") {
		t.Errorf("the environments left without a lookup are not recorded: %v", gapsOf(report, "footprint"))
	}
	if s, _ := statOf(report, "Deployment environments"); s.Value != 4 {
		t.Errorf("environments = %d, want all 4 counted", s.Value)
	}
}

// TestFootprintCapsAreSaid: which repositories are asked when not all can be,
// and what the report says about the rest and about a deployment list longer
// than the page read.
func TestFootprintCapsAreSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	footprintPlainSite(t, gh, "target/target.github.io")
	footprintNoSite(gh, "target/active")
	gh.rest(deploymentsPath("target/active")).replyWith(http.StatusOK,
		linkNext("https://api.github.com/repositories/1/deployments?per_page=100&page=2"),
		toJSON(t, []any{deploymentFixture(5, "production", "target", "User", "2026-11-20T10:00:00Z")}))
	gh.rest(statusesPath("target/active", 5)).reply(http.StatusOK, `[]`)

	fork := ownedRepo("target/forked-template", "2026-11-25T10:00:00Z")
	fork.Fork = true
	task := footprintTask(t, gh,
		ownedRepo("target/older", "2026-06-01T10:00:00Z"),
		// Not pushed to in years, and asked first: it is where the account's
		// own site is served from.
		ownedRepo("target/target.github.io", "2021-01-01T10:00:00Z"),
		ownedRepo("target/active", "2026-11-20T10:00:00Z"),
		ownedRepo("target/oldest", "2024-01-01T10:00:00Z"),
	)
	task.Opts.FootprintRepos = 2
	if err := runCollector(task, Footprint{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	want := []string{
		pagesPath("target/target.github.io"), deploymentsPath("target/target.github.io"),
		pagesPath("target/active"), deploymentsPath("target/active"),
		statusesPath("target/active", 5),
	}
	if got := requestPaths(gh); !reflect.DeepEqual(got, want) {
		t.Errorf("asked for %v\nwant      %v", got, want)
	}
	if !hasGap(report, "footprint", "were read for 2 of the account's 4 repositories") || !hasGap(report, "footprint", "a site or a deployment of the other 2 is missing") {
		t.Errorf("the repositories not asked are not recorded: %v", gapsOf(report, "footprint"))
	}
	if !hasGap(report, "footprint", "only the newest 100 deployments were read from target/active") {
		t.Errorf("a deployment list longer than the page read is not recorded: %v", gapsOf(report, "footprint"))
	}

	// A fork is asked like any other: a personal site is very often one.
	gh = newFakeGitHub(t)
	footprintPlainSite(t, gh, "target/forked-template")
	task = footprintTask(t, gh, fork)
	if err := runCollector(task, Footprint{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if s, ok := statOf(task.Report(), "Repositories with a Pages site"); !ok || s.Value != 1 {
		t.Errorf("a fork with a site: counter = %+v (found %v)", s, ok)
	}
}

// TestFootprintAsksOnlyAboutTheAccountsOwnRepositories: none of the names
// that only resemble the account's is asked about. A request for one has no
// route here and would fail the test.
func TestFootprintAsksOnlyAboutTheAccountsOwnRepositories(t *testing.T) {
	gh := newFakeGitHub(t)
	footprintPlainSite(t, gh, "target/app")
	relation := func(full, relation string) model.Repo {
		r := ownedRepo(full, "2026-12-01T10:00:00Z")
		r.Relation = relation
		return r
	}
	task := footprintTask(t, gh,
		ownedRepo("target-labs/app", "2026-12-01T10:00:00Z"),
		ownedRepo("nottarget/app", "2026-12-01T10:00:00Z"),
		ownedRepo("a-friend/target", "2026-12-01T10:00:00Z"),
		ownedRepo("a-friend/target.github.io", "2026-12-01T10:00:00Z"),
		relation("target/added-to", "collaborator"),
		relation("acme-corp/platform", "org"),
		ownedRepo("target/app/pages", "2026-12-01T10:00:00Z"),
		ownedRepo("target/app", "2026-11-01T10:00:00Z"),
	)
	if err := runCollector(task, Footprint{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got, want := requestPaths(gh), []string{pagesPath("target/app"), deploymentsPath("target/app")}; !reflect.DeepEqual(got, want) {
		t.Errorf("asked for %v, want %v", got, want)
	}
	if w := warningsOf(task.Report(), "footprint"); len(w) != 0 {
		t.Errorf("warnings = %v", w)
	}
}

// TestFootprintFailuresAreGaps: a record that could not be read is not a
// repository with no site or no deployment, and one repository failing does
// not cost the next its answer.
func TestFootprintFailuresAreGaps(t *testing.T) {
	serverError := fakeReply{Status: http.StatusInternalServerError, Body: `{"message":"Server Error"}`}
	page := fakeReply{Status: http.StatusOK, Body: `<html><body>Unicorn</body></html>`}
	oneDeployment := fakeReply{Status: http.StatusOK, Body: `[{"id":5,"environment":"production","created_at":"2026-11-01T10:00:00Z","creator":{"login":"target","type":"User"}}]`}
	site := fakeReply{Status: http.StatusOK, Body: `{"cname":null,"html_url":"https://target.github.io/app/","public":true}`}
	cases := map[string]struct {
		pages, deployments, status fakeReply
		gap                        string
	}{
		"Pages record, server error":     {serverError, oneDeployment, fakeReply{Status: http.StatusOK, Body: `[]`}, "the Pages record of 1 repository/repositories could not be read"},
		"Pages record, a page":           {page, oneDeployment, fakeReply{Status: http.StatusOK, Body: `[]`}, "the Pages record of 1 repository/repositories could not be read"},
		"Pages record, wrong types":      {fakeReply{Status: http.StatusOK, Body: `{"cname":42,"public":"yes","html_url":[]}`}, oneDeployment, fakeReply{Status: http.StatusOK, Body: `[]`}, "the Pages record of 1 repository/repositories could not be read"},
		"deployments, repository gone":   {site, fakeReply{Status: http.StatusNotFound, Body: `{"message":"Not Found"}`}, fakeReply{}, "GitHub answered 404 for the deployments of target/app"},
		"deployments, server error":      {site, serverError, fakeReply{}, "the deployments of 1 repository/repositories could not be read"},
		"deployments, a page":            {site, page, fakeReply{}, "the deployments of 1 repository/repositories could not be read"},
		"deployments, wrong types":       {site, fakeReply{Status: http.StatusOK, Body: `[{"id":"five","environment":7,"creator":"nobody"}]`}, fakeReply{}, "the deployments of 1 repository/repositories could not be read"},
		"status, server error":           {site, oneDeployment, serverError, "the latest status of 1 deployment environment(s) could not be read"},
		"status, an object and no list":  {site, oneDeployment, fakeReply{Status: http.StatusOK, Body: `{"state":"success"}`}, "the latest status of 1 deployment environment(s) could not be read"},
		"status, the deployment is gone": {site, oneDeployment, fakeReply{Status: http.StatusNotFound, Body: `{"message":"Not Found"}`}, "the latest status of 1 deployment environment(s) could not be read"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(pagesPath("target/app")).replyFunc(func(fakeRequest) fakeReply { return c.pages })
			gh.rest(deploymentsPath("target/app")).replyFunc(func(fakeRequest) fakeReply { return c.deployments })
			gh.rest(statusesPath("target/app", 5)).replyFunc(func(fakeRequest) fakeReply { return c.status })
			footprintPlainSite(t, gh, "target/other")
			task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-02T10:00:00Z"), ownedRepo("target/other", "2026-11-01T10:00:00Z"))
			if err := runCollector(task, Footprint{}); err != nil {
				t.Fatalf("Collect: %v: a record that cannot be read must not fail the collector", err)
			}
			report := task.Report()
			if gaps := gapsOf(report, "footprint"); len(gaps) != 1 || !strings.Contains(gaps[0], c.gap) {
				t.Errorf("gaps = %v, want one containing %q", gaps, c.gap)
			}
			if len(gh.requestsTo(pagesPath("target/other"))) != 1 || len(gh.requestsTo(deploymentsPath("target/other"))) != 1 {
				t.Errorf("the repository after the one that could not be read was not asked: %v", requestPaths(gh))
			}
		})
	}
}

// TestFootprintSpentAllowanceStopsTheWalk: once the allowance is gone every
// later request would be refused the same way, so none is sent.
func TestFootprintSpentAllowanceStopsTheWalk(t *testing.T) {
	t.Run("among the repositories", func(t *testing.T) {
		gh := newFakeGitHub(t)
		footprintPlainSite(t, gh, "target/first")
		gh.rest(pagesPath("target/second")).replyWith(http.StatusForbidden, spentAllowance(), `{"message":"API rate limit exceeded"}`)
		task := footprintTask(t, gh,
			ownedRepo("target/first", "2026-11-03T10:00:00Z"),
			ownedRepo("target/second", "2026-11-02T10:00:00Z"),
			ownedRepo("target/third", "2026-11-01T10:00:00Z"),
		)
		if err := runCollector(task, Footprint{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if !hasGap(report, "footprint", "the request allowance ran out with 2 repository/repositories still to ask") {
			t.Errorf("gaps = %v", gapsOf(report, "footprint"))
		}
		for _, path := range []string{deploymentsPath("target/second"), pagesPath("target/third"), deploymentsPath("target/third")} {
			if n := len(gh.requestsTo(path)); n != 0 {
				t.Errorf("%s was asked for after the allowance ran out", path)
			}
		}
		if s, ok := statOf(report, "Repositories with a Pages site"); !ok || s.Value != 1 {
			t.Errorf("what was read before the allowance ran out: counter = %+v (found %v)", s, ok)
		}
	})
	t.Run("among the status lookups", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest(pagesPath("target/app")).reply(http.StatusOK, pagesFixture(t, nil))
		gh.rest(deploymentsPath("target/app")).reply(http.StatusOK, toJSON(t, []any{
			deploymentFixture(3, "production", "target", "User", "2026-11-03T10:00:00Z"),
			deploymentFixture(2, "staging", "target", "User", "2026-11-02T10:00:00Z"),
			deploymentFixture(1, "review", "target", "User", "2026-11-01T10:00:00Z"),
		}))
		gh.rest(statusesPath("target/app", 3)).reply(http.StatusOK, toJSON(t, []any{statusFixture("success", "https://app.example.com/", "")}))
		gh.rest(statusesPath("target/app", 2)).replyWith(http.StatusForbidden, spentAllowance(), `{"message":"API rate limit exceeded"}`)
		task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
		if err := runCollector(task, Footprint{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if !hasGap(report, "footprint", "the request allowance ran out with 2 deployment environment(s) still to look up") {
			t.Errorf("gaps = %v", gapsOf(report, "footprint"))
		}
		if n := len(gh.requestsTo(statusesPath("target/app", 1))); n != 0 {
			t.Error("a status was asked for after the allowance ran out")
		}
		if got := deploymentsBy(report); len(got) != 3 || got["target/app production"].Host != "app.example.com" {
			t.Errorf("rows = %+v, want all three, the first with its host", report.Deployments)
		}
	})
}

func TestFootprintNotReadIsSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	task := footprintTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
	task.Opts.FootprintRepos = 0
	if err := runCollector(task, Footprint{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(gh.requests()) != 0 {
		t.Errorf("nothing should be asked, got %d request(s)", len(gh.requests()))
	}
	if gaps := gapsOf(task.Report(), "footprint"); len(gaps) != 1 || !strings.Contains(gaps[0], "was not read in this scan") {
		t.Errorf("gaps = %v, want the one saying it was not read", gaps)
	}
}

// TestFootprintWithNoTokenAsksNothing: the plan of a scan with no token turns
// this collector off. Sixty core requests an hour is what every visitor of a
// deployment shares, and the Pages record is refused to such a caller anyway.
func TestFootprintWithNoTokenAsksNothing(t *testing.T) {
	gh := newFakeGitHub(t)
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	task.Ran(Repos{}.Name())
	task.SetRepos([]model.Repo{ownedRepo("target/app", "2026-11-01T10:00:00Z")})
	if err := runCollector(task, Footprint{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if n := len(gh.requests()); n != 0 {
		t.Errorf("%d request(s) from a scan with no token, want none", n)
	}
	if gaps := gapsOf(task.Report(), "footprint"); len(gaps) != 1 || !strings.Contains(gaps[0], "was not read in this scan") {
		t.Errorf("gaps = %v", gaps)
	}
}

// TestFootprintCallerWithNoTokenIsNotAskedForPages: turned on for a caller
// with no token all the same, the Pages record is left alone. GitHub would
// answer 404 for a repository that has a site, and that would be counted as
// a repository that has none.
func TestFootprintCallerWithNoTokenIsNotAskedForPages(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(deploymentsPath("target/app")).reply(http.StatusOK, toJSON(t, []any{
		deploymentFixture(7, "github-pages", "github-pages[bot]", "Bot", "2026-10-01T10:00:00Z"),
	}))
	gh.rest(statusesPath("target/app", 7)).reply(http.StatusOK, toJSON(t, []any{statusFixture("success", "http://www.example.com/", "https://github.com/target/app/actions/runs/1")}))
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions())
	task.Ran(Repos{}.Name())
	task.SetRepos([]model.Repo{ownedRepo("target/app", "2026-11-01T10:00:00Z")})
	if err := runCollector(task, Footprint{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(gh.requestsTo(pagesPath("target/app"))); n != 0 {
		t.Errorf("the Pages record was asked for %d time(s) with no token", n)
	}
	if gaps := gapsOf(report, "footprint"); len(gaps) != 1 || !strings.Contains(gaps[0], "Pages records were not read") {
		t.Errorf("gaps = %v, want the one saying the Pages records were not read", gaps)
	}
	if _, ok := statOf(report, "Repositories with a Pages site"); ok {
		t.Error("a count of sites was published although no Pages record was read")
	}
	// The deployments answer anybody, and the host of the Pages environment
	// is the site's own.
	if d := deploymentsBy(report)["target/app github-pages"]; d.Host != "www.example.com" || d.By != "github-pages[bot]" {
		t.Errorf("deployment = %+v", d)
	}
	for _, r := range gh.requests() {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("a caller with no token sent one to %s", r.URL)
		}
	}
}

// TestFootprintWithNoRepositoryToAsk tells an account that owns nothing from
// a scan that never listed what it owns.
func TestFootprintWithNoRepositoryToAsk(t *testing.T) {
	t.Run("the account owns none", func(t *testing.T) {
		gh := newFakeGitHub(t)
		other := ownedRepo("acme-corp/platform", "2026-11-01T10:00:00Z")
		other.Relation = "org"
		task := footprintTask(t, gh, other)
		if err := runCollector(task, Footprint{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if len(gapsOf(report, "footprint")) != 0 || !hasNote(report, "footprint", "the account owns no public repository") {
			t.Errorf("warnings = %v, want a note and no gap", report.Warnings)
		}
		if len(gh.requests()) != 0 || len(report.Stats) != 0 {
			t.Errorf("requests = %d, stats = %v", len(gh.requests()), report.Stats)
		}
	})
	t.Run("the list was never read", func(t *testing.T) {
		gh := newFakeGitHub(t)
		task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
		if err := runCollector(task, Footprint{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if !hasGap(task.Report(), "footprint", "the account's repositories were not listed in this scan") {
			t.Errorf("warnings = %v", task.Report().Warnings)
		}
	})
}

// TestFootprintCancelledMidWayKeepsWhatWasRead: a scan stopped between two
// repositories keeps what the first said, asks nothing more, files no gap
// for the cancellation and publishes no count for a read that was cut short.
func TestFootprintCancelledMidWayKeepsWhatWasRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gh := newFakeGitHub(t)
	gh.rest(pagesPath("target/first")).reply(http.StatusOK, pagesFixture(t, map[string]any{"cname": "example.com", "html_url": "https://example.com/"}))
	gh.rest(deploymentsPath("target/first")).replyFunc(func(fakeRequest) fakeReply {
		cancel()
		return fakeReply{Status: http.StatusOK, Body: toJSON(t, []any{deploymentFixture(5, "production", "target", "User", "2026-11-01T10:00:00Z")})}
	})
	task := footprintTask(t, gh, ownedRepo("target/first", "2026-11-02T10:00:00Z"), ownedRepo("target/second", "2026-11-01T10:00:00Z"))
	task.Begin(Footprint{}.Name())
	err := Footprint{}.Collect(ctx, task)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect returned %v, want the cancellation", err)
	}
	report := task.Report()
	if len(report.Presence) != 1 || len(report.Deployments) != 1 {
		t.Errorf("presence = %+v, deployments = %+v, want what the first repository said", report.Presence, report.Deployments)
	}
	if got, want := requestPaths(gh), []string{pagesPath("target/first"), deploymentsPath("target/first")}; !reflect.DeepEqual(got, want) {
		t.Errorf("asked for %v, want %v: nothing is sent once the scan is stopped", got, want)
	}
	if len(gapsOf(report, "footprint")) != 0 || len(report.Stats) != 0 {
		t.Errorf("gaps = %v, stats = %v", gapsOf(report, "footprint"), report.Stats)
	}
}

// TestFootprintRequestDyingWithTheScanIsNotAFailure: a record that fails
// because the scan was stopped under it says nothing about the repository,
// at whichever of the three requests the stop comes.
func TestFootprintRequestDyingWithTheScanIsNotAFailure(t *testing.T) {
	dying := func(cancel context.CancelFunc) func(fakeRequest) fakeReply {
		return func(fakeRequest) fakeReply {
			cancel()
			return fakeReply{Status: http.StatusBadGateway, Body: `bad gateway`}
		}
	}
	oneDeployment := toJSON(t, []any{deploymentFixture(5, "production", "target", "User", "2026-11-01T10:00:00Z")})
	for name, route := range map[string]func(gh *fakeGitHub, cancel context.CancelFunc){
		"the Pages record": func(gh *fakeGitHub, cancel context.CancelFunc) {
			gh.rest(pagesPath("target/second")).replyFunc(dying(cancel))
		},
		"the deployments": func(gh *fakeGitHub, cancel context.CancelFunc) {
			footprintNoSite(gh, "target/second")
			gh.rest(deploymentsPath("target/second")).replyFunc(dying(cancel))
		},
		"a status": func(gh *fakeGitHub, cancel context.CancelFunc) {
			footprintNoSite(gh, "target/second")
			gh.rest(deploymentsPath("target/second")).reply(http.StatusOK, oneDeployment)
			gh.rest(statusesPath("target/second", 5)).replyFunc(dying(cancel))
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			gh := newFakeGitHub(t)
			gh.rest(pagesPath("target/first")).reply(http.StatusOK, pagesFixture(t, map[string]any{"cname": "example.com", "html_url": "https://example.com/"}))
			footprintNoDeployments(gh, "target/first")
			route(gh, cancel)
			task := footprintTask(t, gh, ownedRepo("target/first", "2026-11-02T10:00:00Z"), ownedRepo("target/second", "2026-11-01T10:00:00Z"))
			task.Begin(Footprint{}.Name())
			if err := (Footprint{}).Collect(ctx, task); !errors.Is(err, context.Canceled) {
				t.Fatalf("Collect returned %v, want the cancellation", err)
			}
			report := task.Report()
			if len(gapsOf(report, "footprint")) != 0 {
				t.Errorf("the cancellation was filed as something else: %v", gapsOf(report, "footprint"))
			}
			if len(report.Presence) != 1 || len(report.Stats) != 0 {
				t.Errorf("presence = %+v, stats = %v, want what was read before the stop and no count", report.Presence, report.Stats)
			}
			// Not even the check against a repository known to have a site.
			if n := len(gh.requestsTo(footprintControl)); n != 0 {
				t.Errorf("%d request(s) were made after the scan was stopped", n)
			}
		})
	}
}

func TestFootprintHost(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.com":                   "example.com",
		"http://App.Example.com:8080/a/b?c=d#e": "app.example.com",
		"https://example.com./":                 "example.com",
		"https://user:secret@example.com/":      "example.com",
		"https://192.0.2.10:3000/":              "192.0.2.10",
		"http://[2001:db8::1]:8080/":            "2001:db8::1",
		"http://localhost:3000/":                "localhost",
		"  https://target.github.io/app/  ":     "target.github.io",
		"":                                      "",
		"example.com":                           "",
		"example.com/app":                       "",
		"//example.com/app":                     "",
		"ftp://example.com/":                    "",
		"javascript:alert(1)":                   "",
		"mailto:user@example.com":               "",
		"https://":                              "",
		"https:///path":                         "",
		"https://exa mple.com/":                 "",
		"https://example.com/" + strings.Repeat("a", 2000): "",
		"not a url": "",
	} {
		got, ok := footprintHost(raw)
		if got != want || ok != (want != "") {
			t.Errorf("footprintHost(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
}
