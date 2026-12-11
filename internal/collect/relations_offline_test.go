package collect

import (
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// The relations collector reads more of GitHub than any other collector and
// presents every number it produces as measured. relations_test.go covers the
// scoring arithmetic. This file runs the collector whole against the fake, one
// signal at a time and then all of them together.
//
// Fifteen of these tests were first written against behaviour the collector
// did not have, and failed. The collector was fixed to pass them.

const (
	relFollowingPath = "/users/target/following"
	relFollowersPath = "/users/target/followers"
	relThreadPath    = "/search/issues"
	relAuthorPath    = "/search/commits"

	// The two GraphQL queries the collector sends are told apart by a field
	// only one of them asks for.
	relReviewField = "pullRequestReviewContributions"
	relNameField   = "repositoryOwner"

	// What GitHub answers, with a 403, for the contributors of a repository
	// whose history is too long to count. It is a refusal and carries no rate
	// limit header.
	relRefusal = `{"message":"The history or contributor list is too large to list contributors for this repository via the API.","status":"403"}`

	relNoReviews = `{"data":{"user":{"contributionsCollection":{"pullRequestReviewContributions":{"totalCount":0,"nodes":[]}}}}}`
	relNoThreads = `{"total_count":0,"incomplete_results":false,"items":[]}`
)

func relMembersPath(org string) string       { return "/orgs/" + org + "/public_members" }
func relContributorsPath(repo string) string { return "/repos/" + repo + "/contributors" }
func relStargazersPath(repo string) string   { return "/repos/" + repo + "/stargazers" }

// relQuiet answers the requests every scan with a token makes (both follow
// lists, a review query for each year, the comment search and the display
// names) with "nothing there", so a test only scripts the signal it is about.
//
// Call it last. Among routes that match a request equally well the earliest
// registered wins, so whatever the test registered before keeps its answer.
// Member, contributor and stargazer lists and the commit search are left out
// on purpose: a test whose fixtures cause one of those has to script it, and
// an unexpected one still fails the test.
func relQuiet(gh *fakeGitHub) {
	gh.rest(relFollowingPath).reply(http.StatusOK, `[]`)
	gh.rest(relFollowersPath).reply(http.StatusOK, `[]`)
	gh.rest(relThreadPath).reply(http.StatusOK, relNoThreads)
	gh.graphql(relReviewField).reply(http.StatusOK, relNoReviews)
	gh.graphql(relNameField).reply(http.StatusOK, `{"data":{}}`)
}

// relTyped is one entry of a follower, member, stargazer or contributor list,
// cut down to the fields the collector reads.
func relTyped(login, kind string) map[string]any {
	return map[string]any{
		"login":         login,
		"type":          kind,
		"avatar_url":    "https://avatars.example/" + login,
		"contributions": 1,
	}
}

func relPeople(logins ...string) []any {
	out := make([]any, 0, len(logins))
	for _, login := range logins {
		out = append(out, relTyped(login, "User"))
	}
	return out
}

// relNumbered is n accounts named prefix-000 and up. The zero padding keeps
// their alphabetical order, which is the tie break of the ranking, the same as
// their numerical one.
func relNumbered(prefix string, n int) []any {
	out := make([]any, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, relTyped(fmt.Sprintf("%s-%03d", prefix, i), "User"))
	}
	return out
}

func relOK(body string) fakeReply { return fakeReply{Status: http.StatusOK, Body: body} }

// relReview is one review the target gave. An empty author is a pull request
// whose author no longer exists, which GraphQL reports as null.
func relReview(author, repo string, private bool) map[string]any {
	pr := map[string]any{
		"author":     nil,
		"repository": map[string]any{"nameWithOwner": repo, "isPrivate": private},
	}
	if author != "" {
		pr["author"] = map[string]any{"login": author}
	}
	return map[string]any{"pullRequest": pr}
}

// relReviewData is the data half of one year's answer.
func relReviewData(total int, nodes ...map[string]any) map[string]any {
	list := make([]any, 0, len(nodes))
	for _, n := range nodes {
		list = append(list, n)
	}
	return map[string]any{"user": map[string]any{"contributionsCollection": map[string]any{
		relReviewField: map[string]any{"totalCount": total, "nodes": list},
	}}}
}

func relReviewBody(t testing.TB, total int, nodes ...map[string]any) string {
	return toJSON(t, map[string]any{"data": relReviewData(total, nodes...)})
}

// relThread is one hit of the issue search: a thread, by who opened it.
func relThread(repo, opener, kind string) map[string]any {
	hit := map[string]any{"repository_url": "https://api.github.com/repos/" + repo, "user": nil}
	if opener != "" {
		hit["user"] = map[string]any{"login": opener, "type": kind}
	}
	return hit
}

func relThreadSearch(t testing.TB, total int, hits ...map[string]any) string {
	list := make([]any, 0, len(hits))
	for _, h := range hits {
		list = append(list, h)
	}
	return toJSON(t, map[string]any{"total_count": total, "incomplete_results": false, "items": list})
}

// relAttributed is the commit search answering which account GitHub
// attributes commits from an address to. An empty login is a commit it
// attributes to nobody.
func relAttributed(t testing.TB, login string) string {
	var author any
	if login != "" {
		author = map[string]any{"login": login, "type": "User"}
	}
	return toJSON(t, map[string]any{"total_count": 1, "items": []any{map[string]any{"author": author}}})
}

// relCoAuthored is one commit of the target's carrying Co-authored-by
// trailers, the way the commits collector leaves it in the report.
func relCoAuthored(repo string, trailers ...string) model.Commit {
	return model.Commit{Repo: repo, CoAuthors: trailers}
}

// relScan runs the collector and holds every record it produced to what a
// record promises, whatever the test is about.
func relScan(t *testing.T, task *Task) model.Report {
	t.Helper()
	if err := runCollector(task, Relations{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	relCheckRecords(t, task.Target, report)
	return report
}

// relCheckRecords asserts what holds for every ranking: the score of a record
// can be recomputed from the signals published on it, the list is in rank
// order with the login as the tie break, the target is not in it, and the
// confidence follows from the kind of evidence. A relationship built only on
// stars, a one way follow, a shared organization or being named is a lead and
// is marked inferred. Shared code, a review, a comment or a mutual follow is
// an interaction somebody observed, and is marked verified.
func relCheckRecords(t *testing.T, target string, report model.Report) {
	t.Helper()
	observed := map[string]bool{
		"co_author": true, "co_contributor": true, "pr_into_their_repo": true,
		"reviewed_their_pr": true, "commented_on_their_thread": true, "mutual_follow": true,
	}
	for i, rel := range report.Relations {
		if strings.EqualFold(strings.TrimSpace(rel.Login), target) {
			t.Errorf("the target is ranked against itself: %+v", rel)
		}
		if rel.Rank != i+1 {
			t.Errorf("%s has rank %d at position %d", rel.Login, rel.Rank, i+1)
		}
		sum, direct := 0.0, false
		for _, s := range rel.Signals {
			if s.Count <= 0 || s.Score != float64(s.Count)*s.Weight {
				t.Errorf("%s: signal %+v does not multiply out", rel.Login, s)
			}
			sum += s.Score
			direct = direct || observed[s.Kind]
		}
		if sum != rel.Score || rel.Score <= 0 {
			t.Errorf("%s: score %v is not the sum of its signals (%v)", rel.Login, rel.Score, sum)
		}
		if rel.Band != rel.Strength() {
			t.Errorf("%s: strength %q disagrees with the score %v", rel.Login, rel.Band, rel.Score)
		}
		if rel.Mutual != (rel.Follows && rel.FollowedBy) {
			t.Errorf("%s: mutual=%v with follows=%v and followed_by=%v", rel.Login, rel.Mutual, rel.Follows, rel.FollowedBy)
		}
		want := model.Inferred
		// Named in commit trailers and connected in no other way is a lead:
		// that is how a tool that signs commits appears, and the data cannot
		// tell it from a person.
		trailersOnly := len(rel.Signals) == 1 && rel.Signals[0].Kind == "co_author"
		if direct && !trailersOnly {
			want = model.Verified
		}
		if rel.Prov.Confidence != want || rel.Prov.Source != "relations" {
			t.Errorf("%s: recorded as %q from %q with signals %v, want %q", rel.Login, rel.Prov.Confidence, rel.Prov.Source, relSignals(rel), want)
		}
		if i == 0 {
			if rel.Normalized != 100 {
				t.Errorf("the strongest relationship normalises to %v, want 100", rel.Normalized)
			}
			continue
		}
		prev := report.Relations[i-1]
		if prev.Score < rel.Score || (prev.Score == rel.Score && strings.ToLower(prev.Login) >= strings.ToLower(rel.Login)) {
			t.Errorf("%s (%v) is listed before %s (%v)", prev.Login, prev.Score, rel.Login, rel.Score)
		}
	}
}

func relRanked(report model.Report) map[string]model.Relation {
	out := make(map[string]model.Relation, len(report.Relations))
	for _, rel := range report.Relations {
		out[rel.Login] = rel
	}
	return out
}

// relOrder is the ranking as logins, strongest first.
func relOrder(report model.Report) []string {
	out := make([]string, 0, len(report.Relations))
	for _, rel := range report.Relations {
		out = append(out, rel.Login)
	}
	return out
}

// relSignals is every signal on a record as "kind=count". A test states the
// whole list, so a signal that should not be there fails it as surely as a
// missing one. The kinds are spelled out in the tests because they are part
// of the report format.
func relSignals(rel model.Relation) []string {
	out := make([]string, 0, len(rel.Signals))
	for _, s := range rel.Signals {
		out = append(out, s.Kind+"="+strconv.Itoa(s.Count))
	}
	return out
}

// relWant asserts one ranked account: all of its signals and its confidence.
func relWant(t *testing.T, report model.Report, login string, conf model.Confidence, signals ...string) model.Relation {
	t.Helper()
	rel, ok := relRanked(report)[login]
	if !ok {
		t.Fatalf("%s is not ranked, the ranking is %v", login, relOrder(report))
	}
	if got := relSignals(rel); !reflect.DeepEqual(got, signals) {
		t.Errorf("%s: signals = %v, want %v", login, got, signals)
	}
	if rel.Prov.Confidence != conf {
		t.Errorf("%s: recorded as %q, want %q", login, rel.Prov.Confidence, conf)
	}
	return rel
}

// relGapMentions reports whether the collector left a gap containing any of
// the words, in any case. The tests about a gap that does not exist yet use
// it, since nobody has chosen its wording.
func relGapMentions(report model.Report, words ...string) bool {
	for _, gap := range gapsOf(report, "relations") {
		for _, w := range words {
			if strings.Contains(strings.ToLower(gap), strings.ToLower(w)) {
				return true
			}
		}
	}
	return false
}

// relAsked counts the requests made, by path.
func relAsked(gh *fakeGitHub) map[string]int {
	out := make(map[string]int)
	for _, r := range gh.requests() {
		out[r.URL.Path]++
	}
	return out
}

// relQueries returns the text of every GraphQL query that asked for field.
func relQueries(gh *fakeGitHub, field string) []string {
	var out []string
	for _, r := range gh.requestsTo("/graphql") {
		if strings.Contains(r.GraphQL, field) {
			out = append(out, r.GraphQL)
		}
	}
	return out
}

// 1. The follow graph.

func TestRelationsFollowGraph(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relFollowingPath).reply(http.StatusOK, toJSON(t, relPeople("a-friend", "octocat")))
	gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, []any{
		relTyped("a-friend", "User"), relTyped("d-fan", "User"), relTyped("acme-corp", "Organization"),
	}))
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	report := relScan(t, task)

	// Three accounts score the same. They are listed by login.
	if got, want := relOrder(report), []string{"a-friend", "acme-corp", "d-fan", "octocat"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v", got, want)
	}
	// Both sides opted in: one signal for the pair, not one for each direction.
	friend := relWant(t, report, "a-friend", model.Verified, "mutual_follow=1")
	if !friend.Mutual || !friend.Follows || !friend.FollowedBy || friend.Score != 10 || friend.Band != "weak" {
		t.Errorf("mutual follow = %+v", friend)
	}
	if friend.Type != "User" || friend.AvatarURL != "https://avatars.example/a-friend" {
		t.Errorf("the account's type and picture were not kept: %+v", friend)
	}
	followed := relWant(t, report, "octocat", model.Inferred, "target_follows_them=1")
	if followed.Mutual || !followed.Follows || followed.FollowedBy || followed.Score != 3 || followed.Band != "peripheral" {
		t.Errorf("one way follow = %+v", followed)
	}
	fan := relWant(t, report, "d-fan", model.Inferred, "they_follow_target=1")
	if fan.Mutual || fan.Follows || !fan.FollowedBy || fan.Score != 3 {
		t.Errorf("follower = %+v", fan)
	}
	if got := relRanked(report)["acme-corp"].Type; got != "Organization" {
		t.Errorf("an organization that follows the target is typed %q", got)
	}

	for _, path := range []string{relFollowingPath, relFollowersPath} {
		reqs := gh.requestsTo(path)
		if len(reqs) != 1 || reqs[0].param("per_page") != "100" {
			t.Errorf("%s: %d request(s), want one page of 100", path, len(reqs))
		}
	}
	for label, want := range map[string]int{"Related accounts ranked": 4, "Mutual follows": 1, "Direct co-authors": 0} {
		if s, ok := statOf(report, label); !ok || s.Value != want || s.Collector != "relations" {
			t.Errorf("%s = %+v, want %d", label, s, want)
		}
	}
	if gaps := gapsOf(report, "relations"); len(gaps) != 0 {
		t.Errorf("a scan in which everything answered left gaps: %v", gaps)
	}
}

