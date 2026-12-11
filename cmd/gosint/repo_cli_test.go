package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/store"
)

// TestRepoRefusesBadArgumentsBeforeDoingAnything covers everything the repo
// command turns away from its arguments alone. None of these may open the
// cache or reach the network: a typo must cost nothing.
func TestRepoRefusesBadArgumentsBeforeDoingAnything(t *testing.T) {
	// A cache path that cannot be opened: reaching it would fail the test
	// with a different error than the one expected.
	blocked := "--cache=" + t.TempDir() + "/no/such/dir/cache.db"
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no repository", []string{blocked}, "takes one repository"},
		{"two repositories", []string{"acme-corp/engine", "acme-corp/other", blocked}, "takes one repository"},
		{"an account and not a repository", []string{"octocat", blocked}, "is not a repository name"},
		{"a path that climbs out", []string{"acme-corp/../../users/octocat", blocked}, "is not a repository name"},
		{"a query string", []string{"acme-corp/engine?per_page=1", blocked}, "is not a repository name"},
		{"an address on another site", []string{"https://example.com/acme-corp/engine", blocked}, "is not a repository name"},
		{"an unknown format", []string{"acme-corp/engine", "--format", "pdf", blocked}, "unknown format"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := cmdRepo(context.Background(), c.args)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("cmdRepo(%v) = %v, want an error containing %q", c.args, err, c.want)
			}
		})
	}
	// Asking for help is not a failure.
	if err := cmdRepo(context.Background(), []string{"--help"}); err != nil {
		t.Errorf("--help returned %v", err)
	}
}

// repoHistory is a small finished repository history, as the collector writes one.
func repoHistory(repo, author string) model.RepoHistory {
	now := time.Now().UTC()
	h := model.RepoHistory{
		Schema: model.SchemaVersion, Tool: "gosint", Repo: repo, RepoID: 4242, Author: author,
		StartedAt: now, FinishedAt: now, CommitsRead: 2, Complete: true,
		Authors: []model.RepoAuthor{{Login: author, Names: []string{"Target"}, Commits: 2, Signed: 1, First: now, Last: now}},
	}
	if author != "" {
		h.Addresses = []model.RepoAddress{{Address: "old.address@example.com", Names: []string{"T. Arget"}, Commits: 2, First: now, Last: now}}
		h.Commits = []model.Commit{{SHA: "a1b2c3d4e5f6", Repo: repo, Message: "change the engine", AuthoredAt: now}}
	}
	return h
}

// storedHistory files a finished repository history and returns its run id.
func (f *fixture) storedHistory(repo, author string) int64 {
	f.t.Helper()
	id, err := f.st.StartRunKind(repo, store.KindRepoHistory)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.st.FinishRun(id, repoHistory(repo, author)); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// capture runs fn with stdout redirected, and returns what it printed.
func capture(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	runErr := fn()
	os.Stdout = saved
	w.Close()
	out, readErr := io.ReadAll(r)
	r.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(out), runErr
}

// TestRunsListsBothKinds: the listing has to say what each row is, because a
// repository history is filed under owner/name beside scans filed under a
// login, and the two are not the same kind of report.
func TestRunsListsBothKinds(t *testing.T) {
	f := newFixture(t)
	scanID := f.finished("octocat", report("octocat", "alpha"))
	historyID := f.storedHistory("acme-corp/engine", "octocat")

	out, err := capture(t, func() error { return cmdRuns([]string{"--cache", f.db}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "KIND") {
		t.Errorf("the listing has no kind column:\n%s", out)
	}
	rows := map[int64][]string{scanID: {"scan", "octocat"}, historyID: {"repo", "acme-corp/engine"}}
	for runID, want := range rows {
		found := false
		for _, line := range strings.Split(out, "\n") {
			if !strings.HasPrefix(line, id(runID)+" ") {
				continue
			}
			found = true
			if !strings.Contains(line, want[0]) || !strings.Contains(line, want[1]) {
				t.Errorf("run %d is listed as %q, want its kind %q and its target %q", runID, line, want[0], want[1])
			}
		}
		if !found {
			t.Errorf("run %d is not in the listing:\n%s", runID, out)
		}
	}
}

// TestShowRendersAStoredRepoHistory covers the whole round trip: a history
// written to the store comes back out rendered by the same code `gosint repo`
// prints, by run id and by the repository's name.
func TestShowRendersAStoredRepoHistory(t *testing.T) {
	f := newFixture(t)
	runID := f.storedHistory("acme-corp/engine", "octocat")
	f.finished("octocat", report("octocat", "alpha"))

	show := func(args ...string) (string, error) {
		out := filepath.Join(t.TempDir(), "show.out")
		err := cmdShow(append(args, "--cache", f.db, "--out", out))
		body, readErr := os.ReadFile(out)
		if readErr != nil && !os.IsNotExist(readErr) {
			t.Fatal(readErr)
		}
		return string(body), err
	}

	md, err := show(id(runID))
	if err != nil {
		t.Fatalf("show of a stored history: %v", err)
	}
	if !strings.HasPrefix(md, "# octocat in acme-corp/engine") {
		t.Errorf("the rendered history does not start with its own heading:\n%s", md)
	}
	if !strings.Contains(md, "old.address@example.com") {
		t.Errorf("the addresses the account committed under are missing:\n%s", md)
	}

	// Named instead of numbered: the newest run under that name.
	byName, err := show("acme-corp/engine")
	if err != nil || !strings.HasPrefix(byName, "# octocat in acme-corp/engine") {
		t.Errorf("show by repository name = %v:\n%s", err, byName)
	}

	raw, err := show(id(runID), "--format", "json")
	if err != nil {
		t.Fatalf("show --format json: %v", err)
	}
	var back model.RepoHistory
	if err := json.Unmarshal([]byte(raw), &back); err != nil {
		t.Fatalf("the JSON a history is shown as does not parse: %v", err)
	}
	if back.Repo != "acme-corp/engine" || back.CommitsRead != 2 {
		t.Errorf("the history came back as %+v", back)
	}

	// A scan in the same store is still shown as a scan.
	if scan, err := show("octocat"); err != nil || !strings.Contains(scan, "octocat/alpha") {
		t.Errorf("the account scan beside it did not render: %v\n%s", err, scan)
	}

	// CSV and NDJSON are tables of a scan's sections. A history has none of
	// them, and an empty file would read as a history that held nothing.
	for _, format := range []string{"csv", "ndjson"} {
		if _, err := show(id(runID), "--format", format); err == nil || !strings.Contains(err.Error(), "md or json") {
			t.Errorf("show --format %s of a history = %v, want a refusal", format, err)
		}
	}
}

// TestDiffRefusesAcrossKinds: the two kinds share a run history, so the
// comparison has to say no rather than read one as the other.
func TestDiffRefusesAcrossKinds(t *testing.T) {
	f := newFixture(t)
	scanID := f.finished("octocat", report("octocat", "alpha"))
	historyID := f.storedHistory("acme-corp/engine", "octocat")
	f.storedHistory("acme-corp/engine", "octocat")

	if _, err := f.run("acme-corp/engine"); err == nil || !strings.Contains(err.Error(), "repository commit histories") {
		t.Errorf("diff of a repository = %v, want a refusal naming what is stored", err)
	}
	if _, err := f.run("--from", id(scanID), "--to", id(historyID)); err == nil ||
		!strings.Contains(err.Error(), "different kinds of report") {
		t.Errorf("diff across kinds = %v, want a refusal", err)
	}
}
