package history

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/store"
)

func at(minute int) time.Time { return time.Date(2026, 12, 1, 10, minute, 0, 0, time.UTC) }

func run(id int64, target string, minute int, complete bool) store.RunInfo {
	return store.RunInfo{ID: id, Target: target, Kind: store.KindScan, StartedAt: at(minute), Complete: complete}
}

func historyRun(id int64, repo string, minute int) store.RunInfo {
	return store.RunInfo{ID: id, Target: repo, Kind: store.KindRepoHistory, StartedAt: at(minute), Complete: true}
}

func TestPreviousIsTheLastCompletedScanOfTheSameAccountBefore(t *testing.T) {
	runs := []store.RunInfo{
		run(1, "octocat", 0, true),
		run(2, "a-friend", 5, true),  // another account
		run(3, "OctoCat", 10, true),  // the same account, spelled differently
		run(4, "octocat", 15, false), // never finished, so it holds no report
		run(5, "octocat", 20, true),
		run(6, "octocat", 30, true), // later than the one asked about
	}
	got, ok := Previous(runs, runs[4])
	if !ok || got.ID != 3 {
		t.Errorf("the scan before run 5 is run 3, got %+v (found %v)", got, ok)
	}
	if _, ok := Previous(runs, runs[0]); ok {
		t.Error("the first scan of an account has nothing before it")
	}
	if _, ok := Previous(runs, runs[1]); ok {
		t.Error("an account scanned once was given another account's scan to compare with")
	}
	// The store keeps whole seconds, so two scans can share a start time.
	// The id, which only ever grows, decides which came first.
	tied := []store.RunInfo{run(7, "octocat", 0, true), run(8, "octocat", 0, true)}
	if got, ok := Previous(tied, tied[1]); !ok || got.ID != 7 {
		t.Errorf("of two scans in the same second, the lower id is the earlier: got %+v (found %v)", got, ok)
	}
	if _, ok := Previous(tied, tied[0]); ok {
		t.Error("the earlier of two tied scans has nothing before it")
	}
}

// TestDiffRefusesRunsThatAreNotBothScans pins the refusals a shared run
// history makes necessary. A repository history and an account scan are two
// shapes of report under one roof, and reading one as the other does not
// fail: it produces an empty, confident, wrong answer.
func TestDiffRefusesRunsThatAreNotBothScans(t *testing.T) {
	runs := []store.RunInfo{
		run(1, "octocat", 0, true),
		run(2, "octocat", 10, true),
		historyRun(3, "acme-corp/engine", 20),
		historyRun(4, "acme-corp/engine", 30),
	}
	cases := []struct {
		name     string
		from, to int64
		want     string
	}{
		{"a scan and a history", 1, 3, "different kinds of report"},
		{"a history and a scan", 3, 2, "different kinds of report"},
		{"two histories", 3, 4, "cannot compare two repository histories"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := Named(runs, "", c.from, c.to)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Named(%d, %d) = %v, want a refusal containing %q", c.from, c.to, err, c.want)
			}
		})
	}
	// Two scans of one account still compare, which is the ordinary case.
	if _, _, err := Named(runs, "", 1, 2); err != nil {
		t.Errorf("two scans of one account were refused: %v", err)
	}

	// Asked for the two latest of a repository, the answer says what is
	// stored under that name rather than claiming nothing is.
	_, _, err := Latest(runs, "acme-corp/engine")
	if err == nil || !strings.Contains(err.Error(), "repository commit histories") {
		t.Errorf("Latest for a repository = %v, want a refusal that names what is stored", err)
	}

	// A history is never the scan before a scan, even filed under one name.
	mixed := []store.RunInfo{run(5, "acme-corp/engine", 0, true), historyRun(6, "acme-corp/engine", 10)}
	if got, ok := Previous(mixed, mixed[1]); ok {
		t.Errorf("the run before a repository history is %+v, want none: the only earlier run is a scan", got)
	}
}

func TestFind(t *testing.T) {
	runs := []store.RunInfo{run(1, "octocat", 0, true), run(2, "octocat", 5, false)}
	if got, ok := Find(runs, 2); !ok || got.ID != 2 {
		t.Errorf("run 2 was not found: %+v", got)
	}
	if _, ok := Find(runs, 9); ok {
		t.Error("a run that is not stored was found")
	}
}

func TestCompareLoadsBothScansAndNamesThemByTheStore(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	save := func(repos ...string) int64 {
		id, err := st.StartRun("octocat")
		if err != nil {
			t.Fatal(err)
		}
		// No schema and no run id: a report as an older version stored it.
		rep := model.Report{Target: "octocat", Profile: &model.Profile{Login: "octocat", ID: 7}}
		for _, name := range repos {
			rep.Repos = append(rep.Repos, model.Repo{FullName: name, Relation: "owned"})
		}
		if err := st.FinishRun(id, rep); err != nil {
			t.Fatal(err)
		}
		return id
	}
	first, second := save("octocat/one"), save("octocat/one", "octocat/two")

	runs, err := st.AllRuns()
	if err != nil {
		t.Fatal(err)
	}
	older, newer, err := Latest(runs, "OCTOCAT")
	if err != nil {
		t.Fatal(err)
	}
	if older.ID != first || newer.ID != second {
		t.Fatalf("picked runs %d and %d, want %d and %d", older.ID, newer.ID, first, second)
	}
	res, err := Compare(st, older, newer)
	if err != nil {
		t.Fatal(err)
	}
	if res.From.ID != first || res.To.ID != second {
		t.Errorf("the result names runs %d and %d, want %d and %d", res.From.ID, res.To.ID, first, second)
	}
	if len(res.Repos.Added) != 1 || res.Repos.Added[0].FullName != "octocat/two" {
		t.Errorf("the new repository was not reported: %+v", res.Repos)
	}

	// A report stored before reports knew their id is told it on loading,
	// and is brought up to the current format.
	rep, err := Load(st, first)
	if err != nil {
		t.Fatal(err)
	}
	if rep.RunID != first || rep.Schema != model.SchemaVersion {
		t.Errorf("loaded report has run id %d and schema %d, want %d and %d", rep.RunID, rep.Schema, first, model.SchemaVersion)
	}
	if _, err := Load(st, 999); err == nil {
		t.Error("loading a run that does not exist did not fail")
	}

	// A repository history in the same store is not a report, and must not be
	// read as an empty one.
	id, err := st.StartRunKind("acme-corp/engine", store.KindRepoHistory)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishRun(id, model.RepoHistory{Repo: "acme-corp/engine", CommitsRead: 3}); err != nil {
		t.Fatal(err)
	}
	if rep, err := Load(st, id); err == nil {
		t.Errorf("a repository history loaded as a report: %+v", rep)
	} else if !strings.Contains(err.Error(), "commit history") {
		t.Errorf("the refusal does not say what the run is: %v", err)
	}
}