// TestRelationsFollowerPageCap: the cap is a gap only when it is what stopped
// the read. That cannot be told from the rows, a list that ends exactly on a
// full page looks the same, so it is read from GitHub offering another page.
func TestRelationsFollowerPageCap(t *testing.T) {
	const pageTwo = "https://api.github.com/users/target/followers?per_page=100&page=2"

	t.Run("GitHub offers another page", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest(relFollowersPath).replyWith(http.StatusOK, linkNext(pageTwo), toJSON(t, relNumbered("fan", 100)))
		relQuiet(gh)
		opts := DefaultOptions()
		opts.FollowPages = 1
		report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))

		if len(report.Relations) != 100 {
			t.Fatalf("%d accounts ranked, want the one page read", len(report.Relations))
		}
		if !hasGap(report, "relations", "follower list truncated at 100 accounts") {
			t.Errorf("the cap stopped the read and nothing says so: %v", report.Warnings)
		}
		if n := len(gh.requestsTo(relFollowersPath)); n != 1 {
			t.Errorf("%d pages read past a cap of 1", n)
		}
	})

	t.Run("a full last page is not a cap", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, relNumbered("fan", 100)))
		relQuiet(gh)
		opts := DefaultOptions()
		opts.FollowPages = 1
		report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))

		if hasWarning(report, "relations", "truncated") {
			t.Errorf("a list that ended on a full page is reported as cut short: %v", report.Warnings)
		}
	})

	t.Run("every page inside the cap is read", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest(relFollowersPath).where("page", "2").reply(http.StatusOK, toJSON(t, relNumbered("late", 30)))
		gh.rest(relFollowersPath).replyWith(http.StatusOK, linkNext(pageTwo), toJSON(t, relNumbered("fan", 100)))
		relQuiet(gh)
		opts := DefaultOptions()
		opts.FollowPages = 2
		report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))

		if len(report.Relations) != 130 || hasWarning(report, "relations", "truncated") {
			t.Errorf("%d accounts ranked, want all 130 and no word of a cap: %v", len(report.Relations), report.Warnings)
		}
	})

	t.Run("zero means ten pages", func(t *testing.T) {
		gh := newFakeGitHub(t)
		// A list with no end: every page holds one account and offers the next.
		gh.rest(relFollowersPath).replyFunc(func(r fakeRequest) fakeReply {
			page := 1
			if p := r.param("page"); p != "" {
				page, _ = strconv.Atoi(p)
			}
			next := fmt.Sprintf("https://api.github.com/users/target/followers?per_page=100&page=%d", page+1)
			return fakeReply{Status: http.StatusOK, Header: linkNext(next), Body: toJSON(t, relPeople(fmt.Sprintf("fan-%03d", page)))}
		})
		relQuiet(gh)
		opts := DefaultOptions()
		opts.FollowPages = 0
		report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))

		if n := len(gh.requestsTo(relFollowersPath)); n != 10 {
			t.Errorf("%d pages read, want the default of 10", n)
		}
		if !hasGap(report, "relations", "follower list truncated at 10 accounts") {
			t.Errorf("the default cap is not recorded: %v", report.Warnings)
		}
	})
}

// TestRelationsFollowingPageCapIsRecorded is the same cap on the other list.
// An account the target follows past the cap is missing from the ranking, and
// a follower past it who is followed back reads as one way and not as mutual.
func TestRelationsFollowingPageCapIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relFollowingPath).replyWith(http.StatusOK,
		linkNext("https://api.github.com/users/target/following?per_page=100&page=2"),
		toJSON(t, relNumbered("followed", 100)))
	relQuiet(gh)
	opts := DefaultOptions()
	opts.FollowPages = 1
	report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))

	if len(report.Relations) != 100 {
		t.Fatalf("%d accounts ranked, want the one page read", len(report.Relations))
	}
	if !relGapMentions(report, "following") {
		t.Errorf("GitHub offered a second page of the following list, the cap stopped the read, and no gap says so: %v", report.Warnings)
	}
}

func TestRelationsFailingFollowList(t *testing.T) {
	cases := map[string]struct {
		failing, working, gap, signal string
	}{
		"following fails": {relFollowingPath, relFollowersPath, "following list failed", "they_follow_target=1"},
		"followers fails": {relFollowersPath, relFollowingPath, "followers list failed", "target_follows_them=1"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(tc.failing).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
			gh.rest(tc.working).reply(http.StatusOK, toJSON(t, relPeople("a-friend")))
			relQuiet(gh)
			report := relScan(t, NewTask(tokenClient(t, gh), "target", DefaultOptions()))

			if !hasGap(report, "relations", tc.gap) {
				t.Errorf("the list failed and no gap records it: %v", report.Warnings)
			}
			// Half a follow graph cannot show a mutual follow, so what the
			// other list gave stays a one way follow.
			relWant(t, report, "a-friend", model.Inferred, tc.signal)
		})
	}
}

// TestRelationsMutualCountNeedsBothLists: with one of the two lists unread no
// pair can be seen to follow each other, so a count of mutual follows is a
// number nobody measured. The other collectors publish no total from a
// listing that never answered.
func TestRelationsMutualCountNeedsBothLists(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relFollowingPath).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, relPeople("a-friend")))
	relQuiet(gh)
	report := relScan(t, NewTask(tokenClient(t, gh), "target", DefaultOptions()))

	if s, ok := statOf(report, "Mutual follows"); ok {
		t.Errorf("Mutual follows = %d was published although the following list never answered", s.Value)
	}
}

// TestRelationsFollowListBreakingOff: the page read before a failure is kept,
// and the list is on record as short. It is not reported as having failed,
// because it did not fail whole.
func TestRelationsFollowListBreakingOff(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relFollowersPath).where("page", "2").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest(relFollowersPath).replyWith(http.StatusOK,
		linkNext("https://api.github.com/users/target/followers?per_page=100&page=2"),
		toJSON(t, relNumbered("fan", 100)))
	relQuiet(gh)
	report := relScan(t, NewTask(tokenClient(t, gh), "target", DefaultOptions()))

	if len(report.Relations) != 100 {
		t.Errorf("%d accounts ranked: the page read before the failure must be kept", len(report.Relations))
	}
	if !hasGap(report, "relations", "the followers list stopped after 100 entries") {
		t.Errorf("a list that broke off must say so: %v", report.Warnings)
	}
	if hasWarning(report, "relations", "followers list failed") {
		t.Errorf("a list that was read in part is reported as not read at all: %v", report.Warnings)
	}
}

// 2. Shared organizations.

func TestRelationsSharedOrganizations(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relMembersPath("acme-corp")).reply(http.StatusOK, toJSON(t, relPeople("a-friend", "target", "b-colleague")))
	gh.rest(relMembersPath("octo-labs")).reply(http.StatusOK, toJSON(t, relPeople("a-friend", "Target")))
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddOrgs(
		model.Org{Login: "acme-corp", Membership: "public"},
		model.Org{Login: "octo-labs", Membership: "public"},
		// Deduced from where the target commits and never listed by GitHub.
		// Its members say nothing about a membership nobody confirmed, so the
		// list is not asked for: no route exists, and a request would fail.
		model.Org{Login: "quiet-org", Membership: "inferred"},
	)
	report := relScan(t, task)

	if got, want := relOrder(report), []string{"a-friend", "b-colleague"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v", got, want)
	}
	// Belonging to the same organization is not an interaction between two
	// accounts, so on its own it stays a lead. Pinned as the code stands.
	friend := relWant(t, report, "a-friend", model.Inferred, "shared_org=2")
	if friend.Score != 8 || !reflect.DeepEqual(friend.SharedOrgs, []string{"acme-corp", "octo-labs"}) {
		t.Errorf("shared organizations = %+v", friend)
	}
	relWant(t, report, "b-colleague", model.Inferred, "shared_org=1")
}

// TestRelationsFailingOrganizationDoesNotStopTheRest: one organization behind
// single sign on, one that errors, and the third is still read.
func TestRelationsFailingOrganizationDoesNotStopTheRest(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relMembersPath("acme-corp")).reply(http.StatusForbidden, `{"message":"Resource protected by organization SAML enforcement. You must grant your OAuth token access to this organization."}`)
	gh.rest(relMembersPath("octo-labs")).reply(http.StatusOK, toJSON(t, relPeople("a-friend")))
	gh.rest(relMembersPath("zeta-org")).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddOrgs(
		model.Org{Login: "acme-corp", Membership: "public"},
		model.Org{Login: "octo-labs", Membership: "public"},
		model.Org{Login: "zeta-org", Membership: "public"},
	)
	report := relScan(t, task)

	for _, org := range []string{"acme-corp", "zeta-org"} {
		if !hasGap(report, "relations", "public members of "+org+" failed") {
			t.Errorf("the members of %s could not be read and no gap records it: %v", org, report.Warnings)
		}
	}
	friend := relWant(t, report, "a-friend", model.Inferred, "shared_org=1")
	if !reflect.DeepEqual(friend.SharedOrgs, []string{"octo-labs"}) {
		t.Errorf("shared organizations = %v", friend.SharedOrgs)
	}
	// A refusal gets the same answer however often it is asked.
	if n := len(gh.requestsTo(relMembersPath("acme-corp"))); n != 1 {
		t.Errorf("a refused member list was asked for %d times", n)
	}
}

// TestRelationsMemberPageCapIsRecorded: the member list of an organization is
// read five pages deep, so past 500 public members the rest are not compared.
func TestRelationsMemberPageCapIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relMembersPath("acme-corp")).replyFunc(func(r fakeRequest) fakeReply {
		page := 1
		if p := r.param("page"); p != "" {
			page, _ = strconv.Atoi(p)
		}
		next := fmt.Sprintf("https://api.github.com/orgs/acme-corp/public_members?per_page=100&page=%d", page+1)
		return fakeReply{Status: http.StatusOK, Header: linkNext(next), Body: toJSON(t, relPeople(fmt.Sprintf("member-%03d", page)))}
	})
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddOrgs(model.Org{Login: "acme-corp", Membership: "public"})
	report := relScan(t, task)

	if n := len(gh.requestsTo(relMembersPath("acme-corp"))); n != 5 {
		t.Fatalf("%d pages of members read, want the cap of 5", n)
	}
	if !relGapMentions(report, "acme-corp") {
		t.Errorf("GitHub offered a sixth page of members, the cap stopped the read, and no gap says so: %v", report.Warnings)
	}
}

// 3. Co-contributors.

