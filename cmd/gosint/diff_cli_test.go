package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/git-o-sint/internal/diff"
	"github.com/sondt99/git-o-sint/internal/model"
	"github.com/sondt99/git-o-sint/internal/store"
)

// report is a small complete scan. repos sets what its inventory holds.
func report(target string, repos ...string) *model.Report {
	r := &model.Report{
		Target:     target,
		StartedAt:  time.Now().UTC(),
		FinishedAt: time.Now().UTC(),
		Tool:       "git-o-sint",
		Profile:    &model.Profile{Login: target, ID: 1001},
	}
	for _, name := range repos {
		r.Repos = append(r.Repos, model.Repo{FullName: target + "/" + name, Relation: "owned"})
	}
	return r
}

type fixture struct {
	t  *testing.T
	db string
	st *store.Store
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := filepath.Join(t.TempDir(), "cache.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &fixture{t: t, db: db, st: st}
}

func (f *fixture) finished(target string, r *model.Report) int64 {
	f.t.Helper()
	id, err := f.st.StartRun(target)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.st.FinishRun(id, r); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) unfinished(target string) int64 {
	f.t.Helper()
	id, err := f.st.StartRun(target)
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) run(args ...string) (string, error) {
	f.t.Helper()
	out := filepath.Join(f.t.TempDir(), "diff.out")
	err := cmdDiff(append(args, "--cache", f.db, "--out", out))
	body, readErr := os.ReadFile(out)
	if readErr != nil && !os.IsNotExist(readErr) {
		f.t.Fatal(readErr)
	}
	return string(body), err
}

func id(v int64) string { return strconv.FormatInt(v, 10) }

func TestDiffTakesTheTwoMostRecentCompletedRuns(t *testing.T) {
	f := newFixture(t)
	f.finished("target", report("target", "alpha"))
	second := f.finished("target", report("target", "alpha", "beta"))
	f.finished("someone-else", report("someone-else", "zeta"))
	third := f.finished("target", report("target", "beta", "gamma"))
	f.unfinished("target")

	out, err := f.run("target")
	if err != nil {
		t.Fatal(err)
	}
	heading := strings.SplitN(out, "\n", 2)[0]
	if !strings.HasPrefix(heading, "# Changes for target: run "+id(second)+" (") || !strings.Contains(heading, ") to run "+id(third)+" (") || !strings.HasSuffix(heading, " UTC)") {
		t.Errorf("heading = %q, want runs %d and %d with their start times", heading, second, third)
	}
	if !strings.Contains(out, "- target/gamma (owned)") || !strings.Contains(out, "**Newly visible: 1.**") {
		t.Errorf("the repository added between the two runs is missing:\n%s", out)
	}
	if !strings.Contains(out, "- target/alpha (owned)") || !strings.Contains(out, "**No longer visible: 1.**") {
		t.Errorf("the repository that went away between the two runs is missing:\n%s", out)
	}
	if strings.Contains(out, "zeta") {
		t.Errorf("another account's run leaked into the comparison:\n%s", out)
	}
}

func TestDiffNamedRunsAndJSON(t *testing.T) {
	f := newFixture(t)
	first := f.finished("target", report("target", "alpha"))
	f.finished("target", report("target", "alpha", "beta"))
	third := f.finished("target", report("target", "alpha", "beta", "gamma"))

	out, err := f.run("--from", id(first), "@Target", "--to", id(third), "--format", "json")
	if err != nil {
		t.Fatal(err)
	}
	var res diff.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("json output does not parse: %v\n%s", err, out)
	}
	if res.From.ID != first || res.To.ID != third || res.Target != "target" {
		t.Errorf("compared runs %d and %d of %q, want %d and %d of target", res.From.ID, res.To.ID, res.Target, first, third)
	}
	if len(res.Repos.Added) != 2 || len(res.Repos.Removed) != 0 {
		t.Errorf("repositories added %+v removed %+v, want beta and gamma added", res.Repos.Added, res.Repos.Removed)
	}
	if res.From.StartedAt.IsZero() || res.From.StartedAt.Location() != time.UTC {
		t.Errorf("start time = %v, want the store's time in UTC", res.From.StartedAt)
	}
	if out, err = f.run("--from", id(first), "--to", id(third)); err != nil || !strings.HasPrefix(out, "# Changes for target: run ") {
		t.Errorf("two run ids with no username: err %v, output %q", err, out)
	}
	if out, err = f.run("target", "--format", "MD"); err != nil || !strings.HasPrefix(out, "# Changes for target: run ") {
		t.Errorf("default run choice in Markdown: err %v, output %q", err, out)
	}
}

