package collect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

// forkFixture is one fork as the fake GitHub serves it: what the description
// query answers about it, and what the comparison query answers for each of
// its branches.
type forkFixture struct {
	// private is the fork itself reported private by GitHub, which the
	// inventory did not know.
	private bool
	// parent is what it was forked from. Empty means GitHub names none,
	// which is a parent that is gone or private.
	parent string
	// parentPrivate is a parent only the scanning token can see.
	parentPrivate bool
	// parentDefault is the parent's default branch. Empty with a parent set
	// is a parent with no branches at all.
	parentDefault string
	// gone makes the description answer with no repository.
	gone bool

	branches []string
	// total overrides refs.totalCount, for a fork with more branches than
	// the fake hands over. Zero means len(branches).
	total int
	// pageSize serves the branch names a page at a time. Zero is one page.
	pageSize int

	// ahead maps a branch to how many commits it holds that the parent does
	// not, and authors maps it to the logins the listed commits carry. An
	// empty string in authors is a commit GitHub links to no account.
	ahead   map[string]int
	authors map[string][]string
	// unresolved lists branches whose comparison alias answers null, and
	// restStatus with restBody what the one branch at a time fallback then
	// answers for them.
	unresolved []string
	restStatus int
	restBody   string
	// restPerBranch answers the fallback differently per branch.
	restPerBranch map[string]fakeReply
}

func forkRepos(full ...string) []model.Repo {
	out := make([]model.Repo, 0, len(full))
	for _, name := range full {
		owner, short, _ := strings.Cut(name, "/")
		out = append(out, model.Repo{FullName: name, Owner: owner, Name: short, Fork: true, Relation: "owned"})
	}
	return out
}

// forkPick finds the fixture a request is about from the variables it sends.
func forkPick(t *testing.T, world map[string]forkFixture, r fakeRequest) (forkFixture, bool) {
	t.Helper()
	owner, _ := r.Variables["o"].(string)
	name, _ := r.Variables["n"].(string)
	fx, ok := world[owner+"/"+name]
	if !ok {
		t.Errorf("the fake was asked about %s/%s, which no fixture covers", owner, name)
	}
	return fx, ok
}

// routeForkDescriptions answers the query that reads a fork's parent and
// branches. It is separate from the comparison so a test can keep these and
// answer the comparisons its own way: the fake prefers the route registered
// first among equally specific ones.
func routeForkDescriptions(t *testing.T, gh *fakeGitHub, world map[string]forkFixture) {
	t.Helper()
	gh.graphql(`refs(refPrefix:"refs/heads/"`).replyFunc(func(r fakeRequest) fakeReply {
		fx, ok := forkPick(t, world, r)
		if !ok {
			return fakeReply{Status: http.StatusNotFound, Body: `{"message":"Not Found"}`}
		}
		return fakeReply{Status: http.StatusOK, Body: forkDescription(t, fx, r)}
	})
}

// routeForks wires the fake to answer for a set of forks keyed by full name.
func routeForks(t *testing.T, gh *fakeGitHub, world map[string]forkFixture) {
	t.Helper()
	routeForkDescriptions(t, gh, world)

	gh.graphql("compare(headRef:$h0)").replyFunc(func(r fakeRequest) fakeReply {
		fx, ok := forkPick(t, world, r)
		if !ok {
			return fakeReply{Status: http.StatusNotFound, Body: `{"message":"Not Found"}`}
		}
		return fakeReply{Status: http.StatusOK, Body: forkComparison(t, fx, r)}
	})

	for full, fx := range world {
		if len(fx.unresolved) == 0 {
			continue
		}
		owner, _, _ := strings.Cut(full, "/")
		for _, branch := range fx.unresolved {
			reply, ok := fx.restPerBranch[branch]
			if !ok {
				reply = fakeReply{Status: fx.restStatus, Body: fx.restBody}
			}
			gh.rest(fmt.Sprintf("/repos/%s/compare/%s...%s:%s", fx.parent, fx.parentDefault, owner, branch)).replyWith(reply.Status, reply.Header, reply.Body)
		}
	}
}

