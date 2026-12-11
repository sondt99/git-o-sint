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

// outsideRows is what a scan writes into the sections that reach past
// GitHub's own record, in the shapes real services use for names. Nothing in
// it may be dropped: a row cleaned away between two steps is a finding the
// visitor loses, with a remark in the report blaming a malformed record.
func outsideRows() *model.Report {
	sha := strings.Repeat("a", 40)
	one := 1
	return &model.Report{
		Target: "octocat",
		Issues: []model.Issue{
			{Role: "opened", Repo: "acme-corp/app"},
			{Role: "commented", Repo: "acme-corp/app.js"},
			{Role: "commented", Repo: "octocat/.github"},
		},
		Removed: []model.RemovedCommit{
			{Repo: "octocat/Hello-World", Ref: "main", SHA: sha, ReplacedBy: strings.Repeat("b", 40)},
			{Repo: "acme-corp/app", Ref: "feature/a b", SHA: sha},
		},
		Presence: []model.Presence{
			{Platform: "keybase", Handle: "octocat", URL: "https://keybase.io/octocat", Basis: model.BasisProof},
			{Platform: "crates.io", Handle: "Octo_Cat", Basis: model.BasisLogin},
			{Platform: "npm", Handle: "@acme-corp/tools", Basis: model.BasisPackages},
			{Platform: "npm", Handle: "~octocat", Basis: model.BasisPackages},
			{Platform: "gravatar", Handle: "octocat", Basis: model.BasisAddress},
			{Platform: "gitlab", Handle: "acme-corp/platform-team", Basis: model.BasisSameName},
			{Platform: "mastodon", Handle: "octocat@social.example.com", Basis: model.BasisDeclared},
			{Platform: "matrix", Handle: "@octocat:chat.example.org", Basis: model.BasisDeclared},
			{Platform: "linkedin", Handle: "The Octocat", Name: "The Octocat", Basis: model.BasisDeclared},
			// Known only by an address, as the account typed it: with a
			// scheme, without one, and one that is not a web page at all.
			{Platform: "website", URL: "https://octocat.example.com/about?ref=readme#me", Basis: model.BasisDeclared},
			{Platform: "website", URL: "octocat.example.com/about", Basis: model.BasisDeclared},
			{Platform: "website", URL: "example.com:8443", Basis: model.BasisDeclared},
			{Platform: "email", URL: "mailto:user@example.com", Basis: model.BasisDeclared},
			{Platform: "funding", URL: "https://example.com/sponsor/100%25", Detail: "funding file", Via: "funding file", Basis: model.BasisDeclared},
		},
		Packages: []model.Package{
			{Registry: "npm", Name: "@acme-corp/widget", URL: "https://www.npmjs.com/package/@acme-corp/widget", Repo: "acme-corp/widget"},
			{Registry: "pypi", Name: "Octo.Widget_2", URL: "https://pypi.org/project/Octo.Widget_2/", Repo: "octocat/widget.py"},
			// Tied by the account that publishes it: no repository.
			{Registry: "crates.io", Name: "widget-rs", URL: "https://crates.io/crates/widget-rs", Publisher: "octocat"},
			{Registry: "npm", Name: "widget", URL: "http://registry.example.com/widget", Maintainers: []string{"A Friend", "octocat"}},
		},
		Snapshots: []model.Snapshot{
			{URL: "https://web.archive.org/web/20200101000000/https://github.com/octocat"},
			{URL: "http://web.archive.org/web/2012/http://github.com/octocat", Name: "Somebody Before"},
		},
		WebMentions: []model.WebMention{
			{Site: "hackernews", URL: "https://news.example.com/item?id=1", Link: "https://github.com/octocat/Hello-World"},
			{Site: "hackernews", URL: "https://news.example.com/item?id=2", Link: "github.com/octocat"},
			{Site: "hackernews", URL: "https://news.example.com/item?id=3"},
		},
		Extras: &model.Extras{
			Pronouns: "they/them", Status: "On leave?", Flags: []string{"GitHub Star"}, Sponsors: &one,
			Pinned:     []string{"octocat/Hello-World", "acme-corp/.github", "notes.md", "a file with spaces.txt"},
			Sponsoring: []string{"a-friend", "acme-corp"}, SponsoringTotal: 2,
		},
	}
}