func TestDiffErrors(t *testing.T) {
	f := newFixture(t)
	a1 := f.finished("target", report("target", "alpha"))
	a2 := f.finished("target", report("target", "beta"))
	other := f.finished("someone-else", report("someone-else", "zeta"))
	f.finished("loner", report("loner", "one"))
	open := f.unfinished("target")
	f.unfinished("stalled")

	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"one completed scan": {[]string{"loner"},
			"only one completed scan of loner is stored, so there is nothing to compare it with yet. Run another scan first."},
		"no scan at all": {[]string{"nobody"},
			"no scan of nobody is stored yet, so there is nothing to compare. Run `gosint scan nobody` now, and again once some time has passed."},
		"only unfinished scans": {[]string{"stalled"},
			"no completed scan of stalled is stored, only 1 that never finished, and an unfinished run holds no report. Run `gosint scan stalled` to the end, twice, some time apart."},
		"run id that does not exist": {[]string{"target", "--from", id(a1), "--to", "9999"},
			"run 9999 does not exist. `gosint runs` lists the runs that are stored."},
		"run that never finished": {[]string{"target", "--from", id(a1), "--to", id(open)},
			"run " + id(open) + " never finished, so it holds no report to compare. `gosint runs` shows which runs are complete."},
		"runs of two accounts": {[]string{"--from", id(a1), "--to", id(other)},
			"run " + id(a1) + " is a scan of target and run " + id(other) + " is a scan of someone-else. Comparing them would describe the difference between two accounts, not a change in one. Pick two runs of the same account."},
		"runs of another account than the one named": {[]string{"loner", "--from", id(a1), "--to", id(a2)},
			"runs " + id(a1) + " and " + id(a2) + " are scans of target, not of loner."},
		"newer run given as --from": {[]string{"target", "--from", id(a2), "--to", id(a1)},
			"run " + id(a2) + " is the newer of the two. --from takes the older scan and --to the newer one: try --from " + id(a1) + " --to " + id(a2) + "."},
		"one run compared with itself": {[]string{"target", "--from", id(a1), "--to", id(a1)},
			"--from and --to both name run " + id(a1) + ", and a scan cannot be compared with itself."},
		"only one of the two ids": {[]string{"target", "--to", id(a2)},
			"--from and --to go together: give both run ids, or neither to compare the two most recent scans"},
		"nothing to go on":  {nil, "diff needs a username, or two run ids given with --from and --to"},
		"two usernames":     {[]string{"target", "loner"}, "diff compares scans of one account, so it takes a single username"},
		"unknown format":    {[]string{"target", "--format", "csv"}, `unknown format "csv": diff writes md or json`},
		"zero is not a run": {[]string{"target", "--from", "0", "--to", id(a2)}, "run 0 does not exist. `gosint runs` lists the runs that are stored."},
	} {
		out, err := f.run(c.args...)
		if err == nil {
			t.Errorf("%s: no error, output:\n%s", name, out)
			continue
		}
		if err.Error() != c.want {
			t.Errorf("%s:\n  got %q\n want %q", name, err.Error(), c.want)
		}
		if out != "" {
			t.Errorf("%s: a failed comparison still wrote %d bytes of output", name, len(out))
		}
	}
}

func TestDiffHelpIsNotAnError(t *testing.T) {
	old := os.Stderr
	devnull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	os.Stderr = devnull
	defer func() { os.Stderr = old; devnull.Close() }()
	if err := cmdDiff([]string{"-h"}); err != nil {
		t.Errorf("asking for help returned an error: %v", err)
	}
}

func TestDiffWritesToStdoutByDefault(t *testing.T) {
	f := newFixture(t)
	f.finished("target", report("target", "alpha"))
	f.finished("target", report("target", "alpha"))

	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := cmdDiff([]string{"target", "--cache", f.db})
	w.Close()
	os.Stdout = old
	body, _ := io.ReadAll(r)
	if runErr != nil {
		t.Fatal(runErr)
	}
	out := string(body)
	if !strings.HasPrefix(out, "# Changes for target: run ") || !strings.Contains(out, "Nothing that could be compared differs between the two scans.") {
		t.Errorf("stdout = %q", out)
	}
	if !strings.HasSuffix(out, "Compared and found identical: owned repositories, publicly listed organizations, advisories, email addresses, other accounts, published keys, relationships, contributions by year.\n") {
		t.Errorf("closing line is missing or wrong:\n%s", out)
	}
}

func TestDiffResumedRunsKeepTheirOwnStartTimes(t *testing.T) {
	f := newFixture(t)
	shared := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	a, b := report("target", "alpha"), report("target", "alpha")
	a.StartedAt, b.StartedAt = shared, shared
	f.finished("target", a)
	f.finished("target", b)
	out, err := f.run("target", "--format", "json")
	if err != nil {
		t.Fatal(err)
	}
	var res diff.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if res.From.StartedAt.Equal(shared) || time.Since(res.From.StartedAt) > time.Minute {
		t.Errorf("start time = %v, want the time the store recorded for the run, not the report's %v", res.From.StartedAt, shared)
	}
}
