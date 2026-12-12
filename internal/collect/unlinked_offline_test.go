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

// unlinkedTooLarge is what GitHub answers, with a 403, for the contributors
// of a repository whose history is very large. Measured on a well known one.
const unlinkedTooLarge = `{"message":"The history or contributor list is too large to list contributors for this repository via the API.","documentation_url":"https://docs.github.com/rest/repos/repos#list-repository-contributors","status":"403"}`

func contributorsPath(repo string) string { return "/repos/" + repo + "/contributors" }

// accountRow is an entry of the contributor list for an author GitHub links
// to an account, cut down to what tells it from an anonymous one.
func accountRow(login string, commits int) map[string]any {
	return map[string]any{"login": login, "id": 583231, "type": "User", "site_admin": false, "contributions": commits}
}

// anonymousRow is an entry for an author GitHub links to no account: the
// whole of it, as measured.
func anonymousRow(name, email string, commits int) map[string]any {
	return map[string]any{"email": email, "name": name, "type": "Anonymous", "contributions": commits}
}

// ownedRepo is a repository of the account's own as the report holds it.
func ownedRepo(full, pushed string) model.Repo {
	owner, name, _ := strings.Cut(full, "/")
	at, _ := time.Parse(time.RFC3339, pushed)
	return model.Repo{FullName: full, Owner: owner, Name: name, Relation: "owned", SizeKB: 120, PushedAt: at}
}

// unlinkedTask is a scan in which the repository list and the account's
// addresses were gathered, the way they are by the time this collector runs.
// The account is "Target Example" on its profile, commits as "tgt-dev" too,
// and lists a third address on a key.
func unlinkedTask(t *testing.T, gh *fakeGitHub, repos ...model.Repo) *Task {
	t.Helper()
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	unlinkedSeed(task, repos...)
	return task
}

func unlinkedSeed(task *Task, repos ...model.Repo) {
	task.Ran(Repos{}.Name())
	task.Ran(Emails{}.Name())
	task.SetProfile(model.Profile{Login: "target", Name: "Target Example"})
	task.SetEmails([]model.Email{
		{Address: "target@example.com", Names: []string{"Target Example", "tgt-dev"}, Count: 40,
			Sources: []model.EmailSource{{Kind: "commit", Ref: "target/app"}}},
		{Address: "signing@example.org", Names: []string{"Target Example"}, Count: 1,
			Sources: []model.EmailSource{{Kind: "gpg", Ref: "ABCD1234"}}},
	})
	task.SetRepos(repos)
}

// unlinkedBy indexes the rows by "repository name".
func unlinkedBy(report model.Report) map[string]model.UnlinkedAuthor {
	out := make(map[string]model.UnlinkedAuthor, len(report.Unlinked))
	for _, u := range report.Unlinked {
		out[u.Repo+" "+u.Name] = u
	}
	return out
}

func requestPaths(gh *fakeGitHub) []string {
	var out []string
	for _, r := range gh.requests() {
		out = append(out, r.URL.Path)
	}
	return out
}

