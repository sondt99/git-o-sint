package main

import (
	"context"
	"strings"
	"testing"
)

// TestRepoRefusesBadArgumentsBeforeDoingAnything covers everything the repo
// command turns away from its arguments alone. None of these may open the
// cache or reach the network: a typo must cost nothing.
func TestRepoRefusesBadArgumentsBeforeDoingAnything(t *testing.T) {
	// A cache path that cannot be opened: reaching it would fail the test
	// with a different error than the one expected.
	blocked := "--cache=" + t.TempDir() + "/no/such/dir/cache.db"
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no repository", []string{blocked}, "takes one repository"},
		{"two repositories", []string{"acme-corp/engine", "acme-corp/other", blocked}, "takes one repository"},
		{"an account and not a repository", []string{"octocat", blocked}, "is not a repository name"},
		{"a path that climbs out", []string{"acme-corp/../../users/octocat", blocked}, "is not a repository name"},
		{"a query string", []string{"acme-corp/engine?per_page=1", blocked}, "is not a repository name"},
		{"an address on another site", []string{"https://example.com/acme-corp/engine", blocked}, "is not a repository name"},
		{"an unknown format", []string{"acme-corp/engine", "--format", "pdf", blocked}, "unknown format"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := cmdRepo(context.Background(), c.args)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("cmdRepo(%v) = %v, want an error containing %q", c.args, err, c.want)
			}
		})
	}
	// Asking for help is not a failure.
	if err := cmdRepo(context.Background(), []string{"--help"}); err != nil {
		t.Errorf("--help returned %v", err)
	}
}
