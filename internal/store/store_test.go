package store

import (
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
