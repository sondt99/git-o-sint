package collect

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

// starListFixture is one list as the stars tab shows it.
type starListFixture struct {
	slug, name, description string
	// repos is the count the tab prints. Zero prints none, which is how the
	// tab shows a list with nothing in it.
	repos int
}

// starsTab builds the stars tab the way github.com serves it to a visitor
// who is not signed in, measured on live pages: a heading that counts the
// lists, one link for each with its name, its description when it has one
// and its count when it holds anything, and after them the frame the starred
// repositories sit in. With no lists the heading and the links are absent
// and the frame is still there.
func starsTab(login string, lists ...starListFixture) string {
	var b strings.Builder
	b.WriteString(`<html><body><main>`)
	fmt.Fprintf(&b, `<nav aria-label="User profile"><a data-tab-item="stars" aria-current="page" href="/%s?tab=stars">Stars</a></nav>`, login)
	if len(lists) > 0 {
		fmt.Fprintf(&b, `<h2 class="f3-light">Lists <span class="color-fg-muted">(%d)</span></h2>`, len(lists))
		// The menu that sorts the lists: links that say "lists" and are not one.
		fmt.Fprintf(&b, `<a class="SelectMenu-item" href="/%s?tab=stars&amp;user_lists_direction=asc&amp;user_lists_sort=created_at">Oldest</a>`, login)
		b.WriteString(`<div id="profile-lists-container"><div class="Box">`)
		for _, l := range lists {
			fmt.Fprintf(&b, "\n  <a\n    class=\"d-block Box-row Box-row--hover-gray mt-0 color-fg-default no-underline \"\n    href=\"/stars/%s/lists/%s\"\n>\n", login, l.slug)
			b.WriteString(`<div class="d-flex flex-row flex-items-baseline flex-justify-between flex-wrap tmp-py-3">`)
			fmt.Fprintf(&b, `<h3 class="f4 text-bold tmp-mr-3">%s</h3>`, html.EscapeString(l.name))
			if l.description != "" {
				fmt.Fprintf(&b, "\n<span class=\"color-fg-muted tmp-mr-3 wb-break-word\" >\n      %s\n    </span>", html.EscapeString(l.description))
			}
			if l.repos > 0 {
				word := "repositories"
				if l.repos == 1 {
					word = "repository"
				}
				fmt.Fprintf(&b, `<div class="color-fg-muted text-small no-wrap" >%d %s</div>`, l.repos, word)
			}
			b.WriteString("</div>\n</a>")
		}
		b.WriteString(`</div></div>`)
	}
	b.WriteString(starsTabFrame)
	b.WriteString(`</main></body></html>`)
	return b.String()
}

// starsTabFrame is the frame the starred repositories are listed in, with
// one of them in it. Every stars tab measured carried it.
const starsTabFrame = `<turbo-frame id="user-starred-repos" data-turbo-skip-scroll="true"><h2 class="f3-light mb-n1">Stars</h2>` +
	`<div><h3><a href="/acme-corp/platform"><span class="text-normal">acme-corp / </span>platform</a></h3></div></turbo-frame>`

// routeStarsTab routes the stars tab, which the stars collector reads for
// the account's lists once it has read the starred list. A test that is not
// about lists gives it starsTab(login): the page of an account with none,
// which is an answer and leaves no warning.
func routeStarsTab(gh *fakeGitHub, login string, status int, body string) {
	gh.web("/"+login).where("tab", "stars").reply(status, body)
}

// starListsTask is a scan of an account that starred nothing, so that what
// the report holds afterwards is the lists and nothing else.
func starListsTask(t *testing.T, gh *fakeGitHub) *Task {
	t.Helper()
	gh.rest(starredPath).reply(http.StatusOK, `[]`)
	return NewTask(tokenClient(t, gh), "target", DefaultOptions())
}

func starListSlugs(report model.Report) []string {
	out := make([]string, 0, len(report.StarLists))
	for _, l := range report.StarLists {
		out = append(out, l.Slug)
	}
	return out
}

