package collect

import (
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

const orgsPath = "/users/target/orgs"

// orgDetail is GET /orgs/{org}, cut down to the fields the collector reads.
const orgDetailAcme = `{
  "login": "acme-corp",
  "name": "Acme Corporation",
  "description": "We make everything",
  "blog": "https://acme.example.com",
  "location": "Springfield",
  "email": "opensource@example.com",
  "public_repos": 2
}`

func TestOrgsListsPublicMemberships(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(orgsPath).reply(http.StatusOK, `[{"login":"acme-corp","description":"thin list description"}]`)
	gh.rest("/orgs/acme-corp").reply(http.StatusOK, orgDetailAcme)
	gh.rest("/orgs/acme-corp/repos").reply(http.StatusOK, toJSON(t, []any{
		repoFixture("acme-corp/platform", map[string]any{"stargazers_count": 40, "license": map[string]any{"spdx_id": "Apache-2.0"}}),
		repoFixture("acme-corp/vendored", map[string]any{"fork": true}),
	}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Orgs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Orgs) != 1 {
		t.Fatalf("organizations = %+v, want one", report.Orgs)
	}
	org := report.Orgs[0]
	if org.Login != "acme-corp" || org.Membership != "public" {
		t.Errorf("login, membership = %q, %q", org.Login, org.Membership)
	}
	if org.Name != "Acme Corporation" || org.Blog != "https://acme.example.com" || org.Location != "Springfield" ||
		org.Email != "opensource@example.com" || org.PublicRepos != 2 || org.Description != "We make everything" {
		t.Errorf("the organization record was not enriched: %+v", org)
	}
	if org.RepoCount != 2 {
		t.Errorf("RepoCount = %d, want 2", org.RepoCount)
	}
	if org.Prov.Confidence != model.Verified {
		t.Errorf("a listed membership is verified, got %q", org.Prov.Confidence)
	}

	if got, want := repoNames(report), []string{"acme-corp/platform", "acme-corp/vendored"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("inventory = %v, want %v", got, want)
	}
	for _, r := range report.Repos {
		if r.Relation != "org" || r.Owner != "acme-corp" {
			t.Errorf("%s: relation %q, owner %q", r.FullName, r.Relation, r.Owner)
		}
	}
	if report.Repos[0].License != "Apache-2.0" || report.Repos[0].Stars != 40 {
		t.Errorf("repository fields were not carried over: %+v", report.Repos[0])
	}
	if len(report.Warnings) != 0 {
		t.Errorf("nothing was skipped, so nothing should be warned about: %v", report.Warnings)
	}
}

// TestOrgsAsksForPublicRepositoriesOnly pins the request itself. The endpoint
// answers relative to the caller: with type=all a member's token gets the
// organization's private repositories back.
func TestOrgsAsksForPublicRepositoriesOnly(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(orgsPath).reply(http.StatusOK, `[{"login":"acme-corp"}]`)
	gh.rest("/orgs/acme-corp").reply(http.StatusOK, orgDetailAcme)
	gh.rest("/orgs/acme-corp/repos").where("page", "2").reply(http.StatusOK, toJSON(t, []any{repoFixture("acme-corp/second", nil)}))
	gh.rest("/orgs/acme-corp/repos").replyWith(http.StatusOK,
		linkNext("https://api.github.com/orgs/acme-corp/repos?type=public&per_page=100&page=2"),
		toJSON(t, []any{repoFixture("acme-corp/first", nil)}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Orgs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}

	listings := gh.requestsTo("/orgs/acme-corp/repos")
	if len(listings) != 2 {
		t.Fatalf("expected both pages to be requested, got %d request(s)", len(listings))
	}
	for _, r := range listings {
		if got := r.param("type"); got != "public" {
			t.Errorf("organization repositories were requested with type=%q (%s): anything but public returns what the scanning token can see", got, r.URL)
		}
	}
	for _, r := range gh.requests() {
		if strings.Contains(r.URL.RawQuery, "type=all") {
			t.Errorf("a request carried type=all: %s", r.URL)
		}
	}
	if len(task.Report().Repos) != 2 {
		t.Errorf("inventory = %v, want both pages", repoNames(task.Report()))
	}
}

func TestOrgsPrivateRepositoryIsDroppedAnyway(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(orgsPath).reply(http.StatusOK, `[{"login":"acme-corp"}]`)
	gh.rest("/orgs/acme-corp").reply(http.StatusOK, orgDetailAcme)
	// type=public was asked for, and GitHub answers with a private row anyway.
	gh.rest("/orgs/acme-corp/repos").reply(http.StatusOK, toJSON(t, []any{
		repoFixture("acme-corp/platform", nil),
		repoFixture("acme-corp/merger-plans", map[string]any{"private": true, "description": "do not share"}),
	}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Orgs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Finish()

	if got, want := repoNames(report), []string{"acme-corp/platform"}; !reflect.DeepEqual(got, want) {
		t.Errorf("inventory = %v, want only the public repository", got)
	}
	if report.Orgs[0].RepoCount != 1 {
		t.Errorf("RepoCount = %d: a private repository was counted", report.Orgs[0].RepoCount)
	}
	text := reportText(t, report)
	for _, secret := range []string{"merger-plans", "do not share"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q, from a private repository, appears in the report", secret)
		}
	}
	if !hasWithheld(report, "orgs", "dropped 1 private") {
		t.Errorf("dropping a private repository silently would hide that the token sees too much, got %v", report.Warnings)
	}
}

func TestOrgsNoPublicMembershipIsAFloor(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(orgsPath).reply(http.StatusOK, `[]`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Orgs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Orgs) != 0 {
		t.Errorf("organizations = %+v", report.Orgs)
	}
	// Membership is private by default, so an empty list is not "none".
	if !hasNote(report, "orgs", "floor") {
		t.Errorf("an empty membership list must be explained, got %v", report.Warnings)
	}
}

func TestOrgsRepositoryInventoriesOff(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(orgsPath).reply(http.StatusOK, `[{"login":"acme-corp"}]`)
	gh.rest("/orgs/acme-corp").reply(http.StatusOK, orgDetailAcme)
	// No route for /orgs/acme-corp/repos: asking for it fails the test.

	opts := DefaultOptions()
	opts.OrgRepos = false
	task := NewTask(tokenClient(t, gh), "target", opts)
	if err := runCollector(task, Orgs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Orgs) != 1 || report.Orgs[0].RepoCount != 0 {
		t.Errorf("organizations = %+v", report.Orgs)
	}
	if !hasGap(report, "orgs", "OrgRepos is off") {
		t.Errorf("a repository count of 0 that was never measured must be explained, got %v", report.Warnings)
	}
}

func TestOrgsDetailFailureKeepsTheThinRecord(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(orgsPath).reply(http.StatusOK, `[{"login":"acme-corp","description":"thin list description"}]`)
	gh.rest("/orgs/acme-corp").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest("/orgs/acme-corp/repos").reply(http.StatusOK, toJSON(t, []any{repoFixture("acme-corp/platform", nil)}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Orgs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Orgs) != 1 || report.Orgs[0].Login != "acme-corp" || report.Orgs[0].Description != "thin list description" {
		t.Fatalf("the membership itself was listed and must survive a failed detail call: %+v", report.Orgs)
	}
	if report.Orgs[0].RepoCount != 1 {
		t.Errorf("RepoCount = %d, want 1: the repository listing still worked", report.Orgs[0].RepoCount)
	}
	if !hasGap(report, "orgs", "org detail unavailable for acme-corp") {
		t.Errorf("missing name, blog and email must be explained, got %v", report.Warnings)
	}
}

func TestOrgsRepositoryListingFailureIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(orgsPath).reply(http.StatusOK, `[{"login":"acme-corp"}]`)
	gh.rest("/orgs/acme-corp").reply(http.StatusOK, orgDetailAcme)
	gh.rest("/orgs/acme-corp/repos").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Orgs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Orgs) != 1 || report.Orgs[0].Name != "Acme Corporation" {
		t.Fatalf("the organization must survive a failed repository listing: %+v", report.Orgs)
	}
	if !hasGap(report, "orgs", "org repo listing incomplete for acme-corp") {
		t.Errorf("a repository count of 0 that was never measured must be explained, got %v", report.Warnings)
	}
}

func TestOrgsFailedListing(t *testing.T) {
	cases := map[string]struct {
		status int
		header http.Header
	}{
		"server error": {status: http.StatusInternalServerError},
		"forbidden":    {status: http.StatusForbidden, header: spentAllowance()},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(orgsPath).replyWith(tc.status, tc.header, `{"message":"no"}`)

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			task.SetProfile(model.Profile{Login: "target"})
			task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})

			_ = runCollector(task, Orgs{})
			report := task.Report()

			if len(gapsOf(report, "orgs")) == 0 {
				t.Error("the membership listing failed and nothing in report.Warnings records it: no organizations would read as a measured answer")
			}
			if hasWarning(report, "orgs", "no public organization memberships") {
				t.Error("a failed listing was reported as an empty one")
			}
			if report.Profile == nil || len(report.Repos) != 1 {
				t.Error("what earlier collectors recorded was lost")
			}
		})
	}
}

