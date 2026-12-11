package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

const (
	pkNpmHost     = "registry.npmjs.org"
	pkNpmPath     = "/-/v1/search"
	pkPyPIHost    = "pypi.org"
	pkCratesHost  = "crates.io"
	pkCratesUser  = "/api/v1/users/target"
	pkCratesList  = "/api/v1/crates"
	pkNpmNothing  = `{"objects":[],"total":0,"time":"2026-12-11T06:32:16.771Z"}`
	pkDownPage    = "<html><body>down for maintenance</body></html>"
	pkCratesEmpty = `{"crates":[],"meta":{"total":0,"next_page":null,"prev_page":null}}`
)

// pkNpmPackage is one result of the registry's search. The first account is
// the publisher and all of them maintain it. Each comes with an address, as
// the registry sends it, and no address may come out the other end.
func pkNpmPackage(name, repository string, accounts ...string) map[string]any {
	who := func(account string) map[string]any {
		return map[string]any{"username": account, "email": account + "@example.com"}
	}
	maintainers := []any{}
	for _, account := range accounts {
		maintainers = append(maintainers, who(account))
	}
	links := map[string]any{"npm": "https://www.npmjs.com/package/" + name, "homepage": "https://example.org/" + name}
	if repository != "" {
		links["repository"] = repository
	}
	pkg := map[string]any{
		"name": name, "version": "1.2.3", "description": "does one thing", "date": "2026-10-10T21:14:49.621Z",
		"keywords": []string{}, "license": "MIT", "links": links, "maintainers": maintainers,
	}
	if len(accounts) > 0 {
		pkg["publisher"] = who(accounts[0])
	}
	return map[string]any{
		"package": pkg, "downloads": map[string]any{"monthly": 133, "weekly": 29},
		"dependents": 0, "searchScore": 78.5, "flags": map[string]any{"insecure": 0},
	}
}

// pkByWorkflow turns a result into one published through a trusted workflow,
// where the registry names "GitHub Actions" as the publisher.
func pkByWorkflow(object map[string]any) map[string]any {
	object["package"].(map[string]any)["publisher"] = map[string]any{
		"username": "GitHub Actions", "email": "workflow@example.com",
		"trustedPublisher": map[string]any{"id": "github", "oidcConfigId": "0641"},
		"approver":         map[string]any{"name": "target-npm", "email": "approver@example.com"},
	}
	// The same field arrives as a number in one result and as text in the
	// next.
	object["dependents"] = "12949"
	return object
}

func pkNpmAnswer(t *testing.T, total int, objects ...map[string]any) string {
	list := make([]any, 0, len(objects))
	for _, o := range objects {
		list = append(list, o)
	}
	return toJSON(t, map[string]any{"objects": list, "total": total, "time": "2026-12-11T06:32:16.771Z"})
}

// pkNpm answers the registry's search by the text asked for: answers maps a
// text to the pages it has. Any other text finds nothing.
func pkNpm(out *fakeOutside, answers map[string][]string) {
	out.on(pkNpmHost, pkNpmPath).replyFunc(func(r outsideRequest) (int, string) {
		text, _ := url.QueryUnescape(r.param("text"))
		from, _ := strconv.Atoi(r.param("from"))
		pages := answers[text]
		if page := from / npmPageSize; page < len(pages) {
			return http.StatusOK, pages[page]
		}
		return http.StatusOK, pkNpmNothing
	})
}

// pkNpmAsked lists the searches sent to the registry, as "text" or
// "text from N".
func pkNpmAsked(out *fakeOutside) []string {
	var asked []string
	for _, r := range out.requestsTo(pkNpmHost) {
		text, _ := url.QueryUnescape(r.param("text"))
		if from := r.param("from"); from != "" {
			text += " from " + from
		}
		asked = append(asked, text)
	}
	return asked
}

// pkPyPIProject is a project as PyPI serves it. over replaces fields of its
// info record.
func pkPyPIProject(t *testing.T, name string, over map[string]any) string {
	info := map[string]any{
		"name": name, "version": "2.0.0", "summary": "a library", "yanked": false,
		"author": nil, "author_email": "A Name <author@example.com>, Other Person <other@example.com>",
		"maintainer": nil, "maintainer_email": "Someone Else <maintainer@example.com>",
		"home_page": nil, "package_url": "https://pypi.org/project/" + name + "/",
		"project_urls": map[string]any{"Documentation": "https://example.org/docs", "Source": "https://github.com/target/" + name},
		"downloads":    map[string]any{"last_day": -1, "last_month": -1, "last_week": -1},
	}
	for k, v := range over {
		info[k] = v
	}
	return toJSON(t, map[string]any{
		"info": info, "last_serial": 37059094,
		"ownership": map[string]any{"organization": nil, "roles": []any{
			map[string]any{"role": "Owner", "user": "target-pypi"},
			map[string]any{"role": "Maintainer", "user": "a-friend"},
		}},
		"releases": map[string]any{"1.0.0": []any{}},
		"urls": []any{
			map[string]any{"upload_time": "2026-05-14T19:25:26", "upload_time_iso_8601": "2026-05-14T19:25:26.443000Z", "packagetype": "bdist_wheel"},
			map[string]any{"upload_time": "2026-05-14T19:25:27", "upload_time_iso_8601": "2026-05-14T19:25:27.735762Z", "packagetype": "sdist"},
		},
		"vulnerabilities": []any{},
	})
}

func pkCrate(name string, repository any) map[string]any {
	return map[string]any{
		"id": name, "name": name, "updated_at": "2026-11-23T06:21:21.769182Z", "created_at": "2019-10-05T19:52:26.646502Z",
		"versions": nil, "keywords": nil, "badges": []any{}, "downloads": 1299536803, "recent_downloads": 349053571,
		"default_version": "1.0.105", "num_versions": 107, "yanked": false,
		"max_version": "1.0.105", "newest_version": "1.0.106", "max_stable_version": "1.0.105",
		"description": "a crate", "homepage": nil, "documentation": "https://example.org/" + name, "repository": repository,
	}
}

func pkCratesPage(t *testing.T, total int, crates ...map[string]any) string {
	list := make([]any, 0, len(crates))
	for _, c := range crates {
		list = append(list, c)
	}
	return toJSON(t, map[string]any{"crates": list, "meta": map[string]any{"total": total, "next_page": nil, "prev_page": nil}})
}

// pkFillerCrates is n crates that point at no repository of the account's.
func pkFillerCrates(n, from int) []map[string]any {
	out := make([]map[string]any, 0, n)
	for i := range n {
		out = append(out, pkCrate(fmt.Sprintf("filler-%03d", from+i), nil))
	}
	return out
}

// pkFillerPackages is n npm results that point at somebody else's repository.
func pkFillerPackages(n, from int) []map[string]any {
	out := make([]map[string]any, 0, n)
	for i := range n {
		out = append(out, pkNpmPackage(fmt.Sprintf("filler-%04d", from+i), "https://github.com/acme-corp/platform", "a-friend"))
	}
	return out
}

func pkRepo(name, language string, stars int) model.Repo {
	return model.Repo{FullName: "target/" + name, Owner: "target", Name: name, Language: language, Stars: stars, Relation: "owned"}
}

// pkNobody makes every registry answer that it has nothing.
func pkNobody(out *fakeOutside) {
	pkNpm(out, nil)
	out.on(pkPyPIHost, "/pypi/").reply(http.StatusNotFound, `{"message": "Not Found"}`)
	out.on(pkCratesHost, "/api/v1/users/").reply(http.StatusNotFound, `{"errors":[{"detail":"Not Found"}]}`)
	out.on(pkCratesHost, pkCratesList).reply(http.StatusOK, pkCratesEmpty)
}