func TestStarListsAreReadFromTheStarsTab(t *testing.T) {
	gh := newFakeGitHub(t)
	routeStarsTab(gh, "target", http.StatusOK, starsTab("target",
		starListFixture{slug: "tools-i-use", name: "Tools I use", description: "Command line & editor", repos: 38},
		starListFixture{slug: "to-read", name: "To read", repos: 1},
		starListFixture{slug: "someday", name: "Someday"},
	))
	task := starListsTask(t, gh)
	if err := runCollector(task, Stars{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	// In the order the page gives them, which is the account's own.
	if got, want := starListSlugs(report), []string{"tools-i-use", "to-read", "someday"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("lists = %v, want %v", got, want)
	}
	first := report.StarLists[0]
	if first.Name != "Tools I use" || first.Description != "Command line & editor" || first.Repos != 38 {
		t.Errorf("list = %+v", first)
	}
	if first.URL != "https://github.com/stars/target/lists/tools-i-use" {
		t.Errorf("address = %q", first.URL)
	}
	if first.Prov.Confidence != model.Verified || first.Prov.Source == "" {
		t.Errorf("provenance = %+v", first.Prov)
	}
	if one := report.StarLists[1]; one.Repos != 1 || one.Description != "" {
		t.Errorf("a list of one repository and no description = %+v", one)
	}
	// The tab prints no count for a list with nothing in it.
	if empty := report.StarLists[2]; empty.Repos != 0 || empty.Name != "Someday" {
		t.Errorf("an empty list = %+v", empty)
	}
	if s, ok := statOf(report, "Star lists"); !ok || s.Value != 3 {
		t.Errorf("counter = %+v (found %v), want 3", s, ok)
	}
	if w := warningsOf(report, "stars"); len(w) != 0 {
		t.Errorf("everything was read, but something was said: %v", w)
	}

	// One page, asked as a visitor: the token goes to the API and nowhere
	// else, so a list the account keeps private cannot be on it.
	reqs := gh.requestsTo("/target")
	if len(reqs) != 1 {
		t.Fatalf("%d requests for the stars tab, want 1 and none for each list", len(reqs))
	}
	if reqs[0].param("tab") != "stars" || reqs[0].URL.Host != fakeWebHost {
		t.Errorf("the tab was asked as %s", reqs[0].URL)
	}
	if reqs[0].Header.Get("Authorization") != "" {
		t.Error("the token was sent to the stars tab")
	}
}

// TestStarListsNoneIsAnAnswer: an account with no lists is served the same
// page without them. That is an answer, and it clears what an earlier scan
// stored.
func TestStarListsNoneIsAnAnswer(t *testing.T) {
	gh := newFakeGitHub(t)
	routeStarsTab(gh, "target", http.StatusOK, starsTab("target"))
	task := starListsTask(t, gh)
	task.SetStarLists([]model.StarList{{Name: "Stale", Slug: "stale"}})
	if err := runCollector(task, Stars{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.StarLists) != 0 {
		t.Errorf("lists = %+v, want none", report.StarLists)
	}
	if w := warningsOf(report, "stars"); len(w) != 0 {
		t.Errorf("an account with no lists is not a warning: %v", w)
	}
	if s, ok := statOf(report, "Star lists"); !ok || s.Value != 0 {
		t.Errorf("counter = %+v (found %v), want a measured zero", s, ok)
	}
}

// TestStarListsUnknownMarkupIsAGapThatNamesTheParser: GitHub's page changes.
// Each way it can stop being what the parser reads has to come out as a gap
// that says which code to fix, and never as "the account has no lists".
func TestStarListsUnknownMarkupIsAGapThatNamesTheParser(t *testing.T) {
	known := starsTab("target", starListFixture{slug: "tools", name: "Tools", repos: 3}, starListFixture{slug: "to-read", name: "To read", repos: 2})
	cases := map[string]struct {
		page string
		gap  string
		// kept is the lists that are still read.
		kept []string
		// counted is whether a counter may be published.
		counted bool
	}{
		"lists linked in markup of another shape": {
			page: `<html><body><ul><li data-href="/stars/target/lists/tools">Tools</li><li data-href="/stars/target/lists/to-read">To read</li></ul>` + starsTabFrame + `</body></html>`,
			gap:  "shows the account has 2 named list(s)",
		},
		"lists carried as data for a script": {
			page: `<html><body><script type="application/json">{"lists":[{"name":"Tools","path":"\/stars\/target\/lists\/tools"}]}</script>` + starsTabFrame + `</body></html>`,
			gap:  "shows the account has 1 named list(s)",
		},
		"links with no name inside": {
			page: `<html><body><a href="/stars/target/lists/tools"><div><svg></svg></div></a>` + starsTabFrame + `</body></html>`,
			gap:  "shows the account has 1 named list(s)",
		},
		"a heading that counts lists and no list": {
			page: `<html><body><h2 class="f3-light">Lists <span class="color-fg-muted">(4)</span></h2>` + starsTabFrame + `</body></html>`,
			gap:  "shows the account has 4 named list(s)",
		},
		"a sign in page": {
			page: `<html><body><h1>Sign in to GitHub</h1><form action="/session"><input name="login"></form></body></html>`,
			gap:  "does not recognise",
		},
		"not a page at all": {
			page: `{"message":"Not Found"}`,
			gap:  "does not recognise",
		},
		"one list of two in another shape": {
			page:    strings.Replace(known, `<h3 class="f4 text-bold tmp-mr-3">To read</h3>`, `<strong>To read</strong>`, 1),
			gap:     "links 2 named list(s) and the star lists parser (starlists.go) could read 1 of them, so 1 are missing",
			kept:    []string{"tools"},
			counted: true,
		},
		"more lists counted than listed": {
			page:    strings.Replace(known, "(2)", "(7)", 1),
			gap:     "says the account has 7 list(s) and the star lists parser (starlists.go) read 2",
			kept:    []string{"tools", "to-read"},
			counted: true,
		},
		"a count in a form never seen": {
			page:    strings.Replace(known, "3 repositories", "1.2k repositories", 1),
			gap:     "the number of repositories in 1 list(s)",
			kept:    []string{"tools", "to-read"},
			counted: true,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			routeStarsTab(gh, "target", http.StatusOK, c.page)
			task := starListsTask(t, gh)
			if err := runCollector(task, Stars{}); err != nil {
				t.Fatalf("Collect: %v: a page that changed must not fail the collector", err)
			}
			report := task.Report()
			gaps := gapsOf(report, "stars")
			if len(gaps) != 1 || !strings.Contains(gaps[0], c.gap) {
				t.Fatalf("gaps = %v, want one containing %q", gaps, c.gap)
			}
			if !strings.Contains(gaps[0], "starlists.go") {
				t.Errorf("the gap does not name the parser to fix: %q", gaps[0])
			}
			if got := starListSlugs(report); !reflect.DeepEqual(got, append([]string{}, c.kept...)) {
				t.Errorf("lists = %v, want %v", got, c.kept)
			}
			if _, ok := statOf(report, "Star lists"); ok != c.counted {
				t.Errorf("counter published = %v, want %v", ok, c.counted)
			}
		})
	}
}

// TestStarListsOfLookAlikeAccountsAreNotTheTargets: the page can link a list
// of somebody else, in a pinned README or a sidebar. Only the account's own
// are taken, whatever case its name is written in.
func TestStarListsOfLookAlikeAccountsAreNotTheTargets(t *testing.T) {
	link := func(owner, slug, name string) string {
		return fmt.Sprintf(`<a href="/stars/%s/lists/%s"><h3>%s</h3><div>2 repositories</div></a>`, owner, slug, name)
	}
	page := `<html><body>` +
		link("target-two", "suffix", "Suffix") +
		link("nottarget", "prefix", "Prefix") +
		link("a-friend", "target", "Named after the target") +
		link("Target", "mine", "Mine") +
		link("target", "mine", "Mine again") +
		`<a href="https://github.com/stars/target/lists/absolute/"><h3>Absolute</h3></a>` +
		`<a href="/target/lists/not-a-list"><h3>No</h3></a>` +
		`<a href="/stars/target/lists/has%20space"><h3>Escaped</h3></a>` +
		starsTabFrame + `</body></html>`

	gh := newFakeGitHub(t)
	routeStarsTab(gh, "target", http.StatusOK, page)
	task := starListsTask(t, gh)
	if err := runCollector(task, Stars{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if got, want := starListSlugs(report), []string{"mine", "absolute", "has%20space"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("lists = %v, want %v: the account's own and no other's, each once", got, want)
	}
	text := reportText(t, report)
	for _, never := range []string{"Suffix", "Prefix", "Named after the target", "not-a-list"} {
		if strings.Contains(text, never) {
			t.Errorf("%q, a list of another account, reached the report", never)
		}
	}
	// The address is built from what the page wrote, the name's case included.
	if report.StarLists[0].URL != "https://github.com/stars/Target/lists/mine" {
		t.Errorf("address = %q", report.StarLists[0].URL)
	}
	if len(gapsOf(report, "stars")) != 0 {
		t.Errorf("gaps = %v", gapsOf(report, "stars"))
	}
}

// TestStarListsTextIsPlainAndBounded: a name and a description are the
// account's own text. They come out as text, and a description that happens
// to talk about repositories is not taken for the count.
func TestStarListsTextIsPlainAndBounded(t *testing.T) {
	long := strings.Repeat("n", 400)
	page := `<html><body>` +
		`<a href="/stars/target/lists/one"><h3 class="f4">  Tools &amp; <em>toys</em>
  </h3><span> my top 5 repositories </span></a>` +
		`<a href="/stars/target/lists/two"><h3>` + long + `</h3><span>` + strings.Repeat("d", 900) + `</span><div>1,204 repositories</div></a>` +
		`<a href="/stars/target/lists/three"><h3>Count in a span</h3><span>12 repositories</span></a>` +
		starsTabFrame + `</body></html>`
	got := parseStarLists([]byte(page), "target")
	if len(got.lists) != 3 || got.uncounted != 0 {
		t.Fatalf("lists = %+v, uncounted = %d", got.lists, got.uncounted)
	}
	one, two, three := got.lists[0], got.lists[1], got.lists[2]
	if one.Name != "Tools & toys" || one.Description != "my top 5 repositories" || one.Repos != 0 {
		t.Errorf("a description that mentions repositories = %+v", one)
	}
	if len([]rune(two.Name)) != starListNameMax+3 || len([]rune(two.Description)) != starListTextMax+3 || two.Repos != 1204 {
		t.Errorf("a long name is %d characters, its description %d, its count %d", len([]rune(two.Name)), len([]rune(two.Description)), two.Repos)
	}
	if three.Description != "" || three.Repos != 12 {
		t.Errorf("a count written where the description goes = %+v", three)
	}
}

// TestStarListsPageFailures: a page that could not be fetched is a gap. A
// 404 is not: it is what GitHub answers for an account with no stars tab.
func TestStarListsPageFailures(t *testing.T) {
	t.Run("server error", func(t *testing.T) {
		gh := newFakeGitHub(t)
		routeStarsTab(gh, "target", http.StatusInternalServerError, `<html>Unicorn</html>`)
		task := starListsTask(t, gh)
		task.SetStarLists([]model.StarList{{Name: "Kept", Slug: "kept"}})
		if err := runCollector(task, Stars{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if !hasGap(report, "stars", "the lists this account sorts its stars into could not be read") {
			t.Errorf("gaps = %v", gapsOf(report, "stars"))
		}
		if _, ok := statOf(report, "Star lists"); ok {
			t.Error("a counter was published for a page that never answered")
		}
		if len(report.StarLists) != 1 {
			t.Error("what an earlier scan stored was thrown away by a failure")
		}
	})
	t.Run("no such tab", func(t *testing.T) {
		gh := newFakeGitHub(t)
		routeStarsTab(gh, "target", http.StatusNotFound, `<html>Not Found</html>`)
		task := starListsTask(t, gh)
		if err := runCollector(task, Stars{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if w := warningsOf(task.Report(), "stars"); len(w) != 0 {
			t.Errorf("a 404 is an answer, not a warning: %v", w)
		}
	})
}

// TestStarListsAreNotAskedOfAnOrganization: measured, the stars tab of an
// organization answers 404. Nothing is asked and nothing is said.
func TestStarListsAreNotAskedOfAnOrganization(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/users/acme-corp/starred").reply(http.StatusOK, `[]`)
	task := NewTask(tokenClient(t, gh), "acme-corp", DefaultOptions())
	task.SetProfile(model.Profile{Login: "acme-corp", Type: "Organization"})
	if err := runCollector(task, Stars{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if n := len(gh.requestsTo("/acme-corp")); n != 0 {
		t.Errorf("%d request(s) for the stars tab of an organization", n)
	}
	if w := warningsOf(task.Report(), "stars"); len(w) != 0 {
		t.Errorf("warnings = %v", w)
	}
}

// TestStarListsDoNotWaitOnTheStarredList: the two are separate sources. A
// starred list that failed does not cost the account its lists.
func TestStarListsDoNotWaitOnTheStarredList(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(starredPath).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	routeStarsTab(gh, "target", http.StatusOK, starsTab("target", starListFixture{slug: "tools", name: "Tools", repos: 3}))
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	_ = runCollector(task, Stars{})
	report := task.Report()
	if got := starListSlugs(report); !reflect.DeepEqual(got, []string{"tools"}) {
		t.Errorf("lists = %v", got)
	}
	if !hasGap(report, "stars", "the starred list could not be read in full") {
		t.Errorf("the failed listing is not recorded: %v", report.Warnings)
	}
}

// TestStarsPartsSwitchedOff: each part says so once when it is off, and asks
// nothing.
func TestStarsPartsSwitchedOff(t *testing.T) {
	t.Run("lists off", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest(starredPath).reply(http.StatusOK, toJSON(t, []any{starFixture("acme-corp/platform", "2026-11-02T10:00:00Z", false)}))
		opts := DefaultOptions()
		opts.StarLists = false
		task := NewTask(tokenClient(t, gh), "target", opts)
		if err := runCollector(task, Stars{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if len(gh.requestsTo("/target")) != 0 {
			t.Error("the stars tab was asked for although the lists are off")
		}
		if gaps := gapsOf(report, "stars"); len(gaps) != 1 || !strings.Contains(gaps[0], "lists this account sorts its stars into were not read in this scan") {
			t.Errorf("gaps = %v, want the one saying the lists were not read", gaps)
		}
		if len(report.Starred) != 1 {
			t.Errorf("the starred list was not read: %v", report.Starred)
		}
	})
	t.Run("everything off", func(t *testing.T) {
		gh := newFakeGitHub(t)
		opts := DefaultOptions()
		opts.StarPages, opts.StarLists = 0, false
		task := NewTask(tokenClient(t, gh), "target", opts)
		if err := runCollector(task, Stars{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if len(gh.requests()) != 0 {
			t.Errorf("%d request(s) from a collector that is off", len(gh.requests()))
		}
		if gaps := gapsOf(task.Report(), "stars"); len(gaps) != 1 {
			t.Errorf("gaps = %v, want the one saying the collector did not run", gaps)
		}
	})
}

// TestStarsWithNoTokenCostsOneRequestOfEach: sixty core requests an hour is
// all a caller with no token has, shared by every visitor of a deployment.
// The lists are a page of github.com and take none of them.
func TestStarsWithNoTokenCostsOneRequestOfEach(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(starredPath).reply(http.StatusOK, toJSON(t, []any{starFixture("acme-corp/platform", "2026-11-02T10:00:00Z", false)}))
	routeStarsTab(gh, "target", http.StatusOK, starsTab("target", starListFixture{slug: "tools", name: "Tools", repos: 3}))

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Stars{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	api, web := 0, 0
	for _, r := range gh.requests() {
		switch r.URL.Host {
		case fakeAPIHost:
			api++
		case fakeWebHost:
			web++
		}
		if r.Header.Get("Authorization") != "" || r.URL.Path == "/graphql" {
			t.Errorf("a scan with no token made a request it cannot make: %s", r.URL)
		}
	}
	if api != 1 || web != 1 {
		t.Errorf("%d API request(s) and %d page(s), want one of each", api, web)
	}
	if report := task.Report(); len(report.StarLists) != 1 || len(report.Starred) != 1 {
		t.Errorf("lists = %v, starred = %v", report.StarLists, report.Starred)
	}
}

// TestStarListsPageDyingWithTheScanIsNotAGap: a page that fails because the
// scan was stopped under it says nothing about the account's lists.
func TestStarListsPageDyingWithTheScanIsNotAGap(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gh := newFakeGitHub(t)
	gh.rest(starredPath).reply(http.StatusOK, `[]`)
	gh.web("/target").where("tab", "stars").replyFunc(func(fakeRequest) fakeReply {
		cancel()
		return fakeReply{Status: http.StatusBadGateway, Body: `bad gateway`}
	})
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.Begin("stars")
	_ = Stars{}.Collect(ctx, task)
	report := task.Report()
	if w := warningsOf(report, "stars"); len(w) != 0 {
		t.Errorf("a cancellation was reported as something else: %v", w)
	}
	if _, ok := statOf(report, "Star lists"); ok {
		t.Error("a counter was published for a page that was never read")
	}
}

// TestStarListsCancelledAskNothing: a scan stopped before the lists are
// reached does not go on to fetch them, and does not call that a gap.
func TestStarListsCancelledAskNothing(t *testing.T) {
	gh := newFakeGitHub(t)
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	task.Begin("stars")
	_ = Stars{}.Collect(ctx, task)
	if len(gh.requests()) != 0 {
		t.Errorf("%d request(s) were made after the scan was cancelled", len(gh.requests()))
	}
	if w := warningsOf(task.Report(), "stars"); len(w) != 0 {
		t.Errorf("a cancellation was reported as something else: %v", w)
	}
}