// forkDescription answers the description query for one fork, honouring the
// cursor so a fixture can serve its branches a page at a time.
func forkDescription(t *testing.T, fx forkFixture, r fakeRequest) string {
	t.Helper()
	if fx.gone {
		return `{"data":{"repository":null}}`
	}
	repo := map[string]any{"isPrivate": fx.private, "parent": nil}
	if fx.parent != "" {
		parent := map[string]any{"nameWithOwner": fx.parent, "isPrivate": fx.parentPrivate, "defaultBranchRef": nil}
		if fx.parentDefault != "" {
			parent["defaultBranchRef"] = map[string]any{"name": fx.parentDefault}
		}
		repo["parent"] = parent
	}

	size := fx.pageSize
	if size <= 0 {
		size = len(fx.branches)
	}
	start := 0
	if after, ok := r.Variables["after"].(string); ok && after != "" {
		if _, err := fmt.Sscanf(after, "cursor-%d", &start); err != nil {
			t.Errorf("the collector sent a cursor the fake did not write: %q", after)
		}
	}
	end := min(start+size, len(fx.branches))
	nodes := make([]any, 0, end-start)
	for _, name := range fx.branches[start:end] {
		nodes = append(nodes, map[string]any{"name": name})
	}
	total := fx.total
	if total == 0 {
		total = len(fx.branches)
	}
	repo["refs"] = map[string]any{
		"totalCount": total,
		"pageInfo":   map[string]any{"hasNextPage": end < len(fx.branches), "endCursor": fmt.Sprintf("cursor-%d", end)},
		"nodes":      nodes,
	}
	return toJSON(t, map[string]any{"data": map[string]any{"repository": repo}})
}

// forkComparison answers one batch of comparisons. The aliases are rebuilt
// from the h0..hN variables, which is how the collector names them.
func forkComparison(t *testing.T, fx forkFixture, r fakeRequest) string {
	t.Helper()
	ref := map[string]any{}
	var errs []any
	for i := 0; ; i++ {
		head, ok := r.Variables[fmt.Sprintf("h%d", i)].(string)
		if !ok {
			break
		}
		_, branch, _ := strings.Cut(head, ":")
		alias := forkAlias(i)
		if slicesContains(fx.unresolved, branch) {
			ref[alias] = nil
			errs = append(errs, map[string]any{"type": "NOT_FOUND", "message": "Could not resolve head ref '" + head + "'."})
			continue
		}
		nodes := make([]any, 0, len(fx.authors[branch]))
		for _, login := range fx.authors[branch] {
			if login == "" {
				nodes = append(nodes, map[string]any{"author": map[string]any{"user": nil}})
				continue
			}
			nodes = append(nodes, map[string]any{"author": map[string]any{"user": map[string]any{"login": login}}})
		}
		ref[alias] = map[string]any{
			"aheadBy": fx.ahead[branch],
			"commits": map[string]any{"totalCount": fx.ahead[branch], "nodes": nodes},
		}
	}
	answer := map[string]any{
		"data": map[string]any{"repository": map[string]any{"parent": map[string]any{"defaultBranchRef": ref}}},
	}
	if len(errs) > 0 {
		answer["errors"] = errs
	}
	return toJSON(t, answer)
}

func slicesContains(in []string, want string) bool {
	for _, v := range in {
		if v == want {
			return true
		}
	}
	return false
}

// forkTask prepares a scan whose inventory already holds the given forks.
func forkTask(t *testing.T, gh *fakeGitHub, repos ...model.Repo) *Task {
	t.Helper()
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(repos...)
	return task
}

func forkOf(t *testing.T, report model.Report, repo string) model.Fork {
	t.Helper()
	for _, f := range report.Forks {
		if f.Repo == repo {
			return f
		}
	}
	t.Fatalf("no row for %s, the report holds %v", repo, forkNames(report))
	return model.Fork{}
}

func forkNames(report model.Report) []string {
	out := make([]string, 0, len(report.Forks))
	for _, f := range report.Forks {
		out = append(out, f.Repo+"="+f.State)
	}
	return out
}

func forkBranchNames(f model.Fork) []string {
	out := make([]string, 0, len(f.Branches))
	for _, b := range f.Branches {
		out = append(out, b.Name)
	}
	sort.Strings(out)
	return out
}