// pkTask is a scan of "target" whose profile and repositories were read.
func pkTask(out *fakeOutside, repos ...model.Repo) *Task {
	task := NewTask(nil, "target", DefaultOptions())
	task.SetProfile(model.Profile{Login: "target", ID: ewTargetID})
	task.Ran(Profile{}.Name())
	task.SetRepos(repos)
	task.Ran(Repos{}.Name())
	out.attach(task)
	return task
}

// pkEverybody makes every registry hold something of the account's, and
// returns the repositories that go with it.
func pkEverybody(t *testing.T, out *fakeOutside) []model.Repo {
	pkNobody(out)
	alpha := pkNpmPackage("alpha", "git+https://github.com/target/alpha.git", "target-npm")
	pkNpm(out, map[string][]string{
		"target": {pkNpmAnswer(t, 1, alpha)},
		"maintainer:target-npm": {pkNpmAnswer(t, 2, alpha,
			pkNpmPackage("Delta", "github:target/delta", "target-npm", "a-friend"))},
	})
	out.on(pkPyPIHost, "/pypi/big-lib/json").reply(http.StatusOK, pkPyPIProject(t, "big-lib", nil))
	out.on(pkCratesHost, pkCratesUser).reply(http.StatusOK, ewCratesUser(t, "target", "https://github.com/target", ewTargetID))
	out.on(pkCratesHost, pkCratesList).reply(http.StatusOK, pkCratesPage(t, 1, pkCrate("own-crate", "https://github.com/target/own-crate")))
	return []model.Repo{pkRepo("alpha", "JavaScript", 3), pkRepo("delta", "JavaScript", 2), pkRepo("big-lib", "Python", 9), pkRepo("own-crate", "Rust", 1)}
}

func pkFound(report model.Report) map[string]model.Package {
	out := make(map[string]model.Package, len(report.Packages))
	for _, p := range report.Packages {
		out[p.Registry+"/"+p.Name] = p
	}
	return out
}

func pkOrder(report model.Report) []string {
	out := make([]string, 0, len(report.Packages))
	for _, p := range report.Packages {
		out = append(out, p.Registry+"/"+p.Name)
	}
	return out
}

// TestPackagesReadsThreeRegistries is the whole picture, on the plan of a
// scan with no token: none of this asks GitHub, so none of it is cut.
func TestPackagesReadsThreeRegistries(t *testing.T) {
	out := newFakeOutside(t)
	repos := pkEverybody(t, out)
	task := pkTask(out, repos...)
	task.Opts = DefaultOptions().Anonymous()
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	// Sorted by registry, then by name without regard to case.
	if got, want := strings.Join(pkOrder(report), " "), "crates.io/own-crate npm/alpha npm/Delta pypi/big-lib"; got != want {
		t.Fatalf("packages = %s, want %s", got, want)
	}
	found := pkFound(report)

	crate := found["crates.io/own-crate"]
	// The list is of crates the account owns, so it is recorded as an owner
	// and not as whoever pushed the newest version.
	if crate.Prov.Confidence != model.Verified || crate.Repo != "target/own-crate" || crate.Publisher != "" || strings.Join(crate.Maintainers, " ") != "target" ||
		crate.URL != "https://crates.io/crates/own-crate" || crate.Version != "1.0.106" || crate.Downloads != 1299536803 ||
		!crate.UpdatedAt.Equal(time.Date(2026, 11, 23, 6, 21, 21, 769182000, time.UTC)) {
		t.Errorf("the crate is recorded as %+v", crate)
	}
	lib := found["pypi/big-lib"]
	if lib.Prov.Confidence != model.Inferred || lib.Repo != "target/big-lib" || lib.URL != "https://pypi.org/project/big-lib/" ||
		lib.Version != "2.0.0" || lib.Publisher != "A Name, Other Person" || strings.Join(lib.Maintainers, " ") != "target-pypi a-friend" ||
		!lib.UpdatedAt.Equal(time.Date(2026, 5, 14, 19, 25, 27, 735762000, time.UTC)) {
		t.Errorf("the PyPI package is recorded as %+v", lib)
	}
	if !strings.Contains(lib.Prov.Note, "The publisher is free text typed by whoever uploaded it") {
		t.Errorf("the PyPI row does not say what its publisher is: %q", lib.Prov.Note)
	}
	alpha := found["npm/alpha"]
	if alpha.Prov.Confidence != model.Inferred || alpha.Repo != "target/alpha" || alpha.Publisher != "target-npm" ||
		alpha.URL != "https://www.npmjs.com/package/alpha" || alpha.Downloads != 133 || alpha.Version != "1.2.3" {
		t.Errorf("the npm package is recorded as %+v", alpha)
	}
	if delta := found["npm/Delta"]; delta.Repo != "target/delta" || strings.Join(delta.Maintainers, " ") != "target-npm a-friend" {
		t.Errorf("the package found through the registry account is recorded as %+v", delta)
	}

	for label, want := range map[string]int{"Packages on npm": 2, "Packages on PyPI": 1, "Packages on crates.io": 1} {
		if s, ok := statOf(report, label); !ok || s.Value != want {
			t.Errorf("%s = %+v (found %v), want %d", label, s, ok, want)
		}
	}
	if gaps := gapsOf(report, "packages"); len(gaps) != 0 {
		t.Errorf("everything was read, but gaps were recorded: %v", gaps)
	}
	if !hasNote(report, "packages", "A package published under another name by an account of another name is not found this way") {
		t.Errorf("the report does not say what this way of reading cannot find: %v", warningsOf(report, "packages"))
	}

	// The registry account that maintains most of what was found, as a
	// lead: nobody states that it is the account's.
	if len(report.Presence) != 1 {
		t.Fatalf("accounts elsewhere = %+v, want the one npm account", report.Presence)
	}
	npm := report.Presence[0]
	if npm.Platform != "npm" || npm.Handle != "target-npm" || npm.URL != "https://www.npmjs.com/~target-npm" ||
		npm.Basis != model.BasisPackages || npm.Via != "npm registry" || npm.Prov.Confidence != model.Inferred ||
		!strings.Contains(npm.Detail, "maintains 2 of the 2 packages") {
		t.Errorf("the npm account is recorded as %+v", npm)
	}

	// The registry is asked for the name, for the account of that name in
	// lower case, and then for the account the packages pointed to.
	if got, want := strings.Join(pkNpmAsked(out), " | "), "target | maintainer:target | maintainer:target-npm"; got != want {
		t.Errorf("npm was asked %q, want %q", got, want)
	}
	if got := out.requestsTo(pkNpmHost)[0].param("size"); got != "250" {
		t.Errorf("npm was asked for %s results a page", got)
	}
	list := out.requestsTo(pkCratesHost)[1]
	if list.Path != pkCratesList || list.param("user_id") != "77" || list.param("per_page") != "100" {
		t.Errorf("the crates were asked for with %+v", list)
	}

	// No address of anybody: the registries send one beside every name.
	text := reportText(t, report)
	for _, leak := range []string{"@example.com", "author@", "maintainer@", "approver@", "Someone Else"} {
		if strings.Contains(text, leak) {
			t.Errorf("%q reached the report", leak)
		}
	}
}