// TestCleanKeepsWhatAScanWrites is the other half of the guard below. Clean
// runs on every step of every hosted scan, so a rule that is too tight does
// not fail loudly: it quietly takes real findings out of real reports.
func TestCleanKeepsWhatAScanWrites(t *testing.T) {
	rep, want := outsideRows(), outsideRows()
	if dropped := Clean(rep); dropped != 0 {
		t.Errorf("Clean dropped %d record(s) a scan writes", dropped)
	}
	for name, n := range map[string][2]int{
		"issues":       {len(rep.Issues), len(want.Issues)},
		"removed":      {len(rep.Removed), len(want.Removed)},
		"elsewhere":    {len(rep.Presence), len(want.Presence)},
		"packages":     {len(rep.Packages), len(want.Packages)},
		"snapshots":    {len(rep.Snapshots), len(want.Snapshots)},
		"web mentions": {len(rep.WebMentions), len(want.WebMentions)},
		"pinned":       {len(rep.Extras.Pinned), len(want.Extras.Pinned)},
		"sponsoring":   {len(rep.Extras.Sponsoring), len(want.Extras.Sponsoring)},
	} {
		if n[0] != n[1] {
			t.Errorf("%s: %d of %d kept", name, n[0], n[1])
		}
	}
	if rep.Extras.Pronouns != "they/them" || rep.Extras.Sponsors == nil || *rep.Extras.Sponsors != 1 {
		t.Errorf("the account's own words were altered: %+v", rep.Extras)
	}

	// Every basis the report format defines is one Clean knows. A basis
	// added to the model and not here would have its rows dropped.
	for _, basis := range []string{model.BasisProof, model.BasisLogin, model.BasisDeclared, model.BasisPackages, model.BasisAddress, model.BasisSameName} {
		row := &model.Report{Target: "octocat", Presence: []model.Presence{{Platform: "keybase", Handle: "octocat", Basis: basis}}}
		if Clean(row) != 0 {
			t.Errorf("a row with basis %q was dropped", basis)
		}
	}
	// The same for every registry the model names.
	for _, registry := range []string{"npm", "pypi", "crates.io"} {
		row := &model.Report{Target: "octocat", Packages: []model.Package{{Registry: registry, Name: "widget", URL: "https://example.com/widget"}}}
		if Clean(row) != 0 {
			t.Errorf("a package on %q was dropped", registry)
		}
	}
}