// TestForkWorkOnABranchThatIsNotTheDefault is the defect itself. The fork
// holds nothing on its default branch and everything on a branch made for a
// pull request, which is where fork work was measured to live.
func TestForkWorkOnABranchThatIsNotTheDefault(t *testing.T) {
	gh := newFakeGitHub(t)
	routeForks(t, gh, map[string]forkFixture{
		"target/widget": {
			parent: "acme-corp/widget", parentDefault: "main",
			branches: []string{"main", "fix-the-parser"},
			ahead:    map[string]int{"fix-the-parser": 3},
			authors:  map[string][]string{"fix-the-parser": {"target", "target", "target"}},
		},
	})

	task := forkTask(t, gh, forkRepos("target/widget")...)
	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	f := forkOf(t, report, "target/widget")
	if f.State != model.ForkAhead {
		t.Fatalf("state = %q, want %q: the fork holds three commits the parent does not", f.State, model.ForkAhead)
	}
	if f.Parent != "acme-corp/widget" || f.ParentDefault != "main" {
		t.Errorf("fork = %+v, want the parent and the branch it was compared against", f)
	}
	if f.Ahead != 3 || f.ByTarget != 3 {
		t.Errorf("ahead = %d by the account %d, want 3 and 3", f.Ahead, f.ByTarget)
	}
	if got := forkBranchNames(f); len(got) != 1 || got[0] != "fix-the-parser" {
		t.Errorf("branches = %v, want only the branch that is ahead: the default branch holds nothing", got)
	}
	if f.BranchesSeen != 2 || f.BranchesChecked != 2 {
		t.Errorf("seen %d checked %d, want both branches", f.BranchesSeen, f.BranchesChecked)
	}
	if b := f.Branches[0]; b.URL != "https://github.com/acme-corp/widget/compare/main...target:fix-the-parser" {
		t.Errorf("branch url = %q, want the comparison a reader can open", b.URL)
	}
	if s, ok := statOf(report, "Commits held only in a fork"); !ok || s.Value != 3 {
		t.Errorf("commits only in a fork = %+v (found %v), want 3", s, ok)
	}
	if s, ok := statOf(report, "Forks holding commits their parent does not"); !ok || s.Value != 1 {
		t.Errorf("forks ahead = %+v (found %v), want 1", s, ok)
	}
	// Two requests: one description, one batch of comparisons. The whole
	// point of the GraphQL shape is that the branches cost one request
	// between them and not one each.
	if n := len(gh.requestsTo("/graphql")); n != 2 {
		t.Errorf("%d request(s) made, want 2: a description and one batch of comparisons", n)
	}
}

// TestForkCommitsAreToldApartByAuthor: a fork keeps whatever its owner pulled
// in, and branches the parent later deleted stay on it with their original
// authors. Measured on a live fork, every commit that put it ahead was
// written by somebody else, so counting them as the account's work would
// invent a contribution history.
func TestForkCommitsAreToldApartByAuthor(t *testing.T) {
	gh := newFakeGitHub(t)
	routeForks(t, gh, map[string]forkFixture{
		"target/widget": {
			parent: "acme-corp/widget", parentDefault: "main",
			branches: []string{"main", "mine", "somebody-elses"},
			ahead:    map[string]int{"mine": 2, "somebody-elses": 3},
			authors: map[string][]string{
				// The last one carries no linked account at all.
				"mine":           {"target", "TARGET"},
				"somebody-elses": {"a-friend", "a-friend", ""},
			},
		},
	})

	task := forkTask(t, gh, forkRepos("target/widget")...)
	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	f := forkOf(t, report, "target/widget")

	if f.Ahead != 5 || f.ByTarget != 2 {
		t.Errorf("ahead = %d by the account %d, want 5 and 2: the case of a login does not make it another account, and an unlinked commit is nobody's", f.Ahead, f.ByTarget)
	}
	for _, b := range f.Branches {
		switch b.Name {
		case "mine":
			if b.Ahead != 2 || b.ByTarget != 2 || b.Listed != 2 {
				t.Errorf("mine = %+v, want 2 ahead, 2 listed, 2 by the account", b)
			}
		case "somebody-elses":
			if b.Ahead != 3 || b.ByTarget != 0 {
				t.Errorf("somebody-elses = %+v, want 3 ahead and none by the account", b)
			}
		}
	}
	if s, ok := statOf(report, "Commits held only in a fork"); !ok || !strings.Contains(s.Note, "2 are attributed to this account") {
		t.Errorf("the counter must say how much of it is the account's: %+v (found %v)", s, ok)
	}
	// No address is collected here at all, the account's own included.
	if strings.Contains(reportText(t, report), "@") && strings.Contains(reportText(t, report), "example.com") {
		t.Error("an address reached the report: this collector counts logins and never addresses")
	}
}