// TestPackagesNpmKeepsOnlyTheAccountsRepositories is about the one test a
// package has to pass: its own repository link is a repository of this
// account. A name that contains the account's, a repository called like it
// under another owner, and another host with github.com in its path are all
// somebody else.
func TestPackagesNpmKeepsOnlyTheAccountsRepositories(t *testing.T) {
	out := newFakeOutside(t)
	pkNobody(out)
	pkNpm(out, map[string][]string{"target": {pkNpmAnswer(t, 20,
		pkNpmPackage("alpha", "git+https://github.com/target/alpha.git", "target-npm"),
		pkByWorkflow(pkNpmPackage("@target-npm/beta", "git+ssh://git@github.com/Target/Beta.git", "target-npm")),
		pkNpmPackage("gamma-copy", "git://github.com/target/gamma.git", "a-friend"),
		pkNpmPackage("short-hand", "target/alpha", "target-npm"),

		pkNpmPackage("longer-owner", "https://github.com/target-other/alpha", "a-friend"),
		pkNpmPackage("owner-prefix", "https://github.com/targe/alpha", "a-friend"),
		pkNpmPackage("repo-named-like-it", "https://github.com/a-friend/target", "a-friend"),
		pkNpmPackage("other-host", "https://github.com.example.org/target/alpha", "a-friend"),
		pkNpmPackage("host-in-path", "https://example.org/github.com/target/alpha", "a-friend"),
		pkNpmPackage("host-in-query", "https://example.org/?to=https://github.com/target/alpha", "a-friend"),
		pkNpmPackage("a-gist", "https://gist.github.com/target/abcdef", "a-friend"),
		pkNpmPackage("no-repository", "https://github.com/target", "a-friend"),
		pkNpmPackage("no-link", "", "a-friend"),
		pkNpmPackage("stepping-out", "https://github.com/target/alpha/../../a-friend/other", "a-friend"),
		pkNpmPackage("escaped-step", "https://github.com/target/%2e%2e/a-friend", "a-friend"),
		pkNpmPackage("other-forge", "https://gitlab.com/target/alpha", "a-friend"),
		pkNpmPackage("short-other", "target-other/alpha", "a-friend"),
		pkNpmPackage("scp-other-host", "git@github.com.example.org:target/alpha.git", "a-friend"),
		pkNpmPackage("user-is-not-host", "https://github.com@example.org/target/alpha", "a-friend"),
		pkNpmPackage("gitlab-shorthand", "gitlab:target/alpha", "a-friend"),
	)}})
	task := pkTask(out, pkRepo("alpha", "JavaScript", 1), pkRepo("beta", "JavaScript", 1))
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if got, want := strings.Join(pkOrder(report), " "), "npm/@target-npm/beta npm/alpha npm/gamma-copy npm/short-hand"; got != want {
		t.Fatalf("packages = %s, want %s", got, want)
	}
	found := pkFound(report)

	// Written the way GitHub writes the repository, when the report holds
	// it, whatever the link's own spelling.
	beta := found["npm/@target-npm/beta"]
	if beta.Repo != "target/beta" || beta.URL != "https://www.npmjs.com/package/@target-npm/beta" {
		t.Errorf("the scoped package is recorded as %+v", beta)
	}
	// "GitHub Actions" is a workflow, not an account on the registry.
	if beta.Publisher != "" || !strings.Contains(beta.Prov.Note, "Published by an automated workflow") || strings.Join(beta.Maintainers, " ") != "target-npm" {
		t.Errorf("a package published by a workflow is recorded as %+v", beta)
	}
	// A copy published by somebody else is kept, because it does point at
	// the repository, and it is why every npm row is a lead.
	gamma := found["npm/gamma-copy"]
	if gamma.Publisher != "a-friend" || gamma.Repo != "target/gamma" || !strings.Contains(gamma.Prov.Note, "The repository is not among those read in this scan") {
		t.Errorf("the copy is recorded as %+v", gamma)
	}
	for key, p := range found {
		if p.Prov.Confidence != model.Inferred || !strings.Contains(p.Prov.Note, "a copy published by somebody else keeps the same link") {
			t.Errorf("%s is recorded as %q with %q, want a lead that says why", key, p.Prov.Confidence, p.Prov.Note)
		}
	}
	// Three of the four are the same account's, so that one is the lead.
	if len(report.Presence) != 1 || report.Presence[0].Handle != "target-npm" || !strings.Contains(report.Presence[0].Detail, "maintains 3 of the 4 packages") {
		t.Errorf("accounts elsewhere = %+v", report.Presence)
	}
	text := reportText(t, report)
	for _, leak := range []string{"@example.com", "GitHub Actions", "approver"} {
		if strings.Contains(text, leak) {
			t.Errorf("%q reached the report", leak)
		}
	}
	if gaps := gapsOf(report, "packages"); len(gaps) != 0 {
		t.Errorf("gaps = %v", gaps)
	}
}

// TestPackagesNpmReadingShortOfTheTotalIsAGap: the name search returns its
// best 250 and no more, and an account's packages are read four pages deep.
// What lies past either is said, with both numbers.
func TestPackagesNpmReadingShortOfTheTotalIsAGap(t *testing.T) {
	out := newFakeOutside(t)
	pkNobody(out)
	var pages []string
	for page := range 6 {
		objects := pkFillerPackages(npmPageSize, page*npmPageSize)
		if page == 3 {
			objects[7] = pkNpmPackage("deep-one", "https://github.com/target/deep-one", "target")
		}
		pages = append(pages, pkNpmAnswer(t, 1300, objects...))
	}
	pkNpm(out, map[string][]string{
		"target":            {pkNpmAnswer(t, 24906, pkFillerPackages(npmPageSize, 9000)...), "a second page that must not be asked for"},
		"maintainer:target": pages,
	})
	task := pkTask(out)
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	want := "target | maintainer:target | maintainer:target from 250 | maintainer:target from 500 | maintainer:target from 750"
	if got := strings.Join(pkNpmAsked(out), " | "); got != want {
		t.Errorf("npm was asked %q, want %q", got, want)
	}
	if got := strings.Join(pkOrder(report), " "); got != "npm/deep-one" {
		t.Errorf("packages = %s, want the one on the fourth page", got)
	}
	if !hasGap(report, "packages", "the search for the account's name matched 24906 packages and the best 250 were read") {
		t.Errorf("the name search's shortfall is not recorded: %v", gapsOf(report, "packages"))
	}
	if !hasGap(report, "packages", "the registry account target maintains 1300 packages and 1000 were read") {
		t.Errorf("the account's shortfall is not recorded: %v", gapsOf(report, "packages"))
	}
	if s, ok := statOf(report, "Packages on npm"); !ok || s.Value != 1 {
		t.Errorf("packages on npm = %+v (found %v)", s, ok)
	}
}

// TestPackagesNpmAsksForTheAccountInLowerCase: the maintainer qualifier
// compares case and registry names are lower case, so a GitHub name written
// with capitals found nothing when it was sent as written.
func TestPackagesNpmAsksForTheAccountInLowerCase(t *testing.T) {
	out := newFakeOutside(t)
	pkNobody(out)
	pkNpm(out, map[string][]string{"maintainer:target": {pkNpmAnswer(t, 1, pkNpmPackage("alpha", "https://github.com/target/alpha", "target"))}})
	task := NewTask(nil, "Target", DefaultOptions())
	task.Ran(Repos{}.Name())
	out.attach(task)
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got, want := strings.Join(pkNpmAsked(out), " | "), "Target | maintainer:target"; got != want {
		t.Errorf("npm was asked %q, want %q", got, want)
	}
	if got := strings.Join(pkOrder(task.Report()), " "); got != "npm/alpha" {
		t.Errorf("packages = %s, want the one the registry account maintains", got)
	}
}

