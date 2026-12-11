package collect

import (
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

const userSearchPath = "/search/users"

// userHits is the envelope of GET /search/users. Each hit is "login:id".
func userHits(t testing.TB, hits ...string) string {
	items := make([]any, 0, len(hits))
	for _, h := range hits {
		login, id, _ := strings.Cut(h, ":")
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			t.Fatalf("user hit %q is not login:id", h)
		}
		items = append(items, map[string]any{"login": login, "id": n, "avatar_url": "https://avatars.example.com/u/" + id})
	}
	return toJSON(t, map[string]any{"total_count": len(items), "items": items})
}

// emailCorpus seeds a task with what the earlier collectors leave behind: a
// profile, a GPG key and three commits.
func emailCorpus(task *Task) {
	task.SetProfile(model.Profile{Login: "target", ID: 1001, Name: "Target Person", Email: "Public@Example.com"})
	task.AddKeys(
		model.Key{Kind: "gpg", Fingerprint: "3262EFF25BA0D270", Emails: []string{"signing@example.com"}},
		model.Key{Kind: "ssh", Material: "ssh-ed25519 AAAA"},
	)
	task.AddCommits(
		model.Commit{SHA: "a1", Repo: "target/app", AuthorName: "Target Person", AuthorEmail: "work@example.com",
			AuthoredAt: time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)},
		model.Commit{SHA: "a2", Repo: "acme-corp/platform", AuthorName: "T. Person", AuthorEmail: "Work@Example.com",
			AuthoredAt: time.Date(2025, 1, 10, 10, 0, 0, 0, time.UTC),
			CoAuthors:  []string{"A Friend <a-friend@example.com>", "Target Person <public@example.com>", "no address here"}},
		model.Commit{SHA: "a3", Repo: "target/app", AuthorName: "Target Person", AuthorEmail: "1001+target@users.noreply.github.com",
			AuthoredAt: time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)},
	)
}

func emailsByAddress(report model.Report) map[string]model.Email {
	out := map[string]model.Email{}
	for _, e := range report.Emails {
		out[e.Address] = e
	}
	return out
}

