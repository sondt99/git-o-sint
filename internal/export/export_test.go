package export

import (
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"io"
	"net/http"
	"net/http/httptest"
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
	}
	for _, section := range []CSVSection{SectionReleases, SectionIdentities, SectionWarnings} {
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