func TestNpmLikelyOwn(t *testing.T) {
	pkg := func(publisher string, maintainers ...string) model.Package {
		return model.Package{Publisher: publisher, Maintainers: maintainers}
	}
	cases := []struct {
		name  string
		pkgs  []model.Package
		want  string
		wantN int
	}{
		{name: "nothing found"},
		{name: "one package, one account", pkgs: []model.Package{pkg("someone", "someone")}, want: "someone", wantN: 1},
		{name: "most of them", pkgs: []model.Package{pkg("mine", "mine"), pkg("", "mine", "helper"), pkg("copier", "copier")}, want: "mine", wantN: 2},
		{name: "publishing and maintaining one package counts once", pkgs: []model.Package{pkg("mine", "mine", "MINE"), pkg("copier", "copier"), pkg("copier")}, want: "copier", wantN: 2},
		{name: "half is not most", pkgs: []model.Package{pkg("one", "one"), pkg("two", "two")}},
		{name: "nobody has most", pkgs: []model.Package{pkg("a"), pkg("b"), pkg("c"), pkg("d")}},
		{name: "the only account named has one of three", pkgs: []model.Package{pkg("copier"), pkg(""), pkg("")}},
		{name: "level, and one carries the account's name", pkgs: []model.Package{pkg("Target", "helper"), pkg("helper", "target")}, want: "Target", wantN: 2},
		{name: "level, and neither does", pkgs: []model.Package{pkg("one", "two"), pkg("two", "one")}},
		{name: "a workflow published them all", pkgs: []model.Package{pkg(""), pkg("")}},
	}
	for _, c := range cases {
		byName := make(map[string]model.Package)
		for i, p := range c.pkgs {
			byName[strconv.Itoa(i)] = p
		}
		if got, n := npmLikelyOwn(byName, "target"); got != c.want || n != c.wantN {
			t.Errorf("%s: npmLikelyOwn = %q with %d, want %q with %d", c.name, got, n, c.want, c.wantN)
		}
	}
}

// TestPackagesPyPIIsAskedByRepositoryName: only the account's own Python
// repositories that are not forks, the most starred first, up to the cap,
// each under the name PyPI would file it. A package of the same name that
// points elsewhere is somebody else's and is dropped without a word.
func TestPackagesPyPIIsAskedByRepositoryName(t *testing.T) {
	out := newFakeOutside(t)
	pkNobody(out)
	out.on(pkPyPIHost, "/pypi/big-lib/json").reply(http.StatusOK, pkPyPIProject(t, "Big_Lib", map[string]any{
		"home_page":    "https://example.org",
		"project_urls": map[string]any{"Changelog": "https://github.com/target/other-repo/blob/main/CHANGES.md", "Issues": "https://github.com/TARGET/big_lib/issues", "Funding": "https://github.com/sponsors/target"},
	}))
	out.on(pkPyPIHost, "/pypi/mid-app/json").reply(http.StatusOK, pkPyPIProject(t, "mid-app", map[string]any{
		"home_page":    "https://github.com/a-friend/mid-app",
		"project_urls": map[string]any{"Source": "https://github.com/target-other/mid-app", "Mirror": "https://example.org/github.com/target/mid-app"},
	}))

	fork := pkRepo("forked-lib", "Python", 999)
	fork.Fork = true
	added := model.Repo{FullName: "a-friend/shared-lib", Owner: "a-friend", Name: "shared-lib", Language: "Python", Stars: 800, Relation: "collaborator"}
	org := model.Repo{FullName: "acme-corp/platform", Owner: "acme-corp", Name: "platform", Language: "Python", Stars: 700, Relation: "org"}
	task := pkTask(out,
		pkRepo("least", "Python", 1),
		pkRepo("small.tool", "python", 5),
		pkRepo("Big_Lib", "Python", 50),
		pkRepo("big.lib", "Python", 2), // the same name to PyPI
		pkRepo("mid-app", "Python", 20),
		pkRepo("-not-a-package-name-", "Python", 500),
		pkRepo("a-website", "JavaScript", 400),
		fork, added, org,
	)
	task.Opts.PackageRepos = 3
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	var asked []string
	for _, r := range out.requestsTo(pkPyPIHost) {
		asked = append(asked, r.Path)
	}
	if got, want := strings.Join(asked, " "), "/pypi/big-lib/json /pypi/mid-app/json /pypi/small-tool/json"; got != want {
		t.Errorf("PyPI was asked %s, want %s", got, want)
	}
	if got := strings.Join(pkOrder(report), " "); got != "pypi/Big_Lib" {
		t.Fatalf("packages = %s, want the one that points back at the account", got)
	}
	lib := report.Packages[0]
	// Of the two links into the account's repositories, the one for the
	// repository that was looked up, written as GitHub writes it.
	if lib.Repo != "target/Big_Lib" || lib.URL != "https://pypi.org/project/big-lib/" || lib.Publisher != "A Name, Other Person" {
		t.Errorf("the package is recorded as %+v", lib)
	}
	gaps := gapsOf(report, "packages")
	if len(gaps) != 1 || !strings.Contains(gaps[0], "PyPI: 3 of the account's 4 Python repositories were looked up by name") {
		t.Errorf("gaps = %v, want only the cap, with both numbers", gaps)
	}
	if s, ok := statOf(report, "Packages on PyPI"); !ok || s.Value != 1 || !strings.Contains(s.Note, "of 3 Python repositories") {
		t.Errorf("packages on PyPI = %+v (found %v)", s, ok)
	}
	// Dropped without a word: it is not a gap and not a finding.
	if said := strings.Join(warningsOf(report, "packages"), " "); strings.Contains(said, "mid-app") || len(report.Presence) != 0 {
		t.Errorf("a package that points at somebody else's repository left a trace: %s %+v", said, report.Presence)
	}
}

// TestPackagesPyPIWithoutARepositoryList tells three things apart that all
// end with no PyPI rows: the repositories were never read (a gap, and the
// other two registries are still read), the account has no Python repository
// (an answer), and the scan was set to look none up (a gap).
func TestPackagesPyPIWithoutARepositoryList(t *testing.T) {
	out := newFakeOutside(t)
	pkEverybody(t, out)
	task := NewTask(nil, "target", DefaultOptions())
	task.SetProfile(model.Profile{Login: "target", ID: ewTargetID})
	out.attach(task)
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	gaps := gapsOf(report, "packages")
	if len(gaps) != 1 || !strings.HasPrefix(gaps[0], "PyPI was not checked: the account's repositories were not read in this scan") {
		t.Errorf("gaps = %v, want PyPI not checked", gaps)
	}
	if n := len(out.requestsTo(pkPyPIHost)); n != 0 {
		t.Errorf("PyPI was asked %d time(s) with no repository to ask about", n)
	}
	if got, want := strings.Join(pkOrder(report), " "), "crates.io/own-crate npm/alpha npm/Delta"; got != want {
		t.Errorf("packages = %s, want npm and crates.io still read: %s", got, want)
	}
	if _, ok := statOf(report, "Packages on PyPI"); ok {
		t.Error("a registry that was not checked has a count")
	}
	// The repository is not in the report, and nothing was read to say so.
	if note := pkFound(report)["npm/alpha"].Prov.Note; strings.Contains(note, "not among those read") {
		t.Errorf("with no repository list, a row claims the repository was not in it: %q", note)
	}

	out = newFakeOutside(t)
	pkNobody(out)
	task = pkTask(out, pkRepo("a-website", "JavaScript", 4))
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report = task.Report()
	if gaps := gapsOf(report, "packages"); len(gaps) != 0 || len(out.requestsTo(pkPyPIHost)) != 0 {
		t.Errorf("an account with no Python repository: gaps %v, %d request(s) to PyPI", gaps, len(out.requestsTo(pkPyPIHost)))
	}
	if s, ok := statOf(report, "Packages on PyPI"); !ok || s.Value != 0 || !strings.Contains(s.Note, "no Python repository") {
		t.Errorf("packages on PyPI = %+v (found %v), want a 0 that says why", s, ok)
	}

	out = newFakeOutside(t)
	pkNobody(out)
	task = pkTask(out, pkRepo("big-lib", "Python", 4))
	task.Opts.PackageRepos = 0
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !hasGap(task.Report(), "packages", "PyPI was not checked: this scan was set to look up none of the account's 1 Python repositories") || len(out.requestsTo(pkPyPIHost)) != 0 {
		t.Errorf("a cap of none: %v, %d request(s) to PyPI", task.Report().Warnings, len(out.requestsTo(pkPyPIHost)))
	}
}

