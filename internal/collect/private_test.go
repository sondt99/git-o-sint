package collect

import (
	"strings"
	"testing"

	"github.com/sondt99/git-o-sint/internal/model"
)

// These tests pin one promise: a report describes PUBLIC exposure, so it must
// read the same whoever runs the scan.
//
// The promise was broken three separate times, each found by measuring and
// none by reading documentation. An organization's repository list returned
// 27 of 27 repositories as private for a member's token. The pull request
// search returned 608 results where 99 were public. The commit search
// returned 6692 where 1515 were public. In every case the surface answered
// relative to the caller, and the private part went into the report looking
// exactly like a public finding.

func TestSearchQueriesAskForPublicOnly(t *testing.T) {
	for name, query := range map[string]string{
		"pull request search": prQuery("octocat"),
		"commit search":       commitSearchQuery("octocat"),
	} {
		if !strings.Contains(query, "is:public") {
			t.Errorf("%s is %q: without is:public it returns whatever private repositories the scanning token can see", name, query)
		}
		if !strings.Contains(query, "author:octocat") {
			t.Errorf("%s is %q and lost its author qualifier", name, query)
		}
	}
}

func TestPrivateRepositoriesNeverReachTheReport(t *testing.T) {
	task := NewTask(nil, "target", DefaultOptions())
	task.AddRepos(
		model.Repo{FullName: "target/public-one"},
		model.Repo{FullName: "target/secret", Private: true},
	)
	task.SetRepos(append(task.SnapshotRepos(),
		model.Repo{FullName: "acme/internal-tool", Private: true},
		model.Repo{FullName: "acme/open-tool"},
	))

	report := task.Finish()
	for _, r := range report.Repos {
		if r.Private {
			t.Errorf("private repository %q reached the report", r.FullName)
		}
	}
	if len(report.Repos) != 2 {
		t.Errorf("expected the 2 public repositories to survive, got %d", len(report.Repos))
	}

	var said bool
	for _, w := range report.Warnings {
		if strings.Contains(w.Message, "private") {
			said = true
			if strings.Contains(w.Message, "secret") || strings.Contains(w.Message, "internal-tool") {
				t.Errorf("the warning names a private repository, which defeats the point: %q", w.Message)
			}
		}
	}
	if !said {
		t.Error("dropping private repositories silently would hide that the token is over privileged, so it must be reported")
	}
	// Finishing twice must not repeat the warning.
	again := task.Finish()
	if n := countWarnings(again.Warnings, "private"); n != 1 {
		t.Errorf("the private repository warning appears %d times, want 1", n)
	}
}

func countWarnings(ws []model.Warning, needle string) int {
	n := 0
	for _, w := range ws {
		if strings.Contains(w.Message, needle) {
			n++
		}
	}
	return n
}