func TestRelationsCoContributors(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relContributorsPath("acme-corp/platform")).reply(http.StatusOK, toJSON(t, []any{
		relTyped("target", "User"),
		relTyped("a-friend", "User"),
		relTyped("b-colleague", "User"),
		// A bot is told by its type, and by its login when the type does not say.
		relTyped("ci-helper", "Bot"),
		relTyped("release-bot[bot]", "User"),
	}))
	gh.rest(relContributorsPath("a-friend/side-project")).reply(http.StatusOK, toJSON(t, relPeople("a-friend", "TARGET")))
	gh.rest(relContributorsPath("target/app")).reply(http.StatusOK, toJSON(t, relPeople("target", "a-friend")))
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepoContribs(
		model.RepoContribution{Repo: "acme-corp/platform", Year: 2026, Commits: 9},
		model.RepoContribution{Repo: "a-friend/side-project", Year: 2026, Commits: 3, PRs: 1},
		// Work in a fork is work on a copy. Neither fork has a route, so
		// reading the contributors of one would fail the test.
		model.RepoContribution{Repo: "octo-labs/their-fork", Year: 2026, Commits: 50, IsFork: true},
	)
	task.AddRepos(
		model.Repo{FullName: "target/app", Relation: "owned"},
		model.Repo{FullName: "target/forked", Fork: true, Relation: "owned"},
	)
	report := relScan(t, task)

	if got, want := relOrder(report), []string{"a-friend", "b-colleague"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v: no bot and not the target", got, want)
	}
	friend := relWant(t, report, "a-friend", model.Verified, "co_contributor=3")
	if friend.Score != 15 || !reflect.DeepEqual(friend.SharedRepos, []string{"a-friend/side-project", "acme-corp/platform", "target/app"}) {
		t.Errorf("co-contributor = %+v", friend)
	}
	relWant(t, report, "b-colleague", model.Verified, "co_contributor=1")

	for _, repo := range []string{"acme-corp/platform", "a-friend/side-project", "target/app"} {
		reqs := gh.requestsTo(relContributorsPath(repo))
		if len(reqs) != 1 || reqs[0].param("per_page") != "100" {
			t.Errorf("contributors of %s: %d request(s), want one page of 100", repo, len(reqs))
		}
	}
}

// TestRelationsContributorRepoCap: the repositories the target did most in
// are read first, and the ones the cap left out are counted. The two left out
// have no route, so reading either would fail the test.
func TestRelationsContributorRepoCap(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relContributorsPath("acme-corp/platform")).reply(http.StatusOK, toJSON(t, relPeople("a-friend")))
	gh.rest(relContributorsPath("a-friend/side-project")).reply(http.StatusOK, toJSON(t, relPeople("a-friend")))
	relQuiet(gh)

	opts := DefaultOptions()
	opts.ContributorRepos = 2
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddRepoContribs(
		// Two years of the same repository add up to 5, which puts it ahead
		// of octo-labs/engine. Read a year at a time it would fall behind.
		model.RepoContribution{Repo: "acme-corp/platform", Year: 2025, Commits: 2},
		model.RepoContribution{Repo: "acme-corp/platform", Year: 2026, PRs: 3},
		model.RepoContribution{Repo: "a-friend/side-project", Year: 2026, Commits: 6},
		model.RepoContribution{Repo: "octo-labs/engine", Year: 2026, Commits: 4},
	)
	task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
	report := relScan(t, task)

	if !hasGap(report, "relations", "co-contributor scan capped at 2 repositories, 2 lower ranked repositories were not read") {
		t.Errorf("the cap is not recorded: %v", report.Warnings)
	}
	relWant(t, report, "a-friend", model.Verified, "co_contributor=2")
}

// TestRelationsEmptyRepositoryIsAnEmptyList: for a repository with no commits
// GitHub answers 204 and no body at all. Nobody contributed, which is an
// answer and not a failure.
func TestRelationsEmptyRepositoryIsAnEmptyList(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relContributorsPath("target/empty")).reply(http.StatusNoContent, ``)
	gh.rest(relContributorsPath("target/app")).reply(http.StatusOK, toJSON(t, relPeople("target", "a-friend")))
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(
		model.Repo{FullName: "target/empty", Relation: "owned"},
		model.Repo{FullName: "target/app", Relation: "owned"},
	)
	report := relScan(t, task)

	if hasWarning(report, "relations", "target/empty") {
		t.Errorf("an empty repository is reported as a problem: %v", report.Warnings)
	}
	relWant(t, report, "a-friend", model.Verified, "co_contributor=1")
}

// TestRelationsContributorRefusalDoesNotCloseThePool: GitHub refuses the
// contributor list of a very large repository with a 403. Read as a rate
// limit, that one answer closed the core pool and every later request of the
// scan failed unsent. The stargazers are read after the contributors from the
// same pool, so they show whether it stayed open.
func TestRelationsContributorRefusalDoesNotCloseThePool(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relContributorsPath("target/huge")).reply(http.StatusForbidden, relRefusal)
	gh.rest(relContributorsPath("target/app")).reply(http.StatusOK, toJSON(t, relPeople("target", "a-friend")))
	gh.rest(relContributorsPath("target/lib")).reply(http.StatusOK, toJSON(t, relPeople("target", "a-friend")))
	for _, repo := range []string{"target/huge", "target/app", "target/lib"} {
		gh.rest(relStargazersPath(repo)).reply(http.StatusOK, toJSON(t, relPeople("d-fan")))
	}
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(
		model.Repo{FullName: "target/huge", Stars: 900, Relation: "owned"},
		model.Repo{FullName: "target/app", Stars: 5, Relation: "owned"},
		model.Repo{FullName: "target/lib", Stars: 2, Relation: "owned"},
	)
	report := relScan(t, task)

	if !hasGap(report, "relations", "contributors of target/huge failed") || !hasGap(report, "relations", "too large to list contributors") {
		t.Errorf("the refused list is not recorded with GitHub's reason: %v", report.Warnings)
	}
	if n := len(gh.requestsTo(relContributorsPath("target/huge"))); n != 1 {
		t.Errorf("a refused list was asked for %d times", n)
	}
	relWant(t, report, "a-friend", model.Verified, "co_contributor=2")
	relWant(t, report, "d-fan", model.Inferred, "starred_their_repos=3")
	if n := len(gapsOf(report, "relations")); n != 1 {
		t.Errorf("%d gaps, want the refused list and nothing else: %v", n, gapsOf(report, "relations"))
	}
}

// TestRelationsContributorPageCapIsRecorded: a contributor list is read two
// pages deep, so in a repository with more than 200 contributors the rest are
// never compared with the target.
func TestRelationsContributorPageCapIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relContributorsPath("target/app")).where("page", "2").replyWith(http.StatusOK,
		linkNext("https://api.github.com/repos/target/app/contributors?per_page=100&page=3"),
		toJSON(t, relNumbered("late", 100)))
	gh.rest(relContributorsPath("target/app")).replyWith(http.StatusOK,
		linkNext("https://api.github.com/repos/target/app/contributors?per_page=100&page=2"),
		toJSON(t, relNumbered("dev", 100)))
	relQuiet(gh)

	opts := DefaultOptions()
	opts.RelationTop = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
	report := relScan(t, task)

	if len(report.Relations) != 200 {
		t.Fatalf("%d accounts ranked, want the two pages read", len(report.Relations))
	}
	if !relGapMentions(report, "target/app") {
		t.Errorf("GitHub offered a third page of contributors, the cap stopped the read, and no gap says so: %v", report.Warnings)
	}
}

// TestRelationsCoContributorNeedsTheTargetInTheRepository: the orgs collector
// files every public repository of an organization the target belongs to, and
// the worklist takes all of them. The signal is published as "repositories
// both accounts committed to" and marks the relationship verified, which is
// not true of a repository the report holds no contribution for and whose
// contributor list does not name the target.
func TestRelationsCoContributorNeedsTheTargetInTheRepository(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relMembersPath("acme-corp")).reply(http.StatusOK, `[]`)
	gh.rest(relContributorsPath("acme-corp/never-touched")).reply(http.StatusOK, toJSON(t, relPeople("c-stranger")))
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddOrgs(model.Org{Login: "acme-corp", Membership: "public"})
	task.AddRepos(model.Repo{FullName: "acme-corp/never-touched", Owner: "acme-corp", Name: "never-touched", Relation: "org"})
	report := relScan(t, task)

	if rel, ok := relRanked(report)["c-stranger"]; ok {
		t.Errorf("an account that committed to a repository the target never committed to is ranked with %v, recorded as %q", relSignals(rel), rel.Prov.Confidence)
	}
}

// 4. Pull requests into other people's repositories.

func TestRelationsPullRequestsIntoOtherRepositories(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relMembersPath("acme-corp")).reply(http.StatusOK, `[]`)
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddOrgs(
		model.Org{Login: "acme-corp", Membership: "public"},
		model.Org{Login: "Quiet-Org", Membership: "inferred"},
	)
	task.AddPRs(
		model.PullRequest{Repo: "a-friend/side-project", Number: 1},
		model.PullRequest{Repo: "a-friend/side-project", Number: 2},
		model.PullRequest{Repo: "A-Friend/other", Number: 3},
		// Its own repositories, however the owner is spelled.
		model.PullRequest{Repo: "target/app", Number: 4},
		model.PullRequest{Repo: "Target/app", Number: 5},
		// An owner known to be an organization is not a person to relate to.
		model.PullRequest{Repo: "acme-corp/platform", Number: 6},
		model.PullRequest{Repo: "quiet-org/thing", Number: 7},
		model.PullRequest{Repo: "no-owner", Number: 8},
	)
	report := relScan(t, task)

	if got, want := relOrder(report), []string{"a-friend"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v", got, want)
	}
	friend := relWant(t, report, "a-friend", model.Verified, "pr_into_their_repo=3")
	if friend.Score != 18 || !reflect.DeepEqual(friend.SharedRepos, []string{"A-Friend/other", "a-friend/side-project"}) {
		t.Errorf("pull requests into their repositories = %+v", friend)
	}
	// The pull requests are already in the report. Nothing is asked about them.
	for path := range relAsked(gh) {
		switch path {
		case relFollowingPath, relFollowersPath, relMembersPath("acme-corp"), relThreadPath, "/graphql":
		default:
			t.Errorf("a request was made to %s", path)
		}
	}
}

// 5. Co-authors.

// TestRelationsCoAuthorPrivacyAddressNeedsNoRequest: a GitHub privacy address
// carries the login, so the trailer is resolved from its text alone.
func TestRelationsCoAuthorPrivacyAddressNeedsNoRequest(t *testing.T) {
	gh := newFakeGitHub(t)
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetCommits([]model.Commit{
		relCoAuthored("acme-corp/platform", "A Friend <12345+a-friend@users.noreply.github.com>"),
		relCoAuthored("target/app", "a-friend@users.noreply.github.com", "Me <1+Target@users.noreply.github.com>"),
		relCoAuthored("target/app", "A Friend <12345+A-FRIEND@USERS.NOREPLY.GITHUB.COM>"),
	})
	report := relScan(t, task)

	if got, want := relOrder(report), []string{"a-friend"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v: one account however its address is cased, and not the target", got, want)
	}
	friend := relWant(t, report, "a-friend", model.Inferred, "co_author=3")
	if friend.Score != 36 || friend.Band != "moderate" || !reflect.DeepEqual(friend.SharedRepos, []string{"acme-corp/platform", "target/app"}) {
		t.Errorf("co-author = %+v", friend)
	}
	if n := len(gh.requestsTo(relAuthorPath)); n != 0 {
		t.Errorf("%d search request(s) spent on addresses that name their account", n)
	}
	if s, _ := statOf(report, "Direct co-authors"); s.Value != 1 {
		t.Errorf("Direct co-authors = %d, want 1", s.Value)
	}
}