// TestPackagesPyPIGivesUpOnARegistryThatIsDown: three failures in a row end
// the lookups, and the gap says how many repositories were never asked about.
func TestPackagesPyPIGivesUpOnARegistryThatIsDown(t *testing.T) {
	out := newFakeOutside(t)
	pkNobody(out)
	out.on(pkPyPIHost, "/pypi/").reply(http.StatusBadGateway, pkDownPage)
	task := pkTask(out, pkRepo("one", "Python", 5), pkRepo("two", "Python", 4), pkRepo("three", "Python", 3), pkRepo("four", "Python", 2), pkRepo("five", "Python", 1))
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(out.requestsTo(pkPyPIHost)); n != pypiGiveUpAfter {
		t.Errorf("PyPI was asked %d times while down, want %d", n, pypiGiveUpAfter)
	}
	gaps := gapsOf(report, "packages")
	if len(gaps) != 1 || !strings.Contains(gaps[0], "PyPI: 3 of 3 lookups failed (pypi.org answered 502 Bad Gateway)") || !strings.Contains(gaps[0], "with 2 repositories not asked about") {
		t.Errorf("gaps = %v", gaps)
	}
	if _, ok := statOf(report, "Packages on PyPI"); ok {
		t.Error("a registry that never answered has a count")
	}
}

// TestPackagesCratesAreReadToTheEnd: every page of the account's crates, the
// repository only on a crate that names one of the account's own, and counts
// larger than fit in 32 bits.
func TestPackagesCratesAreReadToTheEnd(t *testing.T) {
	out := newFakeOutside(t)
	pkNobody(out)
	out.on(pkCratesHost, pkCratesUser).reply(http.StatusOK, ewCratesUser(t, "target", "https://github.com/target", ewTargetID))

	other := pkCrate("at-work", "https://github.com/acme-corp/platform")
	lookalike := pkCrate("lookalike", "https://github.com/target-other/own-crate")
	bare := pkCrate("bare", nil)
	bare["description"], bare["newest_version"], bare["downloads"] = nil, nil, 1e30
	first := append([]map[string]any{pkCrate("own-crate", "https://github.com/Target/Own-Crate/tree/main/core"), other, lookalike, bare}, pkFillerCrates(96, 0)...)
	out.on(pkCratesHost, pkCratesList).replyFunc(func(r outsideRequest) (int, string) {
		if r.param("page") == "2" {
			return http.StatusOK, pkCratesPage(t, 150, pkFillerCrates(50, 96)...)
		}
		return http.StatusOK, pkCratesPage(t, 150, first...)
	})
	task := pkTask(out, pkRepo("own-crate", "Rust", 3))
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Packages) != 150 {
		t.Fatalf("%d crates, want all 150", len(report.Packages))
	}
	var pages []string
	for _, r := range out.requestsTo(pkCratesHost)[1:] {
		pages = append(pages, r.param("page"))
	}
	if strings.Join(pages, ",") != ",2" {
		t.Errorf("pages asked for = %q, want the first and the second", pages)
	}
	found := pkFound(report)
	for key, wantRepo := range map[string]string{"crates.io/own-crate": "target/own-crate", "crates.io/at-work": "", "crates.io/lookalike": "", "crates.io/bare": ""} {
		p, ok := found[key]
		if !ok || p.Repo != wantRepo || p.Prov.Confidence != model.Verified || strings.Join(p.Maintainers, " ") != "target" {
			t.Errorf("%s is recorded as %+v (found %v), want repository %q, tied by the account", key, p, ok, wantRepo)
		}
	}
	if bare := found["crates.io/bare"]; bare.Version != "1.0.105" || bare.Description != "" || bare.Downloads != math.MaxInt {
		t.Errorf("a crate with nulls and an absurd count is recorded as %+v", bare)
	}
	if gaps := gapsOf(report, "packages"); len(gaps) != 0 {
		t.Errorf("gaps = %v", gaps)
	}
	if s, ok := statOf(report, "Packages on crates.io"); !ok || s.Value != 150 {
		t.Errorf("packages on crates.io = %+v (found %v)", s, ok)
	}
}

// TestPackagesCratesTotalAboveWhatWasReadIsAGap covers the account with more
// crates than the pages read.
func TestPackagesCratesTotalAboveWhatWasReadIsAGap(t *testing.T) {
	out := newFakeOutside(t)
	pkNobody(out)
	out.on(pkCratesHost, pkCratesUser).reply(http.StatusOK, ewCratesUser(t, "target", "https://github.com/target", ewTargetID))
	out.on(pkCratesHost, pkCratesList).replyFunc(func(r outsideRequest) (int, string) {
		page, _ := strconv.Atoi(r.param("page"))
		return http.StatusOK, pkCratesPage(t, 5000, pkFillerCrates(cratesPageSize, max(page-1, 0)*cratesPageSize)...)
	})
	task := pkTask(out)
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(out.requestsTo(pkCratesHost)) - 1; n != cratesPages {
		t.Errorf("%d pages were read, want %d", n, cratesPages)
	}
	if !hasGap(report, "packages", "crates.io: the account has 5000 crates and 500 were read") || len(report.Packages) != 500 {
		t.Errorf("%d crates kept, gaps %v", len(report.Packages), gapsOf(report, "packages"))
	}
}

