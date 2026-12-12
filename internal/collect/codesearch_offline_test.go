package collect

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

const codePath_ = "/search/code"

// codeHit builds one item of a code search answer.
func codeHit(repo, path, fragment string, over ...func(map[string]any)) map[string]any {
	owner, _, _ := strings.Cut(repo, "/")
	it := map[string]any{
		"name": path, "path": path,
		"html_url": "https://github.com/" + repo + "/blob/main/" + path,
		"repository": map[string]any{
			"full_name": repo, "private": false, "fork": false,
			"owner": map[string]any{"login": owner},
		},
	}
	if fragment != "" {
		it["text_matches"] = []any{map[string]any{"fragment": fragment}}
	}
	for _, f := range over {
		f(it)
	}
	return it
}

func codeAnswer(t *testing.T, total int, items ...map[string]any) string {
	t.Helper()
	return toJSON(t, map[string]any{
		"total_count": total, "incomplete_results": false, "items": items,
	})
}

// codeTask is a scan with a token, an address of its own and one repository.
func codeTask(t *testing.T, gh *fakeGitHub) *Task {
	t.Helper()
	opts := DefaultOptions()
	opts.CodeSearches = 6
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.SetEmails([]model.Email{
		{Address: "user@example.com", Count: 20},
		{Address: "1+target@users.noreply.github.com", Count: 50, NoReply: true},
	})
	task.SetRepos([]model.Repo{{FullName: "target/app", Owner: "target", Name: "app", Relation: "owned"}})
	return task
}

func codeByRepo(report model.Report) map[string]model.CodeMention {
	out := map[string]model.CodeMention{}
	for _, m := range report.CodeMentions {
		out[m.Repo] = m
	}
	return out
}