// TestForkWithNothingOfItsOwnSaysWhichBranchesThatCovers: "nothing found" is
// the answer this collector is most likely to be read wrongly on, so it has
// to carry its own limits.
func TestForkWithNothingOfItsOwnSaysWhichBranchesThatCovers(t *testing.T) {
	gh := newFakeGitHub(t)
	routeForks(t, gh, map[string]forkFixture{
		"target/widget": {
			parent: "acme-corp/widget", parentDefault: "main",
			branches: []string{"main", "an-old-branch"},
		},
	})

	task := forkTask(t, gh, forkRepos("target/widget")...)
	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	f := forkOf(t, report, "target/widget")

	if f.State != model.ForkSame {
		t.Fatalf("state = %q, want %q: both branches were compared and neither held anything", f.State, model.ForkSame)
	}
	if f.BranchesChecked != 2 || f.BranchesSeen != 2 || len(f.Branches) != 0 {
		t.Errorf("fork = %+v, want two branches checked and none ahead", f)
	}
	if f.Reason != "" {
		t.Errorf("reason = %q, want none: nothing failed", f.Reason)
	}
	// The sentence that stops "holds nothing of its own" being read as "this
	// account never changed this fork".
	if !hasNote(report, "forks", "holds nothing on the branches it has right now") {
		t.Errorf("nothing says what a clean fork was checked against: %v", report.Warnings)
	}
	if !hasNote(report, "forks", "deleted after its pull request was merged") {
		t.Errorf("nothing says a merged branch leaves no trace on the fork: %v", report.Warnings)
	}
	// A source answering "nothing by that name" is not a gap.
	if gaps := gapsOf(report, "forks"); len(gaps) != 0 {
		t.Errorf("a fork that was checked and holds nothing was filed as a gap: %v", gaps)
	}
}

// TestForkThatCannotBeCompared: the third answer. Each of these is a fork
// nothing is known about, and recording any of them as holding nothing would
// turn a failure into a finding.
func TestForkThatCannotBeCompared(t *testing.T) {
	cases := map[string]struct {
		fixture forkFixture
		reason  string
	}{
		"parent gone": {
			fixture: forkFixture{branches: []string{"main"}},
			reason:  "no longer names a repository it was forked from",
		},
		"parent has no branches": {
			fixture: forkFixture{parent: "acme-corp/widget", branches: []string{"main"}},
			reason:  "no default branch to compare against",
		},
		"repository gone": {
			fixture: forkFixture{gone: true},
			reason:  "it is gone, renamed, or no longer public",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			routeForks(t, gh, map[string]forkFixture{"target/widget": tc.fixture})

			task := forkTask(t, gh, forkRepos("target/widget")...)
			if err := runCollector(task, Forks{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			f := forkOf(t, report, "target/widget")
			if f.State != model.ForkUnknown {
				t.Fatalf("state = %q, want %q", f.State, model.ForkUnknown)
			}
			if !strings.Contains(f.Reason, tc.reason) {
				t.Errorf("reason = %q, want it to say %q", f.Reason, tc.reason)
			}
			if len(f.Branches) != 0 || f.Ahead != 0 {
				t.Errorf("a fork that could not be compared carries findings: %+v", f)
			}
			if s, ok := statOf(report, "Forks compared with their parent"); !ok || s.Value != 0 {
				t.Errorf("forks compared = %+v (found %v), want 0", s, ok)
			}
		})
	}
}

// TestForksDropPrivateRepositories: GitHub answers relative to the caller, so
// a token sees forks and parents the public cannot. Both are dropped and both
// are counted, because a report on public exposure must read the same
// whoever runs it.
func TestForksDropPrivateRepositories(t *testing.T) {
	gh := newFakeGitHub(t)
	routeForks(t, gh, map[string]forkFixture{
		// Public when the inventory was read, private by the time it was
		// asked again. A saved scan makes that gap hours wide.
		"target/secret-fork": {private: true, parent: "acme-corp/widget", parentDefault: "main", branches: []string{"main"}},
		"target/widget":      {parent: "acme-corp/widget", parentPrivate: true, parentDefault: "main", branches: []string{"main"}},
	})

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(forkRepos("target/secret-fork", "target/widget")...)
	// A private fork the inventory itself knows about never reaches the
	// report, so it is counted here rather than asked about.
	task.AddRepos(model.Repo{FullName: "target/not-for-you", Owner: "target", Name: "not-for-you", Fork: true, Private: true})

	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Forks) != 0 {
		t.Errorf("forks = %v, want none: every one of them is private to somebody", forkNames(report))
	}
	if !hasWithheld(report, "forks", "1 fork(s) GitHub now reports as private") {
		t.Errorf("a fork that went private is not counted: %v", report.Warnings)
	}
	if !hasWithheld(report, "forks", "the repository they were forked from is private now") {
		t.Errorf("a private parent is not counted: %v", report.Warnings)
	}
	// Named nowhere this collector writes: not in a row, not in a warning.
	said := toJSON(t, report.Forks) + strings.Join(warningsOf(report, "forks"), " ")
	if strings.Contains(said, "secret-fork") || strings.Contains(said, "not-for-you") {
		t.Errorf("a private repository is named by this collector: %s", said)
	}
}

