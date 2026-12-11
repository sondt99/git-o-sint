package history

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/store"
)

func at(minute int) time.Time { return time.Date(2026, 12, 1, 10, minute, 0, 0, time.UTC) }

func run(id int64, target string, minute int, complete bool) store.RunInfo {
	return store.RunInfo{ID: id, Target: target, StartedAt: at(minute), Complete: complete}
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
}
