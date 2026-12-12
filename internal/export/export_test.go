package export

import (
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// hostile is a report whose every free text field was chosen by an attacker,
// which is the normal case: the scanned account controls its own bio,
// repository names and commit subjects.
func hostile() *model.Report {
	return &model.Report{
		Target: "mallory",
		Profile: &model.Profile{
			Login: "mallory",
			Bio:   "![x](https://evil.example/track.png) <img src=x onerror=alert(1)>",
			Name:  "=HYPERLINK(\"https://evil.example\",\"click\")",
		},
		Repos: []model.Repo{{
			FullName: "=cmd|' /C calc'!A0",
			Relation: "owned",
			Language: "@SUM(1+1)",
		}},
		Emails: []model.Email{{Address: "a`b](https://evil.example)@x.io", Count: 1}},
	}
}

func TestCSVDefusesFormulas(t *testing.T) {
	var buf bytes.Buffer
	if err := CSV(&buf, hostile(), SectionRepos); err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records[1:] {
		for _, cell := range record {
			if cell == "" {
				continue
			}
			if strings.ContainsRune("=+-@\t\r", rune(cell[0])) {
				t.Errorf("cell %q would be evaluated as a formula by a spreadsheet", cell)
			}
		}
	}
}

func TestMarkdownNeutralisesUntrustedText(t *testing.T) {
	var buf bytes.Buffer
	if err := Markdown(&buf, hostile()); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(buf.String(), "\n") {
		// Inside a code span everything is literal, so that text is inert as
		// long as the span cannot be closed early. An odd number of backticks
		// would mean the address broke out of its span.
		if strings.Count(line, "`")%2 != 0 {
			t.Errorf("unbalanced code span, untrusted text can escape it: %q", line)
		}
		outside := stripCodeSpans(line)
		for _, live := range []string{"![", "](", "<img", "<script", "<a "} {
			if strings.Contains(outside, live) {
				t.Errorf("live Markdown or HTML %q survived outside a code span: %q", live, line)
			}
		}
	}
}

// stripCodeSpans removes the text between pairs of backticks.
func stripCodeSpans(line string) string {
	var b strings.Builder
	inside := false
	for _, c := range line {
		if c == '`' {
			inside = !inside
			continue
		}
		if !inside {
			b.WriteRune(c)
		}
	}
	return b.String()
}

func TestServeRendered(t *testing.T) {
	body := `{"target":"octo\r\nSet-Cookie: x=1","repos":[{"full_name":"a/b","relation":"owned"}]}`

	rec := httptest.NewRecorder()
	ServeRendered(rec, httptest.NewRequest(http.MethodPost, "/api/render?format=csv&section=repos", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	disposition := rec.Header().Get("Content-Disposition")
	if strings.ContainsAny(disposition, "\r\n") || strings.Contains(disposition, "Set-Cookie") && strings.Contains(disposition, ":") {
		t.Errorf("the target leaked into a response header unsanitised: %q", disposition)
	}
	if !strings.Contains(rec.Body.String(), "a/b") {
		t.Errorf("csv body is missing the repository row: %s", rec.Body.String())
	}

	for name, c := range map[string]struct {
		method, url string
		want        int
	}{
		"get is refused":      {http.MethodGet, "/api/render?format=md", http.StatusMethodNotAllowed},
		"unknown table":       {http.MethodPost, "/api/render?format=csv&section=nope", http.StatusBadRequest},
		"unknown format":      {http.MethodPost, "/api/render?format=exe", http.StatusBadRequest},
		"markdown by default": {http.MethodPost, "/api/render", http.StatusOK},
	} {
		rec := httptest.NewRecorder()
		ServeRendered(rec, httptest.NewRequest(c.method, c.url, strings.NewReader(body)))
		if rec.Code != c.want {
			t.Errorf("%s: status = %d, want %d", name, rec.Code, c.want)
		}
	}
}

// TestMarkdownKeepsTheWordOnACounter pins a loss that only showed up when the
// terminal UI was finally run for real. Counters gained a text value, and the
// renderers kept printing label and number alone, so "Commits made at
// UTC+07:00: 299" came out as "Commits made at: 299", with the finding gone.
func TestMarkdownKeepsTheWordOnACounter(t *testing.T) {
	rep := &model.Report{
		Target: "octocat",
		Stats: []model.Stat{
			{Label: "Commits made at", Text: "UTC+07:00", Value: 299},
			{Label: "Top language", Text: "Go", Value: 12},
		},
	}
	var buf bytes.Buffer
	if err := Markdown(&buf, rep); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Commits made at UTC+07:00", "Top language Go"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("the report lost %q", want)
		}
	}
}

// TestEverySectionWritesItsHeaderAndRows runs every table over a report that
// holds one record of each kind. It pins three things at once: a section
// added to the list is actually written, every row is as wide as its header
// (a missing cell shifts every column after it in a spreadsheet), and an
// empty section still writes its header so it cannot be mistaken for a
// failed download.
func TestEverySectionWritesItsHeaderAndRows(t *testing.T) {
	when := time.Date(2024, 3, 5, 10, 0, 0, 0, time.UTC)
	full := &model.Report{
		Target:      "octocat",
		Repos:       []model.Repo{{FullName: "octocat/one"}},
		Commits:     []model.Commit{{SHA: "abc", Repo: "octocat/one"}},
		PRs:         []model.PullRequest{{Repo: "acme-corp/app", Number: 7}},
		Advisories:  []model.Advisory{{GHSAID: "GHSA-aaaa-bbbb-cccc"}},
		Emails:      []model.Email{{Address: "user@example.com"}},
		Contribs:    []model.ContribYear{{Year: 2024}},
		Orgs:        []model.Org{{Login: "acme-corp"}},
		Relations:   []model.Relation{{Login: "a-friend"}},
		Starred:     []model.Star{{Repo: "acme-corp/app"}},
		Activity:    []model.Activity{{Kind: "PushEvent", At: when}},
		Releases:    []model.Release{{Repo: "octocat/one", TagName: "v1.0.0", PublishedAt: when}},
		Mentions:    []model.Mention{{Kind: "discussion", Repo: "acme-corp/app", Number: 12, Author: "a-friend", UpdatedAt: when}},
		Discussions: []model.Discussion{{Role: "opened", Repo: "octocat/one", Number: 3, UpdatedAt: when}},
		Identities:  []model.Identity{{Login: "octocat-alt", Pivot: "email", UserID: 42}},
		Keys:        []model.Key{{Kind: "ssh", Fingerprint: "SHA256:abc", CreatedAt: &when}},
		Warnings:    []model.Warning{{Collector: "repos", Message: "capped", At: when}},
		Issues:      []model.Issue{{Role: "opened", Repo: "acme-corp/app", Number: 9, UpdatedAt: when}},
		Presence:    []model.Presence{{Platform: "keybase", Handle: "octocat", Basis: model.BasisProof}},
		Packages:    []model.Package{{Registry: "npm", Name: "one", Repo: "octocat/one", Maintainers: []string{"octo", "a-friend"}}},
		Removed:     []model.RemovedCommit{{Repo: "octocat/one", Ref: "main", SHA: "abc", RemovedAt: when}},
		Snapshots:   []model.Snapshot{{At: when, URL: "https://web.archive.org/web/2024/https://github.com/octocat"}},
		WebMentions: []model.WebMention{{Site: "hackernews", URL: "https://news.example.com/item?id=1", CreatedAt: when}},
		// What GitHub says in passing, on records that are about something
		// else. One row each, and the circle's one row is one tally: the
		// record is a single one and the table is a row per value.
		Access:       []model.Access{{Repo: "acme-corp/app", Owner: "acme-corp", Standing: model.StandingCollaborator, Threads: 3, FirstSeen: when, LastSeen: when}},
		Unlinked:     []model.UnlinkedAuthor{{Repo: "octocat/one", Name: "The Octocat", Commits: 4}},
		Signing:      []model.SigningKey{{Kind: "pgp", Key: "AAAABBBBCCCCDDDD", Commits: 9, FirstUsed: when, LastUsed: when}},
		Calendar:     []model.CalendarDay{{Date: "2024-03-05", Count: 2}},
		Circle:       &model.Circle{FollowingTotal: 1, FollowingRead: 1, FollowingLocations: []model.Tally{{Value: "Hanoi", Count: 1}}},
		Deployments:  []model.Deployment{{Repo: "octocat/one", Environment: "production", Host: "one.example.com", By: "a-hosting-app", Count: 5, LastAt: when}},
		StarLists:    []model.StarList{{Name: "Tools", Slug: "tools", URL: "https://github.com/stars/octocat/lists/tools", Repos: 7}},
		CodeMentions: []model.CodeMention{{Repo: "acme-corp/app", Owner: "acme-corp", Path: "CODEOWNERS", Kind: "codeowners", URL: "https://github.com/acme-corp/app/blob/HEAD/CODEOWNERS"}},
	}
	for _, section := range Sections() {
		for name, rep := range map[string]*model.Report{"full": full, "empty": {Target: "octocat"}} {
			var buf bytes.Buffer
			if err := CSV(&buf, rep, section); err != nil {
				t.Fatalf("%s (%s report): %v", section, name, err)
			}
			rows, err := csv.NewReader(&buf).ReadAll()
			if err != nil {
				// ReadAll fails when a row is not as wide as the header.
				t.Fatalf("%s (%s report): rows are not all as wide as the header: %v", section, name, err)
			}
			want := 1
			if name == "full" {
				want = 2
			}
			if len(rows) != want {
				t.Errorf("%s (%s report): %d rows written, want %d (header included)", section, name, len(rows), want)
			}
		}
	}
	if err := CSV(&bytes.Buffer{}, full, "no-such-table"); err == nil {
		t.Error("an unknown section must be an error, not an empty file")
	}
}

// TestNewTablesDefuseFormulas checks the tables added later go through the
// same guard as the first ones. A release name is text the scanned account
// chose, and a spreadsheet runs a cell that starts with an equals sign.
func TestNewTablesDefuseFormulas(t *testing.T) {
	rep := &model.Report{
		Releases:   []model.Release{{Repo: "octocat/one", TagName: "=1+1", Name: "@SUM(A1)"}},
		Identities: []model.Identity{{Login: "octocat-alt", Name: "+cmd", Via: "-2+3"}},
		Warnings:   []model.Warning{{Collector: "repos", Message: "=HYPERLINK(\"http://example.com\")"}},
		// The tables below are filled from further away still: a package
		// description, a page title on another site, a name on a registry.
		Issues:      []model.Issue{{Role: "=1+1", Repo: "acme-corp/app", Title: "=cmd|' /C calc'!A0", Author: "@SUM(A1)", State: "+open", URL: "=HYPERLINK(\"http://example.com\")"}},
		Presence:    []model.Presence{{Basis: "=1+1", Platform: "+npm", Handle: "@octocat", Name: "-2+3", URL: "=A1", Detail: "@x", Via: "+y", Prov: model.Provenance{Note: "=z"}}},
		Packages:    []model.Package{{Registry: "=npm", Name: "@acme-corp/one", Version: "+1.0.0", Repo: "-x", Publisher: "=p", Maintainers: []string{"@m"}, Description: "=d", URL: "=u"}},
		Removed:     []model.RemovedCommit{{Repo: "=r", Ref: "-main", SHA: "+abc", ReplacedBy: "=def", Message: "=HYPERLINK(\"http://example.com\")\nbody", AuthorName: "@name", AuthorLogin: "-login", AuthorEmail: "=user@example.com", URL: "=u"}},
		Snapshots:   []model.Snapshot{{Name: "=name", URL: "=u", Prov: model.Provenance{Note: "@note"}}},
		WebMentions: []model.WebMention{{Site: "=site", Title: "+title", Author: "@author", Link: "-link", URL: "=u"}},
	}
	// The sections read off records that are about something else carry text
	// from further away again: a file in a stranger's repository, a location
	// somebody typed into their own profile, a name on a commit.
	rep.Access = []model.Access{{Repo: "acme-corp/app", Owner: "acme-corp", Standing: model.StandingCollaborator, Prov: model.Provenance{Note: "=n"}}}
	rep.Unlinked = []model.UnlinkedAuthor{{Repo: "octocat/one", Name: "=name", Email: "=user@example.com", Match: "name", Prov: model.Provenance{Note: "@note"}}}
	rep.Signing = []model.SigningKey{{Kind: "=pgp", Key: "+ABCD", Prov: model.Provenance{Note: "-note"}}}
	rep.Calendar = []model.CalendarDay{{Date: "=2024-03-05", Count: 1}}
	rep.Circle = &model.Circle{FollowingLocations: []model.Tally{{Value: "=HYPERLINK(\"http://example.com\")", Count: 1}}}
	rep.Deployments = []model.Deployment{{Repo: "=r", Environment: "+production", Host: "-example.com", By: "@app", Prov: model.Provenance{Note: "=note"}}}
	rep.StarLists = []model.StarList{{Name: "=name", Slug: "+slug", Description: "@d", URL: "=u"}}
	rep.CodeMentions = []model.CodeMention{{Kind: "=k", Repo: "+r", Owner: "-o", Path: "@p", Excerpt: "=cmd|' /C calc'!A0", URL: "=u"}}
	for _, section := range []CSVSection{SectionReleases, SectionIdentities, SectionWarnings, SectionIssues, SectionElsewhere, SectionPackages, SectionRemoved, SectionSnapshots, SectionWebMentions,
		SectionAccess, SectionUnlinked, SectionSigning, SectionCalendar, SectionCircle, SectionDeployments, SectionStarLists, SectionCodeMentions} {
		var buf bytes.Buffer
		if err := CSV(&buf, rep, section); err != nil {
			t.Fatal(err)
		}
		rows, err := csv.NewReader(&buf).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		for _, cell := range rows[1] {
			if cell != "" && strings.ContainsRune("=+-@", rune(cell[0])) {
				t.Errorf("%s: cell %q would run as a formula", section, cell)
			}
		}
	}
}

// TestServeRenderedReadsACompressedReport checks the download path accepts
// the gzipped report the page posts, and gives the same file as for a plain
// one.
func TestServeRenderedReadsACompressedReport(t *testing.T) {
	doc := `{"target":"octocat","repos":[{"full_name":"octocat/one","relation":"owned"}]}`
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	if _, err := zw.Write([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	render := func(body io.Reader, encoding string) string {
		req := httptest.NewRequest(http.MethodPost, "/api/render?format=csv&section=repos", body)
		if encoding != "" {
			req.Header.Set("Content-Encoding", encoding)
		}
		rec := httptest.NewRecorder()
		ServeRendered(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	plain, compressed := render(strings.NewReader(doc), ""), render(&packed, "gzip")
	if plain != compressed || !strings.Contains(plain, "octocat/one") {
		t.Errorf("a compressed report rendered differently from a plain one:\n%s\n---\n%s", plain, compressed)
	}
}

// TestMarkdownKeepsGapsApartFromNotes checks a reader of the report can tell
// what limits it from what merely explains it. They used to share one list
// under one heading that called all of it incomplete.
func TestMarkdownKeepsGapsApartFromNotes(t *testing.T) {
	rep := &model.Report{Target: "octocat"}
	rep.AddNotice(model.KindNote, "advisories", "no credits, parser checked")
	rep.AddWarning("repos", "list capped at 100")
	rep.AddNotice(model.KindWithheld, "runner", "3 private repositories kept out")

	var buf bytes.Buffer
	if err := Markdown(&buf, rep); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	gaps, withheld, notes := strings.Index(out, "### Gaps (1)"), strings.Index(out, "### Left out on purpose (1)"), strings.Index(out, "### Notes (1)")
	if gaps < 0 || withheld < 0 || notes < 0 {
		t.Fatalf("a group is missing from the report:\n%s", out)
	}
	if !(gaps < withheld && withheld < notes) {
		t.Errorf("gaps must come first, then what was left out, then notes")
	}
	if at := strings.Index(out, "list capped at 100"); at < gaps || at > withheld {
		t.Errorf("the gap is not listed under the gaps heading")
	}
	if at := strings.Index(out, "no credits, parser checked"); at < notes {
		t.Errorf("the note is not listed under the notes heading")
	}

	// A scan with nothing to say gets no heading at all.
	buf.Reset()
	if err := Markdown(&buf, &model.Report{Target: "octocat"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "Gaps and notes") {
		t.Error("an empty section heading was written for a scan with no warnings")
	}
}

// TestRepoHistoryMarkdown renders both kinds of history with hostile text in
// every field somebody else chose, and checks none of it survives as markup.
func TestRepoHistoryMarkdown(t *testing.T) {
	when := time.Date(2025, 3, 5, 10, 0, 0, 0, time.UTC)
	hostile := "<script>alert(1)</script> | **bold** [x](http://example.com)"
	yes := true
	one := &model.RepoHistory{
		Repo: "acme-corp/engine", Author: "target", CommitsRead: 1, Complete: false, Oldest: &when, Newest: &when,
		Addresses: []model.RepoAddress{{Address: "user@example.com", Names: []string{hostile}, Commits: 1, First: when, Last: when}},
		Commits:   []model.Commit{{SHA: "abcdef0123456789", Message: hostile + "\nbody", AuthoredAt: when, Verified: &yes}},
		Warnings:  []model.Warning{{Collector: "repo", Kind: model.KindGap, Message: "stopped at the cap " + hostile}},
	}
	all := &model.RepoHistory{
		Repo: "acme-corp/engine", CommitsRead: 3, Complete: true, Oldest: &when, Newest: &when,
		Authors: []model.RepoAuthor{
			{Login: "a-friend", Commits: 2, Signed: 1, First: when, Last: when},
			{Names: []string{hostile}, Commits: 1, First: when, Last: when},
		},
	}
	for name, h := range map[string]*model.RepoHistory{"one account": one, "everyone": all} {
		var buf bytes.Buffer
		if err := RepoHistoryMarkdown(&buf, h); err != nil {
			t.Fatal(err)
		}
		out := buf.String()
		for _, bad := range []string{"<script>", "**bold**", "[x](http"} {
			if strings.Contains(out, bad) {
				t.Errorf("%s: %q survived into the report as markup", name, bad)
			}
		}
		if strings.Contains(out, "NaN") || strings.Contains(out, "%!") {
			t.Errorf("%s: a broken number or format reached the report:\n%s", name, out)
		}
	}
	var buf bytes.Buffer
	_ = RepoHistoryMarkdown(&buf, one)
	for _, want := range []string{"# target in acme-corp/engine", "not the whole of it", "`user@example.com`", "100% of these commits", "`abcdef01`"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("the report for one account lacks %q:\n%s", want, buf.String())
		}
	}
	buf.Reset()
	_ = RepoHistoryMarkdown(&buf, all)
	for _, want := range []string{"# Commit history of acme-corp/engine", "They are by 2 authors", "| a-friend | 2 | 67% | 50% |", "_no account linked:_"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("the report for everyone lacks %q:\n%s", want, buf.String())
		}
	}
	if percent(1, 0) != "n/a" || percent(0, 5) != "0%" || percent(5, 5) != "100%" {
		t.Error("percent mishandles its edges")
	}
}

/* ------------------------------------- what was read outside GitHub's own record --- */

func march(day int) time.Time { return time.Date(2024, 3, day, 10, 0, 0, 0, time.UTC) }

func markdown(t *testing.T, r *model.Report) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Markdown(&buf, r); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// lineWith returns the one line of out that contains want, and fails when
// there is none or more than one.
func lineWith(t *testing.T, out, want string) string {
	t.Helper()
	var found []string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, want) {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d lines contain %q, want exactly 1:\n%s", len(found), want, out)
	}
	return found[0]
}

// inOrder checks the given pieces of text appear in out one after another.
func inOrder(t *testing.T, out string, pieces ...string) {
	t.Helper()
	from := 0
	for _, piece := range pieces {
		at := strings.Index(out[from:], piece)
		if at < 0 {
			t.Fatalf("%q is missing, or comes before the piece it should follow:\n%s", piece, out)
		}
		from += at + len(piece)
	}
}

// elsewhere holds one row for every basis and one with a basis this version
// does not know, in an order no collector would leave them in.
func elsewhere() []model.Presence {
	stated := model.Provenance{Confidence: model.Verified}
	return []model.Presence{
		{Platform: "gitlab", Handle: "target", URL: "https://gitlab.com/target", Basis: model.BasisSameName, Via: "gitlab", Prov: stated},
		{Platform: "website", URL: "https://target.example.com/about", Basis: model.BasisDeclared, Via: "profile readme", Prov: stated},
		{Platform: "docker", Handle: "target", Basis: "hunch", Via: "docker hub", Prov: stated},
		{Platform: "keybase", Handle: "target", URL: "https://keybase.io/target", Name: "Target Account", Detail: "signed statement dated 2020", Basis: model.BasisProof, Via: "keybase", Prov: stated},
		{Platform: "npm", Handle: "target-npm", Basis: model.BasisPackages, Via: "npm registry", Prov: model.Provenance{Confidence: model.Inferred}},
		{Platform: "gravatar", Handle: "target", Basis: model.BasisAddress, Via: "gravatar", Prov: stated},
		{Platform: "crates.io", Handle: "target", URL: "https://crates.io/users/target", Basis: model.BasisLogin, Via: "crates.io", Prov: stated},
	}
}

// TestElsewhereSaysHowSureEachRowIs is the rule the section exists under. A
// row found by its name alone is a stranger until somebody checks it, and the
// report has to say so on the row itself: a reader who lands on one line must
// not be able to take it for a finding.
func TestElsewhereSaysHowSureEachRowIs(t *testing.T) {
	out := markdown(t, &model.Report{Target: "target", Presence: elsewhere()})

	if !strings.Contains(out, "## Elsewhere (7)") {
		t.Fatalf("the section heading is missing or miscounts:\n%s", out)
	}
	// Strongest tie first, whatever order the report held them in, and the
	// two leads last.
	inOrder(t, out, "- keybase:", "- crates.io:", "- website:", "- npm:", "- gravatar:", "- **lead** gitlab:", "- **lead** docker:")

	for platform, words := range map[string]string{
		"keybase:":   "Tie: proved on both sides.",
		"crates.io:": "Tie: signs in with this GitHub account.",
		"website:":   "Tie: the account links to it.",
		"npm:":       "Tie: publishes this account's packages.",
		"gravatar:":  "Tie: registered to an address the account commits under.",
		"gitlab:":    "Tie: same name only: a lead to check, nothing ties the two.",
	} {
		if line := lineWith(t, out, platform); !strings.Contains(line, words) {
			t.Errorf("the %s row does not say its basis in words (%q): %s", platform, words, line)
		}
	}

	// The shared name is marked as a lead although its provenance says
	// "verified": what was verified is that an account of that name exists.
	gitlab := lineWith(t, out, "gitlab:")
	if !strings.HasPrefix(gitlab, "- **lead** ") {
		t.Errorf("a row tied by its name alone is not marked as a lead: %s", gitlab)
	}
	// A basis this version does not know is not shown as a finding either,
	// and the reader is told what the record said.
	docker := lineWith(t, out, "docker:")
	if !strings.HasPrefix(docker, "- **lead** ") || !strings.Contains(docker, "hunch") {
		t.Errorf("a row with an unknown basis must be a lead that names the basis: %s", docker)
	}
	for _, solid := range []string{"keybase:", "crates.io:", "website:", "npm:", "gravatar:"} {
		if line := lineWith(t, out, solid); strings.Contains(line, "lead") {
			t.Errorf("a row with a real tie is marked as a lead: %s", line)
		}
	}
	if !strings.Contains(out, "marked **lead** (2)") {
		t.Errorf("the note above the list does not say how many rows are leads:\n%s", out)
	}

	keybase := lineWith(t, out, "keybase:")
	for _, want := range []string{"[target](https://keybase.io/target)", "(Target Account)", "Read from: keybase.", "signed statement dated 2020"} {
		if !strings.Contains(keybase, want) {
			t.Errorf("the proof row lacks %q: %s", want, keybase)
		}
	}
	// A row with no handle is named by its address.
	if site := lineWith(t, out, "website:"); !strings.Contains(site, "[`https://target.example.com/about`](https://target.example.com/about)") || !strings.Contains(site, "Read from: profile readme.") {
		t.Errorf("a row known only by its address is not shown by it: %s", site)
	}
	if npm := lineWith(t, out, "npm:"); !strings.HasSuffix(npm, "_(inferred)_") {
		t.Errorf("a tie the collector marked as inferred is not marked: %s", npm)
	}
	// With no lead in the list there is nothing to warn about.
	if calm := markdown(t, &model.Report{Target: "target", Presence: elsewhere()[3:4]}); strings.Contains(calm, "lead") {
		t.Errorf("a list with no lead in it talks about leads:\n%s", calm)
	}
}

// TestElsewhereTableIsOrderedAndFlagsLeads checks the spreadsheet tells a
// lead from a finding without the reader having to know the list of bases.
func TestElsewhereTableIsOrderedAndFlagsLeads(t *testing.T) {
	var buf bytes.Buffer
	if err := CSV(&buf, &model.Report{Presence: elsewhere()}, SectionElsewhere); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range rows[1:] {
		got = append(got, row[0]+" lead="+row[1])
	}
	want := []string{"proof lead=false", "github_login lead=false", "declared lead=false", "packages lead=false", "address lead=false", "same_name lead=true", "hunch lead=true"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("basis and lead columns:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestRemovedCommitsAreExplainedBeforeTheyAreListed(t *testing.T) {
	out := markdown(t, &model.Report{Target: "target", Removed: []model.RemovedCommit{
		{Repo: "target/widget", Ref: "main", SHA: "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567", Message: "Add the deploy key\n\nby mistake",
			AuthorName: "Target Account", AuthorLogin: "target", AuthorEmail: "user@example.com",
			AuthoredAt: march(1), RemovedAt: march(2), URL: "https://github.com/target/widget/commit/0a1b2c3d4e5f60718293a4b5c6d7e8f901234567"},
		{Repo: "acme-corp/app", Ref: "release", SHA: "ffff", AuthorLogin: "a-friend", AuthoredAt: march(8), RemovedAt: march(9), URL: "https://github.com/acme-corp/app/commit/ffff"},
	}})

	// The sentence comes first. Without it a list headed "removed" reads as
	// a list of things somebody tried to hide.
	inOrder(t, out, "## Removed commits (2)",
		"commits a later push took out of a branch",
		"may have been rewritten and pushed again under another id",
		"- acme-corp/app", "- target/widget")

	line := lineWith(t, out, "- target/widget")
	want := "- target/widget `main` [`0a1b2c3d`](https://github.com/target/widget/commit/0a1b2c3d4e5f60718293a4b5c6d7e8f901234567): Add the deploy key, by Target Account (target) `user@example.com`, written 2024-03-01, removed 2024-03-02"
	if line != want {
		t.Errorf("a removed commit reads:\n%s\nwant:\n%s", line, want)
	}
	if other := lineWith(t, out, "- acme-corp/app"); !strings.Contains(other, ", by a-friend, written 2024-03-08, removed 2024-03-09") {
		t.Errorf("a commit known only by its author's account: %s", other)
	}
}

func TestIssuesAreSplitByThePartTaken(t *testing.T) {
	out := markdown(t, &model.Report{Target: "target", Issues: []model.Issue{
		{Role: "commented", Repo: "acme-corp/app", Number: 5, Title: "Crash on start", Author: "a-friend", State: "closed", Comments: 4, UpdatedAt: march(3), URL: "https://github.com/acme-corp/app/issues/5"},
		{Role: "opened", Repo: "acme-corp/app", Number: 7, Title: "Older report", State: "open", UpdatedAt: march(4), URL: "https://github.com/acme-corp/app/issues/7"},
		{Role: "opened", Repo: "acme-corp/app", Number: 9, Title: "Newer report", Author: "target", State: "open", Comments: 1, UpdatedAt: march(6), URL: "https://github.com/acme-corp/app/issues/9"},
		// No later activity recorded: it is placed by the day it was opened.
		{Role: "opened", Repo: "acme-corp/app", Number: 8, Title: "Undated activity", CreatedAt: march(5)},
		{Role: "assigned", Repo: "acme-corp/app", Number: 2, Title: "Some other part", UpdatedAt: march(7)},
	}})

	inOrder(t, out, "## Issues (3 opened, 1 commented in, 1 part taken not recorded)",
		"### Opened (3)", "#9", "#8", "#7",
		"### Commented in (1)", "#5",
		"### Part taken not recorded (1)", "#2")

	if line := lineWith(t, out, "#9"); line != "- [acme-corp/app#9](https://github.com/acme-corp/app/issues/9), open, 1 comment, 2024-03-06: Newer report" {
		t.Errorf("an issue the account opened reads: %s", line)
	}
	if line := lineWith(t, out, "#5"); line != "- [acme-corp/app#5](https://github.com/acme-corp/app/issues/5), opened by a-friend, closed, 4 comments, 2024-03-03: Crash on start" {
		t.Errorf("an issue the account commented in reads: %s", line)
	}
	// A role nothing here knows is not filed under either of the known ones.
	if line := lineWith(t, out, "#2"); strings.Contains(line, "opened") || strings.Contains(line, "commented") {
		t.Errorf("an unknown role was given a known one: %s", line)
	}
}

func TestPackagesAreListedByRegistry(t *testing.T) {
	out := markdown(t, &model.Report{Target: "target", Packages: []model.Package{
		{Registry: "npm", Name: "widget", Version: "2.1.0", Description: "A widget", URL: "https://www.npmjs.com/package/widget", Repo: "target/widget",
			Publisher: "target-npm", Maintainers: []string{"target-npm", "a-friend"}, Downloads: 1200, UpdatedAt: march(4)},
		{Registry: "crates.io", Name: "gadget", URL: "https://crates.io/crates/gadget", Publisher: "target", Prov: model.Provenance{Confidence: model.Inferred}},
		{Registry: "npm", Name: "@acme-corp/tool", URL: "https://www.npmjs.com/package/@acme-corp/tool", Repo: "acme-corp/tool"},
	}})

	inOrder(t, out, "## Packages (3)", "### crates.io (1)", "gadget", "### npm (2)", "@acme-corp/tool", "[widget]")

	want := "- [widget](https://www.npmjs.com/package/widget) 2.1.0, built from target/widget, published by target-npm, maintainers: target-npm, a-friend, 1200 downloads, updated 2024-03-04"
	if line := lineWith(t, out, "[widget]"); line != want {
		t.Errorf("a package reads:\n%s\nwant:\n%s", line, want)
	}
	if !strings.Contains(out, "  - A widget") {
		t.Errorf("the package's description is missing:\n%s", out)
	}
	// No repository behind it: the tie is the publishing account, and the
	// row has to say so and not leave "built from" blank.
	if line := lineWith(t, out, "[gadget]"); !strings.Contains(line, "tied by its publisher and not by a repository, published by target") || !strings.HasSuffix(line, "_(inferred)_") {
		t.Errorf("a package tied by its publisher reads: %s", line)
	}
}

func TestArchivedProfileMarksACopyOlderThanTheAccount(t *testing.T) {
	out := markdown(t, &model.Report{Target: "target", Snapshots: []model.Snapshot{
		{At: time.Date(2012, 5, 1, 0, 0, 0, 0, time.UTC), URL: "https://web.archive.org/web/20120501000000/https://github.com/target", Name: "Somebody Before",
			Prov: model.Provenance{Confidence: model.Inferred}},
		{At: time.Date(2021, 5, 1, 0, 0, 0, 0, time.UTC), URL: "https://web.archive.org/web/20210501000000/https://github.com/target", Name: "Target Account",
			Prov: model.Provenance{Confidence: model.Verified}},
		{At: time.Date(2019, 5, 1, 0, 0, 0, 0, time.UTC), URL: "https://web.archive.org/web/20190501000000/https://github.com/target",
			Prov: model.Provenance{Confidence: model.Verified}},
	}})

	inOrder(t, out, "## Archived profile (3 copies)", "[2021-05-01]", "[2019-05-01]", "[2012-05-01]")
	if line := lineWith(t, out, "[2021-05-01]"); line != "- [2021-05-01](https://web.archive.org/web/20210501000000/https://github.com/target): the page showed the name Target Account" {
		t.Errorf("a copy reads: %s", line)
	}
	if line := lineWith(t, out, "[2019-05-01]"); !strings.HasSuffix(line, ": the name on the page was not read") {
		t.Errorf("a copy whose name was not read: %s", line)
	}
	// The name on a copy older than the account is somebody else's. The row
	// must say so, or it reads as a name this account once went by.
	old := lineWith(t, out, "[2012-05-01]")
	if !strings.Contains(old, "Somebody Before") || !strings.Contains(old, "from before this account existed") {
		t.Errorf("a copy from before the account existed is not marked: %s", old)
	}
	for _, later := range []string{"[2021-05-01]", "[2019-05-01]"} {
		if strings.Contains(lineWith(t, out, later), "before this account existed") {
			t.Errorf("a copy from the account's own lifetime is marked as older than it")
		}
	}
	if one := markdown(t, &model.Report{Target: "target", Snapshots: []model.Snapshot{{At: march(1), URL: "https://web.archive.org/web/1/x"}}}); !strings.Contains(one, "## Archived profile (1 copy)") {
		t.Errorf("one copy is not counted in the singular:\n%s", one)
	}
}

func TestWebMentionsLinkThePageAndSayWhatItPointsTo(t *testing.T) {
	out := markdown(t, &model.Report{Target: "target", WebMentions: []model.WebMention{
		{Site: "hackernews", Title: "An older post", URL: "https://news.example.com/item?id=1", Link: "https://github.com/target", CreatedAt: march(1)},
		{Site: "hackernews", Title: "Show: a widget", URL: "https://news.example.com/item?id=2", Link: "https://github.com/target/widget",
			Author: "a-reader", Points: 120, Comments: 1, CreatedAt: march(5)},
	}})

	inOrder(t, out, "## On the web (2 pages)", "Show: a widget", "An older post")
	want := "- hackernews, 2024-03-05: [Show: a widget](https://news.example.com/item?id=2), links to target/widget, 120 points, 1 comment, posted by a-reader"
	if line := lineWith(t, out, "a widget"); line != want {
		t.Errorf("a page reads:\n%s\nwant:\n%s", line, want)
	}
	// No count was read, so none is claimed: "0 points" would be a number.
	if line := lineWith(t, out, "An older post"); strings.Contains(line, "point") || strings.Contains(line, "comment") {
		t.Errorf("a count that was not read is shown: %s", line)
	}
}

// TestExtrasSitInTheProfileBlock checks what the account says about itself is
// shown with the profile, is shown when the profile is not there, and never
// turns "not read" into a number.
func TestExtrasSitInTheProfileBlock(t *testing.T) {
	zero := 0
	extras := &model.Extras{
		Pronouns: "they/them", Status: "On leave", Flags: []string{"GitHub Star", "Campus Expert"},
		Pinned: []string{"target/widget", "notes.md"}, Sponsors: &zero,
		Sponsoring: []string{"a-friend", "acme-corp"}, SponsoringTotal: 5, Watching: 12,
	}
	rows := []string{
		"| Pronouns | they/them |", "| Status | On leave |", "| In GitHub programmes | GitHub Star, Campus Expert |",
		"| Pinned | target/widget, notes.md |", "| Public sponsors | 0 |",
		"| Sponsoring | a-friend, acme-corp \\(2 of 5 listed\\) |", "| Repositories watched | 12 |",
	}

	with := markdown(t, &model.Report{Target: "target", Profile: &model.Profile{Login: "target", Followers: 3}, Extras: extras})
	inOrder(t, with, append([]string{"## Profile", "| Login | target |", "| Followers | 3 |"}, rows...)...)
	if strings.Count(with, "## Profile") != 1 {
		t.Errorf("the profile block was written more than once:\n%s", with)
	}

	// The two are read by different collectors, and only one may have run.
	alone := markdown(t, &model.Report{Target: "target", Extras: extras})
	inOrder(t, alone, append([]string{"## Profile"}, rows...)...)

	// A sponsor count that was not read is not a count of zero.
	unread := markdown(t, &model.Report{Target: "target", Extras: &model.Extras{Pronouns: "she/her", SponsoringTotal: 3}})
	if strings.Contains(unread, "Public sponsors") {
		t.Errorf("a sponsor count nobody read is shown:\n%s", unread)
	}
	if !strings.Contains(unread, "| Sponsoring | 3 accounts, none of them listed |") {
		t.Errorf("a sponsoring total with no names behind it is lost:\n%s", unread)
	}
	// Extras that hold nothing do not bring an empty profile block with them.
	if empty := markdown(t, &model.Report{Target: "target", Extras: &model.Extras{}}); strings.Contains(empty, "## Profile") {
		t.Errorf("an empty record wrote an empty profile block:\n%s", empty)
	}
}

func TestEmptySectionsAreNotWritten(t *testing.T) {
	out := markdown(t, &model.Report{Target: "target", Issues: []model.Issue{}, Presence: []model.Presence{}, Access: []model.Access{}, Calendar: []model.CalendarDay{}})
	for _, heading := range []string{"## Elsewhere", "## Packages", "## Archived profile", "## On the web", "## Issues", "## Removed commits", "## Profile",
		"## Access to repositories", "## Unlinked commit authors", "## Signing keys", "## Contribution calendar", "## The circle", "## Deployments", "## Star lists", "## Named in other people's files"} {
		if strings.Contains(out, heading) {
			t.Errorf("an empty section was written: %q", heading)
		}
	}
}

// TestNewSectionsLinkNothingTheAccountCouldAim is the reason every address in
// these sections goes through one function. They are full of addresses the
// scanned account chose: a link in its README, a package's home page. Each
// address here either runs script when followed, or lands on the reader's own
// machine or network, or shows one host and leads to another.
func TestNewSectionsLinkNothingTheAccountCouldAim(t *testing.T) {
	text := "![x](https://evil.example/track.png) <img src=x onerror=alert(1)> `tick` | [a](https://evil.example)"
	for _, address := range []string{
		"javascript:alert(1)",
		"JaVaScRiPt:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"file:///etc/passwd",
		"http://127.0.0.1/admin",
		"http://127.1/admin",
		"http://2130706433/",
		"http://[::1]/",
		"http://localhost:8080/",
		"http://router.lan/",
		"https://github.com@evil.example/",
		"https://evil.example/ a](https://evil.example/b",
		"https://evil.example/\n](https://evil.example/b)",
		"//evil.example/x",
		"evil.example/x",
		"",
	} {
		rep := &model.Report{
			Target:      "target",
			Extras:      &model.Extras{Pronouns: text, Status: text, Flags: []string{text}, Pinned: []string{text}, Sponsoring: []string{text}},
			Issues:      []model.Issue{{Role: text, Repo: text, Title: text, Author: text, State: text, URL: address}},
			Presence:    []model.Presence{{Platform: text, Handle: text, Name: text, Detail: text, Basis: text, Via: text, URL: address}, {Platform: "website", Basis: model.BasisDeclared, URL: address}},
			Packages:    []model.Package{{Registry: text, Name: text, Version: text, Description: text, Repo: text, Publisher: text, Maintainers: []string{text}, URL: address}},
			Removed:     []model.RemovedCommit{{Repo: text, Ref: text, SHA: text, Message: text, AuthorName: text, AuthorLogin: text, AuthorEmail: text, URL: address}},
			Snapshots:   []model.Snapshot{{At: march(1), Name: text, URL: address}},
			WebMentions: []model.WebMention{{Site: text, Title: text, Author: text, Link: address, URL: address}, {Site: "hackernews", URL: address}},
			// The sections read off records that are about something else.
			// Two of them carry an address: a list's page on GitHub and a
			// file in somebody else's repository. The rest carry text from
			// as far away, and go through the same escaping.
			Access:       []model.Access{{Repo: text, Owner: text, Standing: text}},
			Unlinked:     []model.UnlinkedAuthor{{Repo: text, Name: text, Email: text, Match: "name"}},
			Signing:      []model.SigningKey{{Kind: text, Key: text}},
			Calendar:     []model.CalendarDay{{Date: text, Count: 1}},
			Circle:       &model.Circle{FollowingLocations: []model.Tally{{Value: text, Count: 1}}},
			Deployments:  []model.Deployment{{Repo: text, Environment: text, Host: text, By: text}},
			StarLists:    []model.StarList{{Name: text, Slug: text, Description: text, URL: address}},
			CodeMentions: []model.CodeMention{{Kind: "codeowners", Repo: text, Owner: text, Path: text, Excerpt: text, URL: address}},
		}
		out := markdown(t, rep)
		for _, heading := range []string{"## Profile", "## Elsewhere", "## Packages", "## Archived profile", "## On the web", "## Issues", "## Removed commits",
			"## Access to repositories", "## Unlinked commit authors", "## Signing keys", "## Contribution calendar", "## The circle", "## Deployments", "## Star lists", "## Named in other people's files"} {
			if !strings.Contains(out, heading) {
				t.Fatalf("address %q: the %q section was not written, so it was not tested", address, heading)
			}
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.Count(line, "`")%2 != 0 {
				t.Errorf("address %q: unbalanced code span, untrusted text can escape it: %q", address, line)
			}
			outside := stripCodeSpans(line)
			// "](" is how a link is written. With every address refused,
			// nothing in these sections may write one.
			for _, live := range []string{"![", "](", "<img", "<script", "<a "} {
				if strings.Contains(outside, live) {
					t.Errorf("address %q: live Markdown or HTML %q survived outside a code span: %q", address, live, line)
				}
			}
		}
	}
}

func yes() *bool { v := true; return &v }
func no() *bool  { v := false; return &v }

// TestAccessNeverCallsACollaboratorAMember is the rule the section exists
// under. Measured: an outsider is shown the same collaborator mark for an
// outside collaborator and for a member of the owning organization who does
// not show the membership. A report that turns that mark into "is a member
// of" states as a fact the one thing GitHub refused to say.
func TestAccessNeverCallsACollaboratorAMember(t *testing.T) {
	rep := &model.Report{Target: "octocat", Access: []model.Access{
		{Repo: "octocat/one", Owner: "octocat", Standing: model.StandingOwner, Threads: 2, FirstSeen: march(1), LastSeen: march(2)},
		{Repo: "acme-corp/app", Owner: "acme-corp", Standing: model.StandingCollaborator, OrgPublic: no(), Threads: 39, FirstSeen: march(1), LastSeen: march(9)},
		{Repo: "a-friend/tool", Owner: "a-friend", Standing: model.StandingCollaborator, OrgPublic: nil, Threads: 1, FirstSeen: march(3), LastSeen: march(3)},
		{Repo: "acme-corp/site", Owner: "acme-corp", Standing: model.StandingMember, OrgPublic: yes(), Threads: 4, FirstSeen: march(4), LastSeen: march(5)},
	}}
	out := markdown(t, rep)

	line := lineWith(t, out, "acme-corp/app")
	for _, forbidden := range []string{"is a member", "member of", "a member of the organization"} {
		if strings.Contains(strings.ToLower(line), forbidden) {
			t.Errorf("a collaborator row calls the account a member: %q", line)
		}
	}
	for _, want := range []string{"has been given access", "not in the public member list of acme-corp"} {
		if !strings.Contains(line, want) {
			t.Errorf("the collaborator row is missing %q: %q", want, line)
		}
	}
	// The sentence that says what the mark does and does not mean, and the
	// one that says whose dates these are, are both above the list.
	for _, want := range []string{CollaboratorNote, AccessDatesNote} {
		if !strings.Contains(out, want) {
			t.Errorf("the section does not carry %q", want)
		}
	}
	// A list that was not checked is not a membership that is not public.
	if got := lineWith(t, out, "a-friend/tool"); !strings.Contains(got, "no public member list was checked") {
		t.Errorf("an unchecked owner reads as a checked one: %q", got)
	}
	// The finding leads, and the public membership is not dressed up as one.
	inOrder(t, out, "with no public membership", "acme-corp/app", "Elsewhere it stands above a contributor", "acme-corp/site")
	if got := lineWith(t, out, "acme-corp/site"); !strings.Contains(got, "public member of the organization that owns it") {
		t.Errorf("a public member row reads: %q", got)
	}
}

// TestAccessIsGroupedByOwnerWithTheFindingFirst pins the order the section is
// read in, and that grouping a copy leaves the report alone.
func TestAccessIsGroupedByOwnerWithTheFindingFirst(t *testing.T) {
	rows := []model.Access{
		{Repo: "octocat/one", Owner: "octocat", Standing: model.StandingOwner},
		{Repo: "acme-corp/app", Owner: "acme-corp", Standing: model.StandingCollaborator, OrgPublic: no(), Threads: 3},
		{Repo: "acme-corp/site", Owner: "acme-corp", Standing: model.StandingCollaborator, OrgPublic: no(), Threads: 9},
	}
	groups := AccessByOwner(rows)
	if len(groups) != 2 || !groups[0].Finding || groups[0].Owner != "acme-corp" || groups[1].Owner != "octocat" {
		t.Fatalf("groups: %+v", groups)
	}
	// Within an owner, the repository with the most threads behind the mark.
	if groups[0].Rows[0].Repo != "acme-corp/site" {
		t.Errorf("rows within an owner: %+v", groups[0].Rows)
	}
	if rows[0].Repo != "octocat/one" {
		t.Error("grouping reordered the report itself")
	}
	// An owner with both kinds of row appears in both halves, because the
	// two say different things.
	both := AccessByOwner(append(rows, model.Access{Repo: "acme-corp/old", Owner: "acme-corp", Standing: model.StandingMember, OrgPublic: yes()}))
	if len(both) != 3 || !both[0].Finding || both[1].Finding || both[2].Finding {
		t.Errorf("an owner on both sides: %+v", both)
	}
	if AccessByOwner(nil) != nil {
		t.Error("no rows should give no groups")
	}
}

// TestUnlinkedAuthorsNeverShowAStrangersAddress is the harvesting rule. A row
// that nothing ties to the account is somebody else, and their address is not
// written into a report of this account, whatever the record holds: a report
// loaded from a file is not bound by what a collector would have done.
func TestUnlinkedAuthorsNeverShowAStrangersAddress(t *testing.T) {
	rep := &model.Report{Target: "octocat", Unlinked: []model.UnlinkedAuthor{
		{Repo: "octocat/one", Name: "The Octocat", Email: "octo@example.com", Commits: 12, Match: "address"},
		// A record that should never exist: no reason to take the row for
		// the account, and an address on it all the same.
		{Repo: "octocat/one", Name: "A Friend", Email: "a-friend@example.com", Commits: 3},
	}}
	out := markdown(t, rep)
	if strings.Contains(out, "a-friend@example.com") {
		t.Error("a stranger's address was written into the report")
	}
	if !strings.Contains(out, "octo@example.com") {
		t.Error("the address of a row taken for the account is the finding and is missing")
	}
	if !strings.Contains(out, UnlinkedNote) {
		t.Error("nothing says a name on a commit is free text")
	}
	inOrder(t, out, "Taken for this account", "**lead**", "Somebody else, or unknown", "A Friend")
	if got := lineWith(t, out, "A Friend"); !strings.Contains(got, "3 commits") {
		t.Errorf("a row nothing ties to the account should still carry its count: %q", got)
	}

	// And the table, which is where a reader goes for every row.
	var buf bytes.Buffer
	if err := CSV(&buf, rep, SectionUnlinked); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "a-friend@example.com") {
		t.Errorf("a stranger's address reached the table:\n%s", buf.String())
	}
}

// TestSigningKeysKeepTheThreeAnswersApart: listed, not listed and could not
// be checked are three different facts, and a key the profile no longer lists
// is the one finding here rather than a count.
func TestSigningKeysKeepTheThreeAnswersApart(t *testing.T) {
	rep := &model.Report{Target: "octocat", Signing: []model.SigningKey{
		{Kind: "pgp", Key: "AAAABBBBCCCCDDDD", Commits: 40, Listed: yes(), FirstUsed: march(1), LastUsed: march(9)},
		{Kind: "web", Key: "4AEE18F83AFDEB23", Commits: 89, FirstUsed: march(2), LastUsed: march(8)},
		{Kind: "ssh", Key: "SHA256:" + strings.Repeat("a", 43), Commits: 5, Listed: nil, FirstUsed: march(3), LastUsed: march(4)},
		{Kind: "pgp", Key: "EEEEFFFF00001111", Commits: 7, Listed: no(), FirstUsed: march(5), LastUsed: march(6)},
	}}
	out := markdown(t, rep)
	// The key the profile no longer lists leads, before the ones that are
	// only counts.
	inOrder(t, out, "EEEEFFFF00001111", "AAAABBBBCCCCDDDD")
	if got := lineWith(t, out, "EEEEFFFF00001111"); !strings.Contains(got, "**not listed**") {
		t.Errorf("the key that leads is not marked: %q", got)
	}
	if got := lineWith(t, out, "SHA256:"); !strings.Contains(got, "could not be checked") {
		t.Errorf("a listing nobody checked reads as one that was: %q", got)
	}
	if got := lineWith(t, out, "4AEE18F83AFDEB23"); !strings.Contains(got, "GitHub's own key") {
		t.Errorf("GitHub's own key reads as one of the account's: %q", got)
	}
	if !strings.Contains(out, "made in a browser") {
		t.Error("nothing says what a commit signed with GitHub's own key means")
	}
	// Ordering reads a copy: the report is also what gets stored.
	if rep.Signing[0].Key != "AAAABBBBCCCCDDDD" {
		t.Error("ordering by interest reordered the report itself")
	}
}

// TestCalendarShowsWhatTheDaysAddUpTo: a year is 365 rows and a report is for
// reading, so the section carries the sums and points at the table for the
// days themselves.
func TestCalendarShowsWhatTheDaysAddUpTo(t *testing.T) {
	var days []model.CalendarDay
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 400; i++ {
		count := 0
		if i%3 == 0 {
			count = 1
		}
		days = append(days, model.CalendarDay{Date: start.AddDate(0, 0, i).Format("2006-01-02"), Count: count})
	}
	days[9].Count = 42
	rep := &model.Report{Target: "octocat", Calendar: days}
	out := markdown(t, rep)

	if !strings.Contains(out, CalendarNote) {
		t.Error("nothing says what a day's count counts")
	}
	for _, want := range []string{"400 days observed", "2025-01-01 to 2026-02-04", "The busiest single day was 2025-01-10, with 42"} {
		if !strings.Contains(out, want) {
			t.Errorf("the summary is missing %q", want)
		}
	}
	if n := strings.Count(out, "| 2025-0"); n > 12 {
		t.Errorf("%d day rows were printed: the days belong in the table, not the report", n)
	}
	for _, want := range []string{"Monday", "Sunday", "| 2025-01 |"} {
		if !strings.Contains(out, want) {
			t.Errorf("the summary is missing the %q row", want)
		}
	}

	// The table is the one place that carries every day.
	var buf bytes.Buffer
	if err := CSV(&buf, rep, SectionCalendar); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(days)+1 {
		t.Errorf("the calendar table holds %d rows of %d days", len(rows)-1, len(days))
	}
}

// TestCalendarDigestCountsWhatItCanRead checks the helper both front ends
// share. A day whose date cannot be read is still a day that was observed, so
// it is counted and said, not dropped in silence.
func TestCalendarDigestCountsWhatItCanRead(t *testing.T) {
	// Out of order on purpose: a report loaded from a file is not bound to
	// any order, and the span is read off it.
	s := CalendarDigest([]model.CalendarDay{
		{Date: "2025-01-03", Count: 2},
		{Date: "2025-01-01", Count: 5},
		{Date: "2025-02-30", Count: 9},
		{Date: "not a date", Count: 1},
		{Date: "2025-01-02", Count: 0},
	})
	if s.Days != 5 || s.Active != 4 || s.Total != 17 {
		t.Errorf("days %d, active %d, total %d", s.Days, s.Active, s.Total)
	}
	if s.First != "2025-01-01" || s.Last != "2025-01-03" {
		t.Errorf("span %q to %q", s.First, s.Last)
	}
	if s.Unreadable != 2 {
		t.Errorf("unreadable = %d, want 2 (a day that does not exist and a date that is not one)", s.Unreadable)
	}
	// The busiest day is whatever row carried the largest count, readable or
	// not: the alternative is a report that hides its largest number.
	if s.BusiestDay != "2025-02-30" || s.BusiestCount != 9 {
		t.Errorf("busiest %q with %d", s.BusiestDay, s.BusiestCount)
	}
	if len(s.Weekdays) != 7 || s.Weekdays[0].Weekday != time.Monday || s.Weekdays[6].Weekday != time.Sunday {
		t.Errorf("weekdays: %+v", s.Weekdays)
	}
	// Only the three readable days reach the months and the weekdays.
	total := 0
	for _, w := range s.Weekdays {
		total += w.Days
	}
	if total != 3 || len(s.Months) != 1 || s.Months[0].Days != 3 || s.Months[0].Active != 2 {
		t.Errorf("weekday days %d, months %+v", total, s.Months)
	}
	if got := CalendarDigest(nil); got.Days != 0 || len(got.Weekdays) != 7 {
		t.Errorf("an empty calendar: %+v", got)
	}
}

// TestCircleSaysWhenAListWasReadInPart: the most common location of a list
// read in part is not the most common location of the list.
func TestCircleSaysWhenAListWasReadInPart(t *testing.T) {
	rep := &model.Report{Target: "octocat", Circle: &model.Circle{
		FollowingTotal: 64, FollowingRead: 64,
		FollowersTotal: 400, FollowersRead: 100,
		FollowingLocations: []model.Tally{{Value: "Hanoi", Count: 12}, {Value: "Ha Noi", Count: 3}},
		FollowingCompanies: []model.Tally{{Value: "acme-corp", Count: 5}},
		FollowerLocations:  []model.Tally{{Value: "Berlin", Count: 20}},
	}}
	out := markdown(t, rep)
	if !strings.Contains(out, CircleNote) {
		t.Error("nothing says these are free text counted as written")
	}
	// The followed accounts lead: who somebody chooses to follow says more
	// than who chose to follow them.
	inOrder(t, out, "Accounts it follows", "Hanoi", "Accounts that follow it", "Berlin")
	if got := lineWith(t, out, "Accounts that follow it"); !strings.Contains(got, "100 of 400 read, so the counts cover that part of the list") {
		t.Errorf("a list read in part does not say so: %q", got)
	}
	if got := lineWith(t, out, "Accounts it follows"); !strings.Contains(got, "64 of 64 read") || strings.Contains(got, "part of the list") {
		t.Errorf("a list read whole reads as one that was cut short: %q", got)
	}
	// Near spellings are counted apart, and the report shows them apart.
	if !strings.Contains(out, "| Hanoi | 12 |") || !strings.Contains(out, "| Ha Noi | 3 |") {
		t.Error("near spellings were merged somewhere")
	}
}

// TestCodeMentionsAreGroupedAndSettleNothing: a CODEOWNERS file states a role,
// an address in a file does not, and the second must not be read as the first.
func TestCodeMentionsAreGroupedAndSettleNothing(t *testing.T) {
	rep := &model.Report{Target: "octocat", CodeMentions: []model.CodeMention{
		{Kind: "login", Repo: "a-friend/lib", Owner: "a-friend", Path: "AUTHORS", URL: "https://github.com/a-friend/lib/blob/HEAD/AUTHORS", Excerpt: "octocat"},
		{Kind: "address", Repo: "acme-corp/app", Owner: "acme-corp", Path: "vendor/one/go.mod", URL: "https://github.com/acme-corp/app/blob/HEAD/vendor/one/go.mod", Excerpt: "octo@example.com"},
		{Kind: "codeowners", Repo: "acme-corp/app", Owner: "acme-corp", Path: "CODEOWNERS", URL: "https://github.com/acme-corp/app/blob/HEAD/CODEOWNERS", Excerpt: "* @octocat"},
	}}
	out := markdown(t, rep)
	inOrder(t, out, "### Code owner", "### One of its addresses in a file", "### Named in a file")
	// The address group names all three readings and picks none.
	meaning := lineWith(t, out, "a vendored copy of its work")
	for _, want := range []string{"a credit", "another account of the same person", "cannot be told which"} {
		if !strings.Contains(meaning, want) {
			t.Errorf("the address group settles the question, or leaves a reading out: %q", meaning)
		}
	}
	if got := lineWith(t, out, "vendor/one/go.mod"); !strings.Contains(got, "**lead**") {
		t.Errorf("an address in a file is not marked as a lead: %q", got)
	}
	if got := lineWith(t, out, "`CODEOWNERS`"); strings.Contains(got, "**lead**") {
		t.Errorf("a role the repository states is marked as a lead: %q", got)
	}
	// The passage is a piece of somebody else's file and is shown as code.
	if !strings.Contains(out, "`* @octocat`") {
		t.Error("an excerpt was written as markup rather than as code")
	}
	// A kind this version does not know says so instead of being filed under
	// one it does.
	odd := markdown(t, &model.Report{Target: "octocat", CodeMentions: []model.CodeMention{
		{Kind: "something-new", Repo: "a-friend/lib", Path: "x", URL: "https://github.com/a-friend/lib/blob/HEAD/x"}}})
	if !strings.Contains(odd, "Matched a search this version does not know") || !strings.Contains(odd, "**lead**") {
		t.Errorf("an unknown kind was passed off as a known one:\n%s", odd)
	}
}

// TestDeploymentsAndStarListsAreListed covers the two plainest sections: the
// one that says where a repository is served, and the one that lists what the
// account calls its own collections.
func TestDeploymentsAndStarListsAreListed(t *testing.T) {
	rep := &model.Report{Target: "octocat",
		Deployments: []model.Deployment{
			{Repo: "octocat/site", Environment: "production", Host: "site.example.com", By: "a-hosting-app", Count: 40, LastAt: march(9)},
			{Repo: "octocat/site", Environment: "preview", By: "a-hosting-app", Count: 4, LastAt: march(2)},
			{Repo: "octocat/one", Environment: "github-pages", Host: "octocat.example.com", By: "pages-build-deployment", Count: 2, LastAt: march(1)},
		},
		StarLists: []model.StarList{
			{Name: "Tools I use", Slug: "tools", URL: "https://github.com/stars/octocat/lists/tools", Description: "day to day", Repos: 21},
		}}
	out := markdown(t, rep)
	inOrder(t, out, "### octocat/site", "production", "preview", "### octocat/one")
	if got := lineWith(t, out, "a-hosting-app | 40"); !strings.Contains(got, "`site.example.com`") {
		t.Errorf("the host is missing from the row: %q", got)
	}
	// An environment whose address was never read is not one served at no
	// host: the cell is empty rather than blank text.
	if got := lineWith(t, out, "preview"); !strings.Contains(got, "| - |") {
		t.Errorf("an environment with no host read: %q", got)
	}
	if !strings.Contains(out, "[Tools I use](https://github.com/stars/octocat/lists/tools)") {
		t.Error("the star list is not linked to its page")
	}
	if !strings.Contains(out, "21 repositories") || !strings.Contains(out, "day to day") {
		t.Error("the star list lost its count or its description")
	}
}

// TestStandingIsShownOnlyWhereItSaysSomething. GitHub marks every thread with
// its author's standing, and most of those marks say nothing about the
// account: a contributor, a first timer, nobody at all.
func TestStandingIsShownOnlyWhereItSaysSomething(t *testing.T) {
	for word, want := range map[string]string{
		"OWNER": "owner", "MEMBER": "public member", "COLLABORATOR": "given access",
		"CONTRIBUTOR": "", "FIRST_TIME_CONTRIBUTOR": "", "FIRST_TIMER": "", "NONE": "",
		"": "", "collaborator": "", "ADMIN": "",
	} {
		if got := AssociationShort(word); got != want {
			t.Errorf("AssociationShort(%q) = %q, want %q", word, got, want)
		}
	}
	// Nothing anywhere turns the collaborator mark into a membership.
	if strings.Contains(AssociationShort("COLLABORATOR"), "member") {
		t.Error("a collaborator is called a member")
	}
	for _, word := range []string{"OWNER", "MEMBER", "COLLABORATOR", "CONTRIBUTOR", "FIRST_TIME_CONTRIBUTOR", "FIRST_TIMER", "NONE"} {
		if !KnownAssociation(word) {
			t.Errorf("%q is one of GitHub's own words and is not known", word)
		}
	}
	for _, word := range []string{"", "owner", "ADMIN", "OWNER "} {
		if KnownAssociation(word) {
			t.Errorf("%q is not one of GitHub's words and is treated as one", word)
		}
	}

	// On a thread, and only where the account itself opened it.
	out := markdown(t, &model.Report{Target: "octocat", Issues: []model.Issue{
		{Role: "opened", Repo: "acme-corp/app", Number: 1, Title: "one", Association: "COLLABORATOR", UpdatedAt: march(1)},
		{Role: "opened", Repo: "acme-corp/app", Number: 2, Title: "two", Association: "NONE", UpdatedAt: march(2)},
		{Role: "commented", Repo: "acme-corp/app", Number: 3, Title: "three", Author: "a-friend", Association: "OWNER", UpdatedAt: march(3)},
	}})
	if got := lineWith(t, out, "#1"); !strings.Contains(got, "given access") {
		t.Errorf("a standing worth showing was left off: %q", got)
	}
	if got := lineWith(t, out, "#2"); strings.Contains(got, "given access") || strings.Contains(got, "owner") {
		t.Errorf("a standing that says nothing was printed: %q", got)
	}
	if got := lineWith(t, out, "#3"); strings.Contains(got, "owner") {
		t.Errorf("somebody else's standing was printed beside the account: %q", got)
	}
}

// TestCommitsTableCarriesTheSignature pins the three columns added to the
// commits table. The verdict and the signature are different things: a commit
// GitHub never looked at has neither.
func TestCommitsTableCarriesTheSignature(t *testing.T) {
	signed := true
	rep := &model.Report{Target: "octocat", Commits: []model.Commit{
		{SHA: "abc", Repo: "octocat/one", Verified: &signed, SigKind: "web", SigKey: "4AEE18F83AFDEB23", SigReason: "valid"},
		{SHA: "def", Repo: "octocat/one"},
	}}
	var buf bytes.Buffer
	if err := CSV(&buf, rep, SectionCommits); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"sig_kind", "sig_key", "sig_reason"} {
		at := 6 + i
		if rows[0][at] != name {
			t.Fatalf("column %d is %q, want %q", at, rows[0][at], name)
		}
		if rows[1][at] == "" {
			t.Errorf("the signed commit has no %s", name)
		}
		if rows[2][at] != "" {
			t.Errorf("a commit whose signature was never read has a %s of %q", name, rows[2][at])
		}
	}
}

func TestLinkTarget(t *testing.T) {
	good := map[string]string{
		"https://example.com/a":                                       "https://example.com/a",
		"http://example.com":                                          "http://example.com",
		"  https://example.com/x  ":                                   "https://example.com/x",
		"HTTPS://Example.COM/Path":                                    "HTTPS://Example.COM/Path",
		"https://example.com:8443/x?y=1&z=2#frag":                     "https://example.com:8443/x?y=1&z=2#frag",
		"https://xn--bcher-kva.example/":                              "https://xn--bcher-kva.example/",
		"https://example.xn--p1ai/":                                   "https://example.xn--p1ai/",
		"https://web.archive.org/web/2020/https://github.com/octocat": "https://web.archive.org/web/2020/https://github.com/octocat",
		// What would end the link early, or start markup, is encoded and
		// still leads to the same page.
		"https://example.com/wiki/Widget_(tool)": "https://example.com/wiki/Widget_%28tool%29",
		"https://example.com/a|b*c[d]'e":         "https://example.com/a%7Cb%2Ac%5Bd%5D%27e",
	}
	for raw, want := range good {
		if got, ok := linkTarget(raw); !ok || got != want {
			t.Errorf("linkTarget(%q) = %q, %v; want %q, true", raw, got, ok, want)
		}
	}
	bad := []string{
		"", "   ", "example.com", "//example.com/x", "/local/path", "javascript:alert(1)", "data:text/html,x", "mailto:user@example.com",
		"ftp://example.com/x", "https:example.com", "https://", "https://user:secret@example.com/", "https://github.com@evil.example/",
		"https://localhost/", "https://printer/", "https://nas.local/", "https://build.internal/", "https://example.com./../x y",
		"http://10.0.0.1/", "http://127.1/", "http://2130706433/", "http://0x7f.0.0.1/", "http://[::1]/", "http://[::ffff:10.0.0.1]/",
		"https://example.com/a\tb", "https://example.com/a\nb", "https://exa mple.com/", "https://example.com/a\u00a0b", "https://example.c/",
		"https://" + strings.Repeat("a", 2000) + ".example.com/",
	}
	for _, raw := range bad {
		if got, ok := linkTarget(raw); ok {
			t.Errorf("linkTarget(%q) = %q, true; it must not become a link", raw, got)
		}
	}
}

// TestNewTablesAreKnown pins the names a table is asked for by. The page and
// the command line both ask by name, and a name that is not known writes
// nothing at all.
func TestNewTablesAreKnown(t *testing.T) {
	for _, name := range []CSVSection{"issues", "elsewhere", "packages", "removed_commits", "snapshots", "web_mentions",
		"access", "unlinked_authors", "signing_keys", "calendar", "circle", "deployments", "star_lists", "code_mentions"} {
		if !KnownSection(name) {
			t.Errorf("table %q is not offered", name)
		}
	}
	// One record, not a list: it is part of the profile block and has no
	// table of its own.
	if KnownSection("extras") {
		t.Error("extras is offered as a table, and nothing writes one")
	}
	seen := map[CSVSection]bool{}
	for _, s := range Sections() {
		if seen[s] {
			t.Errorf("table %q is listed twice", s)
		}
		seen[s] = true
	}
}

// TestRowsAreOrderedWithoutTouchingTheReport checks the helpers the terminal
// shares with this package sort a copy. The report is also what gets stored
// and compared with the next scan.
func TestRowsAreOrderedWithoutTouchingTheReport(t *testing.T) {
	presence := elsewhere()
	first := presence[0]
	if got := PresenceByStrength(presence); got[0].Basis != model.BasisProof || presence[0] != first {
		t.Errorf("ordering by strength gave %q first and left %q first in the report", got[0].Basis, presence[0].Basis)
	}
	packages := []model.Package{{Registry: "npm", Name: "b"}, {Registry: "crates.io", Name: "z"}, {Registry: "npm", Name: "A"}}
	got := PackagesByRegistry(packages)
	if got[0].Name != "z" || got[1].Name != "A" || got[2].Name != "b" || packages[0].Name != "b" {
		t.Errorf("packages by registry: %+v, report now %+v", got, packages)
	}
	issues := []model.Issue{{Role: "opened", Number: 1, UpdatedAt: march(1)}, {Role: "opened", Number: 2, UpdatedAt: march(2)}}
	if groups := IssuesByRole(issues); len(groups) != 1 || groups[0].Issues[0].Number != 2 || issues[0].Number != 1 {
		t.Errorf("issues by role: %+v, report now %+v", groups, issues)
	}
	if IssuesByRole(nil) != nil && len(IssuesByRole(nil)) != 0 {
		t.Error("no issues should give no groups")
	}
}

// TestNDJSONWritesEverySection walks model.Report and fails on a section the
// stream has no record kind for. A stream that is meant to be the whole
// report, and silently leaves a section out, is read downstream as an empty
// truth: the one thing this project refuses to do.
//
// Adding a section to the report makes this test fail until the section is
// added to ndjsonKinds.
func TestNDJSONWritesEverySection(t *testing.T) {
	// The fields of a report that are not a section: what the scan was,
	// rather than what it found.
	notSections := map[string]bool{
		"Schema": true, "RunID": true, "Target": true,
		"StartedAt": true, "FinishedAt": true, "Tool": true,
	}
	// What a section's record kind is called, where the two differ.
	named := map[string]string{
		"Orgs": "org", "Contribs": "contrib_year", "RepoContribs": "repo_contrib",
		"Commits": "commit", "PRs": "pull_request", "Releases": "release",
		"Advisories": "advisory", "Emails": "email", "Keys": "key",
		"Identities": "identity", "Relations": "relation", "Starred": "star",
		"Mentions": "mention", "Discussions": "discussion", "Issues": "issue",
		"Presence": "elsewhere", "Packages": "package", "Removed": "removed_commit",
		"Snapshots": "snapshot", "WebMentions": "web_mention", "Gists": "gist",
		"Stats": "stat", "Warnings": "warning", "Repos": "repo",
		"Social": "social", "Activity": "activity", "Profile": "profile",
		"Plan": "plan", "Extras": "extras",
		"Access": "access", "Unlinked": "unlinked_author", "Signing": "signing_key",
		"Calendar": "calendar_day", "Circle": "circle", "Deployments": "deployment",
		"StarLists": "star_list", "CodeMentions": "code_mention", "Forks": "fork",
	}
	have := map[string]bool{}
	for _, kind := range NDJSONKinds() {
		if have[kind] {
			t.Errorf("the record kind %q is written by two sections", kind)
		}
		have[kind] = true
	}

	rt := reflect.TypeOf(model.Report{})
	seen := 0
	for i := 0; i < rt.NumField(); i++ {
		field := rt.Field(i).Name
		if notSections[field] {
			continue
		}
		seen++
		kind, ok := named[field]
		if !ok {
			t.Errorf("Report.%s is a section with no record kind in this test's table: add it to the table and to ndjsonKinds", field)
			continue
		}
		if !have[kind] {
			t.Errorf("Report.%s is never written to the ndjson stream (no %q record)", field, kind)
		}
	}
	if seen != len(NDJSONKinds()) {
		t.Errorf("%d sections and %d record kinds: one of them has no counterpart", seen, len(NDJSONKinds()))
	}
}

// TestNDJSONStreamHoldsEveryFilledSection fills every section of a report and
// reads the stream back, so the table is checked against what it actually
// writes and not only against its own list.
func TestNDJSONStreamHoldsEveryFilledSection(t *testing.T) {
	r := model.Report{Target: "target"}
	fillReport(t, reflect.ValueOf(&r).Elem(), "Report")
	// fillReport overwrote the target with its filler value.
	r.Target = "target"
	var buf bytes.Buffer
	if err := NDJSON(&buf, &r); err != nil {
		t.Fatalf("NDJSON: %v", err)
	}
	counted := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var rec struct {
			Kind   string          `json:"kind"`
			Target string          `json:"target"`
			Record json.RawMessage `json:"record"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("a line of the stream is not JSON: %v", err)
		}
		if rec.Target != "target" {
			t.Errorf("a %s record names the target %q", rec.Kind, rec.Target)
		}
		if len(rec.Record) == 0 || string(rec.Record) == "null" {
			t.Errorf("a %s record carries nothing", rec.Kind)
		}
		counted[rec.Kind]++
	}
	for _, kind := range NDJSONKinds() {
		if counted[kind] == 0 {
			t.Errorf("a report with every section filled wrote no %q record", kind)
		}
	}
}

// TestNDJSONOfAnEmptyReportIsEmpty: a section with nothing in it writes no
// line, so a reader never has to tell a real record from a placeholder.
func TestNDJSONOfAnEmptyReportIsEmpty(t *testing.T) {
	var buf bytes.Buffer
	if err := NDJSON(&buf, &model.Report{Target: "target"}); err != nil {
		t.Fatalf("NDJSON: %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("an empty report wrote %d bytes: %s", buf.Len(), buf.String())
	}
}

// fillReport sets everything reachable from v to something other than its
// zero value, so a section that is never written shows as a missing record
// instead of passing because it was empty anyway.
func fillReport(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	// Raw JSON has to be valid JSON to be encoded at all.
	if v.Type() == reflect.TypeOf(json.RawMessage{}) {
		v.Set(reflect.ValueOf(json.RawMessage(`{"filled":true}`)))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(7)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1.5)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillReport(t, v.Elem(), path)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillReport(t, v.Index(0), path+"[]")
	case reflect.Map:
		key := reflect.New(v.Type().Key()).Elem()
		fillReport(t, key, path+"[key]")
		elem := reflect.New(v.Type().Elem()).Elem()
		fillReport(t, elem, path+"[]")
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, elem)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Date(2026, 12, 11, 2, 4, 5, 6, time.UTC)))
			return
		}
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() {
				t.Fatalf("%s.%s is unexported, so nothing ever writes it", path, f.Name)
			}
			fillReport(t, v.Field(i), path+"."+f.Name)
		}
	default:
		t.Fatalf("%s is a %s, which this test cannot fill: teach it to, so the field is checked and not skipped", path, v.Kind())
	}
}