// TestForkBranchSharingNoHistoryIsTheForksOwn: GraphQL will not compare such
// a branch and answers null, and only GitHub's own 404 message tells that
// from a branch that is gone. Filed as a failed comparison it would hide the
// most complete change a fork can hold.
func TestForkBranchSharingNoHistoryIsTheForksOwn(t *testing.T) {
	gh := newFakeGitHub(t)
	routeForks(t, gh, map[string]forkFixture{
		"target/widget": {
			parent: "acme-corp/widget", parentDefault: "main",
			branches:   []string{"main", "from-scratch"},
			unresolved: []string{"from-scratch"},
			restStatus: http.StatusNotFound,
			restBody:   `{"message":"No common ancestor between main and target:from-scratch."}`,
		},
	})

	task := forkTask(t, gh, forkRepos("target/widget")...)
	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	f := forkOf(t, report, "target/widget")

	if f.State != model.ForkAhead {
		t.Fatalf("state = %q, want %q: a branch sharing no commit with the parent is entirely the fork's own", f.State, model.ForkAhead)
	}
	if got := forkBranchNames(f); len(got) != 1 || got[0] != "from-scratch" {
		t.Fatalf("branches = %v, want the unrelated one", got)
	}
	if b := f.Branches[0]; !b.Unrelated || b.Ahead != 0 {
		t.Errorf("branch = %+v, want it marked unrelated and counted as no commits: how many it holds was never measured", b)
	}
	if f.Ahead != 0 {
		t.Errorf("ahead = %d, want 0: an uncounted branch must not be given a number", f.Ahead)
	}
	if !hasNote(report, "forks", "No common ancestor") {
		t.Errorf("nothing explains the branch that was listed without a count: %v", report.Warnings)
	}
	if hasGap(report, "forks", "could not be compared") {
		t.Errorf("a branch that is wholly the fork's own was filed as a failure: %v", gapsOf(report, "forks"))
	}
	if f.BranchesChecked != 2 {
		t.Errorf("checked = %d, want both branches: the unrelated one was answered for", f.BranchesChecked)
	}
}

// TestForkBranchGoneIsAGapAndNotAFinding is the other 404: GitHub says
// nothing about a common ancestor, so the branch is gone or the parent is not
// served, and what it held is simply missing.
func TestForkBranchGoneIsAGapAndNotAFinding(t *testing.T) {
	gh := newFakeGitHub(t)
	routeForks(t, gh, map[string]forkFixture{
		"target/widget": {
			parent: "acme-corp/widget", parentDefault: "main",
			branches:   []string{"main", "vanished"},
			unresolved: []string{"vanished"},
			restStatus: http.StatusNotFound,
			restBody:   `{"message":"Not Found"}`,
		},
	})

	task := forkTask(t, gh, forkRepos("target/widget")...)
	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	f := forkOf(t, report, "target/widget")

	if f.State != model.ForkUnknown {
		t.Fatalf("state = %q, want %q: one of its two branches was never compared", f.State, model.ForkUnknown)
	}
	if f.BranchesChecked != 1 || f.BranchesSeen != 2 {
		t.Errorf("checked %d of %d, want 1 of 2", f.BranchesChecked, f.BranchesSeen)
	}
	if !hasGap(report, "forks", "without saying the two sides share no commit") {
		t.Errorf("a branch that could not be compared must be a gap: %v", report.Warnings)
	}
	if hasNote(report, "forks", "No common ancestor") {
		t.Errorf("a plain 404 was read as a branch sharing no history: %v", report.Warnings)
	}
}

// TestForkBranchGraphQLHiccupFallsBackToOneComparison: when GraphQL answers
// null and REST answers the comparison, the answer is used. The counts are
// GitHub's either way.
func TestForkBranchGraphQLHiccupFallsBackToOneComparison(t *testing.T) {
	gh := newFakeGitHub(t)
	routeForks(t, gh, map[string]forkFixture{
		"target/widget": {
			parent: "acme-corp/widget", parentDefault: "main",
			branches:   []string{"feature/deep/name"},
			unresolved: []string{"feature/deep/name"},
			restStatus: http.StatusOK,
			restBody: toJSON(t, map[string]any{
				"ahead_by": 2, "total_commits": 2,
				"commits": []any{
					map[string]any{"author": map[string]any{"login": "target"}},
					map[string]any{"author": nil},
				},
			}),
		},
	})

	task := forkTask(t, gh, forkRepos("target/widget")...)
	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	f := forkOf(t, report, "target/widget")

	if f.State != model.ForkAhead || f.Ahead != 2 || f.ByTarget != 1 {
		t.Fatalf("fork = %+v, want 2 ahead with 1 by the account", f)
	}
	// A branch name with slashes in it is what a pull request branch looks
	// like, and the comparison endpoint wants the slashes left alone.
	if n := len(gh.requestsTo("/repos/acme-corp/widget/compare/main...target:feature/deep/name")); n != 1 {
		t.Errorf("%d fallback comparison(s), want 1 at the path with its slashes intact", n)
	}
	if !strings.Contains(f.Prov.Source, "compare") {
		t.Errorf("provenance = %q, want it to name the comparison", f.Prov.Source)
	}
}

