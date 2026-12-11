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