func TestEmailsMergesEverySource(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.Pivot = false
	task := NewTask(tokenClient(t, gh), "target", opts)
	emailCorpus(task)
	if err := runCollector(task, Emails{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	got := emailsByAddress(report)

	if len(got) != 4 {
		t.Fatalf("addresses = %v, want four", report.Emails)
	}
	work := got["work@example.com"]
	if work.Count != 2 || !reflect.DeepEqual(work.Names, []string{"Target Person", "T. Person"}) {
		t.Errorf("work address = %+v, want two sightings merged across casing", work)
	}
	if work.FirstAt == nil || work.FirstAt.Year() != 2025 || work.LastAt == nil || work.LastAt.Year() != 2026 {
		t.Errorf("work address first and last seen = %v, %v", work.FirstAt, work.LastAt)
	}
	// A commit header is whatever the committer typed.
	if work.Prov.Confidence != model.Inferred {
		t.Errorf("an address known only from commits is inferred, got %q", work.Prov.Confidence)
	}
	for _, addr := range []string{"public@example.com", "signing@example.com"} {
		if got[addr].Prov.Confidence != model.Verified {
			t.Errorf("%s is published by the account itself and must be verified, got %+v", addr, got[addr].Prov)
		}
	}
	noreply := got["1001+target@users.noreply.github.com"]
	if !noreply.NoReply || noreply.UserID != 1001 {
		t.Errorf("privacy address = %+v, want it flagged with account id 1001", noreply)
	}

	// The target's own address in a trailer is one more sighting of it.
	var asCoAuthor bool
	for _, s := range got["public@example.com"].Sources {
		asCoAuthor = asCoAuthor || s.Kind == "co-author"
	}
	if !asCoAuthor {
		t.Errorf("sources of the public address = %+v, want the co-author trailer among them", got["public@example.com"].Sources)
	}
	// Somebody else's address is not the target's and is not ours to list.
	if _, listed := got["a-friend@example.com"]; listed {
		t.Error("a third party's co-author address was attributed to the target")
	}
	if !hasNote(report, "emails", "1 distinct co-author address(es) belonging to other people") {
		t.Errorf("addresses left out must be counted, got %v", report.Warnings)
	}

	// Pivot is off: nothing is searched, and the empty section says why.
	if len(gh.requests()) != 0 {
		t.Errorf("%d request(s) were made with the pivot off", len(gh.requests()))
	}
	if !hasGap(report, "emails", "other accounts were not looked for") {
		t.Errorf("an identity section that was never searched must say so, got %v", report.Warnings)
	}
	if s, _ := statOf(report, "Email addresses"); s.Value != 4 {
		t.Errorf("Email addresses = %d, want 4", s.Value)
	}
}

// TestEmailsThirdPartyAddressIsDescribedTruthfully runs the commit sample and
// then the emails collector over a commit with a co-author trailer, and
// takes the report at its word: the address was "deliberately not recorded".
func TestEmailsThirdPartyAddressIsDescribedTruthfully(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(commitSearchPath).reply(http.StatusOK, commitSearchPage(t, 1, commitHit{
		SHA: "a1", Repo: "target/app", Date: "2026-11-02T10:00:00Z",
		Message: "pair on the parser\n\nCo-authored-by: A Friend <a-friend@example.com>",
	}))
	opts := sampleOptions()
	opts.Pivot = false
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Commits{}); err != nil {
		t.Fatalf("Commits: %v", err)
	}
	if err := runCollector(task, Emails{}); err != nil {
		t.Fatalf("Emails: %v", err)
	}
	report := task.Report()

	// The report used to say such an address was "deliberately not
	// recorded" while carrying it in the commit it came from. What it says
	// now has to be true of the report it is in: the address is not listed
	// as the account's, and the report says where it still is.
	if hasWithheld(report, "emails", "") || strings.Contains(reportText(t, report), "deliberately not recorded") {
		t.Errorf("the report still claims the address was kept out: %v", report.Warnings)
	}
	if !hasNote(report, "emails", "They do remain where they were written") {
		t.Fatalf("the report does not say where the address still is: %v", report.Warnings)
	}
	for _, e := range report.Emails {
		if e.Address == "a-friend@example.com" {
			t.Error("a third party's address is listed among the account's addresses")
		}
	}
	// The statement is checked against the report itself: it says the
	// address remains in the commit, and there it is.
	if !strings.Contains(reportText(t, report), "a-friend@example.com") {
		t.Error("the note says the address remains in the commit messages, and it does not")
	}
}

func TestEmailsPivotFindsOtherAccounts(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(userSearchPath).whereContains("q", "public@example.com").reply(http.StatusOK, userHits(t, "target:1001", "target-alt:2002"))
	gh.rest(userSearchPath).whereContains("q", "in:fullname").reply(http.StatusOK, userHits(t, "namesake:3003", "Target:1001"))
	gh.rest(userSearchPath).reply(http.StatusOK, userHits(t))
	gh.rest("/user/5005").reply(http.StatusOK, `{"login":"old-handle-renamed","name":"Somebody Else"}`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	emailCorpus(task)
	// A commit in the corpus carrying another account's id in its address.
	task.AddCommits(model.Commit{SHA: "a4", Repo: "target/app", AuthorEmail: "5005+old-handle@users.noreply.github.com"})
	if err := runCollector(task, Emails{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	by := map[string]model.Identity{}
	for _, id := range report.Identities {
		by[id.Login] = id
	}
	if len(by) != 3 {
		t.Fatalf("identities = %+v, want three: the target is not its own alternate account", report.Identities)
	}
	if id := by["target-alt"]; id.Pivot != "email" || id.Via != "public@example.com" {
		t.Errorf("target-alt = %+v", id)
	}
	if id := by["namesake"]; id.Pivot != "name" || id.Via != "Target Person" {
		t.Errorf("namesake = %+v", id)
	}
	if id := by["old-handle-renamed"]; id.Pivot != "noreply-id" || id.UserID != 5005 || id.Name != "Somebody Else" {
		t.Errorf("old-handle-renamed = %+v", id)
	}
	// None of these is proof of a shared owner.
	for _, id := range report.Identities {
		if id.Prov.Confidence != model.Inferred {
			t.Errorf("%s is marked %q: every pivot is a lead and must be inferred", id.Login, id.Prov.Confidence)
		}
	}

	var queries []string
	for _, r := range gh.requestsTo(userSearchPath) {
		queries = append(queries, r.param("q"))
	}
	want := map[string]bool{
		"public@example.com in:email":  false,
		"signing@example.com in:email": false,
		"work@example.com in:email":    false,
		`"Target Person" in:fullname`:  false,
	}
	for _, q := range queries {
		if _, ok := want[q]; !ok {
			t.Errorf("unexpected user search %q: a privacy address is never worth a search", q)
		}
		want[q] = true
	}
	for q, ran := range want {
		if !ran {
			t.Errorf("user search %q was not run, got %v", q, queries)
		}
	}
	// The target's own id in a privacy address needs no lookup.
	if len(gh.requestsTo("/user/1001")) != 0 {
		t.Error("the target's own account id was looked up")
	}
	if s, _ := statOf(report, "Alternate identities"); s.Value != 3 {
		t.Errorf("Alternate identities = %d, want 3", s.Value)
	}
}

func TestEmailsPivotBudgetIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(userSearchPath).reply(http.StatusOK, userHits(t))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetProfile(model.Profile{Login: "target", ID: 1001})
	for i := 0; i < 12; i++ {
		task.AddCommits(model.Commit{SHA: fmt.Sprintf("c%02d", i), Repo: "target/app", AuthorEmail: fmt.Sprintf("user%02d@example.com", i)})
	}
	if err := runCollector(task, Emails{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	// Search is the scarce bucket, shared with other collectors.
	if n := len(gh.requestsTo(userSearchPath)); n != 8 {
		t.Errorf("%d user searches were spent, want the budget of 8", n)
	}
	if !hasGap(report, "emails", "some addresses were never pivoted") {
		t.Errorf("addresses left unsearched must be recorded, got %v", report.Warnings)
	}
	if len(report.Emails) != 12 {
		t.Errorf("addresses = %d, want all 12: the budget limits searches, not the list", len(report.Emails))
	}
}

func TestEmailsPivotFailedSearch(t *testing.T) {
	cases := map[string]struct {
		status int
		header http.Header
	}{
		"server error": {status: http.StatusInternalServerError},
		"forbidden":    {status: http.StatusForbidden, header: spentAllowance()},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(userSearchPath).replyWith(tc.status, tc.header, `{"message":"no"}`)

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			emailCorpus(task)
			task.AddIdentities(model.Identity{Login: "known-before", Pivot: "name"})

			_ = runCollector(task, Emails{})
			report := task.Report()

			if !hasGap(report, "emails", "address pivot failed") || !hasGap(report, "emails", "name pivot failed") {
				t.Errorf("searches that failed must be recorded, or no other accounts reads as a finding: %v", warningsOf(report, "emails"))
			}
			// The addresses cost no request and must survive a dead search.
			if len(report.Emails) != 4 {
				t.Errorf("addresses = %d, want 4", len(report.Emails))
			}
			if len(report.Identities) != 1 || len(report.Commits) != 3 || report.Profile == nil {
				t.Error("what was already in the report was lost")
			}
		})
	}
}

// TestEmailsOwnPrivacyAddressWithoutAProfile runs the collector with no
// profile in the report, which is what --only emails or --skip profile
// leaves. The only address is the target's own privacy address.
func TestEmailsOwnPrivacyAddressWithoutAProfile(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/user/1001").reply(http.StatusOK, `{"login":"target","name":"Target Person"}`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddCommits(model.Commit{SHA: "a3", Repo: "target/app", AuthorEmail: "1001+target@users.noreply.github.com"})
	if err := runCollector(task, Emails{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	for _, id := range task.Report().Identities {
		if strings.EqualFold(id.Login, "target") {
			t.Errorf("the target is listed as its own alternate account: %+v, %q", id, id.Prov.Note)
		}
	}
}
