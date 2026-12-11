package export

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
