package collect

import (
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

// The advisory collector is the one that reads HTML. Which advisories credit
// an account exists nowhere in the API, so it scrapes the listing at
// github.com/advisories?query=credit:<login> for ids and then reads each
// record from the API. A listing with no ids is ambiguous (no credits, or a
// page the parser no longer understands), which is what the control fetch of
// the unfiltered listing settles.

const advisoriesPath = "/advisories"

// advisoryListing is a page of the github.com advisory listing. Each row
// names its id twice, in the link and in the text, in different casing, as
// the real page does.
func advisoryListing(ids ...string) string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html><body><div class="Box">` + "\n")
	for _, id := range ids {
		fmt.Fprintf(&b, `<div class="Box-row"><a href="/advisories/%s">An advisory</a> <span class="text-bold">%s</span></div>`+"\n",
			strings.ToLower(id), id)
	}
	b.WriteString(`</div></body></html>`)
	return b.String()
}

// advisoryRecord is GET /advisories/{ghsa_id}, cut down to the fields the
// collector reads. Each credit is a "login:role" pair.
func advisoryRecord(t testing.TB, id string, credits ...string) string {
	list := make([]any, 0, len(credits))
	for _, c := range credits {
		login, role, _ := strings.Cut(c, ":")
		list = append(list, map[string]any{"user": map[string]any{"login": login}, "type": role})
	}
	return toJSON(t, map[string]any{
		"ghsa_id":              id,
		"cve_id":               "CVE-2026-0001",
		"summary":              "Path traversal in the upload handler",
		"severity":             "high",
		"cvss":                 map[string]any{"score": 8.1, "vector_string": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:N/A:N"},
		"cwes":                 []any{map[string]any{"cwe_id": "CWE-22", "name": "Path Traversal"}},
		"source_code_location": "https://github.com/acme-corp/platform",
		"html_url":             "https://github.com/advisories/" + id,
		"published_at":         "2026-05-01T10:00:00Z",
		"updated_at":           "2026-05-02T10:00:00Z",
		"withdrawn_at":         nil,
		"credits":              list,
	})
}

// creditSearch and controlSearch are the two listings the collector reads:
// the one filtered by credit, and the unfiltered index that is never empty.
func creditSearch(gh *fakeGitHub) *fakeRoute {
	return gh.web(advisoriesPath).where("query", "credit:target")
}

func controlSearch(gh *fakeGitHub) *fakeRoute {
	return gh.web(advisoriesPath).where("query", "")
}

func advisoryIDs(report model.Report) []string {
	out := make([]string, 0, len(report.Advisories))
	for _, a := range report.Advisories {
		out = append(out, a.GHSAID)
	}
	return out
}

func TestAdvisoriesReadsCreditedRecords(t *testing.T) {
	gh := newFakeGitHub(t)
	creditSearch(gh).where("page", "2").reply(http.StatusOK, advisoryListing())
	creditSearch(gh).reply(http.StatusOK, advisoryListing("GHSA-aaaa-1111-bbbb", "GHSA-cccc-2222-dddd"))
	gh.rest("/advisories/GHSA-aaaa-1111-bbbb").reply(http.StatusOK,
		advisoryRecord(t, "GHSA-aaaa-1111-bbbb", "a-friend:analyst", "target:reporter"))
	gh.rest("/advisories/GHSA-cccc-2222-dddd").reply(http.StatusOK,
		advisoryRecord(t, "GHSA-cccc-2222-dddd", "Target:finder"))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Advisories{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if got, want := advisoryIDs(report), []string{"GHSA-aaaa-1111-bbbb", "GHSA-cccc-2222-dddd"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("advisories = %v, want %v (an id seen twice on the page is one advisory)", got, want)
	}
	adv := report.Advisories[0]
	if adv.CVEID != "CVE-2026-0001" || adv.Severity != "high" || adv.CVSSScore != 8.1 || adv.CVSSVector == "" ||
		adv.Repository != "https://github.com/acme-corp/platform" || adv.PublishedAt.IsZero() {
		t.Errorf("record fields were not carried over: %+v", adv)
	}
	if !reflect.DeepEqual(adv.CWEs, []string{"CWE-22"}) {
		t.Errorf("CWEs = %v", adv.CWEs)
	}
	if adv.TargetRole != "reporter" || len(adv.Credits) != 2 {
		t.Errorf("role %q, credits %+v", adv.TargetRole, adv.Credits)
	}
	if adv.Prov.Confidence != model.Verified {
		t.Errorf("a record confirmed against structured credits is verified, got %q", adv.Prov.Confidence)
	}
	// Logins are case insensitive on GitHub.
	if report.Advisories[1].TargetRole != "finder" {
		t.Errorf("a credit written as Target was not matched to target: %+v", report.Advisories[1])
	}

	for _, r := range gh.requestsTo(advisoriesPath) {
		if r.URL.Host != fakeWebHost {
			t.Errorf("the credit search went to %s, want github.com", r.URL.Host)
		}
		// The token is for the API. A plain page fetch must not carry it.
		if r.Header.Get("Authorization") != "" {
			t.Error("the token was sent to github.com with an HTML page request")
		}
	}
	if s, ok := statOf(report, "Advisories credited"); !ok || s.Value != 2 {
		t.Errorf("Advisories credited = %d (present %v), want 2", s.Value, ok)
	}
	if s, _ := statOf(report, "Advisories with affected repo"); s.Value != 2 {
		t.Errorf("Advisories with affected repo = %d, want 2", s.Value)
	}
	if len(report.Warnings) != 0 {
		t.Errorf("nothing was skipped, so nothing should be warned about: %v", report.Warnings)
	}
}

// TestAdvisoriesNoCreditsWithAWorkingParser is the honest empty answer: the
// filtered listing has no ids, and the unfiltered one proves the parser can
// still find them.
func TestAdvisoriesNoCreditsWithAWorkingParser(t *testing.T) {
	gh := newFakeGitHub(t)
	creditSearch(gh).reply(http.StatusOK, advisoryListing())
	controlSearch(gh).reply(http.StatusOK, advisoryListing("GHSA-9999-xxxx-0001", "GHSA-9999-xxxx-0002", "GHSA-9999-xxxx-0003"))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Advisories{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Advisories) != 0 {
		t.Fatalf("advisories = %v: ids from the control listing are not the target's", advisoryIDs(report))
	}
	if !hasNote(report, "advisories", "no advisory credits found for target") || !hasNote(report, "advisories", "returned 3 ids") {
		t.Errorf("an empty answer must say it was checked and how, got %v", report.Warnings)
	}
	// The parser was proven to work, so the empty section is an answer. Filed
	// as a gap it would tell the reader, and a comparison of two scans, not
	// to trust it.
	if gaps := gapsOf(report, "advisories"); len(gaps) != 0 {
		t.Errorf("a verified empty answer was recorded as a gap: %v", gaps)
	}
	// One page of the control proves the parser works. More would be wasted.
	var control int
	for _, r := range gh.requestsTo(advisoriesPath) {
		if r.param("query") == "" {
			control++
		}
	}
	if control != 1 {
		t.Errorf("the control listing was fetched %d time(s), want once", control)
	}
	for _, r := range gh.requests() {
		if r.URL.Host == fakeAPIHost {
			t.Errorf("an API request was made for an account with no credits: %s", r.URL)
		}
	}
}

// TestAdvisoriesBrokenParserIsNotNoAdvisories is the case the control exists
// for. GitHub changed the page: no id can be found on the filtered listing
// or on the unfiltered one.
func TestAdvisoriesBrokenParserIsNotNoAdvisories(t *testing.T) {
	redesigned := `<!DOCTYPE html><html><body><div data-view-component="true">Advisories now render client side</div></body></html>`
	gh := newFakeGitHub(t)
	creditSearch(gh).reply(http.StatusOK, redesigned)
	controlSearch(gh).reply(http.StatusOK, redesigned)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	err := runCollector(task, Advisories{})
	report := task.Report()

	if err == nil {
		t.Fatal("the parser found nothing on a page that is never empty, and the collector reported success")
	}
	if !hasGap(report, "advisories", "parser is broken") {
		t.Errorf("the report must say the result cannot be trusted, got %v", report.Warnings)
	}
	if hasWarning(report, "advisories", "no advisory credits found") {
		t.Errorf("a broken parser was reported as an account with no advisories: %v", report.Warnings)
	}
	if _, ok := statOf(report, "Advisories credited"); ok {
		t.Error("an advisory count was published by a parser that cannot read the page")
	}
}

func TestAdvisoriesControlFetchFailing(t *testing.T) {
	gh := newFakeGitHub(t)
	creditSearch(gh).reply(http.StatusOK, advisoryListing())
	controlSearch(gh).reply(http.StatusInternalServerError, `<html>Unicorn!</html>`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	err := runCollector(task, Advisories{})
	report := task.Report()

	if err == nil {
		t.Fatal("the control could not be fetched, so the empty answer is unverified, and the collector reported success")
	}
	if !hasGap(report, "advisories", "cannot be trusted") {
		t.Errorf("the report must say the result cannot be trusted, got %v", report.Warnings)
	}
	if hasWarning(report, "advisories", "no advisory credits found") {
		t.Errorf("an unverified empty answer was reported as verified: %v", report.Warnings)
	}
}

func TestAdvisoriesDetailCapListsTheRestByID(t *testing.T) {
	ids := []string{"GHSA-0001-aaaa-aaaa", "GHSA-0002-aaaa-aaaa", "GHSA-0003-aaaa-aaaa", "GHSA-0004-aaaa-aaaa", "GHSA-0005-aaaa-aaaa"}
	gh := newFakeGitHub(t)
	creditSearch(gh).where("page", "2").reply(http.StatusOK, advisoryListing())
	creditSearch(gh).reply(http.StatusOK, advisoryListing(ids...))
	// Only the first two have a route: fetching a third fails the test.
	gh.rest("/advisories/"+ids[0]).reply(http.StatusOK, advisoryRecord(t, ids[0], "target:reporter"))
	gh.rest("/advisories/"+ids[1]).reply(http.StatusOK, advisoryRecord(t, ids[1], "target:reporter"))

	opts := DefaultOptions()
	opts.AdvisoryDetailCap = 2
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Advisories{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if got := advisoryIDs(report); !reflect.DeepEqual(got, ids) {
		t.Fatalf("advisories = %v, want all five: the count is the headline and must survive the cap", got)
	}
	for i, adv := range report.Advisories {
		if i < 2 {
			if adv.Prov.Confidence != model.Verified || adv.Severity == "" {
				t.Errorf("%s was fetched in full and must be verified: %+v", adv.GHSAID, adv)
			}
			continue
		}
		// Known only from a text search of a page: the credit was not
		// confirmed against the structured record.
		if adv.Prov.Confidence != model.Inferred {
			t.Errorf("%s was never fetched and is marked %q, want inferred", adv.GHSAID, adv.Prov.Confidence)
		}
		if adv.Severity != "" || adv.Summary != "" || adv.TargetRole != "" || adv.Credits != nil {
			t.Errorf("%s carries detail that was never fetched: %+v", adv.GHSAID, adv)
		}
		if adv.URL != "https://github.com/advisories/"+adv.GHSAID {
			t.Errorf("%s has URL %q", adv.GHSAID, adv.URL)
		}
	}
	if !hasGap(report, "advisories", "3 of 5 credited advisories are listed by id only") {
		t.Errorf("records without detail must be counted in a warning, got %v", warningsOf(report, "advisories"))
	}
	if s, _ := statOf(report, "Advisories credited"); s.Value != 5 || !strings.Contains(s.Note, "3 listed by id only") {
		t.Errorf("Advisories credited = %d, %q", s.Value, s.Note)
	}
}

func TestAdvisoriesSpentAllowanceListsTheRestByID(t *testing.T) {
	ids := []string{"GHSA-0001-aaaa-aaaa", "GHSA-0002-aaaa-aaaa", "GHSA-0003-aaaa-aaaa"}
	gh := newFakeGitHub(t)
	creditSearch(gh).where("page", "2").reply(http.StatusOK, advisoryListing())
	creditSearch(gh).reply(http.StatusOK, advisoryListing(ids...))
	gh.rest("/advisories/"+ids[0]).reply(http.StatusOK, advisoryRecord(t, ids[0], "target:reporter"))
	gh.rest("/advisories/"+ids[1]).replyWith(http.StatusForbidden, spentAllowance(), `{"message":"API rate limit exceeded"}`)
	// No route for the third: once the allowance is gone it must not be asked.

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Advisories{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if got := advisoryIDs(report); !reflect.DeepEqual(got, ids) {
		t.Fatalf("advisories = %v, want all three", got)
	}
	if report.Advisories[0].Prov.Confidence != model.Verified {
		t.Errorf("the record read before the allowance ran out is verified, got %+v", report.Advisories[0].Prov)
	}
	for _, adv := range report.Advisories[1:] {
		if adv.Prov.Confidence != model.Inferred || !strings.Contains(adv.Prov.Note, "budget ran out") {
			t.Errorf("%s: %+v, want inferred with the reason", adv.GHSAID, adv.Prov)
		}
	}
	if !hasGap(report, "advisories", "2 of 3 credited advisories are listed by id only") {
		t.Errorf("got %v", warningsOf(report, "advisories"))
	}
}

func TestAdvisoriesLooseMatchIsDropped(t *testing.T) {
	gh := newFakeGitHub(t)
	creditSearch(gh).where("page", "2").reply(http.StatusOK, advisoryListing())
	creditSearch(gh).reply(http.StatusOK, advisoryListing("GHSA-aaaa-1111-bbbb", "GHSA-cccc-2222-dddd"))
	gh.rest("/advisories/GHSA-aaaa-1111-bbbb").reply(http.StatusOK, advisoryRecord(t, "GHSA-aaaa-1111-bbbb", "target:reporter"))
	// The page listed this one, and its structured credits name someone else.
	gh.rest("/advisories/GHSA-cccc-2222-dddd").reply(http.StatusOK, advisoryRecord(t, "GHSA-cccc-2222-dddd", "target-two:reporter"))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Advisories{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if got := advisoryIDs(report); !reflect.DeepEqual(got, []string{"GHSA-aaaa-1111-bbbb"}) {
		t.Errorf("advisories = %v: an advisory that does not credit the target was attributed to it", got)
	}
	if !hasNote(report, "advisories", "dropped GHSA-cccc-2222-dddd") {
		t.Errorf("a dropped match must be recorded, got %v", warningsOf(report, "advisories"))
	}
	if s, _ := statOf(report, "Advisories credited"); s.Value != 1 || !strings.Contains(s.Note, "1 loose match") {
		t.Errorf("Advisories credited = %d, %q", s.Value, s.Note)
	}
}

func TestAdvisoriesLaterSearchPageFailing(t *testing.T) {
	gh := newFakeGitHub(t)
	creditSearch(gh).where("page", "2").reply(http.StatusInternalServerError, `<html>Unicorn!</html>`)
	creditSearch(gh).reply(http.StatusOK, advisoryListing("GHSA-aaaa-1111-bbbb"))
	gh.rest("/advisories/GHSA-aaaa-1111-bbbb").reply(http.StatusOK, advisoryRecord(t, "GHSA-aaaa-1111-bbbb", "target:reporter"))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Advisories{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Advisories) != 1 {
		t.Errorf("advisories = %v: the page read before the failure must be kept", advisoryIDs(report))
	}
	if !hasGap(report, "advisories", "page 2 failed") || !hasGap(report, "advisories", "may be short") {
		t.Errorf("a credit list that broke off must say so, got %v", warningsOf(report, "advisories"))
	}
}

func TestAdvisoriesFailedSearch(t *testing.T) {
	cases := map[string]struct {
		status int
		header http.Header
	}{
		"server error": {status: http.StatusInternalServerError},
		// What github.com answers a scraper it has had enough of.
		"too many requests": {status: http.StatusTooManyRequests, header: http.Header{"Retry-After": {"3600"}}},
		"forbidden":         {status: http.StatusForbidden},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.web(advisoriesPath).replyWith(tc.status, tc.header, `<html>no</html>`)

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
			task.AddAdvisories(model.Advisory{GHSAID: "GHSA-kept-0000-0000"})

			err := runCollector(task, Advisories{})
			report := task.Report()

			if err == nil {
				t.Error("the credit search failed and the collector reported success")
			}
			if len(gapsOf(report, "advisories")) == 0 {
				t.Error("the failure did not reach report.Warnings")
			}
			if hasWarning(report, "advisories", "no advisory credits found") {
				t.Errorf("a failed search was reported as an account with no advisories: %v", report.Warnings)
			}
			if _, ok := statOf(report, "Advisories credited"); ok {
				t.Error("an advisory count was published although the search never answered")
			}
			if len(report.Repos) != 1 || len(report.Advisories) != 1 {
				t.Error("what was already in the report was lost")
			}
		})
	}
}

// TestAdvisoriesFailedRecordsKeepTheCount has the credit search find two
// advisories and the API fail on both records.
func TestAdvisoriesFailedRecordsKeepTheCount(t *testing.T) {
	gh := newFakeGitHub(t)
	creditSearch(gh).where("page", "2").reply(http.StatusOK, advisoryListing())
	creditSearch(gh).reply(http.StatusOK, advisoryListing("GHSA-aaaa-1111-bbbb", "GHSA-cccc-2222-dddd"))
	gh.rest("/advisories/GHSA-aaaa-1111-bbbb").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest("/advisories/GHSA-cccc-2222-dddd").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Advisories{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(gapsOf(report, "advisories")) == 0 {
		t.Fatal("two records failed and nothing in report.Warnings records it")
	}
	if s, ok := statOf(report, "Advisories credited"); ok && s.Value != 2 {
		t.Errorf("Advisories credited = %d: the credit search found 2 and the counter states fewer", s.Value)
	}
	if len(report.Advisories) != 2 {
		t.Errorf("advisories = %v: the two ids the search found are absent, where the cap would have listed them by id", advisoryIDs(report))
	}
}

// TestAdvisoriesSearchPageCapIsRecorded serves a credit listing that never
// runs out: every page holds 25 new ids. The walk stops at 20 pages.
func TestAdvisoriesSearchPageCapIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	creditSearch(gh).replyFunc(func(r fakeRequest) fakeReply {
		page, _ := strconv.Atoi(r.param("page"))
		if page == 0 {
			page = 1
		}
		ids := make([]string, 0, 25)
		for i := 0; i < 25; i++ {
			ids = append(ids, fmt.Sprintf("GHSA-%04d-%04d-aaaa", page, i))
		}
		return fakeReply{Status: http.StatusOK, Body: advisoryListing(ids...)}
	})
	gh.rest("/advisories/GHSA-0001-0000-aaaa").reply(http.StatusOK, advisoryRecord(t, "GHSA-0001-0000-aaaa", "target:reporter"))

	opts := DefaultOptions()
	opts.AdvisoryDetailCap = 1
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Advisories{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Advisories) != 500 {
		t.Fatalf("advisories = %d, want the 500 of the 20 pages read", len(report.Advisories))
	}
	var said bool
	for _, w := range gapsOf(report, "advisories") {
		// The id only warning is about detail, not about the search stopping.
		if !strings.Contains(w, "listed by id only") {
			said = true
		}
	}
	if !said {
		t.Error("the search stopped at its page cap while pages were still yielding new ids, and no warning says the credit list may be longer")
	}
}
