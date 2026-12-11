package collect

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

const (
	archiveHost = "web.archive.org"
	storyHost   = "hn.algolia.com"
	archiveList = "/cdx/search/cdx"
	storySearch = "/api/v1/search"
)

// cdxList is the Wayback Machine's list of captures: a header row, then one
// row for each capture.
func cdxList(stamps ...string) string {
	rows := []string{`["timestamp","statuscode"]`}
	for _, s := range stamps {
		rows = append(rows, `["`+s+`","200"]`)
	}
	return "[" + strings.Join(rows, ",\n") + "]\n"
}

// archivedPage is a profile page the way the Wayback Machine presents it:
// its own script first, naming the address and the capture, then the page.
func archivedPage(address, stamp, title string) string {
	return `<!DOCTYPE html><html><head><script type="text/javascript" src="https://web-static.archive.org/_static/js/wombat.js"></script>
<script type="text/javascript">
    __wm.init("https://web.archive.org/web");
  __wm.wombat("` + address + `","` + stamp + `","https://web.archive.org/","web","https://web-static.archive.org/_static/",
	      "1374122830");
</script>
<meta charset="utf-8"><title>` + title + `</title></head><body><h1>profile</h1></body></html>`
}

// storyHit is one story of the Hacker News search answer.
func storyHit(id, link, title, created string) map[string]any {
	return map[string]any{
		"objectID": id, "url": link, "title": title, "author": "a-friend",
		"points": 12, "num_comments": 3, "created_at": created, "created_at_i": 1700000000,
		"_tags": []string{"story"},
	}
}

func storyAnswer(t *testing.T, matched int, hits ...map[string]any) string {
	list := make([]any, 0, len(hits))
	for _, h := range hits {
		list = append(list, h)
	}
	return toJSON(t, map[string]any{"hits": list, "nbHits": matched, "page": 0, "hitsPerPage": 100})
}

// webFake lays down the three things the collector asks for: the list of
// captures, the archived pages by their timestamp, and the story search.
// A page that was not prepared fails the test when it is asked for.
func webFake(t *testing.T, list string, pages map[string]string, stories string) *fakeOutside {
	t.Helper()
	out := newFakeOutside(t)
	out.on(archiveHost, archiveList).reply(http.StatusOK, list)
	out.on(archiveHost, "/web/").replyFunc(func(r outsideRequest) (int, string) {
		stamp := strings.Split(r.Path, "/")[2]
		page, ok := pages[stamp]
		if !ok {
			t.Errorf("the capture of %s was opened and was not meant to be", stamp)
			return http.StatusNotFound, ""
		}
		return http.StatusOK, page
	})
	if stories == "" {
		stories = storyAnswer(t, 0)
	}
	out.on(storyHost, storySearch).reply(http.StatusOK, stories)
	return out
}

// webTask is a scan of "target", an account created at the start of 2012,
// that may open pages many of the archived copies. It has no GitHub client:
// this collector has no business with GitHub.
func webTask(out *fakeOutside, pages int) *Task {
	opts := DefaultOptions()
	opts.ArchiveSnapshots = pages
	task := NewTask(nil, "target", opts)
	task.SetProfile(model.Profile{Login: "target", CreatedAt: time.Date(2012, 1, 1, 0, 0, 0, 0, time.UTC)})
	out.attach(task)
	return task
}

// pagesOpened lists the timestamps of the archived pages asked for, in order.
func pagesOpened(out *fakeOutside) []string {
	var stamps []string
	for _, r := range out.requestsTo(archiveHost) {
		if strings.HasPrefix(r.Path, "/web/") {
			stamps = append(stamps, strings.Split(r.Path, "/")[2])
		}
	}
	return stamps
}

func snapshotNames(report model.Report) map[int]string {
	out := make(map[int]string, len(report.Snapshots))
	for _, s := range report.Snapshots {
		out[s.At.Year()] = s.Name
	}
	return out
}

const profileAddress = "https://github.com/target"

