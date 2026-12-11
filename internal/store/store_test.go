package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// TestDefaultPathMovesTheOldCache covers the rename from git-o-sint to gosint.
// A user who scanned under the old name has stored scans and cached responses
// in the old directory, and losing them silently would cost them every
// request again. The path is found through XDG_CACHE_HOME, so the test never
// touches a real cache.
func TestDefaultPathMovesTheOldCache(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", base)

	old := filepath.Join(base, legacyDir)
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "cache.db"), []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}

	want := filepath.Join(base, "gosint", "cache.db")
	if got := DefaultPath(); got != want {
		t.Fatalf("DefaultPath() = %q, want %q", got, want)
	}
	data, err := os.ReadFile(want)
	if err != nil || string(data) != "kept" {
		t.Fatalf("the old cache did not arrive at the new path: %v, %q", err, data)
	}
	if dirExists(old) {
		t.Error("the old directory should be gone once its contents have moved")
	}
}

// TestDefaultPathLeavesANewCacheAlone guards the case that would destroy
// data: both directories exist, so the new one is in use and must not be
// replaced by the old one.
func TestDefaultPathLeavesANewCacheAlone(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", base)
	for dir, content := range map[string]string{legacyDir: "old", "gosint": "new"} {
		if err := os.MkdirAll(filepath.Join(base, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, dir, "cache.db"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(DefaultPath())
	if err != nil || string(data) != "new" {
		t.Fatalf("the cache in use was disturbed: %v, %q", err, data)
	}
	if !dirExists(filepath.Join(base, legacyDir)) {
		t.Error("the old directory must be left where it is when a new cache already exists")
	}
}

// TestRunsAreListedWhateverTheSpelling pins a miss that was easy to make by
// hand: GitHub logins ignore case, a run is filed under the spelling that
// was typed, and the listing matched exactly.
func TestRunsAreListedWhateverTheSpelling(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, target := range []string{"octocat", "OctoCat", "a-friend"} {
		if _, err := st.StartRun(target); err != nil {
			t.Fatal(err)
		}
	}
	for _, typed := range []string{"octocat", "OCTOCAT", "OctoCat"} {
		runs, err := st.ListRuns(typed, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 2 {
			t.Errorf("asking for %q found %d run(s), want the 2 scans of that account", typed, len(runs))
		}
	}
}

// TestAllRunsIsNotCutOff checks the whole history comes back, newest first,
// with a stable order for runs that started in the same second.
func TestAllRunsIsNotCutOff(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const stored = 45 // more than the default page of 20
	for i := 0; i < stored; i++ {
		if _, err := st.StartRun("octocat"); err != nil {
			t.Fatal(err)
		}
	}
	all, err := st.AllRuns()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != stored {
		t.Fatalf("AllRuns returned %d of %d runs", len(all), stored)
	}
	for i := 1; i < len(all); i++ {
		if all[i-1].StartedAt.Before(all[i].StartedAt) ||
			(all[i-1].StartedAt.Equal(all[i].StartedAt) && all[i-1].ID < all[i].ID) {
			t.Fatalf("runs are not newest first with the id breaking ties, at position %d: %+v then %+v", i, all[i-1], all[i])
		}
	}
	page, err := st.ListRuns("", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 20 {
		t.Errorf("a limit of zero should give the default page of 20, got %d", len(page))
	}
}

// The schema as it stood before runs carried a kind. A database written by
// that version is what a user upgrading has on disk, and it is what the
// migration has to leave intact.
const schemaBeforeKind = `
CREATE TABLE IF NOT EXISTS http_cache (
  url         TEXT PRIMARY KEY,
  etag        TEXT,
  last_mod    TEXT,
  status      INTEGER NOT NULL,
  body        BLOB    NOT NULL,
  fetched_at  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS runs (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  target      TEXT    NOT NULL,
  started_at  INTEGER NOT NULL,
  finished_at INTEGER,
  report      BLOB
);
CREATE INDEX IF NOT EXISTS runs_target_idx ON runs(target, started_at DESC);
CREATE TABLE IF NOT EXISTS progress (
  run_target  TEXT NOT NULL,
  collector   TEXT NOT NULL,
  cursor      TEXT NOT NULL,
  updated_at  INTEGER NOT NULL,
  PRIMARY KEY (run_target, collector)
);
`

// writeOldDatabase lays down a database in the shape the previous version
// wrote, with one finished scan and one cached response in it, and returns
// its path.
func writeOldDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cache.db")
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(schemaBeforeKind); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO runs (target, started_at, finished_at, report) VALUES (?,?,?,?)`,
		"octocat", 1000, 1100, []byte(`{"target":"octocat"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO http_cache (url, status, body, fetched_at) VALUES (?,?,?,?)`,
		"https://api.github.com/users/octocat", 200, []byte("kept"), 1000); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestOpenAddsTheKindToAnOlderDatabase is the upgrade a user actually takes:
// the file on disk was written without the column, and opening it must leave
// every row where it is and read it as what it is, an account scan.
func TestOpenAddsTheKindToAnOlderDatabase(t *testing.T) {
	path := writeOldDatabase(t)
	st, err := Open(path)
	if err != nil {
		t.Fatalf("opening a database written by the previous version: %v", err)
	}
	defer st.Close()

	runs, err := st.ListRuns("", 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("ListRuns = %+v, %v, want the one stored scan", runs, err)
	}
	if runs[0].Kind != KindScan {
		t.Errorf("a run stored before the kind existed reads as %q, want %q", runs[0].Kind, KindScan)
	}
	blob, kind, err := st.LoadRunKind(runs[0].ID)
	if err != nil || kind != KindScan || string(blob) != `{"target":"octocat"}` {
		t.Errorf("the stored report came back as %q, kind %q, err %v", blob, kind, err)
	}
	if entry, err := st.GetCache("https://api.github.com/users/octocat"); err != nil || string(entry.Body) != "kept" {
		t.Errorf("the cached response did not survive the migration: %v, %+v", err, entry)
	}

	// Opening it again must not try to add the column a second time.
	again, err := Open(path)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	again.Close()
}

// TestBothKindsLiveInOneHistory covers what the kind is for: a repository
// history and an account scan stored side by side, each listed as what it is,
// and neither handed back where the other was asked for.
func TestBothKindsLiveInOneHistory(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	scanID, err := st.StartRun("octocat")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishRun(scanID, map[string]string{"target": "octocat"}); err != nil {
		t.Fatal(err)
	}
	historyID, err := st.StartRunKind("acme-corp/engine", KindRepoHistory)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishRun(historyID, map[string]string{"repo": "acme-corp/engine"}); err != nil {
		t.Fatal(err)
	}

	all, err := st.AllRuns()
	if err != nil || len(all) != 2 {
		t.Fatalf("AllRuns = %+v, %v", all, err)
	}
	kinds := map[int64]RunKind{}
	for _, r := range all {
		kinds[r.ID] = r.Kind
	}
	if kinds[scanID] != KindScan || kinds[historyID] != KindRepoHistory {
		t.Errorf("kinds are %+v, want run %d a scan and run %d a repository history", kinds, scanID, historyID)
	}

	// The history is filed under the repository, so asking for the account
	// finds only the scan, and asking for the repository only the history.
	if runs, err := st.ListRuns("octocat", 10); err != nil || len(runs) != 1 || runs[0].ID != scanID {
		t.Errorf("ListRuns(octocat) = %+v, %v, want only the scan", runs, err)
	}
	blob, kind, err := st.LatestRunKind("acme-corp/engine")
	if err != nil || kind != KindRepoHistory || string(blob) != `{"repo":"acme-corp/engine"}` {
		t.Errorf("LatestRunKind(acme-corp/engine) = %q, %q, %v", blob, kind, err)
	}
	// A repository name is matched the way a login is: GitHub ignores case in
	// both, and a run is filed under whatever spelling was typed.
	if _, kind, err := st.LatestRunKind("ACME-corp/Engine"); err != nil || kind != KindRepoHistory {
		t.Errorf("a differently spelled repository was not found: %q, %v", kind, err)
	}
	if _, kind, err := st.LatestRunKind("octocat"); err != nil || kind != KindScan {
		t.Errorf("LatestRunKind(octocat) = %q, %v, want the account scan", kind, err)
	}
}
