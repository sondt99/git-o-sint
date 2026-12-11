package tui

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/sondt99/gosint/internal/model"
)

// ansiSeq matches one complete escape sequence. Whatever is left of an escape
// character after removing these is a sequence that was cut in half.
var ansiSeq = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

func plain(s string) string { return ansiSeq.ReplaceAllString(s, "") }

// reportModel is a model sitting on a finished report with enough in it that
// most sections carry a count, which is what makes the bar long.
func reportModel(width, height int) *uiModel {
	m := newModel(context.Background(), Config{})
	m.phase = phaseReport
	m.width, m.height = width, height
	m.report = model.Report{
		Target:     "octocat",
		Profile:    &model.Profile{Login: "octocat", Name: "The Octocat"},
		Repos:      make([]model.Repo, 101),
		Commits:    make([]model.Commit, 300),
		PRs:        make([]model.PullRequest, 100),
		Advisories: make([]model.Advisory, 87),
		Relations:  make([]model.Relation, 60),
		Starred:    make([]model.Star, 100),
		Activity:   make([]model.Activity, 51),
		Warnings:   make([]model.Warning, 25),
	}
	return m
}

// TestSectionBarShowsEverySection pins the defect that made the last sections
// unreachable by eye: the bar was one row, cut at the edge of the terminal.
// At 140 columns it ended at "St", and the sections after it, the list of
// gaps among them, were not on screen at any width a terminal usually has.
func TestSectionBarShowsEverySection(t *testing.T) {
	for _, width := range []int{40, 60, 80, 100, 140, 220} {
		m := reportModel(width, 40)
		view := plain(m.View())
		lines := strings.Split(view, "\n")

		for _, p := range panes {
			if !strings.Contains(view, p.title) {
				t.Errorf("width %d: section %q is not on screen", width, p.title)
			}
		}
		for i, l := range lines {
			if w := lipgloss.Width(l); w > width {
				t.Errorf("width %d: line %d is %d columns wide: %q", width, i, w, l)
			}
		}
		if len(lines) > m.height {
			t.Errorf("width %d: the view is %d lines on a %d line terminal", width, len(lines), m.height)
		}
	}
}

// TestSelectedSectionIsMarkedWithoutColour checks the selection can be seen
// on every section, including the ones that used to fall off the edge, and
// that it does not depend on colour: this test runs with none.
func TestSelectedSectionIsMarkedWithoutColour(t *testing.T) {
	m := reportModel(80, 40)
	for i, p := range panes {
		m.active = i
		view := plain(m.View())
		if !strings.Contains(view, "["+p.title) {
			t.Errorf("with %q selected, nothing on screen marks it", p.title)
		}
		if n := strings.Count(view, "["); n != 1 && p.key != "warnings" {
			// The warnings section prints collector names in brackets of its
			// own, so only the other sections can be counted this way.
			t.Errorf("with %q selected, %d sections look selected", p.title, n)
		}
	}
}

// TestSectionBarDoesNotReflow checks that moving the selection changes the
// marker and nothing else. A bar whose rows break in different places as the
// selection moves makes every other section jump.
func TestSectionBarDoesNotReflow(t *testing.T) {
	unmarked := func(m *uiModel) string {
		rows := plain(strings.Join(m.tabRows(), "\n"))
		return strings.NewReplacer("[", " ", "]", " ").Replace(rows)
	}
	m := reportModel(80, 40)
	want := unmarked(m)
	for i := range panes {
		m.active = i
		if got := unmarked(m); got != want {
			t.Fatalf("selecting section %d moved the bar:\n%s\n\nwas:\n%s", i, got, want)
		}
	}
}

// TestBodyGivesUpTheRowsTheBarTakes checks the section's own lines shrink as
// the bar grows, so the footer stays on screen.
func TestBodyGivesUpTheRowsTheBarTakes(t *testing.T) {
	wide, narrow := reportModel(220, 40), reportModel(60, 40)
	if len(narrow.tabRows()) <= len(wide.tabRows()) {
		t.Fatalf("a 60 column bar should need more rows than a 220 column one: %d and %d",
			len(narrow.tabRows()), len(wide.tabRows()))
	}
	extra := len(narrow.tabRows()) - len(wide.tabRows())
	if got := wide.reportBodyHeight() - narrow.reportBodyHeight(); got != extra {
		t.Errorf("the bar grew by %d rows and the body shrank by %d", extra, got)
	}
	if !strings.Contains(plain(narrow.View()), "q quit") {
		t.Errorf("the footer was pushed off a 60 column screen")
	}
}

// TestTruncateKeepsEscapeSequencesWhole pins the other half of the same
// defect. Lines are styled before they are cut, and the cut used to drop
// runes off the end until the line fitted, which can stop inside a colour
// code. A terminal handed half a sequence swallows the text after it.
func TestTruncateKeepsEscapeSequencesWhole(t *testing.T) {
	styled := "\x1b[1;38;2;9;105;218mSummary\x1b[0m \x1b[38;5;245mAdvisories 87\x1b[0m \x1b[4mRelations 60\x1b[0m"
	for w := 1; w <= lipgloss.Width(styled)+2; w++ {
		got := truncate(styled, w)
		if strings.ContainsRune(plain(got), '\x1b') {
			t.Fatalf("cut to %d columns leaves a broken escape sequence: %q", w, got)
		}
		if lipgloss.Width(got) > w {
			t.Fatalf("cut to %d columns is %d wide: %q", w, lipgloss.Width(got), got)
		}
	}
	if got := truncate("plain text", 0); got != "" {
		t.Errorf("no room should give nothing, got %q", got)
	}
	if got := truncate("fits", 10); got != "fits" {
		t.Errorf("a line that fits must come back untouched, got %q", got)
	}
}