// TestRelationsCoAuthorAddressIsLookedUp: an ordinary address is resolved by
// asking which account GitHub attributes public commits from it to.
func TestRelationsCoAuthorAddressIsLookedUp(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relAuthorPath).whereContains("q", "co.worker@example.com").reply(http.StatusOK, relAttributed(t, "b-colleague"))
	gh.rest(relAuthorPath).reply(http.StatusOK, `{"total_count":0,"items":[]}`)
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetCommits([]model.Commit{
		relCoAuthored("acme-corp/platform", "Co Worker <co.worker@example.com>"),
		relCoAuthored("acme-corp/platform", "Co Worker <Co.Worker@Example.com>"),
		relCoAuthored("target/app", "Co Worker <co.worker@example.com>", "No Account <nobody@example.org>"),
	})
	report := relScan(t, task)

	colleague := relWant(t, report, "b-colleague", model.Inferred, "co_author=3")
	if !reflect.DeepEqual(colleague.SharedRepos, []string{"acme-corp/platform", "target/app"}) {
		t.Errorf("shared repositories = %v", colleague.SharedRepos)
	}
	if len(report.Relations) != 1 {
		t.Errorf("ranking = %v, want the one resolved account", relOrder(report))
	}
	if !hasGap(report, "relations", "1 co-authored commit(s) name a co-author by an address that could not be tied to an account") {
		t.Errorf("the unresolved co-author is not counted: %v", report.Warnings)
	}

	reqs := gh.requestsTo(relAuthorPath)
	if len(reqs) != 2 {
		t.Fatalf("%d lookups, want one for each distinct address", len(reqs))
	}
	// The address seen most often goes first, and is:public keeps a token
	// that can read private repositories from answering out of them.
	wantQ := []string{"author-email:co.worker@example.com is:public", "author-email:nobody@example.org is:public"}
	for i, r := range reqs {
		if r.param("q") != wantQ[i] || r.param("per_page") != "1" {
			t.Errorf("lookup %d asked %q", i+1, r.URL.RawQuery)
		}
	}
	// The addresses belong to other people. Neither the ranking nor a gap
	// may repeat them.
	if said := toJSON(t, report.Relations) + toJSON(t, report.Warnings); strings.Contains(said, "@example") {
		t.Errorf("a co-author's address was written out: %s", said)
	}
}

// TestRelationsCoAuthorLookupCap: each lookup is a search request, so only
// the most frequent addresses are asked about. The third and fourth have no
// route, so a lookup past the cap would fail the test.
func TestRelationsCoAuthorLookupCap(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relAuthorPath).whereContains("q", "first@example.com").reply(http.StatusOK, relAttributed(t, "b-colleague"))
	gh.rest(relAuthorPath).whereContains("q", "second@example.com").reply(http.StatusOK, `{"total_count":0,"items":[]}`)
	relQuiet(gh)

	opts := DefaultOptions()
	opts.CoAuthorLookups = 2
	task := NewTask(tokenClient(t, gh), "target", opts)
	var commits []model.Commit
	for addr, n := range map[string]int{"first@example.com": 3, "second@example.com": 2, "third@example.com": 1, "fourth@example.com": 1} {
		for i := 0; i < n; i++ {
			commits = append(commits, relCoAuthored("target/app", "Someone <"+addr+">"))
		}
	}
	task.SetCommits(commits)
	report := relScan(t, task)

	relWant(t, report, "b-colleague", model.Inferred, "co_author=3")
	reqs := gh.requestsTo(relAuthorPath)
	if len(reqs) != 2 || !strings.Contains(reqs[0].param("q"), "first@") || !strings.Contains(reqs[1].param("q"), "second@") {
		t.Fatalf("%d lookups, want the two most frequent addresses in order", len(reqs))
	}
	// Two commits whose address matched nobody, and two never asked about.
	if !hasGap(report, "relations", "4 co-authored commit(s) name a co-author by an address that could not be tied to an account") {
		t.Errorf("what the cap left unresolved is not counted: %v", report.Warnings)
	}
}

// TestRelationsCoAuthorPlaceholdersAreNotCredited: GitHub attributes a commit
// it cannot tie to a person to one of a few stand in accounts. None of them
// wrote anything with the target.
func TestRelationsCoAuthorPlaceholdersAreNotCredited(t *testing.T) {
	answers := map[string]string{
		"flow@example.com":    "web-flow",
		"invalid@example.com": "invalid-email-address",
		"ghost@example.com":   "Ghost",
		"bot@example.com":     "release-bot[bot]",
		"nobody@example.com":  "", // a commit GitHub attributes to no account
		"odd@example.com":     "odd--login",
		"own@example.com":     "Target", // the target's own second address
		"real@example.com":    "a-friend",
	}
	gh := newFakeGitHub(t)
	var commits []model.Commit
	for addr, login := range answers {
		gh.rest(relAuthorPath).whereContains("q", "author-email:"+addr+" ").reply(http.StatusOK, relAttributed(t, login))
		commits = append(commits, relCoAuthored("target/app", "Someone <"+addr+">"))
	}
	relQuiet(gh)

	opts := DefaultOptions()
	opts.CoAuthorLookups = len(answers)
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.SetCommits(commits)
	report := relScan(t, task)

	if got, want := relOrder(report), []string{"a-friend"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v", got, want)
	}
	relWant(t, report, "a-friend", model.Inferred, "co_author=1")
	// Five of the eight are unresolved. The target's own address is not a
	// missing collaborator, so it is not among them, and the app is not
	// unresolved at all: GitHub says what it is, and it is counted as a tool.
	if !hasGap(report, "relations", "5 co-authored commit(s) name a co-author by an address that could not be tied to an account") {
		t.Errorf("the unresolved co-authors are not counted: %v", gapsOf(report, "relations"))
	}
	if s, ok := statOf(report, "Commits co-signed by a tool"); !ok || s.Text != "release-bot[bot]" || s.Value != 1 {
		t.Errorf("the app that co-signed a commit is not counted as a tool: %+v (found %v)", s, ok)
	}
}

// TestRelationsCoAuthorPrivacyAddressOfAPlaceholder: the same stand in
// accounts, named by a privacy address in the trailer itself. The lookup path
// refuses them and this path has to as well, since a co-author is the
// heaviest signal in the ranking.
func TestRelationsCoAuthorPrivacyAddressOfAPlaceholder(t *testing.T) {
	gh := newFakeGitHub(t)
	relQuiet(gh)
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetCommits([]model.Commit{
		relCoAuthored("target/app", "GitHub <1+web-flow@users.noreply.github.com>"),
		relCoAuthored("target/app", "Deleted <ghost@users.noreply.github.com>"),
		relCoAuthored("target/app", "Unknown <invalid-email-address@users.noreply.github.com>"),
	})
	report := relScan(t, task)

	if len(report.Relations) != 0 {
		t.Errorf("placeholder accounts are ranked as co-authors: %v", relOrder(report))
	}
}

// TestRelationsCoAuthorUnusableAddressIsCounted: a trailer whose address is
// neither a privacy address nor safe to put into a search cannot be resolved.
// That is one more collaborator missing from the ranking, like an address the
// search matched to nobody.
func TestRelationsCoAuthorUnusableAddressIsCounted(t *testing.T) {
	gh := newFakeGitHub(t)
	relQuiet(gh)
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetCommits([]model.Commit{
		relCoAuthored("target/app", "Local Dev <dev@localhost>"),
		relCoAuthored("target/app", "Local Dev <dev@localhost>"),
	})
	report := relScan(t, task)

	if !relGapMentions(report, "co-author") {
		t.Errorf("two commits name a co-author who could not be resolved and no gap counts them: %v", report.Warnings)
	}
}

// TestRelationsCoAuthorCountsCommitsNotTrailers: a squashed pull request names
// a contributor once for every identity they committed under, so one commit
// can carry two trailers for the same account. The signal is published as
// "commits co-authored with the target" at the heaviest weight in the ranking.
func TestRelationsCoAuthorCountsCommitsNotTrailers(t *testing.T) {
	gh := newFakeGitHub(t)
	relQuiet(gh)
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetCommits([]model.Commit{relCoAuthored("target/app",
		"A Friend <1+a-friend@users.noreply.github.com>",
		"a friend <a-friend@users.noreply.github.com>",
	)})
	report := relScan(t, task)

	relWant(t, report, "a-friend", model.Inferred, "co_author=1")
}

// TestRelationsCoAuthorFailedLookupIsCounted: a lookup that errors leaves its
// co-author unresolved like one that matched nobody, and the next address is
// still asked about.
func TestRelationsCoAuthorFailedLookupIsCounted(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relAuthorPath).whereContains("q", "first@example.com").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest(relAuthorPath).whereContains("q", "second@example.com").reply(http.StatusOK, relAttributed(t, "b-colleague"))
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetCommits([]model.Commit{
		relCoAuthored("target/app", "Someone <first@example.com>"),
		relCoAuthored("target/app", "Someone <first@example.com>"),
		relCoAuthored("target/app", "Someone <second@example.com>"),
	})
	report := relScan(t, task)

	relWant(t, report, "b-colleague", model.Inferred, "co_author=1")
	// A lookup that failed is said to have failed. It used to be folded
	// into "could not be tied to an account", which is a different finding.
	if !hasGap(report, "relations", "the lookup of a co-author's account failed for 2 co-authored commit(s)") {
		t.Errorf("the co-author whose lookup failed is not counted: %v", gapsOf(report, "relations"))
	}
	if hasGap(report, "relations", "could not be tied to an account") {
		t.Errorf("a failed lookup is reported as an address with no account behind it: %v", gapsOf(report, "relations"))
	}
}

// TestRelationsCoAuthorSpentSearchAllowance: once GitHub says the search
// allowance is gone, the remaining addresses are counted and not asked
// about, and the comment search that shares the pool says it could not run.
func TestRelationsCoAuthorSpentSearchAllowance(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relAuthorPath).replyWith(http.StatusForbidden, spentAllowance(), `{"message":"API rate limit exceeded for user ID 1."}`)
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetCommits([]model.Commit{
		relCoAuthored("target/app", "Someone <first@example.com>"),
		relCoAuthored("target/app", "Someone <second@example.com>"),
		relCoAuthored("target/app", "Someone <third@example.com>"),
	})
	report := relScan(t, task)

	if n := len(gh.requestsTo(relAuthorPath)); n != 1 {
		t.Errorf("%d lookups sent after the allowance was spent, want the one that found out", n)
	}
	// Three in all: the lookup that found the allowance spent, and the two
	// that were then never made.
	if !hasGap(report, "relations", "the lookup of a co-author's account failed for 1 co-authored commit(s)") ||
		!hasGap(report, "relations", "2 co-authored commit(s) name a co-author by an address that could not be tied to an account") {
		t.Errorf("the co-authors left unresolved are not counted: %v", gapsOf(report, "relations"))
	}
	if !hasGap(report, "relations", "threads the account commented on could not be read") {
		t.Errorf("the comment search could not run and no gap records it: %v", gapsOf(report, "relations"))
	}
	if n := len(gh.requestsTo(relThreadPath)); n != 0 {
		t.Errorf("%d search request(s) sent into a closed pool", n)
	}
}

// 6. Stargazers, and the stars the target gave.

func TestRelationsStargazers(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relStargazersPath("target/app")).reply(http.StatusOK, toJSON(t, relPeople("d-fan", "a-friend", "target")))
	gh.rest(relStargazersPath("target/lib")).reply(http.StatusOK, toJSON(t, relPeople("d-fan")))
	for _, repo := range []string{"target/app", "target/lib", "target/unstarred", "acme-corp/platform"} {
		gh.rest(relContributorsPath(repo)).reply(http.StatusOK, `[]`)
	}
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	// Only target/app and target/lib have a stargazer route: a repository
	// nobody starred, a fork and somebody else's repository are not asked.
	task.AddRepos(
		model.Repo{FullName: "target/app", Stars: 5, Relation: "owned"},
		model.Repo{FullName: "target/lib", Stars: 2, Relation: "owned"},
		model.Repo{FullName: "target/unstarred", Stars: 0, Relation: "owned"},
		model.Repo{FullName: "target/forked", Stars: 9, Fork: true, Relation: "owned"},
		model.Repo{FullName: "acme-corp/platform", Stars: 100, Relation: "org"},
	)
	report := relScan(t, task)

	if got, want := relOrder(report), []string{"d-fan", "a-friend"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v", got, want)
	}
	fan := relWant(t, report, "d-fan", model.Inferred, "starred_their_repos=2")
	if fan.Score != 2 || !reflect.DeepEqual(fan.SharedRepos, []string{"target/app", "target/lib"}) {
		t.Errorf("stargazer = %+v", fan)
	}
	relWant(t, report, "a-friend", model.Inferred, "starred_their_repos=1")
	if reqs := gh.requestsTo(relStargazersPath("target/app")); len(reqs) != 1 || reqs[0].param("per_page") != "100" {
		t.Errorf("stargazers of target/app: %d request(s), want one page of 100", len(reqs))
	}
}