// TestOrgsOneForbiddenOrganizationDoesNotStopTheRest uses the 403 GitHub
// gives for an organization that enforces SAML single sign on when the token
// was not authorised for it. It is an answer about one resource, not a rate
// limit: the response says thousands of requests remain.
func TestOrgsOneForbiddenOrganizationDoesNotStopTheRest(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(orgsPath).reply(http.StatusOK, `[{"login":"acme-corp"},{"login":"example-org"}]`)
	gh.rest("/orgs/acme-corp").replyWith(http.StatusForbidden, http.Header{
		"X-RateLimit-Remaining": {"4987"},
		"X-RateLimit-Reset":     {strconv.FormatInt(time.Now().Add(40*time.Minute).Unix(), 10)},
	}, `{"message":"Resource protected by organization SAML enforcement. You must grant your OAuth token access to this organization."}`)
	gh.rest("/orgs/acme-corp/repos").reply(http.StatusOK, `[]`)
	gh.rest("/orgs/example-org").reply(http.StatusOK, `{"login":"example-org","name":"Example Organization","public_repos":1}`)
	gh.rest("/orgs/example-org/repos").reply(http.StatusOK, toJSON(t, []any{repoFixture("example-org/tools", nil)}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Orgs{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Orgs) != 2 {
		t.Fatalf("organizations = %+v, want both", report.Orgs)
	}
	if !hasGap(report, "orgs", "org detail unavailable for acme-corp") {
		t.Errorf("the refused organization must be recorded, got %v", report.Warnings)
	}
	if len(gh.requestsTo("/orgs/example-org")) == 0 {
		t.Error("the second organization was never asked for: one refusal closed the whole core allowance")
	}
	if got := repoNames(report); !reflect.DeepEqual(got, []string{"example-org/tools"}) {
		t.Errorf("inventory = %v, want the second organization's repository", got)
	}
	for _, w := range warningsOf(report, "orgs") {
		if strings.Contains(w, "example-org") {
			t.Errorf("the second organization failed too: %s", w)
		}
	}
}