// TestForkWithMoreBranchesThanAreReadIsNotCalledUnchanged: one live fork has
// 723 branches. A cap is unavoidable, and a fork whose branches were not all
// compared must not be reported as holding nothing.
func TestForkWithMoreBranchesThanAreReadIsNotCalledUnchanged(t *testing.T) {
	branches := make([]string, 0, forkRefPage*forkRefPages+40)
	for i := 0; i < cap(branches); i++ {
		branches = append(branches, fmt.Sprintf("topic-%04d", i))
	}
	gh := newFakeGitHub(t)
	routeForks(t, gh, map[string]forkFixture{
		"target/widget": {
			parent: "acme-corp/widget", parentDefault: "main",
			branches: branches, pageSize: forkRefPage,
		},
	})

	task := forkTask(t, gh, forkRepos("target/widget")...)
	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	f := forkOf(t, report, "target/widget")

	if f.State != model.ForkUnknown {
		t.Fatalf("state = %q, want %q: forty of its branches were never compared", f.State, model.ForkUnknown)
	}
	if f.BranchesSeen != len(branches) {
		t.Errorf("seen = %d, want GitHub's own count of %d, which the refs page gives and a REST branch listing does not", f.BranchesSeen, len(branches))
	}
	if f.BranchesChecked != forkRefPage*forkRefPages {
		t.Errorf("checked = %d, want the %d that were read", f.BranchesChecked, forkRefPage*forkRefPages)
	}
	if !hasGap(report, "forks", "reported as not comparable rather than as holding nothing") {
		t.Errorf("the branch cap is not recorded: %v", report.Warnings)
	}
	// Three description pages, and the branches read compared in batches.
	wantBatches := forkRefPage * forkRefPages / forkCompareBatch
	if n := len(gh.requestsTo("/graphql")); n != forkRefPages+wantBatches {
		t.Errorf("%d request(s), want %d descriptions and %d comparison batches", n, forkRefPages, wantBatches)
	}
}

// TestForkRepoCapIsRecorded: the forks left unchecked are a gap, because
// commits that exist only in them are missing from the report.
func TestForkRepoCapIsRecorded(t *testing.T) {
	world := map[string]forkFixture{}
	var names []string
	for i := 0; i < 4; i++ {
		full := fmt.Sprintf("target/fork-%d", i)
		names = append(names, full)
		world[full] = forkFixture{parent: "acme-corp/widget", parentDefault: "main", branches: []string{"main"}}
	}
	gh := newFakeGitHub(t)
	routeForks(t, gh, world)

	opts := DefaultOptions()
	opts.ForkRepos = 2
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddRepos(forkRepos(names...)...)
	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if len(report.Forks) != 2 {
		t.Errorf("forks = %v, want the two the cap allowed", forkNames(report))
	}
	if !hasGap(report, "forks", "2 fork(s) of this account were not compared") {
		t.Errorf("the fork cap is not recorded: %v", report.Warnings)
	}
	if s, ok := statOf(report, "Forks compared with their parent"); !ok || s.Value != 2 || !strings.Contains(s.Note, "of 4 fork(s)") {
		t.Errorf("counter = %+v (found %v), want 2 of 4", s, ok)
	}
}

// TestForksOnlyTheAccountsOwnForks: a fork of the same repository owned by
// somebody else is not this account's work, and a login that merely starts
// with the target's is another account.
func TestForksOnlyTheAccountsOwnForks(t *testing.T) {
	gh := newFakeGitHub(t)
	routeForks(t, gh, map[string]forkFixture{
		"target/widget": {parent: "acme-corp/widget", parentDefault: "main", branches: []string{"main"}},
	})

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(forkRepos("target/widget", "a-friend/widget", "target-two/widget")...)
	// A repository of the account's own that is not a fork has no parent to
	// be compared against.
	task.AddRepos(model.Repo{FullName: "target/app", Owner: "target", Name: "app", Relation: "owned"})

	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if got := forkNames(report); len(got) != 1 || !strings.HasPrefix(got[0], "target/widget=") {
		t.Errorf("forks = %v, want only the account's own fork", got)
	}
}

