package collect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/limiter"
)

// These tests are about the harness in fake_github_test.go, not about any
// collector. Every offline test trusts the fake to fail loudly and never to
// wait, so those two properties are pinned here.

// failureRecorder stands in for *testing.T so a test can watch the fake fail
// without failing itself.
type failureRecorder struct {
	testing.TB
	failures []string
}

func (r *failureRecorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func TestFakeGitHubFailsOnARequestWithNoRoute(t *testing.T) {
	rec := &failureRecorder{TB: t}
	gh := newFakeGitHub(rec)
	gh.rest("/users/target").reply(http.StatusOK, `{}`)

	err := tokenClient(t, gh).GetJSON(context.Background(), "/users/target/surprise?per_page=5", nil)
	if err == nil {
		t.Error("a request with no route was answered as if it had one")
	}
	if len(rec.failures) != 1 || !strings.Contains(rec.failures[0], "GET https://api.github.com/users/target/surprise?per_page=5") {
		t.Errorf("the failure must name the method and the URL, got %q", rec.failures)
	}
}

func TestFakeGitHubMostSpecificRouteAnswers(t *testing.T) {
	gh := newFakeGitHub(t)
	// Registered general first: the order must not matter.
	gh.rest("/things").reply(http.StatusOK, `"any page"`)
	gh.rest("/things").where("page", "2").reply(http.StatusOK, `"page two"`)
	gh.rest("/things").where("page", "2").whereContains("q", "is:public").reply(http.StatusOK, `"page two, public"`)
	client := tokenClient(t, gh)

	for path, want := range map[string]string{
		"/things":                              "any page",
		"/things?page=2":                       "page two",
		"/things?page=2&q=author:x+is:public":  "page two, public",
		"/things?page=3&q=author:x+is:public":  "any page",
		"https://api.github.com/things?page=2": "page two",
	} {
		var got string
		if err := client.GetJSON(context.Background(), path, &got); err != nil || got != want {
			t.Errorf("%s answered %q (%v), want %q", path, got, err, want)
		}
	}
	if n := len(gh.requestsTo("/things")); n != 5 {
		t.Errorf("%d requests were recorded, want 5", n)
	}
}

func TestFakeGitHubRoutesGraphQLByQueryText(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql("contributionsCollection").reply(http.StatusOK, `{"data":{"which":"calendar"}}`)
	gh.graphql("repositoriesContributedTo").reply(http.StatusOK, `{"data":{"which":"cross check"}}`)
	client := tokenClient(t, gh)

	var out struct{ Which string }
	query := `query($u:String!){ user(login:$u){ repositoriesContributedTo(first:1){ totalCount } } }`
	if err := client.GraphQL(context.Background(), query, map[string]any{"u": "target"}, &out); err != nil || out.Which != "cross check" {
		t.Fatalf("got %q (%v), want the cross check route", out.Which, err)
	}
	reqs := gh.requests()
	if len(reqs) != 1 || reqs[0].GraphQL != query || reqs[0].Variables["u"] != "target" {
		t.Errorf("the query and its variables were not recorded: %+v", reqs)
	}
}

// TestFakeGitHubLimiterNeverWaits makes more search calls than the bucket
// holds for a minute. Paced by the real limiter they would take over a
// minute, and with a Sleep that only returns they would spin for that long.
func TestFakeGitHubLimiterNeverWaits(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/search/commits").reply(http.StatusOK, `{}`)

	for name, client := range map[string]*ghclient.Client{
		"with a token": tokenClient(t, gh),
		"anonymous":    anonymousClient(t, gh),
	} {
		start := time.Now()
		for i := 0; i < 40; i++ {
			if err := client.GetJSON(context.Background(), "/search/commits?q=x", nil); err != nil {
				t.Fatalf("%s: call %d: %v", name, i, err)
			}
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s: 40 search calls took %s: the limiter is pacing against the wall clock again", name, took)
		}
	}
}

// TestFakeGitHubSpentAllowanceClosesTheBucket checks the two halves of the
// rate limit simulation: the headers reach the client under the names it
// reads, and a reset an hour away makes the limiter give up instead of wait.
func TestFakeGitHubSpentAllowanceClosesTheBucket(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/search/commits").replyWith(http.StatusForbidden, spentAllowance(), `{"message":"API rate limit exceeded"}`)
	gh.rest("/users/target").reply(http.StatusOK, `{}`)
	client := tokenClient(t, gh)

	err := client.GetJSON(context.Background(), "/search/commits?q=x", nil)
	if !errors.Is(err, limiter.ErrExhausted) {
		t.Fatalf("err = %v, want limiter.ErrExhausted", err)
	}
	if n := len(gh.requestsTo("/search/commits")); n != 1 {
		t.Errorf("%d requests were sent, want 1: a closed bucket must not be retried", n)
	}
	// Buckets are independent: a spent search allowance leaves core alone.
	if err := client.GetJSON(context.Background(), "/users/target", nil); err != nil {
		t.Errorf("a core request failed after the search bucket closed: %v", err)
	}
}