// TestCodeFindsTheThreeKindsOfEvidence, strongest first.
func TestCodeFindsTheThreeKindsOfEvidence(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(codePath_).whereContains("q", "CODEOWNERS").reply(http.StatusOK,
		codeAnswer(t, 1, codeHit("acme-corp/platform", ".github/CODEOWNERS", "/src/ @target @a-friend")))
	gh.rest(codePath_).whereContains("q", "user@example.com").reply(http.StatusOK,
		codeAnswer(t, 1, codeHit("other/thing", "AUTHORS.md", "T. Arget <user@example.com>")))
	gh.rest(codePath_).whereContains("q", "MAINTAINERS").reply(http.StatusOK,
		codeAnswer(t, 1, codeHit("third/party", "AUTHORS", "target")))

	task := codeTask(t, gh)
	if err := runCollector(task, Code{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.CodeMentions) != 3 {
		t.Fatalf("%d rows: %+v", len(report.CodeMentions), report.CodeMentions)
	}
	// Strongest evidence leads.
	if got := []string{report.CodeMentions[0].Kind, report.CodeMentions[1].Kind, report.CodeMentions[2].Kind}; got[0] != codeKindOwners || got[1] != codeKindAddress || got[2] != codeKindLogin {
		t.Errorf("kinds = %v, want codeowners, address, login", got)
	}
	rows := codeByRepo(report)
	owners := rows["acme-corp/platform"]
	if owners.Prov.Confidence != model.Verified {
		t.Errorf("a hit whose passage carries the handle is %q", owners.Prov.Confidence)
	}
	if !strings.Contains(owners.Prov.Note, "required reviewer") {
		t.Errorf("the note does not say what a CODEOWNERS row means: %q", owners.Prov.Note)
	}
	if s, _ := statOf(report, "Repositories that make it a code owner"); s.Value != 1 {
		t.Errorf("code owner count = %d", s.Value)
	}
	// An address row says all three readings and settles none.
	addr := rows["other/thing"]
	for _, want := range []string{"credit", "vendored", "another account of the same person", "does not say which"} {
		if !strings.Contains(addr.Prov.Note, want) {
			t.Errorf("the address note does not say %q: %s", want, addr.Prov.Note)
		}
	}
	if !hasNote(report, "code", "lead to check and none is a finding") {
		t.Errorf("the report does not say what an address match is worth: %v", report.Warnings)
	}
	// The link is built and not taken from the answer.
	if addr.URL != "https://github.com/other/thing/blob/HEAD/AUTHORS.md" {
		t.Errorf("url = %q", addr.URL)
	}
}

// TestCodeChecksEveryHitAgainstItsPassage. Measured: code search matches
// words and not phrases, and the same address quoted and unquoted returned
// the same 226,304 matches. An unchecked hit means only that a file holds
// those words somewhere.
func TestCodeChecksEveryHitAgainstItsPassage(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(codePath_).whereContains("q", "CODEOWNERS").reply(http.StatusOK, codeAnswer(t, 4,
		codeHit("a/one", "CODEOWNERS", "/docs/ @target"),
		// A longer handle that merely starts the same.
		codeHit("a/two", "CODEOWNERS", "/src/ @target-bot"),
		// The handle inside somebody else's team name.
		codeHit("a/three", "CODEOWNERS", "/x/ @other/target-team"),
		// No passage at all.
		codeHit("a/four", "CODEOWNERS", ""),
	))
	gh.rest(codePath_).reply(http.StatusOK, codeAnswer(t, 0))

	task := codeTask(t, gh)
	if err := runCollector(task, Code{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	rows := codeByRepo(report)
	if rows["a/one"].Prov.Confidence != model.Verified {
		t.Errorf("the exact handle is %q", rows["a/one"].Prov.Confidence)
	}
	for _, repo := range []string{"a/two", "a/three", "a/four"} {
		if rows[repo].Prov.Confidence != model.Inferred {
			t.Errorf("%s was taken for a finding: %+v", repo, rows[repo])
		}
	}
	if !hasGap(report, "code", "came back without a passage to check") {
		t.Errorf("the unchecked hit is not recorded: %v", gapsOf(report, "code"))
	}
}

// TestCodeNeverStoresSomebodyElsesAddress: an authors file is a list of
// them, and this tool records nobody's address but the account's own.
func TestCodeNeverStoresSomebodyElsesAddress(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(codePath_).whereContains("q", "user@example.com").reply(http.StatusOK, codeAnswer(t, 1,
		codeHit("other/thing", "AUTHORS.md",
			"A Friend <friend@example.org>\nT. Arget <user@example.com>\nSomebody <third.person+tag@mail.example.net>")))
	gh.rest(codePath_).reply(http.StatusOK, codeAnswer(t, 0))

	task := codeTask(t, gh)
	if err := runCollector(task, Code{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	blob, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, theirs := range []string{"friend@example.org", "third.person+tag@mail.example.net"} {
		if strings.Contains(string(blob), theirs) {
			t.Errorf("somebody else's address is in the report: %s", theirs)
		}
	}
	// The account's own is kept: it is what was searched for.
	if !strings.Contains(string(blob), "user@example.com") {
		t.Errorf("the address searched for was scrubbed out of its own excerpt")
	}
	if got := codeByRepo(report)["other/thing"].Excerpt; strings.Count(got, "<address>") != 2 {
		t.Errorf("excerpt = %q, want the two other addresses replaced", got)
	}
}

// TestCodeDropsWhatIsNotAMentionBySomebodyElse.
func TestCodeDropsWhatIsNotAMentionBySomebodyElse(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(codePath_).whereContains("q", "CODEOWNERS").reply(http.StatusOK, codeAnswer(t, 5,
		// The account's own repository, which the qualifier should have
		// excluded and is dropped again here.
		codeHit("target/app", "CODEOWNERS", "@target"),
		codeHit("TARGET/other", "CODEOWNERS", "@target"),
		// A fork of one of the account's own.
		codeHit("somebody/app", "CODEOWNERS", "@target", func(m map[string]any) {
			m["repository"].(map[string]any)["fork"] = true
		}),
		// A private repository the token can see and the public cannot.
		codeHit("acme-corp/secret", "CODEOWNERS", "@target", func(m map[string]any) {
			m["repository"].(map[string]any)["private"] = true
		}),
		// A look-alike owner.
		codeHit("target-labs/app", "CODEOWNERS", "@target"),
	))
	gh.rest(codePath_).reply(http.StatusOK, codeAnswer(t, 0))

	task := codeTask(t, gh)
	if err := runCollector(task, Code{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	rows := codeByRepo(report)
	if len(rows) != 1 {
		t.Fatalf("rows = %v, want only the look-alike owner, which is somebody else", rows)
	}
	if _, ok := rows["target-labs/app"]; !ok {
		t.Errorf("rows = %v", rows)
	}
	if !hasWithheld(report, "code", "1 private repository/repositories matched and were left out") {
		t.Errorf("the private match is not recorded: %v", report.Warnings)
	}
	if !hasNote(report, "code", "3 match(es) were in this account's own repositories or forks") {
		t.Errorf("the account's own matches are not accounted for: %v", report.Warnings)
	}
}

// TestCodeNeverReportsGitHubsOwnCountAsANumberOfFiles. Measured: a query
// whose first three results were all right reported 38,272 matches.
func TestCodeNeverReportsGitHubsOwnCountAsANumberOfFiles(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(codePath_).whereContains("q", "CODEOWNERS").reply(http.StatusOK,
		codeAnswer(t, 38272, codeHit("a/one", "CODEOWNERS", "@target")))
	gh.rest(codePath_).reply(http.StatusOK, codeAnswer(t, 0))

	task := codeTask(t, gh)
	if err := runCollector(task, Code{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if s, _ := statOf(report, "Files naming the account in other repositories"); s.Value != 1 {
		t.Errorf("the counter says %d, want the 1 that was read and checked", s.Value)
	}
	if !hasGap(report, "code", "GitHub's own count for a code search is an estimate") {
		t.Errorf("the estimate is not said to be one: %v", gapsOf(report, "code"))
	}
	for _, w := range report.Warnings {
		if strings.Contains(w.Message, "38272 file") {
			t.Errorf("the estimate was reported as a number of files: %q", w.Message)
		}
	}
}

// TestCodeAsksNothingWithoutATokenOrABudget: code search refuses a caller
// with no token outright, so there is no point spending a request to learn
// it.
func TestCodeAsksNothingWithoutATokenOrABudget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		anonymous bool
		budget    int
		want      string
	}{
		{"no token", true, 6, "refuses a caller with no token"},
		{"turned off", false, 0, "were not searched for in this scan"},
		{"the anonymous plan", true, DefaultOptions().Anonymous().CodeSearches, "not searched for"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			opts := DefaultOptions()
			opts.CodeSearches = tc.budget
			client := tokenClient(t, gh)
			if tc.anonymous {
				client = anonymousClient(t, gh)
			}
			task := NewTask(client, "target", opts)
			if err := runCollector(task, Code{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if len(task.Report().CodeMentions) != 0 {
				t.Errorf("rows were recorded without searching")
			}
			if !hasGap(task.Report(), "code", tc.want) {
				t.Errorf("gaps = %v, want one saying %q", gapsOf(task.Report(), "code"), tc.want)
			}
			if n := len(gh.requests()); n != 0 {
				t.Errorf("%d requests were made", n)
			}
		})
	}
}

// TestCodeSpendsItsBudgetOnTheStrongestQuestionsFirst.
func TestCodeSpendsItsBudgetOnTheStrongestQuestionsFirst(t *testing.T) {
	gh := newFakeGitHub(t)
	var asked []string
	gh.rest(codePath_).replyFunc(func(r fakeRequest) fakeReply {
		asked = append(asked, r.param("q"))
		return fakeReply{Status: http.StatusOK, Body: codeAnswer(t, 0)}
	})

	opts := DefaultOptions()
	opts.CodeSearches = 2
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.SetEmails([]model.Email{
		{Address: "first@example.com", Count: 90},
		{Address: "second@example.com", Count: 5},
	})
	if err := runCollector(task, Code{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(asked) != 2 {
		t.Fatalf("%d searches, want the budget of 2", len(asked))
	}
	if !strings.Contains(asked[0], "CODEOWNERS") {
		t.Errorf("the first question was %q, want the strongest evidence", asked[0])
	}
	// Of the addresses, the one the account commits under most often.
	if !strings.Contains(asked[1], "first@example.com") {
		t.Errorf("the second question was %q", asked[1])
	}
	if !hasGap(task.Report(), "code", "code search(es) were not run, for want of budget") {
		t.Errorf("the unasked questions are not recorded: %v", gapsOf(task.Report(), "code"))
	}
}

// TestCodeNeverSearchesForAPrivacyAddress: a noreply address is GitHub's
// own and says nothing about anybody's configuration.
func TestCodeNeverSearchesForAPrivacyAddress(t *testing.T) {
	gh := newFakeGitHub(t)
	var asked []string
	gh.rest(codePath_).replyFunc(func(r fakeRequest) fakeReply {
		asked = append(asked, r.param("q"))
		return fakeReply{Status: http.StatusOK, Body: codeAnswer(t, 0)}
	})
	task := codeTask(t, gh)
	if err := runCollector(task, Code{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	for _, q := range asked {
		if strings.Contains(q, "noreply") {
			t.Errorf("a privacy address was searched for: %q", q)
		}
	}
}

// TestCodeKeepsWhatItReadWhenAQuestionFails.
func TestCodeKeepsWhatItReadWhenAQuestionFails(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(codePath_).whereContains("q", "CODEOWNERS").reply(http.StatusOK,
		codeAnswer(t, 1, codeHit("a/one", "CODEOWNERS", "@target")))
	gh.rest(codePath_).whereContains("q", "user@example.com").reply(http.StatusUnprocessableEntity, `{"message":"Validation Failed"}`)
	gh.rest(codePath_).whereContains("q", "MAINTAINERS").reply(http.StatusOK, codeAnswer(t, 0))

	task := codeTask(t, gh)
	if err := runCollector(task, Code{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.CodeMentions) != 1 {
		t.Errorf("what was read before the failure was lost: %+v", report.CodeMentions)
	}
	if !hasGap(report, "code", "code search(es) failed") {
		t.Errorf("the failure is not recorded: %v", gapsOf(report, "code"))
	}
}

func TestCodeCarriesWholeTokensOnly(t *testing.T) {
	for _, tc := range []struct {
		frag, want string
		ok         bool
	}{
		{"/src/ @target", "@target", true},
		{"@target @other", "@target", true},
		{"owner: @target, reviewer", "@target", true},
		{"@target-bot", "@target", false},
		{"@other/target-team", "@target", false},
		{"x@target", "@target", false},
		{"T <user@example.com>", "user@example.com", true},
		{"user@example.comx", "user@example.com", false},
		{"", "@target", false},
		{"nothing here", "@target", false},
	} {
		if got := codeCarries(tc.frag, tc.want); got != tc.ok {
			t.Errorf("codeCarries(%q, %q) = %v, want %v", tc.frag, tc.want, got, tc.ok)
		}
	}
}

func TestCodeCleanCutsAndScrubs(t *testing.T) {
	long := strings.Repeat("a ", 200) + "user@example.com"
	got := codeClean(long, "user@example.com")
	if len([]rune(got)) > codeExcerptMax {
		t.Errorf("an excerpt of %d runes was kept", len([]rune(got)))
	}
	if got := codeClean("a\n\tb   c", "x"); got != "a b c" {
		t.Errorf("whitespace = %q", got)
	}
	// A path is escaped, so a name with a space or a quote cannot break a
	// link.
	if got := codePath("a dir/a\"file.md"); strings.ContainsAny(got, " \"") {
		t.Errorf("codePath = %q", got)
	}
}