// TestRelationsStargazerPageCap: both repositories fill their one page, and
// only the one GitHub offered more of counts as cut short.
func TestRelationsStargazerPageCap(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relStargazersPath("target/app")).replyWith(http.StatusOK,
		linkNext("https://api.github.com/repos/target/app/stargazers?per_page=100&page=2"),
		toJSON(t, relNumbered("fan", 100)))
	gh.rest(relStargazersPath("target/lib")).reply(http.StatusOK, toJSON(t, relNumbered("fan", 100)))
	for _, repo := range []string{"target/app", "target/lib"} {
		gh.rest(relContributorsPath(repo)).reply(http.StatusOK, `[]`)
	}
	relQuiet(gh)

	opts := DefaultOptions()
	opts.StargazerPages = 1
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddRepos(
		model.Repo{FullName: "target/app", Stars: 900, Relation: "owned"},
		model.Repo{FullName: "target/lib", Stars: 100, Relation: "owned"},
	)
	report := relScan(t, task)

	if !hasGap(report, "relations", "stargazer list hit the page cap on 1 repositories") {
		t.Errorf("the cap is not recorded for the one repository it cut short: %v", gapsOf(report, "relations"))
	}
	if n := len(gh.requestsTo(relStargazersPath("target/app"))); n != 1 {
		t.Errorf("%d pages read past a cap of 1", n)
	}
	relWant(t, report, "fan-000", model.Inferred, "starred_their_repos=2")
}

// TestRelationsUnlistedStargazersAreSaidOnce: GitHub answers "not found" for
// the stargazers of some repositories that exist. That is one fact about the
// account's repositories, and one warning a repository would bury the rest.
func TestRelationsUnlistedStargazersAreSaidOnce(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relStargazersPath("target/app")).reply(http.StatusNotFound, `{"message":"Not Found"}`)
	gh.rest(relStargazersPath("target/lib")).reply(http.StatusNotFound, `{"message":"Not Found"}`)
	gh.rest(relStargazersPath("target/old")).reply(http.StatusForbidden, `{"message":"Repository access blocked"}`)
	gh.rest(relStargazersPath("target/site")).reply(http.StatusOK, toJSON(t, relPeople("d-fan")))
	repos := []string{"target/app", "target/lib", "target/old", "target/site"}
	for _, repo := range repos {
		gh.rest(relContributorsPath(repo)).reply(http.StatusOK, `[]`)
	}
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	for i, repo := range repos {
		task.AddRepos(model.Repo{FullName: repo, Stars: 10 - i, Relation: "owned"})
	}
	report := relScan(t, task)

	gaps := gapsOf(report, "relations")
	if len(gaps) != 1 || !strings.Contains(gaps[0], "would not list who starred 3 of the account's repositories") {
		t.Errorf("gaps = %v, want the three unlisted repositories counted in one", gaps)
	}
	relWant(t, report, "d-fan", model.Inferred, "starred_their_repos=1")
}

// TestRelationsStargazerFailureIsNotARefusal: a list that errors is a failure
// of this scan and is named, unlike a list GitHub declines to serve.
func TestRelationsStargazerFailureIsNotARefusal(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relStargazersPath("target/app")).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest(relStargazersPath("target/lib")).reply(http.StatusOK, toJSON(t, relPeople("d-fan")))
	for _, repo := range []string{"target/app", "target/lib"} {
		gh.rest(relContributorsPath(repo)).reply(http.StatusOK, `[]`)
	}
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(
		model.Repo{FullName: "target/app", Stars: 5, Relation: "owned"},
		model.Repo{FullName: "target/lib", Stars: 2, Relation: "owned"},
	)
	report := relScan(t, task)

	if !hasGap(report, "relations", "stargazers of target/app failed") || hasWarning(report, "relations", "would not list who starred") {
		t.Errorf("gaps = %v, want the failed list named", gapsOf(report, "relations"))
	}
	relWant(t, report, "d-fan", model.Inferred, "starred_their_repos=1")
}

func TestRelationsStargazersTurnedOff(t *testing.T) {
	for name, off := range map[string]func(*Options){
		"no repositories": func(o *Options) { o.StargazerRepos = 0 },
		"no pages":        func(o *Options) { o.StargazerPages = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(relContributorsPath("target/app")).reply(http.StatusOK, `[]`)
			relQuiet(gh)
			opts := DefaultOptions()
			off(&opts)
			task := NewTask(tokenClient(t, gh), "target", opts)
			// No stargazer route: asking anyway would fail the test.
			task.AddRepos(model.Repo{FullName: "target/app", Stars: 5, Relation: "owned"})
			report := relScan(t, task)

			if !hasGap(report, "relations", "who starred this account's repositories was not read in this scan") {
				t.Errorf("a signal that was switched off must say so: %v", report.Warnings)
			}
		})
	}
}

// TestRelationsStargazerRepoCapIsRecorded: only the most starred repositories
// are walked. Whoever starred the others is not counted, and the contributor
// cap right above it in the same function says as much about itself.
func TestRelationsStargazerRepoCapIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relStargazersPath("target/app")).reply(http.StatusOK, toJSON(t, relPeople("d-fan")))
	for _, repo := range []string{"target/app", "target/lib"} {
		gh.rest(relContributorsPath(repo)).reply(http.StatusOK, `[]`)
	}
	relQuiet(gh)

	opts := DefaultOptions()
	opts.StargazerRepos = 1
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddRepos(
		model.Repo{FullName: "target/lib", Stars: 4, Relation: "owned"},
		model.Repo{FullName: "target/app", Stars: 9, Relation: "owned"},
	)
	report := relScan(t, task)

	relWant(t, report, "d-fan", model.Inferred, "starred_their_repos=1")
	if !relGapMentions(report, "stargazer", "starred") {
		t.Errorf("a starred repository was left unread by the cap and no gap says so: %v", report.Warnings)
	}
}

// TestRelationsStarsTheTargetGave: the mirror image of a stargazer, read from
// what the stars collector left in the report.
func TestRelationsStarsTheTargetGave(t *testing.T) {
	gh := newFakeGitHub(t)
	relQuiet(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddOrgs(model.Org{Login: "acme-corp", Membership: "inferred"})
	task.SetStarred([]model.Star{
		{Repo: "a-friend/side-project", Owner: "a-friend"},
		{Repo: "a-friend/other", Owner: "a-friend"},
		{Repo: "acme-corp/platform", Owner: "Acme-Corp"}, // an organization, not a person
		{Repo: "target/app", Owner: "target"},
	})
	report := relScan(t, task)

	if got, want := relOrder(report), []string{"a-friend"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v", got, want)
	}
	friend := relWant(t, report, "a-friend", model.Inferred, "target_starred_their_repos=2")
	if friend.Score != 2 {
		t.Errorf("score = %v, want 2: a star is the cheapest action there is", friend.Score)
	}
}

// 7. Reviews.

func TestRelationsReviews(t *testing.T) {
	year := time.Now().UTC().Year()
	gh := newFakeGitHub(t)
	gh.graphql(relReviewField).replyFunc(func(r fakeRequest) fakeReply {
		from, _ := r.Variables["from"].(string)
		if !strings.HasPrefix(from, strconv.Itoa(year)) {
			return relOK(relReviewBody(t, 1, relReview("octocat", "octo-labs/engine", false)))
		}
		return relOK(relReviewBody(t, 6,
			relReview("octocat", "acme-corp/platform", false),
			relReview("octocat", "octo-labs/engine", false),
			// A review this token can see and an outside observer cannot.
			relReview("a-friend", "acme-corp/unreleased-product", true),
			relReview("Target", "target/app", false),
			relReview("release-bot[bot]", "target/app", false),
			relReview("", "target/app", false),
		))
	})
	relQuiet(gh)

	opts := DefaultOptions()
	opts.ReviewYears = 2
	report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))

	if got, want := relOrder(report), []string{"octocat"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v", got, want)
	}
	// Credited to whoever wrote the pull request, across both years.
	reviewed := relWant(t, report, "octocat", model.Verified, "reviewed_their_pr=3")
	if reviewed.Score != 18 || !reflect.DeepEqual(reviewed.SharedRepos, []string{"acme-corp/platform", "octo-labs/engine"}) {
		t.Errorf("reviews = %+v", reviewed)
	}
	if strings.Contains(reportText(t, report), "unreleased-product") {
		t.Error("the name of a private repository reached the report")
	}

	var asked []string
	for _, r := range gh.requestsTo("/graphql") {
		if !strings.Contains(r.GraphQL, relReviewField) {
			continue
		}
		from, _ := r.Variables["from"].(string)
		to, _ := r.Variables["to"].(string)
		asked = append(asked, from)
		if r.Variables["u"] != "target" {
			t.Errorf("the reviews were asked of %v", r.Variables["u"])
		}
		end, err := time.Parse(time.RFC3339, to)
		if err != nil || len(from) < 4 || end.After(time.Now().UTC().Add(time.Minute)) || !strings.HasPrefix(to, from[:4]) {
			t.Errorf("a year was asked from %q to %q: it has to end inside itself and not in the future", from, to)
		}
	}
	want := []string{fmt.Sprintf("%d-01-01T00:00:00Z", year), fmt.Sprintf("%d-01-01T00:00:00Z", year-1)}
	if !reflect.DeepEqual(asked, want) {
		t.Errorf("years asked from %v, want one query for each of %v", asked, want)
	}
}

// TestRelationsReviewsPastTheFirstHundred: one query reads at most 100
// reviews of a year, and GitHub says how many there were.
func TestRelationsReviewsPastTheFirstHundred(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(relReviewField).reply(http.StatusOK, relReviewBody(t, 140,
		relReview("octocat", "octo-labs/engine", false),
		relReview("octocat", "octo-labs/engine", false),
	))
	relQuiet(gh)

	opts := DefaultOptions()
	opts.ReviewYears = 1
	report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))

	relWant(t, report, "octocat", model.Verified, "reviewed_their_pr=2")
	if !hasGap(report, "relations", "138 review(s) beyond the first 100 of a year were not read") {
		t.Errorf("the unread reviews are not counted: %v", report.Warnings)
	}
}

// TestRelationsReviewsPartialAnswer: data together with an errors array means
// part of the year is missing, typically an organization behind single sign
// on. What arrived is used, and the year is on record as short.
func TestRelationsReviewsPartialAnswer(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(relReviewField).reply(http.StatusOK, toJSON(t, map[string]any{
		"data": relReviewData(1, relReview("octocat", "octo-labs/engine", false)),
		"errors": []any{map[string]any{
			"type": "FORBIDDEN", "message": "Resource protected by organization SAML enforcement.",
		}},
	}))
	relQuiet(gh)

	opts := DefaultOptions()
	opts.ReviewYears = 1
	report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))

	relWant(t, report, "octocat", model.Verified, "reviewed_their_pr=1")
	year := strconv.Itoa(time.Now().UTC().Year())
	if !hasGap(report, "relations", "the reviews given in "+year+" came back only in part") || !hasGap(report, "relations", "SAML enforcement") {
		t.Errorf("a partial answer was taken for a whole one: %v", report.Warnings)
	}
}

func TestRelationsReviewsOneFailingYear(t *testing.T) {
	cases := map[string]fakeReply{
		"GraphQL error":   {Status: http.StatusOK, Body: `{"data":null,"errors":[{"message":"Something went wrong"}]}`},
		"transport error": {Status: http.StatusBadGateway, Body: `<html>Bad Gateway</html>`},
	}
	for name, failure := range cases {
		t.Run(name, func(t *testing.T) {
			year := time.Now().UTC().Year()
			gh := newFakeGitHub(t)
			gh.graphql(relReviewField).replyFunc(func(r fakeRequest) fakeReply {
				if from, _ := r.Variables["from"].(string); strings.HasPrefix(from, strconv.Itoa(year-1)) {
					return failure
				}
				return relOK(relReviewBody(t, 1, relReview("octocat", "octo-labs/engine", false)))
			})
			relQuiet(gh)

			opts := DefaultOptions()
			opts.ReviewYears = 3
			report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))

			if !hasGap(report, "relations", fmt.Sprintf("reviews for %d could not be read", year-1)) {
				t.Errorf("the failed year is not recorded: %v", report.Warnings)
			}
			// The year before the failed one is still asked for and counted.
			relWant(t, report, "octocat", model.Verified, "reviewed_their_pr=2")
		})
	}
}

