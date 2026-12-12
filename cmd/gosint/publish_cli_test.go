package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/pgstore"
	"github.com/sondt99/gosint/internal/store"
)

// noDatabase makes sure nothing here can reach a real database. Every case in
// this file is one publish refuses before it opens anything, and a connection
// string in the environment of whoever runs the tests must not change that.
func noDatabase(t *testing.T) {
	t.Helper()
	t.Setenv(pgstore.EnvURL, "")
}

// TestPublishRefusesBadArgumentsBeforeDoingAnything. None of these may open
// the cache or reach the database: a typo must cost nothing.
func TestPublishRefusesBadArgumentsBeforeDoingAnything(t *testing.T) {
	noDatabase(t)
	blocked := "--cache=" + t.TempDir() + "/no/such/dir/cache.db"
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no account", []string{blocked}, "takes one account"},
		{"two accounts", []string{"octocat", "a-friend", blocked}, "takes one account"},
		{"a repository and not an account", []string{"acme-corp/engine", blocked}, "is not a GitHub username"},
		{"a name GitHub could not have", []string{"not--valid", blocked}, "is not a GitHub username"},
		{"a path that climbs out", []string{"../../etc/passwd", blocked}, "is not a GitHub username"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := cmdPublish(context.Background(), c.args)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("cmdPublish(%v) = %v, want an error containing %q", c.args, err, c.want)
			}
		})
	}
	// Asking for help is not a failure.
	if err := cmdPublish(context.Background(), []string{"--help"}); err != nil {
		t.Errorf("--help returned %v", err)
	}
}

// TestPublishSaysWhenNoDatabaseIsConfigured. A machine that was never set up
// for this is the ordinary case, and the message has to say what to do.
func TestPublishSaysWhenNoDatabaseIsConfigured(t *testing.T) {
	noDatabase(t)
	for _, args := range [][]string{
		{"octocat", "--cache=" + filepath.Join(t.TempDir(), "cache.db")},
		{"octocat", "--remove", "--cache=" + filepath.Join(t.TempDir(), "cache.db")},
	} {
		err := cmdPublish(context.Background(), args)
		if err == nil {
			t.Fatalf("cmdPublish(%v) published something with no database configured", args)
		}
		if !strings.Contains(err.Error(), pgstore.EnvURL) {
			t.Errorf("the refusal does not name the variable to set: %v", err)
		}
		if !strings.Contains(err.Error(), "environment") {
			t.Errorf("the refusal does not say the connection string belongs in the environment: %v", err)
		}
	}
}

// TestPublishNeedsAScanToPublish. The local scan is read before the database
// is opened, so a machine with nothing to publish is told so on the spot.
func TestPublishNeedsAScanToPublish(t *testing.T) {
	// A connection string that is syntactically a connection string and names
	// a host that does not resolve. It is never reached: the refusal comes
	// first, which is what this test is about.
	t.Setenv(pgstore.EnvURL, "postgresql://u:p@nothing.invalid/db")
	cache := filepath.Join(t.TempDir(), "cache.db")

	err := cmdPublish(context.Background(), []string{"octocat", "--cache=" + cache})
	if err == nil || !strings.Contains(err.Error(), "no finished scan") {
		t.Fatalf("cmdPublish of an account nobody scanned = %v, want it to say there is nothing to publish", err)
	}

	// A repository history is kept in the same run history and is not a scan
	// of an account, so it is not published under a login.
	st, err := store.Open(cache)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.StartRunKind("octocat", store.KindRepoHistory)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.FinishRun(id, model.RepoHistory{
		Schema: model.SchemaVersion, Tool: "gosint", Repo: "octocat/app",
		StartedAt: now, FinishedAt: now, Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	err = cmdPublish(context.Background(), []string{"octocat", "--cache=" + cache})
	if err == nil || !strings.Contains(err.Error(), "repository commit history") {
		t.Fatalf("cmdPublish of a repository history = %v, want it refused as not a scan of an account", err)
	}
}

// TestPruneWorksOnTheWholeStoreAndNothingElse. It is the one thing here that
// removes an account nobody named, so what it means has to be settled before
// anything is opened: a command that could be read two ways is refused.
func TestPruneWorksOnTheWholeStoreAndNothingElse(t *testing.T) {
	noDatabase(t)
	blocked := "--cache=" + t.TempDir() + "/no/such/dir/cache.db"
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"an account named beside it", []string{"--prune", "octocat", blocked}, "takes no account"},
		{"with --remove, which is a different thing", []string{"--prune", "--remove", blocked}, "two different things"},
		{"--yes on its own removes nothing by surprise", []string{"octocat", "--yes", blocked}, "only means something with --prune"},
		{"--yes with no account either", []string{"--yes", blocked}, "only means something with --prune"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := cmdPublish(context.Background(), c.args)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("cmdPublish(%v) = %v, want an error containing %q", c.args, err, c.want)
			}
		})
	}
}