// TestWebReadsArchivedCopiesAndStories is the whole picture: seven yearly
// copies of which three may be opened, and two stories.
func TestWebReadsArchivedCopiesAndStories(t *testing.T) {
	out := webFake(t,
		cdxList("20130718044710", "20140804021806", "20150207223832", "20160119200209", "20170104075642", "20180309225719", "20190114024117"),
		map[string]string{
			"20190114024117": archivedPage(profileAddress, "20190114024117", "target (Tara Target) · GitHub"),
			"20130718044710": archivedPage("http://github.com:80/target", "20130718044710", "target (T. Target) &middot; GitHub"),
			"20160119200209": archivedPage("https://github.com/Target/", "20160119200209", "target · GitHub"),
		},
		storyAnswer(t, 2,
			storyHit("1001", "https://github.com/target/app", "Show HN: app", "2024-03-02T10:00:00Z"),
			storyHit("1002", "https://github.com/target", "A profile worth reading", "2026-01-05T08:30:00Z"),
		))
	task := webTask(out, 3)
	if err := runCollector(task, Web{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Snapshots) != 7 {
		t.Fatalf("%d snapshots, want one for each year listed", len(report.Snapshots))
	}
	first := report.Snapshots[0]
	if first.URL != "https://web.archive.org/web/20130718044710/https://github.com/target" || !first.At.Equal(time.Date(2013, 7, 18, 4, 47, 10, 0, time.UTC)) {
		t.Errorf("the oldest copy is recorded as %+v", first)
	}
	// The newest, the oldest, and one from the middle, in that order: the two
	// ends say the most and are read while there is time.
	if got, want := pagesOpened(out), []string{"20190114024117", "20130718044710", "20160119200209"}; !reflect.DeepEqual(got, want) {
		t.Errorf("pages opened = %v, want %v", got, want)
	}
	names := snapshotNames(report)
	if names[2013] != "T. Target" || names[2019] != "Tara Target" || names[2016] != "" || names[2015] != "" {
		t.Errorf("names by year = %v", names)
	}
	for _, s := range report.Snapshots {
		if s.Prov.Confidence != model.Verified {
			t.Errorf("the copy of %d is recorded as %q", s.At.Year(), s.Prov.Confidence)
		}
	}
	if s, ok := statOf(report, "Archived copies of the profile"); !ok || s.Value != 7 || !strings.Contains(s.Note, "3 were opened") {
		t.Errorf("counter = %+v (found %v)", s, ok)
	}
	if s, ok := statOf(report, "Names the archived profile showed"); !ok || s.Value != 2 {
		t.Errorf("names counter = %+v (found %v), want 2", s, ok)
	}
	if !hasNote(report, "web", "showed 2 display names over the years: T. Target (first seen 2013), Tara Target (first seen 2019)") {
		t.Errorf("the change of name is not pointed out: %v", report.Warnings)
	}
	// Four copies were listed and never opened: one gap, which says so.
	gaps := gapsOf(report, "web")
	if len(gaps) != 1 || !strings.Contains(gaps[0], "opened in 3 of 7 archived copies") || !strings.Contains(gaps[0], "4 left unopened by the limit of 3 a scan") {
		t.Errorf("gaps = %v", gaps)
	}

	list := out.requestsTo(archiveHost)[0]
	for _, want := range []string{"url=github.com%2Ftarget", "filter=statuscode:200", "collapse=timestamp:4", "output=json"} {
		if !strings.Contains(list.Query, want) {
			t.Errorf("the list was asked for with %q, which does not carry %q", list.Query, want)
		}
	}

	if len(report.WebMentions) != 2 {
		t.Fatalf("stories = %+v", report.WebMentions)
	}
	newest := report.WebMentions[0]
	if newest.Site != "hackernews" || newest.URL != "https://news.ycombinator.com/item?id=1002" || newest.Link != "https://github.com/target" ||
		newest.Author != "a-friend" || newest.Points != 12 || newest.Comments != 3 || newest.Title != "A profile worth reading" {
		t.Errorf("the newest story is recorded as %+v", newest)
	}
	// The story links here, which is a fact. Who posted it and why is not.
	for _, m := range report.WebMentions {
		if m.Prov.Confidence != model.Verified || !strings.Contains(m.Prov.Note, "is about the project, and anybody can post one") {
			t.Errorf("story %s: %q, %q", m.URL, m.Prov.Confidence, m.Prov.Note)
		}
	}
	search := out.requestsTo(storyHost)[0]
	for _, want := range []string{"query=github.com%2Ftarget", "restrictSearchableAttributes=url", "tags=story", "hitsPerPage=100"} {
		if !strings.Contains(search.Query, want) {
			t.Errorf("the search was asked with %q, which does not carry %q", search.Query, want)
		}
	}
	if s, ok := statOf(report, "Hacker News stories linking here"); !ok || s.Value != 2 {
		t.Errorf("stories counter = %+v (found %v)", s, ok)
	}
}

func TestWebTitleName(t *testing.T) {
	cases := map[string]string{
		// The forms the title has had, measured on captures of 2008 to 2026.
		"target (Tara Target) · GitHub":           "Tara Target",
		"target (Tara Target) - GitHub":           "Tara Target",
		"target · GitHub":                         "",
		"target's Profile - GitHub":               "",
		"GitHub &mdash; Git 'R' Done":             "",
		"Target (Tara Target) · GitHub":           "Tara Target",
		"target (Tara Target) &middot; GitHub":    "Tara Target",
		"target (Tara &amp; Tom &lt;3) · GitHub":  "Tara & Tom <3",
		"target (Jos&eacute; Target) · GitHub":    "José Target",
		"target (Tara (TT) Target) · GitHub":      "Tara (TT) Target",
		"\n  target (Tara\n   Target) · GitHub\n": "Tara Target",
		"target (  ) · GitHub":                    "",
		// A page that turned out to be about another account says nothing
		// about this one, however alike the names.
		"target2 (Somebody Else) · GitHub":     "",
		"target-dev (Somebody Else) · GitHub":  "",
		"my-target (Somebody Else) · GitHub":   "",
		"tar (Somebody Else) · GitHub":         "",
		"Somebody Else (target) · GitHub":      "",
		"Acme Corporation · GitHub":            "",
		"target (Tara Target)":                 "",
		"target (Tara Target) · GitHub Mirror": "",
		"target (Tara Target · GitHub":         "",
		"Page not found · GitHub":              "",
		"":                                     "",
	}
	for title, want := range cases {
		page := []byte("<html><head><title>" + title + "</title></head></html>")
		if got := webTitleName(page, "target"); got != want {
			t.Errorf("title %q gives %q, want %q", title, got, want)
		}
	}
	if got := webTitleName([]byte("<html><body>no title at all</body></html>"), "target"); got != "" {
		t.Errorf("a page with no title gives %q", got)
	}
	if got := webTitleName([]byte(`<HTML><TITLE lang="en">target (Tara Target) · GitHub</TITLE>`), "target"); got != "Tara Target" {
		t.Errorf("a title in capitals with an attribute gives %q", got)
	}
}

// TestWebCaptureOlderThanTheAccount: a name is handed on when its holder
// gives it up. A page archived before the account existed is about whoever
// had the name then, and must never be read as this account's.
func TestWebCaptureOlderThanTheAccount(t *testing.T) {
	out := webFake(t,
		cdxList("20100103041442", "20110427041542", "20200120162423", "20230105003253"),
		map[string]string{
			"20100103041442": archivedPage(profileAddress, "20100103041442", "target (Somebody Else) · GitHub"),
			"20110427041542": archivedPage(profileAddress, "20110427041542", "target (Somebody Else) · GitHub"),
			"20200120162423": archivedPage(profileAddress, "20200120162423", "target (Tara Target) · GitHub"),
			"20230105003253": archivedPage(profileAddress, "20230105003253", "target (Tara Target) · GitHub"),
		}, "")
	task := webTask(out, 5)
	if err := runCollector(task, Web{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	for _, s := range report.Snapshots {
		old := s.At.Year() < 2012
		switch {
		case old && (s.Prov.Confidence != model.Inferred || !strings.Contains(s.Prov.Note, "somebody else held the name then")):
			t.Errorf("the copy of %d, older than the account, is recorded as %q: %q", s.At.Year(), s.Prov.Confidence, s.Prov.Note)
		case old && !strings.Contains(s.Prov.Note, "2012-01-01"):
			t.Errorf("the copy of %d does not say when the account was created: %q", s.At.Year(), s.Prov.Note)
		case !old && s.Prov.Confidence != model.Verified:
			t.Errorf("the copy of %d is recorded as %q", s.At.Year(), s.Prov.Confidence)
		}
	}
	// One name, the account's own. The earlier holder's is on its copies and
	// nowhere it could pass for this account's.
	if s, ok := statOf(report, "Names the archived profile showed"); !ok || s.Value != 1 || !strings.Contains(s.Note, "2 archived copies") {
		t.Errorf("names counter = %+v (found %v), want the one name from the two copies of the account's own", s, ok)
	}
	if hasNote(report, "web", "display names over the years") {
		t.Errorf("the earlier holder's name was counted as a second name of the account: %v", report.Warnings)
	}
	if !hasNote(report, "web", "2 archived copy/copies are older than the account") {
		t.Errorf("the report does not say that some copies are of an earlier holder: %v", report.Warnings)
	}
	if len(gapsOf(report, "web")) != 0 {
		t.Errorf("every copy was opened, but gaps were recorded: %v", gapsOf(report, "web"))
	}
}

// TestWebWithoutACreationDateCountsNoNames: with no date to check a copy
// against, there is no telling whose page it was.
func TestWebWithoutACreationDateCountsNoNames(t *testing.T) {
	out := webFake(t, cdxList("20200120162423"),
		map[string]string{"20200120162423": archivedPage(profileAddress, "20200120162423", "target (Tara Target) · GitHub")}, "")
	opts := DefaultOptions()
	task := NewTask(nil, "target", opts)
	out.attach(task)
	if err := runCollector(task, Web{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Snapshots) != 1 || report.Snapshots[0].Prov.Confidence != model.Inferred ||
		!strings.Contains(report.Snapshots[0].Prov.Note, "creation date was not read") {
		t.Fatalf("snapshots = %+v", report.Snapshots)
	}
	if _, ok := statOf(report, "Names the archived profile showed"); ok {
		t.Error("a name was counted as the account's with nothing to say the page was")
	}
}

// TestWebAnotherCaptureIsNeverFiledUnderTheOneAsked: the Wayback Machine
// sometimes answers a request for one capture with another (measured). The
// page says which capture it is, and a name is taken only from the one asked.
func TestWebAnotherCaptureIsNeverFiledUnderTheOneAsked(t *testing.T) {
	out := webFake(t,
		cdxList("20130718044710", "20160119200209", "20190114024117", "20220105070912", "20250103084702"),
		map[string]string{
			// Asked for 2013, answered with the page of 2014.
			"20130718044710": archivedPage(profileAddress, "20140804021806", "target (From Another Year) · GitHub"),
			// A capture of another account's page.
			"20160119200209": archivedPage("https://github.com/target2", "20160119200209", "target (From Another Account) · GitHub"),
			// A page that does not say what it is.
			"20190114024117": "<html><head><title>target (From Nowhere) · GitHub</title></head></html>",
			// The older of the two markers is enough.
			"20220105070912": "<html><head><title>target (Tara Target) · GitHub</title></head><body></body></html>\n<!--\n     FILE ARCHIVED ON 07:09:12 Jan 05, 2022 AND RETRIEVED FROM THE\n     INTERNET ARCHIVE ON 06:37:52 Dec 11, 2026.\n-->",
			"20250103084702": archivedPage(profileAddress, "20250103084702", "target (Tara Target) · GitHub"),
		}, "")
	task := webTask(out, 5)
	if err := runCollector(task, Web{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	names := snapshotNames(report)
	want := map[int]string{2013: "", 2016: "", 2019: "", 2022: "Tara Target", 2025: "Tara Target"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("names by year = %v, want %v", names, want)
	}
	text := reportText(t, report)
	for _, never := range []string{"From Another Year", "From Another Account", "From Nowhere"} {
		if strings.Contains(text, never) {
			t.Errorf("%q reached the report", never)
		}
	}
	gaps := gapsOf(report, "web")
	if len(gaps) != 1 {
		t.Fatalf("gaps = %v, want the one that covers the archive", gaps)
	}
	for _, why := range []string{"opened in 2 of 5", "a different capture than the one asked for", "a capture of another address", "does not say which capture it is"} {
		if !strings.Contains(gaps[0], why) {
			t.Errorf("the gap %q does not say %q", gaps[0], why)
		}
	}
	// A copy that could not be read is listed as unopened, not as nameless.
	for _, s := range report.Snapshots {
		if s.At.Year() == 2013 && !strings.Contains(s.Prov.Note, "was not opened") {
			t.Errorf("the copy of 2013 is recorded as %q", s.Prov.Note)
		}
	}
}

// TestWebArchiveBudget: the Wayback Machine gets 25 seconds and no more. The
// budget ending is one gap, the copies read before it are kept, and the
// stories are still searched. Nothing here waits: the budget is ended by hand.
func TestWebArchiveBudget(t *testing.T) {
	stamps := []string{"20130718044710", "20160119200209", "20190114024117", "20220105070912", "20250103084702"}
	stories := func(t *testing.T) string {
		return storyAnswer(t, 1, storyHit("1001", "https://github.com/target/app", "Show HN: app", "2024-03-02T10:00:00Z"))
	}
	restore := webArchiveContext
	t.Cleanup(func() { webArchiveContext = restore })

	t.Run("spent before anything was asked", func(t *testing.T) {
		webArchiveContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
			spent, cancel := context.WithCancel(ctx)
			cancel()
			return spent, cancel
		}
		out := webFake(t, cdxList(stamps...), nil, stories(t))
		task := webTask(out, 5)
		if err := runCollector(task, Web{}); err != nil {
			t.Fatalf("Collect: %v: a budget running out is a gap, not a failure", err)
		}
		report := task.Report()
		if n := len(out.requestsTo(archiveHost)); n != 0 {
			t.Errorf("%d request(s) were made to the Wayback Machine with no time left", n)
		}
		gaps := gapsOf(report, "web")
		if len(gaps) != 1 || !strings.Contains(gaps[0], "the 25 seconds given to the Wayback Machine ran out") {
			t.Errorf("gaps = %v", gaps)
		}
		if _, ok := statOf(report, "Archived copies of the profile"); ok {
			t.Error("a count of archived copies was published from a list that was never read")
		}
		if len(report.WebMentions) != 1 {
			t.Errorf("the stories were not searched after the archive ran out of time: %+v", report.WebMentions)
		}
	})

	t.Run("spent part way through", func(t *testing.T) {
		var end context.CancelFunc
		webArchiveContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
			budget, cancel := context.WithCancel(ctx)
			end = cancel
			return budget, cancel
		}
		out := newFakeOutside(t)
		out.on(archiveHost, archiveList).reply(http.StatusOK, cdxList(stamps...))
		out.on(archiveHost, "/web/").replyFunc(func(r outsideRequest) (int, string) {
			stamp := strings.Split(r.Path, "/")[2]
			// The second page arrives as the time runs out.
			if stamp == "20130718044710" {
				end()
			}
			return http.StatusOK, archivedPage(profileAddress, stamp, "target (Tara Target) · GitHub")
		})
		out.on(storyHost, storySearch).reply(http.StatusOK, stories(t))
		task := webTask(out, 5)
		if err := runCollector(task, Web{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if got, want := pagesOpened(out), []string{"20250103084702", "20130718044710"}; !reflect.DeepEqual(got, want) {
			t.Errorf("pages opened = %v, want %v and none after the budget ended", got, want)
		}
		if names := snapshotNames(report); names[2025] != "Tara Target" || names[2013] != "Tara Target" || names[2019] != "" {
			t.Errorf("names by year = %v: what was read in time is kept", names)
		}
		gaps := gapsOf(report, "web")
		if len(gaps) != 1 || !strings.Contains(gaps[0], "opened in 2 of 5") ||
			!strings.Contains(gaps[0], "3 not read: the 25 seconds given to the Wayback Machine ran out") {
			t.Errorf("gaps = %v, want one that counts the three copies the budget cut", gaps)
		}
		if s, ok := statOf(report, "Archived copies of the profile"); !ok || s.Value != 5 {
			t.Errorf("counter = %+v (found %v): the list was read whole", s, ok)
		}
		if len(report.WebMentions) != 1 {
			t.Errorf("the stories were not searched after the archive ran out of time: %+v", report.WebMentions)
		}
	})
}

// TestWebArchiveListAnswers: what the list can come back as, and that only
// an answer saying "none" is read as none.
func TestWebArchiveListAnswers(t *testing.T) {
	cases := map[string]struct {
		status   int
		body     string
		copies   int // -1: no count may be published
		gap      string
		noGaps   bool
		snapshot bool
	}{
		"nothing archived":           {status: http.StatusOK, body: "[]\n", copies: 0, noGaps: true},
		"nothing archived, no body":  {status: http.StatusOK, body: "", copies: 0, noGaps: true},
		"only the header":            {status: http.StatusOK, body: `[["timestamp","statuscode"]]`, copies: 0, noGaps: true},
		"overloaded":                 {status: http.StatusServiceUnavailable, body: "<html>503</html>", copies: -1, gap: "could not be read (web.archive.org answered 503"},
		"endpoint gone":              {status: http.StatusNotFound, body: "", copies: -1, gap: "list of archived copies of the profile could not be read"},
		"a page where the list was":  {status: http.StatusOK, body: "<html><body>Wayback Machine</body></html>", copies: -1, gap: "not the expected list"},
		"numbers where strings were": {status: http.StatusOK, body: `[["timestamp","statuscode"],[20130718044710,200]]`, copies: -1, gap: "not the expected list"},
		"an object, not a list":      {status: http.StatusOK, body: `{"error":"too many requests"}`, copies: -1, gap: "not the expected list"},
		"rows that are no captures": {status: http.StatusOK,
			body:   `[["timestamp","statuscode"],["20130718044710","200"],["2013","200"],[],["20140804021806","404"],["99999999999999","200"],["20130718044710","200"],null]`,
			copies: 1, gap: "list of archived copies may be short: 5 row(s) of the list were not copies of the profile page", snapshot: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			out := newFakeOutside(t)
			out.on(archiveHost, archiveList).reply(c.status, c.body)
			out.on(archiveHost, "/web/").reply(http.StatusOK, archivedPage(profileAddress, "20130718044710", "target (Tara Target) · GitHub"))
			out.on(storyHost, storySearch).reply(http.StatusOK, storyAnswer(t, 0))
			task := webTask(out, 5)
			if err := runCollector(task, Web{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			s, ok := statOf(report, "Archived copies of the profile")
			switch {
			case c.copies < 0 && ok:
				t.Errorf("a count of %d archived copies was published from a list that was never read", s.Value)
			case c.copies >= 0 && (!ok || s.Value != c.copies):
				t.Errorf("counter = %+v (found %v), want %d", s, ok, c.copies)
			}
			gaps := gapsOf(report, "web")
			switch {
			case c.noGaps && len(gaps) != 0:
				t.Errorf("an account nobody archived is an answer, not a gap: %v", gaps)
			case !c.noGaps && (len(gaps) != 1 || !strings.Contains(gaps[0], c.gap)):
				t.Errorf("gaps = %v, want one containing %q", gaps, c.gap)
			}
			if got := len(report.Snapshots) > 0; got != c.snapshot {
				t.Errorf("snapshots = %+v", report.Snapshots)
			}
			// The other half of the collector runs whatever this one met.
			if _, ok := statOf(report, "Hacker News stories linking here"); !ok {
				t.Error("the stories were not searched")
			}
		})
	}
}

// TestWebArchivedPagesThatFail: each page that could not be read is counted
// with its reason, in the one gap, and the others are read.
func TestWebArchivedPagesThatFail(t *testing.T) {
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	_, _ = zw.Write([]byte(archivedPage(profileAddress, "20220105070912", "target (Tara Target) · GitHub")))
	_ = zw.Close()

	out := newFakeOutside(t)
	out.on(archiveHost, archiveList).reply(http.StatusOK, cdxList("20130718044710", "20160119200209", "20190114024117", "20220105070912", "20250103084702"))
	out.on(archiveHost, "/web/").replyFunc(func(r outsideRequest) (int, string) {
		switch strings.Split(r.Path, "/")[2] {
		case "20130718044710":
			return http.StatusServiceUnavailable, "<html>503</html>"
		case "20160119200209":
			return http.StatusNotFound, ""
		case "20190114024117":
			// Says it is compressed and is not whole.
			return http.StatusOK, "\x1f\x8b\x08broken"
		case "20220105070912":
			// Compressed, with no header to say so.
			return http.StatusOK, packed.String()
		}
		return http.StatusOK, archivedPage(profileAddress, "20250103084702", "target (Tara Target) · GitHub")
	})
	out.on(storyHost, storySearch).reply(http.StatusOK, storyAnswer(t, 0))
	task := webTask(out, 5)
	if err := runCollector(task, Web{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if names := snapshotNames(report); names[2022] != "Tara Target" || names[2025] != "Tara Target" || names[2013] != "" {
		t.Errorf("names by year = %v", names)
	}
	gaps := gapsOf(report, "web")
	if len(gaps) != 1 {
		t.Fatalf("gaps = %v, want one for the whole archive", gaps)
	}
	for _, why := range []string{"opened in 2 of 5", "web.archive.org answered 503", "did not have the copy it listed", "could not be unpacked"} {
		if !strings.Contains(gaps[0], why) {
			t.Errorf("the gap %q does not say %q", gaps[0], why)
		}
	}
	if n := len(pagesOpened(out)); n != 5 {
		t.Errorf("%d pages were asked for, want all five: one failing does not stop the rest", n)
	}
}

func TestWebNoPagesToOpenIsSaid(t *testing.T) {
	out := webFake(t, cdxList("20130718044710", "20160119200209"), nil, "")
	task := webTask(out, 0)
	if err := runCollector(task, Web{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Snapshots) != 2 || len(pagesOpened(out)) != 0 {
		t.Errorf("snapshots = %d, pages opened = %v", len(report.Snapshots), pagesOpened(out))
	}
	if !hasGap(report, "web", "opened in 0 of 2 archived copies") {
		t.Errorf("gaps = %v", gapsOf(report, "web"))
	}
	if _, ok := statOf(report, "Names the archived profile showed"); ok {
		t.Error("a count of names was published with no page opened")
	}
}

// TestWebStoriesAreFilteredByOwner: the search matches words. A story is
// kept only when its link is the account's own profile, repository, gist or
// site, and a name that merely resembles the account's is another account.
func TestWebStoriesAreFilteredByOwner(t *testing.T) {
	hits := []map[string]any{
		storyHit("101", "https://github.com/target/app", "the app", "2021-05-01T10:00:00Z"),
		storyHit("102", "https://github.com/Target", "the profile", "2023-05-01T10:00:00Z"),
		storyHit("103", "https://gist.github.com/target/0123abcd", "a gist", "2022-05-01T10:00:00Z"),
		storyHit("104", "https://target.github.io/notes/", "the site", "2026-05-01T10:00:00Z"),
		storyHit("105", "http://www.github.com/TARGET/lib/issues/7", "an issue", "2020-05-01T10:00:00Z"),
		// Not this account.
		storyHit("201", "https://github.com/target-two/app", "longer name", "2026-06-01T10:00:00Z"),
		storyHit("202", "https://github.com/my-target/app", "name with a prefix", "2026-06-01T10:00:00Z"),
		storyHit("203", "https://github.com/acme-corp/target", "a repository of that name", "2026-06-01T10:00:00Z"),
		storyHit("204", "https://example.com/browse?repo=https://github.com/target/app", "a site about it", "2026-06-01T10:00:00Z"),
		storyHit("205", "https://github.com.example.com/target/app", "a host that looks alike", "2026-06-01T10:00:00Z"),
		storyHit("206", "https://github.com/target.keys", "not a path of the account", "2026-06-01T10:00:00Z"),
		storyHit("207", "https://target.github.io.example.com/", "a site that looks alike", "2026-06-01T10:00:00Z"),
		storyHit("208", "https://target-two.github.io/", "another account's site", "2026-06-01T10:00:00Z"),
		storyHit("209", "", "Ask HN: with no link", "2026-06-01T10:00:00Z"),
		storyHit("210", "ftp://github.com/target/app", "not a web address", "2026-06-01T10:00:00Z"),
		storyHit("211", "https://github.com/", "no account at all", "2026-06-01T10:00:00Z"),
		// The same story twice.
		storyHit("101", "https://github.com/target/app", "the app", "2021-05-01T10:00:00Z"),
	}
	// Hits that are not in the expected shape.
	wrongTypes := storyHit("301", "https://github.com/target/app", "points as text", "2026-06-01T10:00:00Z")
	wrongTypes["points"] = "many"
	hostileID := storyHit("1&goto=/elsewhere", "https://github.com/target/app", "an id that is not a number", "2026-06-01T10:00:00Z")
	numericID := storyHit("", "https://github.com/target/app", "an id that is a number", "2026-06-01T10:00:00Z")
	numericID["objectID"] = 302
	noCounts := storyHit("106", "https://github.com/target/quiet", "no points yet", "not a date")
	noCounts["points"], noCounts["num_comments"] = nil, nil
	hits = append(hits, wrongTypes, hostileID, numericID, noCounts)

	out := webFake(t, "[]", nil, storyAnswer(t, 250, hits...))
	task := webTask(out, 5)
	if err := runCollector(task, Web{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	var got []string
	for _, m := range report.WebMentions {
		got = append(got, strings.TrimPrefix(m.URL, "https://news.ycombinator.com/item?id="))
	}
	// Newest first. The one with no usable date falls back on the other field.
	if want := []string{"104", "106", "102", "103", "101", "105"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stories kept = %v, want %v", got, want)
	}
	for _, m := range report.WebMentions {
		if m.URL == "https://news.ycombinator.com/item?id=106" && (m.Points != 0 || m.Comments != 0 || m.CreatedAt.IsZero()) {
			t.Errorf("the story with no counts is recorded as %+v", m)
		}
	}
	text := reportText(t, report)
	for _, never := range []string{"target-two", "my-target", "acme-corp", "example.com", "target.keys", "elsewhere", "points as text"} {
		if strings.Contains(text, never) {
			t.Errorf("%q reached the report", never)
		}
	}
	if s, ok := statOf(report, "Hacker News stories linking here"); !ok || s.Value != 6 {
		t.Errorf("counter = %+v (found %v), want 6", s, ok)
	}
	// Two things kept this from being whole, and both are said.
	if !hasGap(report, "web", "matched 250 stories and 21 were read") {
		t.Errorf("the stories left unread are not recorded: %v", gapsOf(report, "web"))
	}
	if !hasGap(report, "web", "3 of the stories Hacker News returned were not in a shape that could be read") {
		t.Errorf("the hits dropped for their shape are not recorded: %v", gapsOf(report, "web"))
	}
}

// TestWebStorySearchFailures: a search that did not answer is not a search
// that found nothing.
func TestWebStorySearchFailures(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
		gap    string
	}{
		"server error":          {http.StatusInternalServerError, `{"message":"error"}`, "hn.algolia.com answered 500"},
		"rate limited":          {http.StatusTooManyRequests, "", "hn.algolia.com answered 429"},
		"endpoint gone":         {http.StatusNotFound, "", "answered with nothing where the search should be"},
		"empty answer":          {http.StatusOK, "", "answered with nothing where the search should be"},
		"a page, not a search":  {http.StatusOK, "<html><body>Hacker News Search</body></html>", "not the expected JSON"},
		"hits in another shape": {http.StatusOK, `{"hits":"none","nbHits":"0"}`, "not the expected JSON"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			out := newFakeOutside(t)
			out.on(archiveHost, archiveList).reply(http.StatusOK, "[]")
			out.on(storyHost, storySearch).reply(c.status, c.body)
			task := webTask(out, 5)
			if err := runCollector(task, Web{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			gaps := gapsOf(report, "web")
			if len(gaps) != 1 || !strings.Contains(gaps[0], "Hacker News could not be searched") || !strings.Contains(gaps[0], c.gap) {
				t.Errorf("gaps = %v, want one containing %q", gaps, c.gap)
			}
			if _, ok := statOf(report, "Hacker News stories linking here"); ok {
				t.Error("a count of stories was published from a search that never answered")
			}
			// The archive was read whatever the search did.
			if _, ok := statOf(report, "Archived copies of the profile"); !ok {
				t.Error("the archive half was lost with the search")
			}
		})
	}
	t.Run("no stories is an answer", func(t *testing.T) {
		out := webFake(t, "[]", nil, `{"hits":[],"nbHits":0,"page":0,"nbPages":0}`)
		task := webTask(out, 5)
		if err := runCollector(task, Web{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if w := warningsOf(report, "web"); len(w) != 0 {
			t.Errorf("an account nobody wrote about is not a warning: %v", w)
		}
		if s, ok := statOf(report, "Hacker News stories linking here"); !ok || s.Value != 0 {
			t.Errorf("counter = %+v (found %v), want a measured zero", s, ok)
		}
	})
}

// TestWebTurnedOffAsksNothing: each of these services learns which account
// is being looked up. A scan told not to ask them asks none, and says so.
func TestWebTurnedOffAsksNothing(t *testing.T) {
	out := newFakeOutside(t)
	opts := DefaultOptions()
	opts.External = false
	task := NewTask(nil, "target", opts)
	out.attach(task)
	if err := runCollector(task, Web{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if out.total() != 0 {
		t.Errorf("%d request(s) were made by a scan told to ask nobody but GitHub", out.total())
	}
	if !hasWithheld(report, "web", "what the open web holds about this account was not looked up") {
		t.Errorf("the collector was silent about what it left undone: %v", report.Warnings)
	}
	if len(report.Stats) != 0 || len(report.Snapshots) != 0 || len(report.WebMentions) != 0 {
		t.Errorf("something was recorded without a request: %+v", report.Stats)
	}
}

func TestWebCancelledAsksNothing(t *testing.T) {
	out := newFakeOutside(t)
	task := webTask(out, 5)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	task.Begin("web")
	if err := (Web{}).Collect(ctx, task); !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect = %v, want the cancellation", err)
	}
	report := task.Report()
	if out.total() != 0 {
		t.Errorf("%d request(s) were made after the scan was cancelled", out.total())
	}
	if len(warningsOf(report, "web")) != 0 || len(report.Stats) != 0 {
		t.Errorf("a cancellation was reported as something else: %v, %+v", warningsOf(report, "web"), report.Stats)
	}
}

// TestWebCancelledPartWayKeepsWhatWasRead: the copies listed and the page
// read before the scan was stopped stay in the report.
func TestWebCancelledPartWayKeepsWhatWasRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := newFakeOutside(t)
	out.on(archiveHost, archiveList).reply(http.StatusOK, cdxList("20130718044710", "20160119200209", "20190114024117"))
	out.on(archiveHost, "/web/").replyFunc(func(r outsideRequest) (int, string) {
		cancel()
		return http.StatusOK, archivedPage(profileAddress, strings.Split(r.Path, "/")[2], "target (Tara Target) · GitHub")
	})
	task := webTask(out, 5)
	task.Begin("web")
	if err := (Web{}).Collect(ctx, task); !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect = %v, want the cancellation", err)
	}
	report := task.Report()
	if len(report.Snapshots) != 3 || snapshotNames(report)[2019] != "Tara Target" {
		t.Errorf("snapshots = %+v", report.Snapshots)
	}
	if n := len(pagesOpened(out)); n != 1 {
		t.Errorf("%d pages were asked for, want none after the scan was stopped", n)
	}
	if len(out.requestsTo(storyHost)) != 0 || len(report.Stats) != 0 {
		t.Errorf("the scan went on after it was stopped: %d search(es), stats %+v", len(out.requestsTo(storyHost)), report.Stats)
	}
}

func TestWebPick(t *testing.T) {
	cases := []struct {
		n, k int
		want []int
	}{
		{0, 5, nil},
		{7, 0, nil},
		{7, -1, nil},
		{1, 5, []int{0}},
		{2, 5, []int{1, 0}},
		{7, 1, []int{6}},
		{7, 2, []int{6, 0}},
		{7, 3, []int{6, 0, 3}},
		{14, 5, []int{13, 0, 3, 7, 10}},
		{5, 5, []int{4, 0, 1, 2, 3}},
		{5, 9, []int{4, 0, 1, 2, 3}},
	}
	for _, c := range cases {
		got := webPick(c.n, c.k)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("webPick(%d, %d) = %v, want %v", c.n, c.k, got, c.want)
		}
		seen := make(map[int]bool)
		for _, i := range got {
			if i < 0 || i >= c.n || seen[i] {
				t.Errorf("webPick(%d, %d) = %v: %d is out of range or picked twice", c.n, c.k, got, i)
			}
			seen[i] = true
		}
	}
}