// TestRelationsReviewsCountPullRequests: asking for changes and then
// approving is two reviews of one pull request, and GitHub returns one row
// for each. The signal is published as "pull requests by this account that
// the target reviewed".
func TestRelationsReviewsCountPullRequests(t *testing.T) {
	review := func(number int) map[string]any {
		node := relReview("octocat", "octo-labs/engine", false)
		pr := node["pullRequest"].(map[string]any)
		pr["number"] = number
		pr["url"] = "https://github.com/octo-labs/engine/pull/" + strconv.Itoa(number)
		return node
	}
	gh := newFakeGitHub(t)
	gh.graphql(relReviewField).reply(http.StatusOK, relReviewBody(t, 4, review(12), review(12), review(12), review(40)))
	relQuiet(gh)

	opts := DefaultOptions()
	opts.ReviewYears = 1
	report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))

	relWant(t, report, "octocat", model.Verified, "reviewed_their_pr=2")
}

// TestRelationsReviewOfABotPullRequest: GraphQL names a bot by its bare
// login. The "[bot]" suffix the collector looks for is something only the
// REST API adds, and GraphQL tells a bot from a person by __typename, which
// the query does not ask for. Approving a dependency update is an everyday
// review, and it is not a working relationship.
func TestRelationsReviewOfABotPullRequest(t *testing.T) {
	bot := relReview("release-bot", "target/app", false)
	bot["pullRequest"].(map[string]any)["author"] = map[string]any{"login": "release-bot", "__typename": "Bot"}
	gh := newFakeGitHub(t)
	gh.graphql(relReviewField).reply(http.StatusOK, relReviewBody(t, 2, bot, relReview("octocat", "octo-labs/engine", false)))
	relQuiet(gh)

	opts := DefaultOptions()
	opts.ReviewYears = 1
	report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))

	if got, want := relOrder(report), []string{"octocat"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ranking = %v, want %v: a bot is not somebody the target works with", got, want)
	}
}

// 8. Comments.

func TestRelationsComments(t *testing.T) {
	first := make([]map[string]any, 0, 100)
	for i := 0; i < 60; i++ {
		first = append(first, relThread("acme-corp/platform", "a-friend", "User"))
	}
	for i := 0; i < 37; i++ {
		first = append(first, relThread("octo-labs/engine", "octocat", "User"))
	}
	first = append(first,
		relThread("octo-labs/engine", "ci-helper", "Bot"),
		relThread("octo-labs/engine", "release-bot[bot]", "User"),
		relThread("octo-labs/engine", "", ""), // opened by an account that no longer exists
	)
	gh := newFakeGitHub(t)
	gh.rest(relThreadPath).where("page", "2").reply(http.StatusOK, relThreadSearch(t, 103,
		relThread("a-friend/side-project", "a-friend", "User"),
		relThread("a-friend/side-project", "a-friend", "User"),
		relThread("target/app", "Target", "User"),
	))
	gh.rest(relThreadPath).reply(http.StatusOK, relThreadSearch(t, 103, first...))
	relQuiet(gh)

	report := relScan(t, NewTask(tokenClient(t, gh), "target", DefaultOptions()))

	if got, want := relOrder(report), []string{"a-friend", "octocat"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v: no bot and not the target", got, want)
	}
	friend := relWant(t, report, "a-friend", model.Verified, "commented_on_their_thread=62")
	if friend.Score != 124 || !reflect.DeepEqual(friend.SharedRepos, []string{"a-friend/side-project", "acme-corp/platform"}) {
		t.Errorf("comments = %+v", friend)
	}
	relWant(t, report, "octocat", model.Verified, "commented_on_their_thread=37")

	reqs := gh.requestsTo(relThreadPath)
	if len(reqs) != 2 {
		t.Fatalf("%d pages read, want a second one after a full first", len(reqs))
	}
	for i, r := range reqs {
		// is:public is what keeps a privileged token from counting threads
		// in private repositories, and -author leaves out the target's own.
		if got := r.param("q"); got != "commenter:target -author:target is:public" {
			t.Errorf("page %d searched for %q", i+1, got)
		}
		if r.param("page") != strconv.Itoa(i+1) || r.param("per_page") != "100" || r.param("sort") != "updated" || r.param("order") != "desc" {
			t.Errorf("page %d asked as %q", i+1, r.URL.RawQuery)
		}
	}
}

// TestRelationsCommentPageCapIsRecorded: the search says how many threads
// match. When the pages allowed hold fewer than that, the comment signal is a
// floor, the same way the review signal says it is.
func TestRelationsCommentPageCapIsRecorded(t *testing.T) {
	page := make([]map[string]any, 0, 100)
	for i := 0; i < 100; i++ {
		page = append(page, relThread("acme-corp/platform", "a-friend", "User"))
	}
	gh := newFakeGitHub(t)
	gh.rest(relThreadPath).reply(http.StatusOK, relThreadSearch(t, 250, page...))
	relQuiet(gh)

	opts := DefaultOptions()
	opts.CommentPages = 1
	report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))

	relWant(t, report, "a-friend", model.Verified, "commented_on_their_thread=100")
	if !relGapMentions(report, "thread", "comment") {
		t.Errorf("100 of 250 threads were read and no gap says so: %v", report.Warnings)
	}
}

// TestRelationsCommentThreadIsCountedOnce: the search is sorted by last
// update, so a thread somebody touches between two page requests moves to the
// top and pushes the last row of the page already read onto the next one.
func TestRelationsCommentThreadIsCountedOnce(t *testing.T) {
	numbered := func(n int) map[string]any {
		hit := relThread("octo-labs/engine", "octocat", "User")
		hit["number"] = n
		hit["html_url"] = "https://github.com/octo-labs/engine/issues/" + strconv.Itoa(n)
		return hit
	}
	first := make([]map[string]any, 0, 100)
	for n := 1; n <= 100; n++ {
		first = append(first, numbered(n))
	}
	gh := newFakeGitHub(t)
	gh.rest(relThreadPath).where("page", "2").reply(http.StatusOK, relThreadSearch(t, 101, numbered(100), numbered(101)))
	gh.rest(relThreadPath).reply(http.StatusOK, relThreadSearch(t, 101, first...))
	relQuiet(gh)

	report := relScan(t, NewTask(tokenClient(t, gh), "target", DefaultOptions()))

	relWant(t, report, "octocat", model.Verified, "commented_on_their_thread=101")
}

func TestRelationsFailedCommentSearch(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relThreadPath).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, relPeople("d-fan")))
	relQuiet(gh)

	report := relScan(t, NewTask(tokenClient(t, gh), "target", DefaultOptions()))

	if !hasGap(report, "relations", "threads the account commented on could not be read") {
		t.Errorf("the failed search is not recorded: %v", report.Warnings)
	}
	relWant(t, report, "d-fan", model.Inferred, "they_follow_target=1")
}

// TestRelationsSignalsTurnedOffSaySo: every other signal that is not read says
// so, and so does every other collector that is switched off. A ranking with
// no review and no comment signal reads the same as an account that reviews
// nothing and talks to nobody.
func TestRelationsSignalsTurnedOffSaySo(t *testing.T) {
	t.Run("reviews off", func(t *testing.T) {
		gh := newFakeGitHub(t)
		relQuiet(gh)
		opts := DefaultOptions()
		opts.ReviewYears = 0
		report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))
		if !relGapMentions(report, "review") {
			t.Errorf("reviews were not read and no gap says so: %v", report.Warnings)
		}
	})
	t.Run("comments off", func(t *testing.T) {
		gh := newFakeGitHub(t)
		relQuiet(gh)
		opts := DefaultOptions()
		opts.CommentPages = 0
		report := relScan(t, NewTask(tokenClient(t, gh), "target", opts))
		if !relGapMentions(report, "comment", "thread") {
			t.Errorf("comments were not read and no gap says so: %v", report.Warnings)
		}
	})
	t.Run("reviews without a token", func(t *testing.T) {
		gh := newFakeGitHub(t)
		relQuiet(gh)
		report := relScan(t, NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous()))
		if !relGapMentions(report, "review") {
			t.Errorf("reviews need a token, were not read, and no gap says so: %v", report.Warnings)
		}
	})
}

// TestRelationsWithoutAToken: stargazers and GraphQL are closed to a caller
// with no credential. The options are deliberately the full plan and not the
// anonymous one, so it is the collector that has to hold back.
func TestRelationsWithoutAToken(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relFollowingPath).reply(http.StatusOK, toJSON(t, relPeople("a-friend")))
	gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, relPeople("a-friend")))
	gh.rest(relContributorsPath("target/app")).reply(http.StatusOK, toJSON(t, relPeople("target", "b-colleague")))
	gh.rest(relThreadPath).reply(http.StatusOK, relThreadSearch(t, 1, relThread("octo-labs/engine", "octocat", "User")))
	relQuiet(gh)

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions())
	task.AddRepos(model.Repo{FullName: "target/app", Stars: 5, Relation: "owned"})
	report := relScan(t, task)

	if got, want := relOrder(report), []string{"a-friend", "b-colleague", "octocat"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v from the surfaces that need no token", got, want)
	}
	if !hasGap(report, "relations", "GitHub only lists stargazers for a caller with a token") {
		t.Errorf("the stargazers were not read and the gap does not say a token is needed: %v", report.Warnings)
	}
	for _, r := range gh.requests() {
		if r.URL.Path == "/graphql" || r.URL.Path == relStargazersPath("target/app") || r.Header.Get("Authorization") != "" {
			t.Errorf("a scan with no token made a request it cannot make: %s", r.URL)
		}
	}
	// The limiter refuses GraphQL to an anonymous caller before anything is
	// sent, so no request alone would not show the collector held back. A
	// refused attempt would have left one of these.
	if hasWarning(report, "relations", "reviews for") || hasWarning(report, "relations", "display names") {
		t.Errorf("GraphQL was attempted without a token: %v", report.Warnings)
	}
}

// 10. Display names.

func TestRelationsDisplayNames(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relFollowingPath).reply(http.StatusOK, toJSON(t, []any{
		relTyped("a-friend", "User"), relTyped("acme-corp", "Organization"), relTyped("d-fan", "User"), relTyped("octocat", "User"),
	}))
	// The aliases are positions in the ranking: four equal scores, by login.
	gh.graphql(relNameField).reply(http.StatusOK, toJSON(t, map[string]any{"data": map[string]any{
		"u0": map[string]any{"login": "a-friend", "name": "A Friend"},
		"u1": map[string]any{"login": "acme-corp", "name": "Acme Corporation"},
		"u2": nil,                                             // GitHub no longer knows the login
		"u3": map[string]any{"login": "octocat", "name": nil}, // an account with no name set
	}}))
	relQuiet(gh)

	report := relScan(t, NewTask(tokenClient(t, gh), "target", DefaultOptions()))

	by := relRanked(report)
	for login, want := range map[string]string{"a-friend": "A Friend", "acme-corp": "Acme Corporation", "d-fan": "", "octocat": ""} {
		if got := by[login].Name; got != want {
			t.Errorf("%s is named %q, want %q", login, got, want)
		}
	}
	queries := relQueries(gh, relNameField)
	if len(queries) != 1 {
		t.Fatalf("%d name queries, want one for four accounts", len(queries))
	}
	for _, want := range []string{
		`u0:repositoryOwner(login:"a-friend")`, `u1:repositoryOwner(login:"acme-corp")`, `u3:repositoryOwner(login:"octocat")`,
		// user() answers null for an organization, so both kinds are asked for.
		`... on User{name}`, `... on Organization{name}`,
	} {
		if !strings.Contains(queries[0], want) {
			t.Errorf("the name query lacks %q: %s", want, queries[0])
		}
	}
}

// TestRelationsDisplayNamesInBatchesOfFifty: one alias for each account, fifty
// to a query, and an answer lands on the account its alias stands for.
func TestRelationsDisplayNamesInBatchesOfFifty(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, relNumbered("fan", 120)))
	names := map[string]string{"u0": "First Fan", "u57": "Middle Fan", "u119": "Last Fan"}
	gh.graphql(relNameField).replyFunc(func(r fakeRequest) fakeReply {
		data := map[string]any{}
		for alias, name := range names {
			// Only an alias this query asked for is answered, as GitHub would.
			if strings.Contains(r.GraphQL, alias+":"+relNameField) {
				data[alias] = map[string]any{"name": name}
			}
		}
		return relOK(toJSON(t, map[string]any{"data": data}))
	})
	relQuiet(gh)

	report := relScan(t, NewTask(tokenClient(t, gh), "target", DefaultOptions()))

	var sizes []int
	for _, q := range relQueries(gh, relNameField) {
		sizes = append(sizes, strings.Count(q, relNameField+"("))
	}
	if !reflect.DeepEqual(sizes, []int{50, 50, 20}) {
		t.Errorf("accounts asked for in each query = %v, want 50, 50 and 20", sizes)
	}
	by := relRanked(report)
	for login, want := range map[string]string{"fan-000": "First Fan", "fan-057": "Middle Fan", "fan-119": "Last Fan", "fan-058": ""} {
		if got := by[login].Name; got != want {
			t.Errorf("%s is named %q, want %q", login, got, want)
		}
	}
}

