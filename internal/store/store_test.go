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