// TestCleanDropsWhatAScanNeverWrites runs each kind of row past Clean one at
// a time, so a row that survives is named. A collector on a later step reads
// these rows back: a repository name goes into a GitHub request made with the
// deployment's credential, and a name on a registry can go into a request to
// that registry.
func TestCleanDropsWhatAScanNeverWrites(t *testing.T) {
	sha := strings.Repeat("a", 40)
	good := model.Presence{Platform: "keybase", Handle: "octocat", Basis: model.BasisProof}
	with := func(change func(*model.Presence)) model.Presence {
		v := good
		change(&v)
		return v
	}
	pkg := model.Package{Registry: "npm", Name: "widget", URL: "https://www.npmjs.com/package/widget", Repo: "octocat/widget"}
	withPkg := func(change func(*model.Package)) model.Package {
		v := pkg
		change(&v)
		return v
	}

	cases := map[string]*model.Report{
		"issue in a path that climbs":       {Issues: []model.Issue{{Repo: "../../user"}}},
		"issue with a query in its name":    {Issues: []model.Issue{{Repo: "acme-corp/app?x=1"}}},
		"issue with no repository":          {Issues: []model.Issue{{Number: 3}}},
		"removed commit in a bad repo":      {Removed: []model.RemovedCommit{{Repo: "octocat/..", SHA: sha}}},
		"removed commit with no hash":       {Removed: []model.RemovedCommit{{Repo: "octocat/Hello-World", SHA: "not-a-hash"}}},
		"removed commit with a short hash":  {Removed: []model.RemovedCommit{{Repo: "octocat/Hello-World", SHA: "abcdef0"}}},
		"removed commit, hash that climbs":  {Removed: []model.RemovedCommit{{Repo: "octocat/Hello-World", SHA: "../../../../../../../../../../../../user"}}},
		"presence with an unknown basis":    {Presence: []model.Presence{with(func(v *model.Presence) { v.Basis = "hunch" })}},
		"presence with no basis":            {Presence: []model.Presence{with(func(v *model.Presence) { v.Basis = "" })}},
		"presence, basis in another case":   {Presence: []model.Presence{with(func(v *model.Presence) { v.Basis = "Proof" })}},
		"presence with no platform":         {Presence: []model.Presence{with(func(v *model.Presence) { v.Platform = " " })}},
		"presence with nothing to find":     {Presence: []model.Presence{with(func(v *model.Presence) { v.Handle, v.URL = "", " " })}},
		"presence, handle with a query":     {Presence: []model.Presence{with(func(v *model.Presence) { v.Handle = "octocat?usernames=someone-else" })}},
		"presence, handle with a fragment":  {Presence: []model.Presence{with(func(v *model.Presence) { v.Handle = "octocat#x" })}},
		"presence, handle that climbs":      {Presence: []model.Presence{with(func(v *model.Presence) { v.Handle = "../../_/api/1.0/user" })}},
		"presence, handle climbing midway":  {Presence: []model.Presence{with(func(v *model.Presence) { v.Handle = "a/../b" })}},
		"presence, handle percent escaped":  {Presence: []model.Presence{with(func(v *model.Presence) { v.Handle = "octocat%2f..%2fadmin" })}},
		"presence, handle with a backslash": {Presence: []model.Presence{with(func(v *model.Presence) { v.Handle = `a\..\b` })}},
		"presence, handle with a newline":   {Presence: []model.Presence{with(func(v *model.Presence) { v.Handle = "octo\ncat" })}},
		"presence, handle with a zero byte": {Presence: []model.Presence{with(func(v *model.Presence) { v.Handle = "octocat\x00" })}},
		"presence, handle far too long":     {Presence: []model.Presence{with(func(v *model.Presence) { v.Handle = strings.Repeat("a", 201) })}},
		"presence, address with an escape":  {Presence: []model.Presence{with(func(v *model.Presence) { v.URL = "https://example.com/\x1b[2J" })}},
		"presence, platform with a newline": {Presence: []model.Presence{with(func(v *model.Presence) { v.Platform = "key\nbase" })}},
		"package on an unknown registry":    {Packages: []model.Package{withPkg(func(v *model.Package) { v.Registry = "elsewhere" })}},
		"package, registry in another case": {Packages: []model.Package{withPkg(func(v *model.Package) { v.Registry = "NPM" })}},
		"package with no registry":          {Packages: []model.Package{withPkg(func(v *model.Package) { v.Registry = "" })}},
		"package with no name":              {Packages: []model.Package{withPkg(func(v *model.Package) { v.Name = "" })}},
		"package, name that climbs":         {Packages: []model.Package{withPkg(func(v *model.Package) { v.Name = "../-/user/someone" })}},
		"package, name with a query":        {Packages: []model.Package{withPkg(func(v *model.Package) { v.Name = "widget?write=true" })}},
		"package in a bad repository":       {Packages: []model.Package{withPkg(func(v *model.Package) { v.Repo = "octocat/widget/extra" })}},
		"package with a script address":     {Packages: []model.Package{withPkg(func(v *model.Package) { v.URL = "javascript:alert(1)" })}},
		"package with no address":           {Packages: []model.Package{withPkg(func(v *model.Package) { v.URL = "" })}},
		"package, address with no scheme":   {Packages: []model.Package{withPkg(func(v *model.Package) { v.URL = "//www.npmjs.com/package/widget" })}},
		"package, address with a password":  {Packages: []model.Package{withPkg(func(v *model.Package) { v.URL = "https://www.npmjs.com@evil.example/widget" })}},
		"snapshot with a script address":    {Snapshots: []model.Snapshot{{URL: "javascript:alert(1)"}}},
		"snapshot with a file address":      {Snapshots: []model.Snapshot{{URL: "file:///etc/passwd"}}},
		"snapshot with no address":          {Snapshots: []model.Snapshot{{Name: "Somebody"}}},
		"snapshot, address with no scheme":  {Snapshots: []model.Snapshot{{URL: "web.archive.org/web/2020/https://github.com/octocat"}}},
		"snapshot, address with no host":    {Snapshots: []model.Snapshot{{URL: "https:///web/2020/x"}}},
		"web mention with a data address":   {WebMentions: []model.WebMention{{Site: "hackernews", URL: "data:text/html,x"}}},
		"web mention with no address":       {WebMentions: []model.WebMention{{Site: "hackernews", Link: "https://github.com/octocat"}}},
		"web mention, link with an escape":  {WebMentions: []model.WebMention{{Site: "hackernews", URL: "https://news.example.com/item?id=1", Link: "https://github.com/octocat\r\nX: y"}}},
		"sponsored account that is no name": {Extras: &model.Extras{Sponsoring: []string{"a b"}}},
		"sponsored account that climbs":     {Extras: &model.Extras{Sponsoring: []string{"../x"}}},
		"pinned repository that climbs":     {Extras: &model.Extras{Pinned: []string{"../../user"}}},
		"pinned repository named ..":        {Extras: &model.Extras{Pinned: []string{"octocat/.."}}},
	}
	for name, rep := range cases {
		rep.Target = "octocat"
		if dropped := Clean(rep); dropped != 1 {
			t.Errorf("%s: dropped = %d, want 1", name, dropped)
		}
		left := len(rep.Issues) + len(rep.Removed) + len(rep.Presence) + len(rep.Packages) + len(rep.Snapshots) + len(rep.WebMentions)
		if rep.Extras != nil {
			left += len(rep.Extras.Sponsoring) + len(rep.Extras.Pinned)
		}
		if left != 0 {
			t.Errorf("%s: the record survived", name)
		}
	}

	// A bad row does not take its neighbours with it, and one record is one
	// count, so the remark in the report says how much was lost.
	mixed := outsideRows()
	mixed.Presence = append(mixed.Presence, with(func(v *model.Presence) { v.Basis = "hunch" }))
	mixed.Packages = append([]model.Package{withPkg(func(v *model.Package) { v.Registry = "elsewhere" })}, mixed.Packages...)
	mixed.Extras.Sponsoring = append(mixed.Extras.Sponsoring, "not a login")
	kept := outsideRows()
	if dropped := Clean(mixed); dropped != 3 {
		t.Errorf("dropped = %d, want 3", dropped)
	}
	if len(mixed.Presence) != len(kept.Presence) || len(mixed.Packages) != len(kept.Packages) || len(mixed.Extras.Sponsoring) != len(kept.Extras.Sponsoring) {
		t.Errorf("a bad row took good ones with it: %d presence, %d packages, %d sponsored", len(mixed.Presence), len(mixed.Packages), len(mixed.Extras.Sponsoring))
	}
	if mixed.Packages[0].Name != kept.Packages[0].Name {
		t.Errorf("the rows that were kept changed order: %q is first", mixed.Packages[0].Name)
	}

	// A report with no extras at all is cleaned without a fault.
	if dropped := Clean(&model.Report{Target: "octocat"}); dropped != 0 {
		t.Errorf("an empty report: dropped = %d", dropped)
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