// relHostile are logins no GitHub account can have. Each would change the
// query it is written into, or is simply not a login. All carry the word
// "hostile" so one search of the query text finds any of them.
func relHostile() []string {
	return []string{
		`hostile"){login} x:user(login:"octocat`,
		`hostile"`,
		`hostile\`,
		`hostile space`,
		"hostile\nline",
		"hostile\ttab",
		"hostile\x00nul",
		`{hostile}`,
		`hostile}`,
		`hostile#comment`,
		`hostile$var`,
		`hostile,comma`,
		`hostile@at`,
		`hostile.dot`,
		`hostile_underscore`,
		"hostileé",
		// Legal characters in an order GitHub does not allow.
		`-hostile`,
		`hostile-`,
		`hostile--dash`,
		"hostile" + strings.Repeat("a", 33), // 40 characters, one too many
	}
}

// TestRelationsDisplayNameQueryTakesOnlyLogins: the login is written into the
// text of a GraphQL query. Every list the collector reads comes from GitHub,
// but the query must not depend on that: anything that is not a login by
// GitHub's own rules stays out, and the account is listed by what it was
// called.
func TestRelationsDisplayNameQueryTakesOnlyLogins(t *testing.T) {
	hostile := relHostile()

	t.Run("among real accounts", func(t *testing.T) {
		reviews := []map[string]any{relReview("a-friend", "octo-labs/engine", false)}
		threads := []map[string]any{relThread("octo-labs/engine", "a-friend", "User")}
		for _, login := range hostile {
			reviews = append(reviews, relReview(login, "octo-labs/engine", false))
			threads = append(threads, relThread("octo-labs/engine", login, "User"))
		}
		gh := newFakeGitHub(t)
		gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, relPeople(append([]string{"a-friend"}, hostile...)...)))
		gh.rest(relContributorsPath("target/app")).reply(http.StatusOK, toJSON(t, relPeople(append([]string{"a-friend"}, hostile...)...)))
		gh.rest(relStargazersPath("target/app")).reply(http.StatusOK, toJSON(t, relPeople(hostile...)))
		gh.rest(relMembersPath("acme-corp")).reply(http.StatusOK, toJSON(t, relPeople(hostile...)))
		gh.rest(relThreadPath).reply(http.StatusOK, relThreadSearch(t, len(threads), threads...))
		gh.graphql(relReviewField).reply(http.StatusOK, relReviewBody(t, len(reviews), reviews...))
		gh.graphql(relNameField).replyFunc(func(r fakeRequest) fakeReply {
			data := map[string]any{}
			for i := 0; i <= len(hostile); i++ {
				// Only an alias this query asked for is answered, as GitHub would.
				if alias := "u" + strconv.Itoa(i); strings.Contains(r.GraphQL, alias+":"+relNameField) {
					data[alias] = map[string]any{"name": "A Name"}
				}
			}
			return relOK(toJSON(t, map[string]any{"data": data}))
		})
		relQuiet(gh)

		opts := DefaultOptions()
		opts.ReviewYears = 1
		task := NewTask(tokenClient(t, gh), "target", opts)
		task.AddOrgs(model.Org{Login: "acme-corp", Membership: "public"})
		task.AddRepos(model.Repo{FullName: "target/app", Stars: 5, Relation: "owned"})
		report := relScan(t, task)

		for _, r := range gh.requestsTo("/graphql") {
			if strings.Contains(r.GraphQL, "hostile") {
				t.Errorf("something that is not a login was written into a query: %s", r.GraphQL)
			}
		}
		queries := relQueries(gh, relNameField)
		if len(queries) != 1 || strings.Count(queries[0], relNameField+"(") != 1 || !strings.Contains(queries[0], `repositoryOwner(login:"a-friend")`) {
			t.Fatalf("name queries = %q, want one asking for a-friend alone", queries)
		}
		// Nothing was dropped on the way: the accounts are ranked, without a
		// name, and only the one that was asked about has one.
		if len(report.Relations) != len(hostile)+1 {
			t.Errorf("%d accounts ranked, want %d", len(report.Relations), len(hostile)+1)
		}
		for _, rel := range report.Relations {
			if (rel.Name != "") != (rel.Login == "a-friend") {
				t.Errorf("%q is named %q", rel.Login, rel.Name)
			}
		}
	})

	t.Run("nothing safe to ask", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, relPeople(hostile...)))
		relQuiet(gh)
		report := relScan(t, NewTask(tokenClient(t, gh), "target", DefaultOptions()))

		if n := len(relQueries(gh, relNameField)); n != 0 {
			t.Errorf("%d name queries sent with no login to ask about", n)
		}
		if len(report.Relations) != len(hostile) {
			t.Errorf("%d accounts ranked, want %d", len(report.Relations), len(hostile))
		}
	})
}

func TestRelationsDisplayNamesFailing(t *testing.T) {
	t.Run("the query fails", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, relPeople("a-friend", "d-fan")))
		gh.graphql(relNameField).reply(http.StatusOK, `{"data":null,"errors":[{"message":"Something went wrong"}]}`)
		relQuiet(gh)
		report := relScan(t, NewTask(tokenClient(t, gh), "target", DefaultOptions()))

		if got, want := relOrder(report), []string{"a-friend", "d-fan"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("ranking = %v, want %v by username", got, want)
		}
		for _, rel := range report.Relations {
			if rel.Name != "" {
				t.Errorf("%s has the name %q from a query that failed", rel.Login, rel.Name)
			}
		}
		if !hasGap(report, "relations", "display names for the ranked accounts could not be read") || !hasGap(report, "relations", "listed by username only") {
			t.Errorf("the missing names are not recorded: %v", report.Warnings)
		}
	})

	t.Run("a later batch fails", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, relNumbered("fan", 60)))
		gh.graphql(relNameField).replyFunc(func(r fakeRequest) fakeReply {
			if strings.Contains(r.GraphQL, "u50:") {
				return relOK(`{"data":null,"errors":[{"message":"Something went wrong"}]}`)
			}
			return relOK(`{"data":{"u0":{"name":"First Fan"}}}`)
		})
		relQuiet(gh)
		report := relScan(t, NewTask(tokenClient(t, gh), "target", DefaultOptions()))

		if got := relRanked(report)["fan-000"].Name; got != "First Fan" {
			t.Errorf("the names read before the failure were lost: fan-000 is named %q", got)
		}
		if !hasGap(report, "relations", "display names for the ranked accounts could not be read") {
			t.Errorf("the missing names are not recorded: %v", report.Warnings)
		}
	})
}

// 11. The ranking end to end.

// TestRelationsEverySignalAddsUp runs one scan in which a single account
// shows up under every signal, next to one known only by weak signals and one
// known only for naming the target.
func TestRelationsEverySignalAddsUp(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(relFollowingPath).reply(http.StatusOK, toJSON(t, relPeople("a-friend")))
	gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, relPeople("a-friend", "d-fan")))
	gh.rest(relMembersPath("acme-corp")).reply(http.StatusOK, toJSON(t, relPeople("a-friend", "target")))
	gh.rest(relContributorsPath("acme-corp/platform")).reply(http.StatusOK, toJSON(t, relPeople("target", "a-friend")))
	gh.rest(relContributorsPath("target/app")).reply(http.StatusOK, toJSON(t, relPeople("target", "a-friend")))
	gh.rest(relStargazersPath("target/app")).reply(http.StatusOK, toJSON(t, relPeople("a-friend", "d-fan")))
	gh.graphql(relReviewField).reply(http.StatusOK, relReviewBody(t, 1, relReview("a-friend", "acme-corp/platform", false)))
	gh.rest(relThreadPath).reply(http.StatusOK, relThreadSearch(t, 1, relThread("acme-corp/platform", "a-friend", "User")))
	relQuiet(gh)

	opts := DefaultOptions()
	opts.ReviewYears = 1
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddOrgs(model.Org{Login: "acme-corp", Membership: "public"})
	task.AddRepoContribs(model.RepoContribution{Repo: "acme-corp/platform", Year: 2026, Commits: 5})
	task.AddRepos(model.Repo{FullName: "target/app", Stars: 2, Relation: "owned"})
	task.SetCommits([]model.Commit{relCoAuthored("target/app", "A Friend <1+a-friend@users.noreply.github.com>")})
	task.AddPRs(
		model.PullRequest{Repo: "a-friend/side-project", Number: 1},
		model.PullRequest{Repo: "acme-corp/platform", Number: 2},
	)
	task.SetStarred([]model.Star{{Repo: "a-friend/side-project", Owner: "a-friend"}})
	var mentions []model.Mention
	for i := 0; i < 7; i++ {
		mentions = append(mentions, model.Mention{Kind: "issue", Repo: "octo-labs/engine", Number: 10 + i, Author: "octocat"})
	}
	task.SetMentions(mentions)
	report := relScan(t, task)

	if got, want := relOrder(report), []string{"a-friend", "octocat", "d-fan"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v", got, want)
	}
	friend := relWant(t, report, "a-friend", model.Verified,
		"mutual_follow=1", "co_author=1", "co_contributor=2", "pr_into_their_repo=1", "shared_org=1",
		"reviewed_their_pr=1", "commented_on_their_thread=1", "starred_their_repos=1", "target_starred_their_repos=1")
	// 10 + 12 + 2*5 + 6 + 4 + 6 + 2 + 1 + 1
	if friend.Score != 52 || friend.Band != "strong" || friend.Rank != 1 {
		t.Errorf("a-friend = %+v, want a score of 52", friend)
	}
	if !reflect.DeepEqual(friend.SharedRepos, []string{"a-friend/side-project", "acme-corp/platform", "target/app"}) || !reflect.DeepEqual(friend.SharedOrgs, []string{"acme-corp"}) {
		t.Errorf("a-friend shares %v and %v", friend.SharedRepos, friend.SharedOrgs)
	}
	// Seven threads by one person count as five, and naming somebody is a
	// lead however often it happens.
	named := relWant(t, report, "octocat", model.Inferred, "named_target_in_their_thread=5")
	if named.Score != 10 || named.Band != "weak" {
		t.Errorf("octocat = %+v, want a score of 10", named)
	}
	fan := relWant(t, report, "d-fan", model.Inferred, "they_follow_target=1", "starred_their_repos=1")
	if fan.Score != 4 || fan.Band != "peripheral" {
		t.Errorf("d-fan = %+v, want a score of 4", fan)
	}
	if fan.Normalized != 4.0/52*100 {
		t.Errorf("d-fan normalises to %v", fan.Normalized)
	}
	for label, want := range map[string]int{"Related accounts ranked": 3, "Mutual follows": 1, "Direct co-authors": 1} {
		if s, _ := statOf(report, label); s.Value != want {
			t.Errorf("%s = %d, want %d", label, s.Value, want)
		}
	}
	if gaps := gapsOf(report, "relations"); len(gaps) != 0 {
		t.Errorf("a scan in which everything answered left gaps: %v", gaps)
	}
}

// relTopWorld is five followers and one mutual follow, six accounts in all.
func relTopWorld(t *testing.T, top int) (*fakeGitHub, model.Report) {
	gh := newFakeGitHub(t)
	gh.rest(relFollowingPath).reply(http.StatusOK, toJSON(t, relPeople("z-mutual")))
	gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, append(relNumbered("fan", 5), relTyped("z-mutual", "User"))))
	relQuiet(gh)
	opts := DefaultOptions()
	opts.RelationTop = top
	return gh, relScan(t, NewTask(tokenClient(t, gh), "target", opts))
}

func TestRelationsTopCapsTheList(t *testing.T) {
	t.Run("the strongest are kept", func(t *testing.T) {
		gh, report := relTopWorld(t, 3)
		if got, want := relOrder(report), []string{"z-mutual", "fan-000", "fan-001"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("ranking = %v, want %v", got, want)
		}
		// A name is only looked up for an account that is kept.
		if queries := relQueries(gh, relNameField); len(queries) != 1 || strings.Count(queries[0], relNameField+"(") != 3 {
			t.Errorf("name queries = %q, want one for the three kept", queries)
		}
	})
	t.Run("zero keeps all", func(t *testing.T) {
		_, report := relTopWorld(t, 0)
		if len(report.Relations) != 6 {
			t.Errorf("%d accounts ranked, want all 6", len(report.Relations))
		}
	})
}