// TestForksOffIsSaid: an empty section must never be mistaken for an empty
// truth, and this one is the only place a fork's own work is ever read.
func TestForksOffIsSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	opts := DefaultOptions()
	opts.ForkRepos = 0
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddRepos(forkRepos("target/widget")...)

	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if n := len(gh.requests()); n != 0 {
		t.Errorf("%d request(s) made with the collector off, want none", n)
	}
	if !hasGap(task.Report(), "forks", "which the contribution calendar never counts") {
		t.Errorf("a skipped collector must say what it leaves missing: %v", task.Report().Warnings)
	}
}

// TestForksAskNothingWithoutAToken: GitHub answers an anonymous caller 403 at
// the GraphQL endpoint, and the request by request alternative would spend
// the sixty an hour a deployment shares between all its visitors. The plan
// turns it off and says what it left unchecked.
func TestForksAskNothingWithoutAToken(t *testing.T) {
	if got := DefaultOptions().Anonymous().ForkRepos; got != 0 {
		t.Fatalf("the anonymous plan compares %d fork(s), want none", got)
	}
	gh := newFakeGitHub(t)
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions())
	task.AddRepos(forkRepos("target/widget")...)

	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if n := len(gh.requests()); n != 0 {
		t.Errorf("%d request(s) made with no token, want none: every one of them is taken from every other visitor", n)
	}
	report := task.Report()
	if !hasGap(report, "forks", "refuses a caller with no token") {
		t.Errorf("the anonymous plan must say why it checked nothing: %v", report.Warnings)
	}
	if len(report.Forks) != 0 {
		t.Errorf("forks = %v, want none", forkNames(report))
	}
}

// TestForksCancelledMidWayKeepsWhatWasRead: the fork read before the stop is
// kept, nothing more is asked, and the stop is not filed as a failure of
// GitHub's.
func TestForksCancelledMidWayKeepsWhatWasRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	world := map[string]forkFixture{
		"target/widget": {
			parent: "acme-corp/widget", parentDefault: "main",
			branches: []string{"fix-the-parser"},
			ahead:    map[string]int{"fix-the-parser": 1},
			authors:  map[string][]string{"fix-the-parser": {"target"}},
		},
		"target/gadget": {parent: "acme-corp/gadget", parentDefault: "main", branches: []string{"main"}},
	}
	gh := newFakeGitHub(t)
	routeForkDescriptions(t, gh, world)
	seen := 0
	// The scan is stopped while the first fork's comparison is in flight. The
	// answer still arrives and is still read: it was paid for.
	gh.graphql("compare(headRef:$h0)").replyFunc(func(r fakeRequest) fakeReply {
		seen++
		fx, _ := forkPick(t, world, r)
		cancel()
		return fakeReply{Status: http.StatusOK, Body: forkComparison(t, fx, r)}
	})

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(forkRepos("target/widget", "target/gadget")...)
	task.Begin(Forks{}.Name())
	err := Forks{}.Collect(ctx, task)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect returned %v, want the cancellation", err)
	}
	report := task.Report()

	if len(report.Forks) != 1 {
		t.Fatalf("forks = %v, want the one read before the stop", forkNames(report))
	}
	f := report.Forks[0]
	if f.State != model.ForkAhead || f.Ahead != 1 {
		t.Errorf("fork = %+v, want what was read kept as it was read", f)
	}
	if seen != 1 {
		t.Errorf("%d comparison batch(es) sent, want 1: nothing is asked once the scan is stopped", seen)
	}
	if !hasGap(report, "forks", "still to compare") {
		t.Errorf("a walk cut short must say how far it got: %v", report.Warnings)
	}
}

// TestForksWithNoForksSayNothingIsMissing: a source answering "nothing by
// that name" is an answer, not a gap.
func TestForksWithNoForksSayNothingIsMissing(t *testing.T) {
	gh := newFakeGitHub(t)
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(model.Repo{FullName: "target/app", Owner: "target", Name: "app", Relation: "owned"})

	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(gh.requests()); n != 0 {
		t.Errorf("%d request(s) made for an account with no forks, want none", n)
	}
	if len(gapsOf(report, "forks")) != 0 {
		t.Errorf("an account with no forks was filed as a gap: %v", gapsOf(report, "forks"))
	}
	if !hasNote(report, "forks", "owns no forks") {
		t.Errorf("an empty section must say why it is empty: %v", report.Warnings)
	}
}