// TestPackagesCratesOfAnotherAccountAreNotListed: the crates of an earlier
// holder of the name are somebody else's work. They are not even asked for.
func TestPackagesCratesOfAnotherAccountAreNotListed(t *testing.T) {
	cases := []struct {
		name      string
		user      func(t *testing.T) (int, string)
		noProfile bool
		wantNote  string
		wantList  bool
		wantConf  model.Confidence
	}{
		{name: "an earlier holder of the name", wantNote: "an earlier holder of the name",
			user: func(t *testing.T) (int, string) {
				return http.StatusOK, ewCratesUser(t, "target", "https://github.com/target", 99)
			}},
		{name: "an account that points at another", wantNote: "the GitHub address it gives is not this account's",
			user: func(t *testing.T) (int, string) {
				return http.StatusOK, ewCratesUser(t, "target", "https://github.com/target-other", ewTargetID)
			}},
		{name: "no account by the name",
			user: func(t *testing.T) (int, string) { return http.StatusNotFound, `{"errors":[{"detail":"Not Found"}]}` }},
		{name: "the same account", wantList: true, wantConf: model.Verified,
			user: func(t *testing.T) (int, string) {
				return http.StatusOK, ewCratesUser(t, "target", "https://github.com/target", ewTargetID)
			}},
		// With no profile there is no id to compare. The crates are listed,
		// and each row says the account behind them was not checked.
		{name: "an account whose id cannot be compared", noProfile: true, wantList: true, wantConf: model.Inferred,
			user: func(t *testing.T) (int, string) {
				return http.StatusOK, ewCratesUser(t, "target", "https://github.com/target", 99)
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := newFakeOutside(t)
			pkNobody(out)
			status, body := c.user(t)
			out.on(pkCratesHost, pkCratesUser).reply(status, body)
			out.on(pkCratesHost, pkCratesList).reply(http.StatusOK, pkCratesPage(t, 1, pkCrate("their-crate", "https://github.com/target/their-crate")))
			task := pkTask(out)
			if c.noProfile {
				task = NewTask(nil, "target", DefaultOptions())
				task.Ran(Repos{}.Name())
				out.attach(task)
			}
			if err := runCollector(task, Packages{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			listed := len(out.requestsTo(pkCratesHost)) > 1
			if listed != c.wantList || (len(report.Packages) == 1) != c.wantList {
				t.Fatalf("crates asked for = %v, packages = %v, want listed = %v", listed, pkOrder(report), c.wantList)
			}
			if c.wantList {
				if got := report.Packages[0].Prov.Confidence; got != c.wantConf {
					t.Errorf("recorded as %q, want %q", got, c.wantConf)
				}
				if c.wantConf == model.Inferred && !strings.Contains(report.Packages[0].Prov.Note, "may be an earlier holder of the name") {
					t.Errorf("an unchecked account is not said to be one: %q", report.Packages[0].Prov.Note)
				}
			}
			if c.wantNote != "" && !hasNote(report, "packages", c.wantNote) {
				t.Errorf("leaving the crates out is not explained with %q: %v", c.wantNote, warningsOf(report, "packages"))
			}
			if gaps := gapsOf(report, "packages"); len(gaps) != 0 {
				t.Errorf("gaps = %v", gaps)
			}
			if s, ok := statOf(report, "Packages on crates.io"); !ok || (s.Value == 1) != c.wantList {
				t.Errorf("packages on crates.io = %+v (found %v)", s, ok)
			}
		})
	}
}

// TestPackagesAsksNobodyWhenToldNotTo: with External off, not one request
// leaves for any registry, and the report says the section was left undone.
func TestPackagesAsksNobodyWhenToldNotTo(t *testing.T) {
	out := newFakeOutside(t)
	opts := DefaultOptions()
	opts.External = false
	task := NewTask(nil, "target", opts)
	task.SetRepos([]model.Repo{pkRepo("big-lib", "Python", 9)})
	out.attach(task)
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if out.total() != 0 {
		t.Errorf("%d request(s) left for outside services in a scan told not to ask them", out.total())
	}
	report := task.Report()
	if !hasWithheld(report, "packages", "what the account publishes to package registries was not looked up") {
		t.Errorf("leaving the section undone is not recorded: %v", report.Warnings)
	}
	if len(report.Packages) != 0 || len(report.Presence) != 0 || len(report.Stats) != 0 {
		t.Errorf("a scan that asked nobody reports %v, %v and %v", report.Packages, report.Presence, report.Stats)
	}
}

// TestPackagesOneRegistryFailingDoesNotLoseTheOthers fails each registry in
// turn. Its failure is one gap that names it, it gets no count that could be
// read as a measured zero, and what the other two hold is all still there.
func TestPackagesOneRegistryFailingDoesNotLoseTheOthers(t *testing.T) {
	failures := []struct {
		name, registry, host, path, gap, stat string
	}{
		{"npm", "npm", pkNpmHost, pkNpmPath, "npm: the search for the account's name could not be read (registry.npmjs.org answered 503 Service Unavailable)", "Packages on npm"},
		{"PyPI", "pypi", pkPyPIHost, "/pypi/", "PyPI: 1 of 1 lookups failed (pypi.org answered 503 Service Unavailable)", "Packages on PyPI"},
		{"the crates.io account", "crates.io", pkCratesHost, pkCratesUser, "crates.io: the account could not be looked up (crates.io answered 503 Service Unavailable)", "Packages on crates.io"},
		{"the crates.io list", "crates.io", pkCratesHost, pkCratesList, "crates.io: the account's crates could not be read (crates.io answered 503 Service Unavailable)", "Packages on crates.io"},
	}
	for _, f := range failures {
		t.Run(f.name, func(t *testing.T) {
			out := newFakeOutside(t)
			repos := pkEverybody(t, out)
			out.on(f.host, f.path).reply(http.StatusServiceUnavailable, pkDownPage)
			task := pkTask(out, repos...)
			if err := runCollector(task, Packages{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			gaps := gapsOf(report, "packages")
			if len(gaps) != 1 || !strings.HasPrefix(gaps[0], f.gap) {
				t.Fatalf("gaps = %v, want one starting %q", gaps, f.gap)
			}
			var want []string
			for _, key := range []string{"crates.io/own-crate", "npm/alpha", "npm/Delta", "pypi/big-lib"} {
				if !strings.HasPrefix(key, f.registry+"/") {
					want = append(want, key)
				}
			}
			if got := strings.Join(pkOrder(report), " "); got != strings.Join(want, " ") {
				t.Errorf("with %s down, packages = %s, want %v", f.name, got, want)
			}
			for _, label := range []string{"Packages on npm", "Packages on PyPI", "Packages on crates.io"} {
				if _, ok := statOf(report, label); ok == (label == f.stat) {
					t.Errorf("with %s down, %q has a count = %v", f.name, label, ok)
				}
			}
			if f.registry == "npm" && (len(report.Presence) != 0 || len(out.requestsTo(pkNpmHost)) != 1) {
				t.Errorf("npm was asked %d time(s) after failing and left %+v", len(out.requestsTo(pkNpmHost)), report.Presence)
			}
		})
	}
}

// TestPackagesSurvivesAnswersOfTheWrongShape: a page where JSON was
// expected, JSON of the wrong types, missing totals and absurd numbers. Each
// is a gap under the registry's name, and what could be read is kept.
func TestPackagesSurvivesAnswersOfTheWrongShape(t *testing.T) {
	good := `{"package":{"name":"good-one","version":null,"description":null,"date":"yesterday","links":{"repository":"https://github.com/target/alpha"},"publisher":null,"maintainers":null},"downloads":{"monthly":"lots"},"dependents":"7"}`
	huge := `{"package":{"name":"huge-one","links":{"repository":"https://github.com/target/alpha"}},"downloads":{"monthly":1e30}}`
	npm := []struct {
		name, body, gap string
		kept            []string
	}{
		{name: "a page", body: pkDownPage, gap: "npm: the search for the account's name could not be read"},
		{name: "no total", body: `{"objects":[]}`, gap: "npm: the search for the account's name could not be read (registry.npmjs.org answered without a total"},
		{name: "a total that is no count", body: `{"objects":[],"total":1e30}`, gap: "npm: the search for the account's name could not be read"},
		{name: "objects of the wrong type", body: `{"objects":"none","total":3}`, gap: "npm: the search for the account's name could not be read"},
		{name: "an error in the place of an answer", body: `{"error":"too many requests"}`, gap: "npm: the search for the account's name could not be read"},
		{name: "results of the wrong types", gap: "npm: 4 search result(s) could not be read and were skipped", kept: []string{"npm/good-one", "npm/huge-one"},
			body: `{"total":6,"objects":[42,{"package":{"name":7}},{"package":{"name":"not a package name","links":{"repository":"https://github.com/target/alpha"}}},` +
				`{"package":{"name":"downloads-wrong","links":{"repository":"https://github.com/target/alpha"}},"downloads":5},` + good + `,` + huge + `]}`},
		{name: "a negative total", body: `{"objects":[],"total":-5}`},
	}
	for _, c := range npm {
		t.Run("npm "+c.name, func(t *testing.T) {
			out := newFakeOutside(t)
			pkNobody(out)
			pkNpm(out, map[string][]string{"target": {c.body}})
			task := pkTask(out, pkRepo("alpha", "JavaScript", 1))
			if err := runCollector(task, Packages{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			gaps := gapsOf(report, "packages")
			if (c.gap == "") != (len(gaps) == 0) || (c.gap != "" && (len(gaps) != 1 || !strings.HasPrefix(gaps[0], c.gap))) {
				t.Errorf("gaps = %v, want %q", gaps, c.gap)
			}
			if got := strings.Join(pkOrder(report), " "); got != strings.Join(c.kept, " ") {
				t.Errorf("packages = %s, want %v", got, c.kept)
			}
		})
	}

	// What could be read of the two that were kept: a count that is not a
	// number is no count, an absurd one is the largest there is, and a date
	// that is not a date is no date.
	out := newFakeOutside(t)
	pkNobody(out)
	pkNpm(out, map[string][]string{"target": {`{"total":2,"objects":[` + good + `,` + huge + `]}`}})
	task := pkTask(out, pkRepo("alpha", "JavaScript", 1))
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	found := pkFound(task.Report())
	if g := found["npm/good-one"]; g.Downloads != 0 || !g.UpdatedAt.IsZero() || g.Version != "" || g.Publisher != "" || g.Maintainers != nil {
		t.Errorf("a result full of nulls is recorded as %+v", g)
	}
	if h := found["npm/huge-one"]; h.Downloads != math.MaxInt {
		t.Errorf("an absurd count is recorded as %d", h.Downloads)
	}
	if len(task.Report().Presence) != 0 {
		t.Errorf("packages nobody maintains named an account: %+v", task.Report().Presence)
	}

	pypi := []struct {
		name, body string
		kept       bool
	}{
		{name: "a page", body: pkDownPage},
		{name: "no record", body: `{"info":null}`},
		{name: "nothing", body: `{}`},
		{name: "a name that is a number", body: `{"info":{"name":5}}`},
		{name: "files of the wrong type", body: `{"info":{"name":"big-lib","home_page":"https://github.com/target/big-lib"},"urls":"none"}`},
		{name: "links of the wrong types, and one that is right", kept: true,
			body: `{"info":{"name":"big-lib","author":"someone@example.com","author_email":null,"home_page":"https://github.com/target/big-lib","project_urls":{"Source":5,"Docs":["https://github.com/target/big-lib"],"Nothing":null}},"ownership":{"roles":[{"user":"not a name"},{"user":""}]},"urls":[{"upload_time_iso_8601":"soon"}]}`},
		{name: "no links at all", body: `{"info":{"name":"big-lib","project_urls":null}}`},
	}
	for _, c := range pypi {
		t.Run("PyPI "+c.name, func(t *testing.T) {
			out := newFakeOutside(t)
			pkNobody(out)
			out.on(pkPyPIHost, "/pypi/big-lib/json").reply(http.StatusOK, c.body)
			task := pkTask(out, pkRepo("big-lib", "Python", 1))
			if err := runCollector(task, Packages{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			gaps := gapsOf(report, "packages")
			switch {
			case c.kept:
				p := pkFound(report)["pypi/big-lib"]
				if len(gaps) != 0 || p.Repo != "target/big-lib" || p.Publisher != "" || p.Maintainers != nil || !p.UpdatedAt.IsZero() {
					t.Errorf("gaps %v, package %+v", gaps, p)
				}
			case c.name == "no links at all":
				// A package that links nowhere is not the account's, and
				// that is an answer.
				if len(gaps) != 0 || len(report.Packages) != 0 {
					t.Errorf("gaps %v, packages %v", gaps, pkOrder(report))
				}
			default:
				if len(gaps) != 1 || !strings.HasPrefix(gaps[0], "PyPI: 1 of 1 lookups failed") || len(report.Packages) != 0 {
					t.Errorf("gaps %v, packages %v", gaps, pkOrder(report))
				}
			}
		})
	}

	crates := []struct {
		name, user, list, gap string
		kept                  []string
	}{
		{name: "a page for the list", list: pkDownPage, gap: "crates.io: the account's crates could not be read"},
		{name: "no total", list: `{"crates":[]}`, gap: "crates.io: the account's crates could not be read (crates.io answered without a total"},
		{name: "crates of the wrong type", list: `{"crates":"none","meta":{"total":1}}`, gap: "crates.io: the account's crates could not be read"},
		{name: "entries of the wrong types", gap: "crates.io: 3 crate(s) could not be read and were skipped", kept: []string{"crates.io/good-crate"},
			list: `{"crates":[7,{"name":"not a crate name!"},{"name":["x"]},{"name":"good-crate","downloads":"many","updated_at":"soon","description":null,"repository":null}],"meta":{"total":4}}`},
		{name: "an account with no number", user: `{"user":{"login":"target","url":"https://github.com/target","avatar":"https://avatars.githubusercontent.com/u/4242?v=4"}}`,
			gap: "crates.io: the account was found but the answer carried no account number"},
		{name: "a page for the account", user: pkDownPage, gap: "crates.io: the account could not be looked up"},
	}
	for _, c := range crates {
		t.Run("crates.io "+c.name, func(t *testing.T) {
			out := newFakeOutside(t)
			pkNobody(out)
			user := c.user
			if user == "" {
				user = ewCratesUser(t, "target", "https://github.com/target", ewTargetID)
			}
			out.on(pkCratesHost, pkCratesUser).reply(http.StatusOK, user)
			if c.list != "" {
				out.on(pkCratesHost, pkCratesList).reply(http.StatusOK, c.list)
			}
			task := pkTask(out)
			if err := runCollector(task, Packages{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if gaps := gapsOf(report, "packages"); len(gaps) != 1 || !strings.HasPrefix(gaps[0], c.gap) {
				t.Errorf("gaps = %v, want %q", gaps, c.gap)
			}
			if got := strings.Join(pkOrder(report), " "); got != strings.Join(c.kept, " ") {
				t.Errorf("packages = %s, want %v", got, c.kept)
			}
		})
	}
}

// TestPackagesCancelledPartWay: a scan stopped while a registry is being
// read asks nothing further, does not blame the registry that was cut off,
// and leaves the section as it was. That holds for the last registry too.
func TestPackagesCancelledPartWay(t *testing.T) {
	stops := []struct {
		name, host, path string
		notAsked         []string
	}{
		{"while npm is read", pkNpmHost, pkNpmPath, []string{pkPyPIHost, pkCratesHost}},
		{"while PyPI is read", pkPyPIHost, "/pypi/", []string{pkCratesHost}},
		{"while the crates.io account is looked up", pkCratesHost, pkCratesUser, nil},
		{"while the last list is read", pkCratesHost, pkCratesList, nil},
	}
	for _, s := range stops {
		t.Run(s.name, func(t *testing.T) {
			out := newFakeOutside(t)
			repos := pkEverybody(t, out)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			out.on(s.host, s.path).replyFunc(func(outsideRequest) (int, string) {
				cancel()
				return http.StatusInternalServerError, ""
			})
			task := pkTask(out, repos...)
			task.Begin(Packages{}.Name())
			err := Packages{}.Collect(ctx, task)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Collect returned %v, want the cancellation", err)
			}
			for _, host := range s.notAsked {
				if n := len(out.requestsTo(host)); n != 0 {
					t.Errorf("%s was asked %d time(s) after the cancellation", host, n)
				}
			}
			report := task.Report()
			if len(report.Packages) != 0 || len(report.Warnings) != 0 {
				t.Errorf("a cancelled collector wrote its section or blamed a registry: %v %v", pkOrder(report), report.Warnings)
			}
		})
	}
}

func TestGitHubRepoRef(t *testing.T) {
	// Every form a manifest was seen to carry, for the one repository.
	same := []string{
		"https://github.com/target/alpha",
		"http://github.com/target/alpha",
		"https://www.github.com/target/alpha/",
		"https://GitHub.com/TARGET/alpha",
		"git+https://github.com/target/alpha.git",
		"git://github.com/target/alpha.git",
		"git+ssh://git@github.com/target/alpha.git",
		"ssh://git@github.com/target/alpha",
		"git@github.com:target/alpha.git",
		"github:target/alpha",
		"github.com/target/alpha",
		"https://github.com/target/alpha#readme",
		"https://github.com/target/alpha.git#v2",
		"https://github.com/target/alpha.GIT",
		"https://github.com/target/alpha/tree/main/packages/x",
		"https://github.com/target/alpha/issues?q=is%3Aopen",
		"https://someone@github.com/target/alpha",
		"  https://github.com/target/alpha  ",
	}
	for _, raw := range same {
		owner, repo, ok := githubLinkRepo(raw)
		if !ok || !strings.EqualFold(owner, "target") || repo != "alpha" {
			t.Errorf("githubLinkRepo(%q) = %q, %q, %v, want target/alpha", raw, owner, repo, ok)
		}
	}
	// Everything that only looks like it.
	notIt := []string{
		"",
		"target",
		"target/alpha",
		"@target/alpha",
		"github.com",
		"https://github.com/",
		"https://github.com/target",
		"https://github.com/target/",
		"https://github.com/target-other/alpha",
		"https://github.com/targetx/alpha",
		"https://github.com/targe/alpha",
		"https://github.com/a-friend/target",
		"https://github.com/a-friend/target/alpha",
		"https://github.com/orgs/target/repositories",
		"https://github.com.example.org/target/alpha",
		"https://example.org/github.com/target/alpha",
		"https://example.org/?to=https://github.com/target/alpha",
		"https://example.org/#https://github.com/target/alpha",
		"https://notgithub.com/target/alpha",
		"https://gist.github.com/target/abcdef",
		"https://raw.githubusercontent.com/target/alpha/main/README.md",
		"https://target.github.io/alpha",
		"https://github.com@example.org/target/alpha",
		"https://github.com:8443/target/alpha",
		"https://github.com/target/alpha/../../a-friend/other",
		"https://github.com/target/%2e%2e/a-friend",
		"https://github.com/target/..",
		"https://github.com/target//alpha",
		"https://github.com/tar get/alpha",
		"https://github.com\\@example.org/target/alpha",
		"ftp://github.com/target/alpha",
		"javascript://github.com/target/alpha",
		"git@example.org:target/alpha.git",
		"git@github.com.example.org:target/alpha.git",
		"gitlab:target/alpha",
		"https://gitlab.com/target/alpha",
		"https://github.com/" + strings.Repeat("a", 600) + "/alpha",
	}
	for _, raw := range notIt {
		if owner, repo, ok := githubLinkRepo(raw); ok && strings.EqualFold(owner, "target") {
			t.Errorf("githubLinkRepo(%q) = %q, %q: taken for a repository of the account", raw, owner, repo)
		}
	}
	// A bare owner/name means GitHub in an npm manifest, and only there.
	for raw, want := range map[string]bool{
		"target/alpha": true, "Target/alpha#main": true, "github:target/alpha": true,
		"target-other/alpha": false, "a-friend/target": false, "@target/alpha": false, "target/alpha/extra": false,
		"gitlab:target/alpha": false, "bitbucket:target/alpha": false, "gist:abcdef": false, "target/..": false, "target/": false, "": false,
	} {
		owner, _, ok := npmLinkRepo(raw)
		if got := ok && strings.EqualFold(owner, "target"); got != want {
			t.Errorf("npmLinkRepo(%q) points at the account = %v, want %v", raw, got, want)
		}
	}
}

func TestPyPINormalise(t *testing.T) {
	for name, want := range map[string]string{
		"requests": "requests", "My_Pkg.Name": "my-pkg-name", "a--b__c..d": "a-b-c-d", " padded ": "padded", "x": "x",
		"": "", "-lead": "", "trail.": "", "has space": "", "sl/ash": "", "q?uery": "", "..": "", "üml": "",
	} {
		if got := pypiNormalise(name); got != want {
			t.Errorf("pypiNormalise(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestPyPIAuthorCarriesNoAddress: the author is free text, and the name is
// as often inside the address field. Whatever is kept has no address in it.
func TestPyPIAuthorCarriesNoAddress(t *testing.T) {
	cases := []struct{ author, authorEmail, want string }{
		{"A Name", "author@example.com", "A Name"},
		{"", "A Name <author@example.com>", "A Name"},
		{"", "A Name <author@example.com>, Other Person <other@example.com>", "A Name, Other Person"},
		{"A Name <author@example.com>", "", "A Name"},
		{"A Name <author@example.com", "", "A Name"},
		{"A Name (author@example.com)", "", "A Name"},
		{"author@example.com", "", ""},
		{"author@example.com", "A Name <author@example.com>", "A Name"},
		{"", "author@example.com", ""},
		{"", "", ""},
		{strings.Repeat("long ", 100), "", strings.Repeat("long ", 24) + "..."},
	}
	for _, c := range cases {
		got := pypiAuthor(c.author, c.authorEmail)
		if got != c.want || strings.Contains(got, "@") {
			t.Errorf("pypiAuthor(%q, %q) = %q, want %q", c.author, c.authorEmail, got, c.want)
		}
	}
}

func TestOutsideNumbersAndTimes(t *testing.T) {
	for raw, want := range map[string]int64{
		`133`: 133, `"12949"`: 12949, `4370060441`: 4370060441, `-1`: -1, `78.9`: 78, `1e30`: math.MaxInt64, `-1e30`: math.MinInt64,
		`"lots"`: 0, `null`: 0, `true`: 0, `{"a":1}`: 0, `[1]`: 0, `""`: 0,
	} {
		var got struct {
			N serviceCount `json:"n"`
		}
		if err := json.Unmarshal([]byte(`{"n":`+raw+`}`), &got); err != nil || int64(got.N) != want {
			t.Errorf("serviceCount from %s = %d (%v), want %d", raw, got.N, err, want)
		}
	}
	if serviceCount(-1).count() != 0 || serviceCount(math.MaxInt64).count() != math.MaxInt || serviceCount(7).count() != 7 {
		t.Error("count() does not clamp a count to what a report holds")
	}
	for raw, want := range map[string]bool{`true`: true, `"true"`: true, `1`: true, `false`: false, `"false"`: false, `null`: false, `"yes"`: false, `{}`: false} {
		var got struct {
			B serviceFlag `json:"b"`
		}
		if err := json.Unmarshal([]byte(`{"b":`+raw+`}`), &got); err != nil || bool(got.B) != want {
			t.Errorf("serviceFlag from %s = %v (%v), want %v", raw, got.B, err, want)
		}
	}
	for raw, want := range map[string]time.Time{
		"2026-11-23T06:21:21.769182Z": time.Date(2026, 11, 23, 6, 21, 21, 769182000, time.UTC),
		"2020-04-28T19:32:21.755Z":    time.Date(2020, 4, 28, 19, 32, 21, 755000000, time.UTC),
		"2013-04-04T07:59:17Z":        time.Date(2013, 4, 4, 7, 59, 17, 0, time.UTC),
		"2012-01-22T05:08:17":         time.Date(2012, 1, 22, 5, 8, 17, 0, time.UTC),
		"2026-05-14T21:25:26+02:00":   time.Date(2026, 5, 14, 19, 25, 26, 0, time.UTC),
		"yesterday":                   {},
		"":                            {},
	} {
		if got := serviceTime(raw); !got.Equal(want) {
			t.Errorf("serviceTime(%q) = %v, want %v", raw, got, want)
		}
	}
}
