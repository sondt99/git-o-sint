package pgstore

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// liveStore opens the real database when one is configured, and skips
// otherwise. Nothing in the ordinary suite depends on it.
func liveStore(t *testing.T) *Store {
	t.Helper()
	url := os.Getenv("GOSINT_DATABASE_URL")
	if url == "" {
		t.Skip("no GOSINT_DATABASE_URL: the live database tests are skipped")
	}
	s, err := Open(context.Background(), url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestLiveRoundTrip(t *testing.T) {
	s := liveStore(t)
	ctx := context.Background()
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	got, err := s.Applied(ctx)
	if err != nil || len(got) == 0 || got[0] != Newest() {
		t.Fatalf("Applied = %v, %v, want the newest step %d", got, err, Newest())
	}
	// Migrating twice must do nothing at all.
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate again: %v", err)
	}

	const login = "probe-account"
	t.Cleanup(func() { _ = s.Delete(context.Background(), login) })
	_ = s.Delete(ctx, login)

	r := &model.Report{
		Schema: model.SchemaVersion, Target: login,
		StartedAt:  time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC),
		FinishedAt: time.Date(2026, 12, 11, 8, 2, 0, 0, time.UTC),
		Tool:       "gosint",
		Profile:    &model.Profile{Login: login, Name: "A Name", ID: 7},
		Plan:       &model.Plan{Collectors: []string{"profile", "repos"}, Anonymous: true},
		Repos:      []model.Repo{{FullName: login + "/app", Owner: login, Name: "app"}},
	}
	r.AddWarning("repos", "a gap, so the count is checked")

	id, err := s.Save(ctx, r)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if id <= 0 {
		t.Fatalf("Save returned id %d", id)
	}

	info, back, err := s.Latest(ctx, "PROBE-Account") // the login is case insensitive
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if info.ID != id || info.Login != login || !info.Anonymous {
		t.Errorf("info = %+v", info)
	}
	if got, want := info.Collectors, []string{"profile", "repos"}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("collectors = %v, want %v", got, want)
	}
	if info.Gaps != 1 || info.Summary.Repos != 1 || info.Summary.Name != "A Name" {
		t.Errorf("summary = %+v, gaps %d", info.Summary, info.Gaps)
	}
	if !info.StartedAt.Equal(r.StartedAt) || !info.FinishedAt.Equal(r.FinishedAt) {
		t.Errorf("times = %v to %v, want %v to %v", info.StartedAt, info.FinishedAt, r.StartedAt, r.FinishedAt)
	}
	if back == nil || back.Target != login || len(back.Repos) != 1 || back.Repos[0].FullName != login+"/app" {
		t.Fatalf("the report did not come back whole: %+v", back)
	}
	if len(back.Warnings) != 1 {
		t.Errorf("warnings = %v, want the one that was stored", back.Warnings)
	}

	// A particular scan, and one that is not there.
	if _, _, err := s.One(ctx, login, id); err != nil {
		t.Errorf("One: %v", err)
	}
	if _, _, err := s.One(ctx, login, id+100000); err != ErrNoRow {
		t.Errorf("One of a missing id = %v, want ErrNoRow", err)
	}
	if _, _, err := s.Latest(ctx, "nobody-scanned-this-name"); err != ErrNoRow {
		t.Errorf("Latest of an unknown login = %v, want ErrNoRow", err)
	}

	// Publishing, and taking it back.
	if err := s.SetPublished(ctx, login, true); err != nil {
		t.Fatalf("SetPublished: %v", err)
	}
	if info, _, _ := s.Latest(ctx, login); !info.Published {
		t.Error("the scan does not read as published")
	}
	profiles, err := s.ListProfiles(ctx, 10, true)
	if err != nil {
		t.Fatalf("ListProfiles: %v", err)
	}
	found := false
	for _, p := range profiles {
		if p.Login == login {
			found = true
			if p.ScanCount != 1 || p.DisplayName != "A Name" {
				t.Errorf("profile = %+v", p)
			}
		}
	}
	if !found {
		t.Error("the published account is not in the published listing")
	}

	// Delete really deletes, and takes the scans with it.
	if err := s.Delete(ctx, login); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, _, err := s.Latest(ctx, login); err != ErrNoRow {
		t.Errorf("after Delete, Latest = %v, want ErrNoRow", err)
	}
	if list, _ := s.ListScans(ctx, login, 10); len(list) != 0 {
		t.Errorf("%d scans survived the delete", len(list))
	}
	if err := s.Delete(ctx, login); err != ErrNoRow {
		t.Errorf("deleting what is gone = %v, want ErrNoRow", err)
	}
}

func TestLiveKeepsOnlyTheNewestFew(t *testing.T) {
	s := liveStore(t)
	ctx := context.Background()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const login = "probe-trim"
	t.Cleanup(func() { _ = s.Delete(context.Background(), login) })
	_ = s.Delete(ctx, login)

	var ids []int64
	for i := 0; i < keepPerLogin+3; i++ {
		r := &model.Report{
			Schema: model.SchemaVersion, Target: login, Tool: "gosint",
			StartedAt:  time.Now().UTC().Add(time.Duration(i) * time.Second),
			FinishedAt: time.Now().UTC().Add(time.Duration(i) * time.Second),
		}
		id, err := s.Save(ctx, r)
		if err != nil {
			t.Fatalf("Save %d: %v", i, err)
		}
		ids = append(ids, id)
	}
	list, err := s.ListScans(ctx, login, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != keepPerLogin {
		t.Errorf("%d scans kept, want %d", len(list), keepPerLogin)
	}
	// The newest survived and the oldest did not.
	if _, _, err := s.One(ctx, login, ids[len(ids)-1]); err != nil {
		t.Errorf("the newest scan is gone: %v", err)
	}
	if _, _, err := s.One(ctx, login, ids[0]); err != ErrNoRow {
		t.Errorf("the oldest scan survived the trim: %v", err)
	}
}

func TestLiveRefusesWhatCannotBeAddressed(t *testing.T) {
	s := liveStore(t)
	ctx := context.Background()
	for _, target := range []string{"", "has space", "-leading", "trailing-", "a--b", "x/y", "'; DROP TABLE scans; --"} {
		if _, err := s.Save(ctx, &model.Report{Schema: model.SchemaVersion, Target: target, Tool: "gosint"}); err == nil {
			_ = s.Delete(ctx, target)
			t.Errorf("a scan of %q was stored", target)
		}
	}
	// The table is still there, which is the point of the last one.
	if _, err := s.Applied(ctx); err != nil {
		t.Fatalf("the schema did not survive: %v", err)
	}
}

func TestLiveErrorsNeverCarryTheCredential(t *testing.T) {
	url := os.Getenv("GOSINT_DATABASE_URL")
	if url == "" {
		t.Skip("no GOSINT_DATABASE_URL")
	}
	s := liveStore(t)
	// A statement the database refuses, so the error comes from it.
	_, err := s.c.Query(context.Background(), `SELECT * FROM a_table_that_is_not_there`)
	if err == nil {
		t.Fatal("the database accepted a query against a table that is not there")
	}
	msg := err.Error()
	for _, secret := range []string{url, s.c.host, "neon.tech"} {
		if secret != "" && contains(msg, secret) {
			t.Errorf("the error carries the credential or the host: %q", msg)
		}
	}
}

func contains(h, n string) bool {
	return len(n) > 0 && len(h) >= len(n) && (func() bool {
		for i := 0; i+len(n) <= len(h); i++ {
			if h[i:i+len(n)] == n {
				return true
			}
		}
		return false
	})()
}