// TestUnlinkedTakesWhatIsTheAccountsAndWithholdsTheRest is the whole of it:
// a row tied to the account by a name or an address keeps its address as a
// lead, and nobody else's address is written anywhere.
func TestUnlinkedTakesWhatIsTheAccountsAndWithholdsTheRest(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(contributorsPath("target/app")).reply(http.StatusOK, toJSON(t, []any{
		accountRow("target", 120),
		anonymousRow("Target Example", "work-laptop@example.net", 31),
		accountRow("a-friend", 12),
		anonymousRow("Somebody Else", "Somebody.Else@example.org", 9),
		anonymousRow("  TGT-dev ", "Old-Box@Example.NET", 4),
		anonymousRow("Build Machine", "SIGNING@example.org", 3),
		anonymousRow("Drive By", "drive-by@example.com", 1),
	}))
	task := unlinkedTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
	if err := runCollector(task, Unlinked{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	got := unlinkedBy(report)
	if len(report.Unlinked) != 5 {
		t.Fatalf("rows = %+v, want the five anonymous authors and neither account", report.Unlinked)
	}

	taken := map[string]struct{ match, address, says string }{
		"target/app Target Example": {"name", "work-laptop@example.net", "the name on its profile"},
		"target/app TGT-dev":        {"name", "old-box@example.net", "a name it commits under"},
		"target/app Build Machine":  {"address", "signing@example.org", "a key it published carries it"},
	}
	for key, want := range taken {
		row, ok := got[key]
		if !ok {
			t.Errorf("no row for %q in %v", key, report.Unlinked)
			continue
		}
		if row.Match != want.match || row.Email != want.address {
			t.Errorf("%s is recorded as match %q with address %q, want %q and %q", key, row.Match, row.Email, want.match, want.address)
		}
		// A lead, and said to be one: the name is free text and so is the
		// address on a commit.
		if row.Prov.Confidence != model.Inferred || !strings.Contains(row.Prov.Note, want.says) || !strings.Contains(row.Prov.Note, "lead") {
			t.Errorf("%s is recorded as %q: %q", key, row.Prov.Confidence, row.Prov.Note)
		}
	}
	if note := got["target/app Target Example"].Prov.Note; !strings.Contains(note, "free text that anyone can write") {
		t.Errorf("a match by name does not say what a name is worth: %q", note)
	}
	if got["target/app Target Example"].Commits != 31 {
		t.Errorf("commits = %d, want GitHub's count of 31", got["target/app Target Example"].Commits)
	}

	for _, key := range []string{"target/app Somebody Else", "target/app Drive By"} {
		row, ok := got[key]
		if !ok {
			t.Errorf("no row for %q", key)
			continue
		}
		if row.Match != "" || row.Email != "" {
			t.Errorf("%s, tied to the account by nothing, is recorded as match %q with address %q", key, row.Match, row.Email)
		}
		if row.Prov.Confidence != model.Verified || !strings.Contains(row.Prov.Note, "somebody else or unknown") {
			t.Errorf("%s is recorded as %q: %q", key, row.Prov.Confidence, row.Prov.Note)
		}
	}
	// Not in a row, a counter, a warning or a note: nowhere.
	text := strings.ToLower(reportText(t, report))
	for _, address := range []string{"somebody.else@example.org", "drive-by@example.com"} {
		if strings.Contains(text, address) {
			t.Errorf("%s, the address of somebody nothing ties to the account, is in the report", address)
		}
	}
	if !hasWithheld(report, "unlinked", "2 address(es) of unlinked authors were left out") {
		t.Errorf("the addresses left out are not counted: %v", report.Warnings)
	}

	// A lead is not a finding. The account's list of addresses is built by
	// its own collector and stays as it was.
	if len(report.Emails) != 2 {
		t.Errorf("the account's addresses were changed: %+v", report.Emails)
	}
	for label, want := range map[string]int{
		"Repositories read for unlinked authors": 1,
		"Unlinked authors":                       5,
		"Unlinked authors taken for the account": 3,
	} {
		if s, ok := statOf(report, label); !ok || s.Value != want {
			t.Errorf("%s = %+v (found %v), want %d", label, s, ok, want)
		}
	}
	if s, _ := statOf(report, "Unlinked authors taken for the account"); !strings.Contains(s.Note, "leads") || !strings.Contains(s.Note, "not added to the account's list of addresses") {
		t.Errorf("the counter does not say its addresses are leads: %q", s.Note)
	}
	if gaps := gapsOf(report, "unlinked"); len(gaps) != 0 {
		t.Errorf("everything was read, but gaps were recorded: %v", gaps)
	}

	reqs := gh.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want one for the one repository", len(reqs))
	}
	if reqs[0].param("anon") != "1" || reqs[0].param("per_page") != "100" {
		t.Errorf("the list was asked as %q: without anon=1 it holds accounts only", reqs[0].URL.RawQuery)
	}
}

// TestUnlinkedNameHasToSayEnough: a name ties a row to the account only when
// it is the same name and long enough to be somebody's.
func TestUnlinkedNameHasToSayEnough(t *testing.T) {
	cases := []struct {
		goesBy, onTheCommit string
		want                bool
	}{
		{"Target Example", "Target Example", true},
		{"Target Example", "target example", true},
		{"Target Example", "  TARGET \t  EXAMPLE  ", true},
		// Part of a name, or more than it, is another name.
		{"Target Example", "Target", false},
		{"Target Example", "Target Example Jr", false},
		{"Target Example", "Target-Example", false},
		{"Target Example", "", false},
		// One word: five letters tie, four do not.
		{"abcde", "ABCDE", true},
		{"abcd", "abcd", false},
		{"a.b.c", "a.b.c", false},
		{"?????", "?????", false},
		// Two words do, however short.
		{"ab cd", "Ab Cd", true},
		// A script that puts no space inside a name: three characters tie,
		// two do not. These are words for "tester" and "test", not names.
		{"测试者", "测试者", true},
		{"测试", "测试", false},
		{"テスト", "テスト", true},
		{"테스트", "테스트", true},
		// Latin letters among them make it a word like any other.
		{"测a试", "测a试", false},
	}
	for _, c := range cases {
		known := unlinkedKnown{addresses: map[string]string{}, names: map[string]string{unlinkedNameKey(c.goesBy): "a name it commits under"}}
		rec, _ := known.record("target/app", "source", unlinkedRow{Type: "Anonymous", Name: c.onTheCommit, Email: "user@example.com", Contributions: 1})
		if matched := rec.Match == unlinkedByName; matched != c.want {
			t.Errorf("an account that goes by %q, a commit under %q: matched = %v, want %v", c.goesBy, c.onTheCommit, matched, c.want)
		}
		if rec.Match == "" && rec.Email != "" {
			t.Errorf("a commit under %q was not matched and its address was kept", c.onTheCommit)
		}
	}
}

// TestUnlinkedLoginCountsAsAName: a good many people use their login as
// their name in git. It is held to the same length as any other name.
func TestUnlinkedLoginCountsAsAName(t *testing.T) {
	for login, want := range map[string]bool{"target": true, "octo": false} {
		gh := newFakeGitHub(t)
		gh.rest(contributorsPath(login+"/app")).reply(http.StatusOK, toJSON(t, []any{
			anonymousRow(strings.ToUpper(login), "user@example.com", 2),
		}))
		task := NewTask(tokenClient(t, gh), login, DefaultOptions())
		task.Ran(Repos{}.Name())
		task.Ran(Emails{}.Name())
		task.SetRepos([]model.Repo{ownedRepo(login+"/app", "2026-11-01T10:00:00Z")})
		if err := runCollector(task, Unlinked{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		rows := task.Report().Unlinked
		if len(rows) != 1 {
			t.Fatalf("%s: rows = %+v", login, rows)
		}
		if matched := rows[0].Match == "name"; matched != want {
			t.Errorf("an author named after the login %q: matched = %v, want %v", login, matched, want)
		}
		if want && !strings.Contains(rows[0].Prov.Note, "its login") {
			t.Errorf("the row does not say what tied it: %q", rows[0].Prov.Note)
		}
	}
}

// TestUnlinkedAddressesOfOthersNeverReachTheReport covers the ways an
// address could get in sideways: typed where the name goes, or shared
// between a row that is the account's and one that is not.
func TestUnlinkedAddressesOfOthersNeverReachTheReport(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(contributorsPath("target/app")).reply(http.StatusOK, toJSON(t, []any{
		// Git takes anything for a name, an address included.
		anonymousRow("name-is-address@example.org", "name-is-address@example.org", 6),
		anonymousRow("reach me at other-box@example.org", "", 5),
		anonymousRow("@handle-not-address", "handle@example.org", 4),
		// One address under two names: the account's, and somebody's.
		anonymousRow("Target Example", "shared@example.net", 3),
		anonymousRow("Another Name", "Shared@Example.net", 2),
		// The same stranger twice is one address left out.
		anonymousRow("Twice Over", "twice@example.org", 1),
		anonymousRow("Twice", "twice@example.org", 1),
	}))
	task := unlinkedTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
	if err := runCollector(task, Unlinked{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Unlinked) != 7 {
		t.Fatalf("rows = %+v, want all seven", report.Unlinked)
	}
	text := strings.ToLower(reportText(t, report))
	for _, address := range []string{"name-is-address@example.org", "other-box@example.org", "handle@example.org", "twice@example.org"} {
		if strings.Contains(text, address) {
			t.Errorf("%s is in the report", address)
		}
	}
	got := unlinkedBy(report)
	// A handle written with an at sign is a name and is kept as one.
	if _, ok := got["target/app @handle-not-address"]; !ok {
		t.Errorf("a name that only starts with an at sign was dropped: %+v", report.Unlinked)
	}
	// The shared address is in the report once, on the row that is the
	// account's, and the other row does not carry it.
	if row := got["target/app Target Example"]; row.Email != "shared@example.net" || row.Match != "name" {
		t.Errorf("the account's row = %+v", row)
	}
	if row := got["target/app Another Name"]; row.Email != "" || row.Match != "" {
		t.Errorf("a row matched by nothing = %+v", row)
	}
	if n := strings.Count(text, "shared@example.net"); n != 1 {
		t.Errorf("the shared address appears %d times, want once", n)
	}
	// Four left out: the two typed as names, the handle's, and the one seen
	// twice. The shared one is in the report and is not counted.
	if !hasWithheld(report, "unlinked", "4 address(es) of unlinked authors were left out") {
		t.Errorf("withheld = %v", report.Warnings)
	}
}

// TestUnlinkedReadsOnlyTheAccountsOwnRepositories: the inventory also holds
// repositories of organizations, of other people, and of names that only
// resemble the account's. None of them is asked about: a request for one has
// no route here and would fail the test.
func TestUnlinkedReadsOnlyTheAccountsOwnRepositories(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(contributorsPath("target/app")).reply(http.StatusOK, `[]`)
	gh.rest(contributorsPath("Target/Tool")).reply(http.StatusOK, `[]`)

	relation := func(full, relation string) model.Repo {
		r := ownedRepo(full, "2026-11-01T10:00:00Z")
		r.Relation = relation
		return r
	}
	fork := ownedRepo("target/forked", "2026-12-01T10:00:00Z")
	fork.Fork = true
	private := ownedRepo("target/secret-plans", "2026-12-02T10:00:00Z")
	private.Private = true

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	// A saved report is taken as it is, which is the one way a private
	// repository can be in the list at all.
	task.Restore(model.Report{Repos: []model.Repo{
		ownedRepo("target/app", "2026-11-01T10:00:00Z"),
		ownedRepo("target/app", "2026-11-01T10:00:00Z"),
		ownedRepo("Target/Tool", "2026-10-01T10:00:00Z"),
		// Marked as the account's own, and plainly not.
		ownedRepo("target-labs/app", "2026-11-02T10:00:00Z"),
		ownedRepo("nottarget/app", "2026-11-02T10:00:00Z"),
		ownedRepo("targe/app", "2026-11-02T10:00:00Z"),
		ownedRepo("a-friend/target", "2026-11-02T10:00:00Z"),
		// Its own name, and not its own repository.
		relation("target/added-to", "collaborator"),
		relation("acme-corp/platform", "org"),
		relation("a-friend/side-project", "contributed"),
		// A name that cannot go into the path of a request.
		ownedRepo("target/app/contributors?x=1", "2026-11-03T10:00:00Z"),
		ownedRepo("target/..", "2026-11-03T10:00:00Z"),
		fork,
		private,
	}})
	task.Ran(Repos{}.Name())
	task.Ran(Emails{}.Name())
	if err := runCollector(task, Unlinked{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got, want := requestPaths(gh), []string{contributorsPath("target/app"), contributorsPath("Target/Tool")}; !reflect.DeepEqual(got, want) {
		t.Errorf("asked for %v, want %v", got, want)
	}
	report := task.Report()
	if !hasWithheld(report, "unlinked", "1 private repository/repositories were not asked") {
		t.Errorf("the private repository was passed over without a word: %v", report.Warnings)
	}
	for _, w := range warningsOf(report, "unlinked") {
		if strings.Contains(w, "secret-plans") {
			t.Errorf("a warning names the private repository: %q", w)
		}
	}
	if s, ok := statOf(report, "Repositories read for unlinked authors"); !ok || s.Value != 2 {
		t.Errorf("repositories read = %+v (found %v), want 2", s, ok)
	}
}

// TestUnlinkedRefusalsAreNotFailures: GitHub has four ways of not listing
// the contributors of a repository. None of them fails the collector, each
// is told from "this repository has no unlinked author", and the next
// repository is still read.
func TestUnlinkedRefusalsAreNotFailures(t *testing.T) {
	cases := map[string]struct {
		reply fakeReply
		// gap is what the report has to say. Empty means the answer is a
		// plain one and nothing is said.
		gap string
		// read is how many repositories count as read.
		read int
	}{
		"gone":               {fakeReply{Status: http.StatusNotFound, Body: `{"message":"Not Found","status":"404"}`}, "GitHub answered 404 for the contributors of target/first", 1},
		"too large to list":  {fakeReply{Status: http.StatusForbidden, Body: unlinkedTooLarge}, "GitHub refused to list the contributors of target/first", 1},
		"no commits":         {fakeReply{Status: http.StatusNoContent}, "", 2},
		"an empty list":      {fakeReply{Status: http.StatusOK, Body: `[]`}, "", 2},
		"server error":       {fakeReply{Status: http.StatusInternalServerError, Body: `{"message":"Server Error"}`}, "the contributors of 1 repository/repositories could not be read", 1},
		"a page, not a list": {fakeReply{Status: http.StatusOK, Body: `<html><body>Unicorn</body></html>`}, "the contributors of 1 repository/repositories could not be read", 1},
		"an object":          {fakeReply{Status: http.StatusOK, Body: `{"message":"Moved"}`}, "the contributors of 1 repository/repositories could not be read", 1},
		"wrong types":        {fakeReply{Status: http.StatusOK, Body: `[{"type":"Anonymous","name":["a","b"],"email":7,"contributions":"many"}]`}, "the contributors of 1 repository/repositories could not be read", 1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(contributorsPath("target/first")).replyFunc(func(fakeRequest) fakeReply { return c.reply })
			gh.rest(contributorsPath("target/second")).reply(http.StatusOK, toJSON(t, []any{
				anonymousRow("Target Example", "work-laptop@example.net", 2),
			}))
			task := unlinkedTask(t, gh,
				ownedRepo("target/first", "2026-11-02T10:00:00Z"),
				ownedRepo("target/second", "2026-11-01T10:00:00Z"),
			)
			if err := runCollector(task, Unlinked{}); err != nil {
				t.Fatalf("Collect: %v: a repository that cannot be read must not fail the collector", err)
			}
			report := task.Report()
			gaps := gapsOf(report, "unlinked")
			switch {
			case c.gap == "" && len(gaps) != 0:
				t.Errorf("an answer was recorded as a gap: %v", gaps)
			case c.gap != "" && (len(gaps) != 1 || !strings.Contains(gaps[0], c.gap)):
				t.Errorf("gaps = %v, want one containing %q", gaps, c.gap)
			}
			if len(report.Unlinked) != 1 || report.Unlinked[0].Repo != "target/second" {
				t.Errorf("rows = %+v, want the one of the repository that answered", report.Unlinked)
			}
			if s, ok := statOf(report, "Repositories read for unlinked authors"); !ok || s.Value != c.read {
				t.Errorf("repositories read = %+v (found %v), want %d", s, ok, c.read)
			}
			if len(gh.requestsTo(contributorsPath("target/second"))) != 1 {
				t.Error("the repository after the one that could not be read was not asked")
			}
		})
	}
}

// TestUnlinkedNothingAnsweredPublishesNoCount: every list failing is not a
// count of zero, and what an earlier scan stored is left alone.
func TestUnlinkedNothingAnsweredPublishesNoCount(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(contributorsPath("target/app")).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	task := unlinkedTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
	task.SetUnlinked([]model.UnlinkedAuthor{{Repo: "target/app", Name: "Kept", Commits: 1}})
	if err := runCollector(task, Unlinked{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(gapsOf(report, "unlinked")) != 1 {
		t.Errorf("gaps = %v", gapsOf(report, "unlinked"))
	}
	for _, label := range []string{"Repositories read for unlinked authors", "Unlinked authors", "Unlinked authors taken for the account"} {
		if _, ok := statOf(report, label); ok {
			t.Errorf("%q was published although no list answered", label)
		}
	}
	if len(report.Unlinked) != 1 || report.Unlinked[0].Name != "Kept" {
		t.Errorf("what an earlier scan stored was lost: %+v", report.Unlinked)
	}
}

// TestUnlinkedSpentAllowanceStopsTheWalk: once the allowance is gone every
// later request would be refused the same way, so none is sent, and the
// repositories left are counted.
func TestUnlinkedSpentAllowanceStopsTheWalk(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(contributorsPath("target/first")).reply(http.StatusOK, toJSON(t, []any{anonymousRow("Target Example", "work-laptop@example.net", 2)}))
	gh.rest(contributorsPath("target/second")).replyWith(http.StatusForbidden, spentAllowance(), `{"message":"API rate limit exceeded"}`)
	task := unlinkedTask(t, gh,
		ownedRepo("target/first", "2026-11-03T10:00:00Z"),
		ownedRepo("target/second", "2026-11-02T10:00:00Z"),
		ownedRepo("target/third", "2026-11-01T10:00:00Z"),
	)
	if err := runCollector(task, Unlinked{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if !hasGap(report, "unlinked", "the request allowance ran out with 2 repository/repositories still to read") {
		t.Errorf("gaps = %v", gapsOf(report, "unlinked"))
	}
	if n := len(gh.requestsTo(contributorsPath("target/third"))); n != 0 {
		t.Errorf("%d request(s) were sent after the allowance ran out", n)
	}
	if len(report.Unlinked) != 1 {
		t.Errorf("what was read before the allowance ran out was lost: %+v", report.Unlinked)
	}
}

// TestUnlinkedCapsAreSaid: which repositories are read when not all of them
// can be, and what the report says about the ones that were not and about a
// list longer than the page read.
func TestUnlinkedCapsAreSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	page := make([]any, 0, 100)
	for i := 0; i < 99; i++ {
		page = append(page, accountRow(fmt.Sprintf("contributor-%02d", i), 200-i))
	}
	page = append(page, anonymousRow("Target Example", "work-laptop@example.net", 2))
	gh.rest(contributorsPath("target/active")).replyWith(http.StatusOK,
		linkNext("https://api.github.com/repositories/1/contributors?anon=1&per_page=100&page=2"), toJSON(t, page))
	gh.rest(contributorsPath("target/archived-years-ago")).reply(http.StatusOK, `[]`)
	gh.rest(contributorsPath("target/older")).reply(http.StatusOK, `[]`)

	// Pushed to last of all, and holding nothing: it waits behind the rest.
	empty := ownedRepo("target/newest-and-empty", "2026-12-01T10:00:00Z")
	empty.SizeKB = 0
	archived := ownedRepo("target/archived-years-ago", "2026-10-01T10:00:00Z")
	archived.Archived = true

	task := unlinkedTask(t, gh,
		ownedRepo("target/oldest", "2024-01-01T10:00:00Z"),
		empty,
		ownedRepo("target/older", "2026-06-01T10:00:00Z"),
		archived,
		ownedRepo("target/active", "2026-11-20T10:00:00Z"),
	)
	task.Opts.UnlinkedRepos = 3
	if err := runCollector(task, Unlinked{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	want := []string{contributorsPath("target/active"), contributorsPath("target/archived-years-ago"), contributorsPath("target/older")}
	if got := requestPaths(gh); !reflect.DeepEqual(got, want) {
		t.Errorf("asked for %v, want %v: most recently pushed first, and one page of each", got, want)
	}
	if !hasGap(report, "unlinked", "were read from 3 of the account's 5 repositories that are not forks") || !hasGap(report, "unlinked", "the other 2 were not asked") {
		t.Errorf("the repositories not read are not recorded: %v", gapsOf(report, "unlinked"))
	}
	if !hasGap(report, "unlinked", "only the 100 most active contributors were read from target/active") {
		t.Errorf("a list longer than the page read is not recorded: %v", gapsOf(report, "unlinked"))
	}
	if len(report.Unlinked) != 1 {
		t.Errorf("rows = %+v", report.Unlinked)
	}
}

func TestUnlinkedNotReadIsSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	task := unlinkedTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
	task.Opts.UnlinkedRepos = 0
	if err := runCollector(task, Unlinked{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(gh.requests()) != 0 {
		t.Errorf("nothing should be asked, got %d request(s)", len(gh.requests()))
	}
	if gaps := gapsOf(task.Report(), "unlinked"); len(gaps) != 1 || !strings.Contains(gaps[0], "not read in this scan") {
		t.Errorf("gaps = %v, want the one saying it was not read", gaps)
	}
}

// TestUnlinkedWithNoTokenAsksOnce: sixty core requests an hour is what every
// visitor of a deployment shares, and a scan already spends about half.
func TestUnlinkedWithNoTokenAsksOnce(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(contributorsPath("target/active")).reply(http.StatusOK, toJSON(t, []any{
		anonymousRow("Target Example", "work-laptop@example.net", 2),
	}))
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	unlinkedSeed(task,
		ownedRepo("target/older", "2026-06-01T10:00:00Z"),
		ownedRepo("target/active", "2026-11-20T10:00:00Z"),
		ownedRepo("target/oldest", "2024-01-01T10:00:00Z"),
	)
	if err := runCollector(task, Unlinked{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	reqs := gh.requests()
	if len(reqs) != 1 || reqs[0].URL.Path != contributorsPath("target/active") {
		t.Fatalf("requests = %v, want one, for the most recently pushed repository", requestPaths(gh))
	}
	if reqs[0].Header.Get("Authorization") != "" {
		t.Error("a scan with no token sent one")
	}
	report := task.Report()
	if len(report.Unlinked) != 1 || report.Unlinked[0].Match != "name" {
		t.Errorf("rows = %+v", report.Unlinked)
	}
	if !hasGap(report, "unlinked", "the other 2 were not asked") {
		t.Errorf("the repositories not read are not recorded: %v", gapsOf(report, "unlinked"))
	}
}

// TestUnlinkedWithNoRepositoryToRead tells an account that owns nothing from
// a scan that never listed what it owns.
func TestUnlinkedWithNoRepositoryToRead(t *testing.T) {
	fork := ownedRepo("target/forked", "2026-11-01T10:00:00Z")
	fork.Fork = true
	other := ownedRepo("acme-corp/platform", "2026-11-01T10:00:00Z")
	other.Relation = "org"

	t.Run("the account owns none", func(t *testing.T) {
		gh := newFakeGitHub(t)
		task := unlinkedTask(t, gh, fork, other)
		if err := runCollector(task, Unlinked{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if len(gapsOf(report, "unlinked")) != 0 || !hasNote(report, "unlinked", "owns no public repository that is not a fork") {
			t.Errorf("warnings = %v, want a note and no gap", report.Warnings)
		}
		if len(gh.requests()) != 0 || len(report.Stats) != 0 {
			t.Errorf("requests = %d, stats = %v", len(gh.requests()), report.Stats)
		}
	})
	t.Run("the list was never read", func(t *testing.T) {
		gh := newFakeGitHub(t)
		task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
		if err := runCollector(task, Unlinked{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if !hasGap(task.Report(), "unlinked", "the account's repositories were not listed in this scan") {
			t.Errorf("warnings = %v", task.Report().Warnings)
		}
	})
}

// TestUnlinkedWithoutTheAddressesSaysSo: this collector matches against what
// the emails collector gathered. Run without it, fewer rows are matched, and
// the report has to say that it is the scan's doing.
func TestUnlinkedWithoutTheAddressesSaysSo(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(contributorsPath("target/app")).reply(http.StatusOK, toJSON(t, []any{
		anonymousRow("Target Example", "work-laptop@example.net", 3),
		anonymousRow("tgt-dev", "old-box@example.net", 2),
	}))
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.Ran(Repos{}.Name())
	task.SetProfile(model.Profile{Login: "target", Name: "Target Example", Email: "public@example.com"})
	task.SetRepos([]model.Repo{ownedRepo("target/app", "2026-11-01T10:00:00Z")})
	if err := runCollector(task, Unlinked{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if !hasGap(report, "unlinked", "the account's addresses and the names on its commits were not gathered in this scan") {
		t.Errorf("gaps = %v", gapsOf(report, "unlinked"))
	}
	got := unlinkedBy(report)
	if got["target/app Target Example"].Match != "name" {
		t.Errorf("the name on the profile still ties a row: %+v", report.Unlinked)
	}
	if row := got["target/app tgt-dev"]; row.Match != "" || row.Email != "" {
		t.Errorf("a name nobody gathered was matched: %+v", row)
	}
}

// TestUnlinkedCancelledMidWayKeepsWhatWasRead: a scan stopped between two
// repositories keeps the first, asks nothing more, files no gap for the
// cancellation and publishes no count for a read that was cut short.
func TestUnlinkedCancelledMidWayKeepsWhatWasRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gh := newFakeGitHub(t)
	gh.rest(contributorsPath("target/first")).replyFunc(func(fakeRequest) fakeReply {
		cancel()
		return fakeReply{Status: http.StatusOK, Body: toJSON(t, []any{anonymousRow("Target Example", "work-laptop@example.net", 2)})}
	})
	task := unlinkedTask(t, gh,
		ownedRepo("target/first", "2026-11-02T10:00:00Z"),
		ownedRepo("target/second", "2026-11-01T10:00:00Z"),
	)
	task.Begin(Unlinked{}.Name())
	err := Unlinked{}.Collect(ctx, task)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect returned %v, want the cancellation", err)
	}
	report := task.Report()
	if len(report.Unlinked) != 1 {
		t.Errorf("rows = %+v, want the one read before the scan was stopped", report.Unlinked)
	}
	if n := len(gh.requests()); n != 1 {
		t.Errorf("%d requests, want 1: nothing is sent once the scan is stopped", n)
	}
	if len(gapsOf(report, "unlinked")) != 0 || len(report.Stats) != 0 {
		t.Errorf("gaps = %v, stats = %v", gapsOf(report, "unlinked"), report.Stats)
	}
}

// TestUnlinkedRequestDyingWithTheScanIsNotAFailure: a list that fails because
// the scan was stopped under it says nothing about the repository. Filed as
// a failed read, it would blame GitHub for the user's own stop.
func TestUnlinkedRequestDyingWithTheScanIsNotAFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gh := newFakeGitHub(t)
	gh.rest(contributorsPath("target/first")).reply(http.StatusOK, toJSON(t, []any{anonymousRow("Target Example", "work-laptop@example.net", 2)}))
	gh.rest(contributorsPath("target/second")).replyFunc(func(fakeRequest) fakeReply {
		cancel()
		return fakeReply{Status: http.StatusBadGateway, Body: `bad gateway`}
	})
	task := unlinkedTask(t, gh,
		ownedRepo("target/first", "2026-11-03T10:00:00Z"),
		ownedRepo("target/second", "2026-11-02T10:00:00Z"),
		ownedRepo("target/third", "2026-11-01T10:00:00Z"),
	)
	task.Begin(Unlinked{}.Name())
	if err := (Unlinked{}).Collect(ctx, task); !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect returned %v, want the cancellation", err)
	}
	report := task.Report()
	if len(gapsOf(report, "unlinked")) != 0 {
		t.Errorf("the cancellation was filed as something else: %v", gapsOf(report, "unlinked"))
	}
	if len(report.Unlinked) != 1 {
		t.Errorf("rows = %+v, want the one read before the scan was stopped", report.Unlinked)
	}
	if n := len(gh.requestsTo(contributorsPath("target/third"))); n != 0 {
		t.Errorf("the third repository was asked for after the scan was stopped")
	}
}

// TestUnlinkedHostileRows: a list is GitHub's, and the names in it are
// whatever somebody typed into git.
func TestUnlinkedHostileRows(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(contributorsPath("target/app")).reply(http.StatusOK, toJSON(t, []any{
		anonymousRow("", "", 4),
		anonymousRow("   ", "not an address", 3),
		anonymousRow(strings.Repeat("x", 5000), "long@example.org", 2),
		anonymousRow("Line\nBreak\tName", "break@example.org", -7),
		map[string]any{"type": "Anonymous", "name": "Huge Count", "email": "huge@example.org", "contributions": int64(4000000000000)},
		// Lower case, as GitHub does not write it, is still anonymous.
		map[string]any{"type": "anonymous", "name": "Lower Case", "email": "lower@example.org", "contributions": 1},
		// A login makes it an account whatever the type says.
		map[string]any{"type": "Anonymous", "login": "a-friend", "name": "A Friend", "email": "friend@example.org", "contributions": 1},
		map[string]any{"name": "No Type", "email": "notype@example.org", "contributions": 1},
	}))
	task := unlinkedTask(t, gh, ownedRepo("target/app", "2026-11-01T10:00:00Z"))
	if err := runCollector(task, Unlinked{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Unlinked) != 6 {
		t.Fatalf("%d rows, want six: not the account, not the row of no type", len(report.Unlinked))
	}
	got := unlinkedBy(report)
	if row, ok := got["target/app Line Break Name"]; !ok || row.Commits != 0 {
		t.Errorf("a name with a line break in it, and a count below zero: %+v (found %v)", row, ok)
	}
	if int64(got["target/app Huge Count"].Commits) != 4000000000000 {
		t.Errorf("a large count was not kept as GitHub gave it: %+v", got["target/app Huge Count"])
	}
	for _, row := range report.Unlinked {
		if n := len([]rune(row.Name)); n > unlinkedNameMax+3 {
			t.Errorf("a name of %d characters was kept whole", n)
		}
		if row.Email != "" || row.Match != "" {
			t.Errorf("%+v was taken for the account", row)
		}
	}
	text := reportText(t, report)
	for _, never := range []string{"long@example.org", "break@example.org", "huge@example.org", "lower@example.org", "friend@example.org", "notype@example.org",
		"A Friend", "No Type", "not an address"} {
		if strings.Contains(text, never) {
			t.Errorf("%q reached the report", never)
		}
	}
	// Four addresses: what is not an address at all is not counted as one.
	if !hasWithheld(report, "unlinked", "4 address(es) of unlinked authors were left out") {
		t.Errorf("withheld = %v", report.Warnings)
	}
}