// TestForkBranchLongerThanOnePageIsAFloor: GitHub's count stands, the
// attribution does not, and the difference is said rather than rounded over.
func TestForkBranchLongerThanOnePageIsAFloor(t *testing.T) {
	authors := make([]string, forkCommitPage)
	for i := range authors {
		authors[i] = "target"
	}
	gh := newFakeGitHub(t)
	routeForks(t, gh, map[string]forkFixture{
		"target/widget": {
			parent: "acme-corp/widget", parentDefault: "main",
			branches: []string{"long-lived"},
			ahead:    map[string]int{"long-lived": forkCommitPage + 25},
			authors:  map[string][]string{"long-lived": authors},
		},
	})

	task := forkTask(t, gh, forkRepos("target/widget")...)
	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	f := forkOf(t, report, "target/widget")

	if f.Ahead != forkCommitPage+25 {
		t.Errorf("ahead = %d, want GitHub's own count of %d: the list stops, the count does not", f.Ahead, forkCommitPage+25)
	}
	if f.Branches[0].Listed != forkCommitPage || f.ByTarget != forkCommitPage {
		t.Errorf("branch = %+v, want %d listed and attributed", f.Branches[0], forkCommitPage)
	}
	if !hasGap(report, "forks", "a floor and not a total") {
		t.Errorf("a partial attribution must say so: %v", report.Warnings)
	}
}

// TestForkComparisonFailureIsNotAnEmptyFork: the comparison failing is the
// one case most likely to be read as a clean fork, because the row would
// otherwise look exactly like one that was checked and held nothing.
func TestForkComparisonFailureIsNotAnEmptyFork(t *testing.T) {
	world := map[string]forkFixture{
		"target/widget": {parent: "acme-corp/widget", parentDefault: "main", branches: []string{"main", "wip"}},
	}
	gh := newFakeGitHub(t)
	routeForkDescriptions(t, gh, world)
	gh.graphql("compare(headRef:$h0)").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)

	task := forkTask(t, gh, forkRepos("target/widget")...)
	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	f := forkOf(t, report, "target/widget")

	if f.State != model.ForkUnknown {
		t.Fatalf("state = %q, want %q: not one of its branches was compared", f.State, model.ForkUnknown)
	}
	if f.BranchesChecked != 0 || f.BranchesSeen != 2 {
		t.Errorf("checked %d of %d, want 0 of 2", f.BranchesChecked, f.BranchesSeen)
	}
	if !hasGap(report, "forks", "2 branch(es) of target/widget could not be compared") {
		t.Errorf("a failed comparison must be a gap naming what is missing: %v", report.Warnings)
	}
}

// TestForkUnresolvedBranchesBeyondTheAllowance: the one branch at a time
// question is a core request each, so it is capped. The branches past the cap
// are a gap and not a quiet nothing.
func TestForkUnresolvedBranchesBeyondTheAllowance(t *testing.T) {
	var branches []string
	for i := 0; i < forkReasonLookups+2; i++ {
		branches = append(branches, fmt.Sprintf("orphan-%02d", i))
	}
	gh := newFakeGitHub(t)
	routeForks(t, gh, map[string]forkFixture{
		"target/widget": {
			parent: "acme-corp/widget", parentDefault: "main",
			branches: branches, unresolved: branches,
			restStatus: http.StatusNotFound,
			restBody:   `{"message":"No common ancestor between main and target:orphan."}`,
		},
	})

	task := forkTask(t, gh, forkRepos("target/widget")...)
	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	f := forkOf(t, report, "target/widget")

	if len(f.Branches) != forkReasonLookups {
		t.Errorf("%d branch(es) recorded, want the %d the allowance paid for", len(f.Branches), forkReasonLookups)
	}
	if f.State != model.ForkAhead {
		t.Errorf("state = %q, want %q: ten of its branches share no commit with the parent", f.State, model.ForkAhead)
	}
	if !hasGap(report, "forks", "GitHub was not asked why") {
		t.Errorf("the branches past the allowance must be a gap: %v", report.Warnings)
	}
	if n := len(gh.requests()) - len(gh.requestsTo("/graphql")); n != forkReasonLookups {
		t.Errorf("%d one at a time comparison(s), want %d", n, forkReasonLookups)
	}
}

// TestForkDescriptionFailureIsAForkNobodyKnowsAbout: a fork GitHub would not
// describe still gets a row, because an absent row reads as a fork that was
// never looked at and an empty one reads as a fork with nothing in it.
func TestForkDescriptionFailureIsAForkNobodyKnowsAbout(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(`refs(refPrefix:"refs/heads/"`).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)

	task := forkTask(t, gh, forkRepos("target/widget")...)
	if err := runCollector(task, Forks{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	f := forkOf(t, report, "target/widget")

	if f.State != model.ForkUnknown || !strings.Contains(f.Reason, "would not describe it") {
		t.Errorf("fork = %+v, want a row saying nothing could be read about it", f)
	}
	if s, ok := statOf(report, "Forks compared with their parent"); !ok || !strings.Contains(s.Note, "1 could not be compared") {
		t.Errorf("counter = %+v (found %v), want the one that failed counted", s, ok)
	}
}
