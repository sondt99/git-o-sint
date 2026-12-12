package hosted

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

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
	on, off := true, false
	return &model.Report{
		Target: "octocat",
		Issues: []model.Issue{
			{Role: "opened", Repo: "acme-corp/app", Association: "MEMBER"},
			{Role: "commented", Repo: "acme-corp/app.js", Association: "NONE"},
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

		// What GitHub says in passing, on records that are about something
		// else. Every shape here is one a collector writes.
		Access: []model.Access{
			{Repo: "acme-corp/app", Owner: "acme-corp", Standing: model.StandingCollaborator, OrgPublic: &off, Threads: 39},
			{Repo: "octocat/Hello-World", Owner: "octocat", Standing: model.StandingOwner, Threads: 4},
			{Repo: "acme-corp/.github", Owner: "acme-corp", Standing: model.StandingMember, OrgPublic: &on, Threads: 1},
		},
		Unlinked: []model.UnlinkedAuthor{
			{Repo: "octocat/Hello-World", Name: "The Octocat", Email: "octocat@example.com", Commits: 12, Match: "address"},
			// A name match where GitHub gave no address at all.
			{Repo: "octocat/Hello-World", Name: "The Octocat", Commits: 2, Match: "name"},
			// Somebody else: a name, a count, and no address.
			{Repo: "octocat/widget.py", Name: "A Friend", Commits: 3},
			{Repo: "octocat/Hello-World", Commits: 1},
		},
		Signing: []model.SigningKey{
			// A key id, a version 4 fingerprint and a version 6 one.
			{Kind: "pgp", Key: "AAAABBBBCCCCDDDD", Commits: 9},
			{Kind: "pgp", Key: strings.Repeat("AB", 20), Commits: 3},
			{Kind: "pgp", Key: strings.Repeat("AB", 32), Commits: 1},
			{Kind: "ssh", Key: "SHA256:" + strings.Repeat("a", 43), Commits: 4},
			{Kind: "web", Key: "4AEE18F83AFDEB23", Commits: 89},
			// An x509 signature names no key the scan can read.
			{Kind: "x509", Commits: 1},
		},
		Calendar: []model.CalendarDay{{Date: "2025-01-01"}, {Date: "2024-02-29", Count: 7}},
		Circle: &model.Circle{
			FollowingTotal: 64, FollowingRead: 64, FollowersTotal: 117, FollowersRead: 100,
			FollowingLocations: []model.Tally{{Value: "Ha Noi, Viet Nam", Count: 12}, {Value: "@acme-corp", Count: 1}},
			FollowerCompanies:  []model.Tally{{Value: "acme-corp", Count: 5}},
		},
		Deployments: []model.Deployment{
			{Repo: "octocat/Hello-World", Environment: "production", Host: "one.example.com", By: "a-hosting-app", Count: 40},
			// An environment whose address the newest status never named.
			{Repo: "octocat/Hello-World", Environment: "preview - a branch", Count: 2},
			{Repo: "octocat/widget.py", Environment: "github-pages", Host: "octocat.example.com", By: "pages-build-deployment", Count: 1},
		},
		StarLists: []model.StarList{
			{Name: "Tools I use", Slug: "tools", URL: "https://github.com/stars/octocat/lists/tools", Description: "day to day", Repos: 21},
			{Name: "To read", Slug: "to-read_2", URL: "https://github.com/stars/octocat/lists/to-read_2"},
		},
		CodeMentions: []model.CodeMention{
			{Kind: "codeowners", Repo: "acme-corp/app", Owner: "acme-corp", Path: "CODEOWNERS", Excerpt: "docs/ @octocat", URL: "https://github.com/acme-corp/app/blob/HEAD/CODEOWNERS"},
			{Kind: "address", Repo: "a-friend/lib", Owner: "a-friend", Path: "vendor/one/go.mod", Excerpt: "octocat@example.com", URL: "https://github.com/a-friend/lib/blob/HEAD/vendor/one/go.mod"},
			{Kind: "login", Repo: "a-friend/lib", Path: "AUTHORS.md", URL: "https://github.com/a-friend/lib/blob/HEAD/AUTHORS.md"},
		},
		Commits: []model.Commit{
			{Repo: "octocat/Hello-World", SHA: sha, SigKind: "web", SigKey: "4AEE18F83AFDEB23", SigReason: "valid"},
			{Repo: "octocat/Hello-World", SHA: strings.Repeat("c", 40), SigReason: "unsigned"},
			{Repo: "octocat/Hello-World", SHA: strings.Repeat("d", 40), SigKind: "x509", SigReason: "unverified_email"},
		},
		PRs: []model.PullRequest{
			{Repo: "acme-corp/app", Number: 1, Association: "COLLABORATOR"},
			{Repo: "acme-corp/app", Number: 2, Association: "FIRST_TIME_CONTRIBUTOR"},
			{Repo: "acme-corp/app", Number: 3},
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
		"issues":        {len(rep.Issues), len(want.Issues)},
		"removed":       {len(rep.Removed), len(want.Removed)},
		"elsewhere":     {len(rep.Presence), len(want.Presence)},
		"packages":      {len(rep.Packages), len(want.Packages)},
		"snapshots":     {len(rep.Snapshots), len(want.Snapshots)},
		"web mentions":  {len(rep.WebMentions), len(want.WebMentions)},
		"pinned":        {len(rep.Extras.Pinned), len(want.Extras.Pinned)},
		"sponsoring":    {len(rep.Extras.Sponsoring), len(want.Extras.Sponsoring)},
		"access":        {len(rep.Access), len(want.Access)},
		"unlinked":      {len(rep.Unlinked), len(want.Unlinked)},
		"signing keys":  {len(rep.Signing), len(want.Signing)},
		"calendar":      {len(rep.Calendar), len(want.Calendar)},
		"deployments":   {len(rep.Deployments), len(want.Deployments)},
		"star lists":    {len(rep.StarLists), len(want.StarLists)},
		"code mentions": {len(rep.CodeMentions), len(want.CodeMentions)},
		"commits":       {len(rep.Commits), len(want.Commits)},
		"pull requests": {len(rep.PRs), len(want.PRs)},
	} {
		if n[0] != n[1] {
			t.Errorf("%s: %d of %d kept", name, n[0], n[1])
		}
	}
	if rep.Extras.Pronouns != "they/them" || rep.Extras.Sponsors == nil || *rep.Extras.Sponsors != 1 {
		t.Errorf("the account's own words were altered: %+v", rep.Extras)
	}
	// The fields GitHub writes on a record that is about something else are
	// cleared and not dropped, so a legitimate one has to survive whole.
	if rep.Commits[0].SigKind != "web" || rep.Commits[0].SigKey != "4AEE18F83AFDEB23" || rep.Commits[0].SigReason != "valid" {
		t.Errorf("a signature a scan wrote was scrubbed: %+v", rep.Commits[0])
	}
	if rep.PRs[0].Association != "COLLABORATOR" || rep.Issues[0].Association != "MEMBER" {
		t.Errorf("a standing a scan wrote was scrubbed: %q and %q", rep.PRs[0].Association, rep.Issues[0].Association)
	}
	if rep.Circle == nil || len(rep.Circle.FollowingLocations) != 2 || rep.Circle.FollowersRead != 100 {
		t.Errorf("the circle after cleaning: %+v", rep.Circle)
	}

	// Every standing, kind and reason the report format defines is one Clean
	// knows. One added to the model and not here would have its rows dropped.
	for _, standing := range []string{model.StandingCollaborator, model.StandingMember, model.StandingOwner} {
		row := &model.Report{Target: "octocat", Access: []model.Access{{Repo: "acme-corp/app", Owner: "acme-corp", Standing: standing}}}
		if Clean(row) != 0 {
			t.Errorf("an access row of standing %q was dropped", standing)
		}
	}
	for _, kind := range []string{"pgp", "ssh", "x509", "web"} {
		row := &model.Report{Target: "octocat", Signing: []model.SigningKey{{Kind: kind, Key: "AAAABBBBCCCCDDDD"}}}
		if Clean(row) != 0 {
			t.Errorf("a key of kind %q was dropped", kind)
		}
	}
	for _, match := range []string{"name", "address"} {
		row := &model.Report{Target: "octocat", Unlinked: []model.UnlinkedAuthor{{Repo: "octocat/one", Match: match, Email: "octocat@example.com"}}}
		if Clean(row) != 0 {
			t.Errorf("an unlinked author matched by %q was dropped", match)
		}
	}
	for _, kind := range []string{"codeowners", "address", "login"} {
		row := &model.Report{Target: "octocat", CodeMentions: []model.CodeMention{
			{Kind: kind, Repo: "a-friend/lib", Path: "x", URL: "https://github.com/a-friend/lib/blob/HEAD/x"}}}
		if Clean(row) != 0 {
			t.Errorf("a code mention of kind %q was dropped", kind)
		}
	}
	for _, word := range []string{"OWNER", "MEMBER", "COLLABORATOR", "CONTRIBUTOR", "FIRST_TIME_CONTRIBUTOR", "FIRST_TIMER", "NONE"} {
		row := &model.Report{Target: "octocat", Issues: []model.Issue{{Repo: "acme-corp/app", Association: word}}}
		if Clean(row) != 0 || row.Issues[0].Association != word {
			t.Errorf("the standing %q was scrubbed off a thread", word)
		}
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

// TestCleanDropsWhatAScanNeverWritesInThePassingSections is the other side of
// the guard for the sections read off records that are about something else.
// None of these rows is read back by a later collector, so none can steer a
// request: what a bad one can do is make a claim. A standing the report format
// does not define would be shown as something; a host with credentials in it
// shows one name and means another; an address on a row that nothing ties to
// the account is a stranger's, and this tool does not carry those.
func TestCleanDropsWhatAScanNeverWritesInThePassingSections(t *testing.T) {
	good := model.Access{Repo: "acme-corp/app", Owner: "acme-corp", Standing: model.StandingCollaborator}
	access := func(change func(*model.Access)) model.Access {
		v := good
		change(&v)
		return v
	}
	key := model.SigningKey{Kind: "pgp", Key: "AAAABBBBCCCCDDDD", Commits: 3}
	withKey := func(change func(*model.SigningKey)) model.SigningKey {
		v := key
		change(&v)
		return v
	}
	deploy := model.Deployment{Repo: "octocat/one", Environment: "production", Host: "one.example.com", By: "an-app", Count: 2}
	withDeploy := func(change func(*model.Deployment)) model.Deployment {
		v := deploy
		change(&v)
		return v
	}
	list := model.StarList{Name: "Tools", Slug: "tools", URL: "https://github.com/stars/octocat/lists/tools"}
	withList := func(change func(*model.StarList)) model.StarList {
		v := list
		change(&v)
		return v
	}
	mention := model.CodeMention{Kind: "codeowners", Repo: "acme-corp/app", Owner: "acme-corp", Path: "CODEOWNERS", URL: "https://github.com/acme-corp/app/blob/HEAD/CODEOWNERS"}
	withMention := func(change func(*model.CodeMention)) model.CodeMention {
		v := mention
		change(&v)
		return v
	}

	cases := map[string]*model.Report{
		"access in a path that climbs":      {Access: []model.Access{access(func(v *model.Access) { v.Repo = "../../user" })}},
		"access with an unknown standing":   {Access: []model.Access{access(func(v *model.Access) { v.Standing = "admin" })}},
		"access with no standing":           {Access: []model.Access{access(func(v *model.Access) { v.Standing = "" })}},
		"access, standing in another case":  {Access: []model.Access{access(func(v *model.Access) { v.Standing = "Collaborator" })}},
		"access filed under another owner":  {Access: []model.Access{access(func(v *model.Access) { v.Owner = "octocat" })}},
		"access with no owner":              {Access: []model.Access{access(func(v *model.Access) { v.Owner = "" })}},
		"unlinked in a bad repository":      {Unlinked: []model.UnlinkedAuthor{{Repo: "octocat/..", Match: "name"}}},
		"unlinked, address with no match":   {Unlinked: []model.UnlinkedAuthor{{Repo: "octocat/one", Email: "a-friend@example.com"}}},
		"unlinked with an unknown match":    {Unlinked: []model.UnlinkedAuthor{{Repo: "octocat/one", Match: "hunch", Email: "octocat@example.com"}}},
		"unlinked, address that is not one": {Unlinked: []model.UnlinkedAuthor{{Repo: "octocat/one", Match: "name", Email: "not an address"}}},
		"unlinked, name with an escape":     {Unlinked: []model.UnlinkedAuthor{{Repo: "octocat/one", Name: "a\x1b[2Jb"}}},
		"unlinked, name far too long":       {Unlinked: []model.UnlinkedAuthor{{Repo: "octocat/one", Name: strings.Repeat("a", 501)}}},
		"key of an unknown kind":            {Signing: []model.SigningKey{withKey(func(v *model.SigningKey) { v.Kind = "minisign" })}},
		"key of no kind":                    {Signing: []model.SigningKey{withKey(func(v *model.SigningKey) { v.Kind = "" })}},
		"key that is not hex":               {Signing: []model.SigningKey{withKey(func(v *model.SigningKey) { v.Key = "ZZZZBBBBCCCCDDDD" })}},
		"key in lower case hex":             {Signing: []model.SigningKey{withKey(func(v *model.SigningKey) { v.Key = "aaaabbbbccccdddd" })}},
		"key of an odd length":              {Signing: []model.SigningKey{withKey(func(v *model.SigningKey) { v.Key = "AAAABBBBCCCCDDDDEE" })}},
		"key that is a whole address":       {Signing: []model.SigningKey{withKey(func(v *model.SigningKey) { v.Key = "https://evil.example/k" })}},
		"ssh key with no digest":            {Signing: []model.SigningKey{withKey(func(v *model.SigningKey) { v.Kind, v.Key = "ssh", "SHA256:short" })}},
		"calendar day that is not a date":   {Calendar: []model.CalendarDay{{Date: "yesterday"}}},
		"calendar day that does not exist":  {Calendar: []model.CalendarDay{{Date: "2025-02-30"}}},
		"calendar day with no date":         {Calendar: []model.CalendarDay{{Count: 3}}},
		"calendar day with the time on it":  {Calendar: []model.CalendarDay{{Date: "2025-01-01T00:00:00Z"}}},
		"calendar day counted backwards":    {Calendar: []model.CalendarDay{{Date: "2025-01-01", Count: -1}}},
		"tally with no value":               {Circle: &model.Circle{FollowingLocations: []model.Tally{{Value: " ", Count: 2}}}},
		"tally counted backwards":           {Circle: &model.Circle{FollowingLocations: []model.Tally{{Value: "Hanoi", Count: -1}}}},
		"tally with an escape in it":        {Circle: &model.Circle{FollowerCompanies: []model.Tally{{Value: "acme\x1b[2Jcorp", Count: 1}}}},
		"tally far too long":                {Circle: &model.Circle{FollowerLocations: []model.Tally{{Value: strings.Repeat("a", 201), Count: 1}}}},
		"a circle read backwards":           {Circle: &model.Circle{FollowersRead: -1}},
		"deployment in a bad repository":    {Deployments: []model.Deployment{withDeploy(func(v *model.Deployment) { v.Repo = "octocat/one/extra" })}},
		"deployment host that is a URL":     {Deployments: []model.Deployment{withDeploy(func(v *model.Deployment) { v.Host = "https://one.example.com/" })}},
		"deployment host with credentials":  {Deployments: []model.Deployment{withDeploy(func(v *model.Deployment) { v.Host = "github.com@evil.example" })}},
		"deployment host with a port":       {Deployments: []model.Deployment{withDeploy(func(v *model.Deployment) { v.Host = "one.example.com:8443" })}},
		"deployment host with a path":       {Deployments: []model.Deployment{withDeploy(func(v *model.Deployment) { v.Host = "one.example.com/admin" })}},
		"deployment host with an escape":    {Deployments: []model.Deployment{withDeploy(func(v *model.Deployment) { v.Host = "one.example.com\x1b[2J" })}},
		"deployment counted backwards":      {Deployments: []model.Deployment{withDeploy(func(v *model.Deployment) { v.Count = -1 })}},
		"star list with no slug":            {StarLists: []model.StarList{withList(func(v *model.StarList) { v.Slug = "" })}},
		"star list, slug that climbs":       {StarLists: []model.StarList{withList(func(v *model.StarList) { v.Slug = "../../octocat" })}},
		"star list off github.com":          {StarLists: []model.StarList{withList(func(v *model.StarList) { v.URL = "https://evil.example/stars" })}},
		"star list on a look-alike host":    {StarLists: []model.StarList{withList(func(v *model.StarList) { v.URL = "https://github.com.evil.example/x" })}},
		"star list with a script address":   {StarLists: []model.StarList{withList(func(v *model.StarList) { v.URL = "javascript:alert(1)" })}},
		"star list with no name":            {StarLists: []model.StarList{withList(func(v *model.StarList) { v.Name = " " })}},
		"code mention of an unknown kind":   {CodeMentions: []model.CodeMention{withMention(func(v *model.CodeMention) { v.Kind = "readme" })}},
		"code mention in a bad repository":  {CodeMentions: []model.CodeMention{withMention(func(v *model.CodeMention) { v.Repo = "a b/c" })}},
		"code mention off github.com":       {CodeMentions: []model.CodeMention{withMention(func(v *model.CodeMention) { v.URL = "https://evil.example/f" })}},
		"code mention with credentials":     {CodeMentions: []model.CodeMention{withMention(func(v *model.CodeMention) { v.URL = "https://github.com@evil.example/f" })}},
		"code mention of another owner":     {CodeMentions: []model.CodeMention{withMention(func(v *model.CodeMention) { v.Owner = "octocat" })}},
		"code mention, excerpt far too big": {CodeMentions: []model.CodeMention{withMention(func(v *model.CodeMention) { v.Excerpt = strings.Repeat("a", 1001) })}},
		"code mention, excerpt escape":      {CodeMentions: []model.CodeMention{withMention(func(v *model.CodeMention) { v.Excerpt = "a\x1b[2Jb" })}},
	}
	for name, rep := range cases {
		rep.Target = "octocat"
		if dropped := Clean(rep); dropped != 1 {
			t.Errorf("%s: dropped = %d, want 1", name, dropped)
		}
		left := len(rep.Access) + len(rep.Unlinked) + len(rep.Signing) + len(rep.Calendar) +
			len(rep.Deployments) + len(rep.StarLists) + len(rep.CodeMentions)
		if c := rep.Circle; c != nil {
			left += len(c.FollowingLocations) + len(c.FollowingCompanies) + len(c.FollowerLocations) + len(c.FollowerCompanies)
		}
		if left != 0 {
			t.Errorf("%s: the record survived", name)
		}
	}
}

// TestCleanScrubsAFieldAndKeepsTheRecord: a word GitHub writes beside a
// commit or a thread is not a reason to throw the commit or the thread away.
// The value goes, the record stays, and the loss is counted.
func TestCleanScrubsAFieldAndKeepsTheRecord(t *testing.T) {
	sha := strings.Repeat("a", 40)
	cases := map[string]struct {
		report *model.Report
		field  func(*model.Report) string
	}{
		"a signature of an unknown kind": {
			&model.Report{Commits: []model.Commit{{Repo: "octocat/one", SHA: sha, SigKind: "minisign"}}},
			func(r *model.Report) string { return r.Commits[0].SigKind }},
		"a key that is not a key": {
			&model.Report{Commits: []model.Commit{{Repo: "octocat/one", SHA: sha, SigKey: "https://evil.example/k"}}},
			func(r *model.Report) string { return r.Commits[0].SigKey }},
		"a verdict GitHub does not write": {
			&model.Report{Commits: []model.Commit{{Repo: "octocat/one", SHA: sha, SigReason: "TOTALLY VALID"}}},
			func(r *model.Report) string { return r.Commits[0].SigReason }},
		"a verdict with an escape in it": {
			&model.Report{Commits: []model.Commit{{Repo: "octocat/one", SHA: sha, SigReason: "valid\x1b[2J"}}},
			func(r *model.Report) string { return r.Commits[0].SigReason }},
		"a standing on a pull request": {
			&model.Report{PRs: []model.PullRequest{{Repo: "acme-corp/app", Association: "ADMINISTRATOR"}}},
			func(r *model.Report) string { return r.PRs[0].Association }},
		"a standing in the wrong case": {
			&model.Report{Issues: []model.Issue{{Repo: "acme-corp/app", Association: "collaborator"}}},
			func(r *model.Report) string { return r.Issues[0].Association }},
	}
	for name, c := range cases {
		c.report.Target = "octocat"
		dropped := Clean(c.report)
		if dropped != 1 {
			t.Errorf("%s: dropped = %d, want 1", name, dropped)
		}
		if got := c.field(c.report); got != "" {
			t.Errorf("%s: the value survived as %q", name, got)
		}
		if len(c.report.Commits)+len(c.report.PRs)+len(c.report.Issues) != 1 {
			t.Errorf("%s: the record was thrown away over one field", name)
		}
	}
}

// TestCleanBoundsTheCalendarAndTheTallies: the lists that can be long are
// cut, and what was cut is counted so the report says so.
func TestCleanBoundsTheCalendarAndTheTallies(t *testing.T) {
	day := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	rep := &model.Report{Target: "octocat"}
	for i := 0; i < maxCalendarDays+10; i++ {
		rep.Calendar = append(rep.Calendar, model.CalendarDay{Date: day.AddDate(0, 0, i).Format("2006-01-02")})
	}
	circle := &model.Circle{}
	for i := 0; i < maxCircleTallies+5; i++ {
		circle.FollowingLocations = append(circle.FollowingLocations, model.Tally{Value: fmt.Sprint("place ", i), Count: 1})
	}
	rep.Circle = circle
	if dropped := Clean(rep); dropped != 15 {
		t.Errorf("dropped = %d, want 15", dropped)
	}
	if len(rep.Calendar) != maxCalendarDays || len(rep.Circle.FollowingLocations) != maxCircleTallies {
		t.Errorf("%d days and %d tallies survived", len(rep.Calendar), len(rep.Circle.FollowingLocations))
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