// TestPruneNeedsOnlyTheDatabase: it reads nothing on this machine, so a
// machine with no cache at all can still make room in the shared store.
func TestPruneNeedsOnlyTheDatabase(t *testing.T) {
	noDatabase(t)
	err := cmdPublish(context.Background(), []string{"--prune", "--cache=" + t.TempDir() + "/no/such/dir/cache.db"})
	if err == nil {
		t.Fatal("prune ran with no database configured")
	}
	if !strings.Contains(err.Error(), pgstore.EnvURL) {
		t.Errorf("the refusal does not name the variable to set: %v", err)
	}
	// Not the local cache: prune has nothing to do with what this machine
	// scanned, and saying so would send whoever ran it looking in the wrong
	// place.
	if strings.Contains(err.Error(), "cache") || strings.Contains(err.Error(), "no finished scan") {
		t.Errorf("prune complained about the local cache: %v", err)
	}
}

// TestHowMuchWouldHaveToGo is the arithmetic prune does before it removes
// anything, apart from the removing, so it can be checked without a database
// and without anything being deleted to check it.
func TestHowMuchWouldHaveToGo(t *testing.T) {
	const mb = 1 << 20
	for _, c := range []struct {
		name  string
		usage pgstore.Usage
		want  int64
	}{
		{"room to spare", pgstore.Usage{Bytes: 10 * mb, Ceiling: 384 * mb}, 0},
		{"exactly at the ceiling", pgstore.Usage{Bytes: 384 * mb, Ceiling: 384 * mb}, 0},
		{"one megabyte over", pgstore.Usage{Bytes: 385 * mb, Ceiling: 384 * mb}, mb},
		{"no ceiling at all", pgstore.Usage{Bytes: 900 * mb, Ceiling: 0}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := overBy(c.usage); got != c.want {
				t.Errorf("overBy(%+v) = %d, want %d", c.usage, got, c.want)
			}
		})
	}
}

// TestOnlyAsManyAccountsGoAsHaveTo. Prune removes the fewest accounts that
// bring the store back under its ceiling and stops the moment there is room:
// an address somebody may be linking to is not removed to round a number.
func TestOnlyAsManyAccountsGoAsHaveTo(t *testing.T) {
	list := []pgstore.Candidate{
		{Login: "octocat", Bytes: 100},
		{Login: "a-friend", Bytes: 100},
		{Login: "acme-corp", Bytes: 100},
	}
	for _, c := range []struct {
		name string
		over int64
		want int
	}{
		{"nothing has to go", 0, 0},
		{"a store with room is never pruned", -50, 0},
		{"less than the first account holds", 40, 1},
		{"exactly the first", 100, 1},
		{"a byte more than the first", 101, 2},
		{"all of them", 300, 3},
		{"more than the whole store holds", 1000, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := enoughToFree(c.over, list); got != c.want {
				t.Errorf("enoughToFree(%d) = %d accounts, want %d", c.over, got, c.want)
			}
		})
	}
	if got := enoughToFree(100, nil); got != 0 {
		t.Errorf("enoughToFree of an empty store = %d", got)
	}
}

// TestPublishReadsTheNewestScanOfThatAccount covers the step that decides
// what would be sent, without sending it.
func TestPublishReadsTheNewestScanOfThatAccount(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache.db")
	st, err := store.Open(cache)
	if err != nil {
		t.Fatal(err)
	}
	keep := func(target string, repos ...string) {
		t.Helper()
		id, startErr := st.StartRun(target)
		if startErr != nil {
			t.Fatal(startErr)
		}
		rep := model.Report{
			Schema: model.SchemaVersion, Tool: "gosint", Target: target,
			StartedAt: time.Now().UTC(), FinishedAt: time.Now().UTC(),
			Profile: &model.Profile{Login: target, ID: 7},
		}
		for _, name := range repos {
			rep.Repos = append(rep.Repos, model.Repo{FullName: name, Relation: "owned"})
		}
		if err := st.FinishRun(id, rep); err != nil {
			t.Fatal(err)
		}
	}
	keep("octocat", "octocat/one")
	keep("octocat", "octocat/one", "octocat/two")
	keep("a-friend", "a-friend/tool")
	st.Close()

	got, err := newestScan(cache, "octocat")
	if err != nil {
		t.Fatalf("newestScan: %v", err)
	}
	if got.Target != "octocat" {
		t.Errorf("target = %q, want the account asked for", got.Target)
	}
	if len(got.Repos) != 2 {
		t.Errorf("the scan read has %d repositories, want the newest one's 2", len(got.Repos))
	}
	if _, err := newestScan(cache, "nobody-scanned-this"); err == nil {
		t.Error("newestScan of an account nobody scanned returned a report")
	}
}