// TestRelationsTopCapIsRecorded: three accounts with a measured interaction
// are not in the report, and the counter that goes with the list describes
// itself as "accounts with at least one measured interaction".
func TestRelationsTopCapIsRecorded(t *testing.T) {
	_, report := relTopWorld(t, 3)
	if len(report.Relations) != 3 {
		t.Fatalf("%d accounts ranked, want the cap of 3", len(report.Relations))
	}
	if len(warningsOf(report, "relations")) == 0 {
		t.Error("six accounts interacted with the target, three were kept, and nothing in the report says the list was cut")
	}
}

// relBusyWorld is a scan with enough repositories to keep every worker of the
// contributor and stargazer pools busy, and with most accounts tied on score.
// Two repositories fail in different ways so the workers also write warnings.
func relBusyWorld(t *testing.T) model.Report {
	t.Helper()
	const repos = 12
	devs := append(relNumbered("dev", 30), relTyped("target", "User"), relTyped("ci-helper", "Bot"))
	fans := relNumbered("fan", 40)

	gh := newFakeGitHub(t)
	gh.rest(relFollowingPath).reply(http.StatusOK, toJSON(t, relNumbered("dev", 10)))
	gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, append(relNumbered("dev", 5), relNumbered("fan", 20)...)))
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	for i := 0; i < repos; i++ {
		repo := fmt.Sprintf("target/repo-%02d", i)
		// The star counts differ, so which ten are walked does not depend on
		// how a sort breaks a tie.
		task.AddRepos(model.Repo{FullName: repo, Stars: 100 - i, Relation: "owned"})
		switch i {
		case 3:
			gh.rest(relContributorsPath(repo)).reply(http.StatusForbidden, relRefusal)
		case 7:
			gh.rest(relContributorsPath(repo)).reply(http.StatusNoContent, ``)
		default:
			gh.rest(relContributorsPath(repo)).reply(http.StatusOK, toJSON(t, devs))
		}
		if i == 5 {
			gh.rest(relStargazersPath(repo)).reply(http.StatusNotFound, `{"message":"Not Found"}`)
		} else {
			gh.rest(relStargazersPath(repo)).reply(http.StatusOK, toJSON(t, fans))
		}
	}
	relQuiet(gh)
	return relScan(t, task)
}

// TestRelationsConcurrentScanAddsUp is the scan to run under -race. Every
// count is exact, so a write lost between two workers shows as a wrong number
// even without the detector.
func TestRelationsConcurrentScanAddsUp(t *testing.T) {
	report := relBusyWorld(t)

	if len(report.Relations) != 70 {
		t.Fatalf("%d accounts ranked, want 30 contributors and 40 stargazers", len(report.Relations))
	}
	by := relRanked(report)
	for i := 0; i < 30; i++ {
		// Twelve repositories, one refused and one empty.
		if got := relSignalCount(by[fmt.Sprintf("dev-%03d", i)], "co_contributor"); got != 10 {
			t.Errorf("dev-%03d shares %d repositories, want 10", i, got)
		}
	}
	for i := 0; i < 40; i++ {
		// The ten most starred repositories, one of them unlisted.
		if got := relSignalCount(by[fmt.Sprintf("fan-%03d", i)], "starred_their_repos"); got != 9 {
			t.Errorf("fan-%03d starred %d repositories, want 9", i, got)
		}
	}
	if !hasGap(report, "relations", "contributors of target/repo-03 failed") || !hasGap(report, "relations", "would not list who starred 1 of the account's repositories") {
		t.Errorf("gaps = %v", gapsOf(report, "relations"))
	}
	if !hasGap(report, "relations", "stargazers were read for the 10 most starred repositories, 2 others were not read") {
		t.Errorf("the repositories whose stargazers were not read are not recorded: %v", gapsOf(report, "relations"))
	}
	if n := len(gapsOf(report, "relations")); n != 3 {
		t.Errorf("%d gaps, want the refused contributor list, the stargazer cut and the unlisted stargazers: %v", n, gapsOf(report, "relations"))
	}
}

func relSignalCount(rel model.Relation, kind string) int {
	for _, s := range rel.Signals {
		if s.Kind == kind {
			return s.Count
		}
	}
	return 0
}

// TestRelationsRankingIsDeterministic: the accounts are gathered by a pool of
// workers into a map, and most of them tie. The same scan has to produce the
// same list every time, or two reports of one account differ for no reason.
func TestRelationsRankingIsDeterministic(t *testing.T) {
	// The time a record was fetched is the one field that may differ.
	strip := func(report model.Report) []model.Relation {
		out := append([]model.Relation(nil), report.Relations...)
		for i := range out {
			out[i].Prov.FetchedAt = time.Time{}
		}
		return out
	}
	first := strip(relBusyWorld(t))
	for run := 2; run <= 6; run++ {
		if again := strip(relBusyWorld(t)); !reflect.DeepEqual(first, again) {
			t.Fatalf("run %d ranked the same scan differently", run)
		}
	}
}

// TestRelationsTargetIsNeverRanked puts the target, under several spellings,
// into every source the collector reads.
func TestRelationsTargetIsNeverRanked(t *testing.T) {
	self := relPeople("target", "Target", "TARGET", "d-fan")
	gh := newFakeGitHub(t)
	gh.rest(relFollowingPath).reply(http.StatusOK, toJSON(t, self))
	gh.rest(relFollowersPath).reply(http.StatusOK, toJSON(t, self))
	gh.rest(relMembersPath("acme-corp")).reply(http.StatusOK, toJSON(t, self))
	gh.rest(relContributorsPath("target/app")).reply(http.StatusOK, toJSON(t, self))
	gh.rest(relStargazersPath("target/app")).reply(http.StatusOK, toJSON(t, self))
	gh.rest(relAuthorPath).reply(http.StatusOK, relAttributed(t, "TARGET"))
	gh.graphql(relReviewField).reply(http.StatusOK, relReviewBody(t, 2,
		relReview("TARGET", "octo-labs/engine", false), relReview("d-fan", "octo-labs/engine", false)))
	gh.rest(relThreadPath).reply(http.StatusOK, relThreadSearch(t, 2,
		relThread("octo-labs/engine", "Target", "User"), relThread("octo-labs/engine", "d-fan", "User")))
	relQuiet(gh)

	opts := DefaultOptions()
	opts.ReviewYears = 1
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddOrgs(model.Org{Login: "acme-corp", Membership: "public"})
	task.AddRepos(model.Repo{FullName: "target/app", Stars: 5, Relation: "owned"})
	task.SetCommits([]model.Commit{
		relCoAuthored("target/app", "Me <1+TARGET@users.noreply.github.com>", "Me <second.address@example.com>"),
	})
	task.AddPRs(model.PullRequest{Repo: "TARGET/app", Number: 1})
	task.SetStarred([]model.Star{{Repo: "target/app", Owner: "Target"}})
	task.SetMentions([]model.Mention{{Kind: "issue", Repo: "target/app", Number: 2, Author: "TARGET"}})
	task.SetDiscussions([]model.Discussion{{Role: "commented", Repo: "target/app", Number: 3, Author: "Target"}})
	report := relScan(t, task)

	// d-fan is in every list beside the target, to show the lists were read.
	if got, want := relOrder(report), []string{"d-fan"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want %v", got, want)
	}
	relWant(t, report, "d-fan", model.Verified,
		"mutual_follow=1", "co_contributor=1", "shared_org=1", "reviewed_their_pr=1", "commented_on_their_thread=1", "starred_their_repos=1")
}

func TestRelationsTurnedOffSaysSo(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.Relations = false
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddRepos(model.Repo{FullName: "target/app", Stars: 5, Relation: "owned"})
	report := relScan(t, task)

	if !hasGap(report, "relations", "relationships were not ranked in this scan") {
		t.Errorf("a collector that was switched off must say so: %v", report.Warnings)
	}
	if n := len(gh.requests()); n != 0 {
		t.Errorf("%d request(s) made by a collector that was switched off", n)
	}
	if _, ok := statOf(report, "Related accounts ranked"); ok || len(report.Relations) != 0 {
		t.Error("a ranking that was never built published a count")
	}
}

// TestRelationsToolsAreNotCollaborators pins what a real scan showed: the
// account ranked first of 451, above every person, was a coding assistant,
// because it signs the commits it helps write. A tool is counted as a tool
// the account uses and is not ranked among people.
func TestRelationsToolsAreNotCollaborators(t *testing.T) {
	gh := newFakeGitHub(t)
	// An address nobody listed, which the lookup resolves to a known tool.
	gh.rest(relAuthorPath).whereContains("q", "author-email:other-domain@example.com ").reply(http.StatusOK, relAttributed(t, "cursoragent"))
	relQuiet(gh)

	var commits []model.Commit
	for i := 0; i < 40; i++ {
		commits = append(commits, relCoAuthored("target/app", "Claude <noreply@anthropic.com>"))
	}
	commits = append(commits,
		relCoAuthored("target/app", "Cursor Agent <cursoragent@cursor.com>"),
		relCoAuthored("target/app", "Cursor <other-domain@example.com>"),
		relCoAuthored("target/app", "an app <123+deploy-helper[bot]@users.noreply.github.com>"),
		relCoAuthored("target/app", "A Friend <1+a-friend@users.noreply.github.com>"),
		// The one app whose login has no "[bot]" on it.
		relCoAuthored("target/app", "Copilot <198982749+Copilot@users.noreply.github.com>"),
	)
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetCommits(commits)
	report := relScan(t, task)

	if got, want := relOrder(report), []string{"a-friend"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ranking = %v, want only the person", got)
	}
	tools := map[string]int{}
	for _, s := range report.Stats {
		if s.Label == "Commits co-signed by a tool" {
			tools[s.Text] = s.Value
		}
	}
	want := map[string]int{"Claude": 40, "Copilot": 1, "Cursor Agent": 2, "deploy-helper[bot]": 1}
	if !reflect.DeepEqual(tools, want) {
		t.Errorf("tools = %v, want %v", tools, want)
	}
	if !hasNote(report, "relations", "44 commit(s) name a tool as co-author (Claude, Cursor Agent, Copilot, deploy-helper[bot])") {
		t.Errorf("the report does not say tools were counted apart: %v", report.Warnings)
	}
	// The two addresses a known tool commits under cost no lookup. Only the
	// address nobody listed was asked about.
	if n := len(gh.requestsTo(relAuthorPath)); n != 1 {
		t.Errorf("%d lookups, want 1: a known tool address needs none", n)
	}
	// Nothing about tools is a gap: nobody is missing from the ranking.
	if relGapMentions(report, "tool", "co-author") {
		t.Errorf("counting tools apart is recorded as a gap: %v", gapsOf(report, "relations"))
	}
}

// TestToolAccountsAreRecognisedExactly: a tool is an entry in a measured
// list or an account GitHub marks as an app, and nothing that merely looks
// like one.
func TestToolAccountsAreRecognisedExactly(t *testing.T) {
	for login, want := range map[string]string{
		"claude": "Claude", "Claude": "Claude", "CURSORAGENT": "Cursor Agent", "Copilot": "Copilot",
		"dependabot[bot]": "dependabot[bot]",
	} {
		if got, ok := toolName(login); !ok || got != want {
			t.Errorf("toolName(%q) = %q, %v, want %q", login, got, ok, want)
		}
	}
	for _, person := range []string{"claude-dev", "claudette", "myclaude", "cursor", "bot", "robot", "a-bot", "claude[bot", ""} {
		if name, ok := toolName(person); ok {
			t.Errorf("%q is taken for the tool %q", person, name)
		}
	}
	// Every entry carries the address that was measured for it, and no two
	// share one.
	if len(toolByAddress) != len(toolAccounts) {
		t.Errorf("%d addresses for %d tool accounts", len(toolByAddress), len(toolAccounts))
	}
	for login, tool := range toolAccounts {
		if login != strings.ToLower(login) || !strings.Contains(tool.address, "@") || tool.name == "" {
			t.Errorf("entry %q is malformed: %+v", login, tool)
		}
	}
}
