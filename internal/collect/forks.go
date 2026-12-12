package collect

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/limiter"
	"github.com/sondt99/gosint/internal/model"
)

// Forks compares every fork the account owns with the repository it was
// forked from, and says one of three things about each: it holds commits the
// parent does not, it was checked and holds none, or it could not be compared
// and why. Never a silent nothing.
//
// This exists because no other collector can see into a fork. The commit walk
// ranks repositories by the contributions calendar, and the calendar does not
// count a commit made in a fork until it is merged into the parent, which
// contribs.go says of itself. So a fork holding unmerged work has no row
// there, is never a candidate, and is never walked, whatever --commit-repos
// says. The inventory keeps the account's own forks on purpose, and until now
// the report showed them with nothing beside them, which reads as a fork that
// was never touched.
//
// Four things decide how this is done, each of them measured against live
// public repositories on 2026-12-12:
//
//   - Changed means ahead of the parent, which is a comparison and not a
//     listing. A fork inherits its parent's whole history, so asking a fork
//     for commits?author={login} answers for the parent too: an account that
//     ever contributed upstream has "its commits" in every fork of that
//     repository, strangers' forks included.
//   - Fork work sits on branches other than the default, because that is what
//     a pull request is made from. Of the forks of one public account that
//     held anything of their own, every one held it on a branch other than
//     the default, and most held nothing at all on the default branch.
//     Checking the default branch alone would have found none of it.
//   - One GraphQL request compares many branches at once. Measured: twenty
//     aliased compare fields under the parent's default branch ref, each
//     carrying up to a hundred commits and their authors, came back as one
//     request of cost 1 (nodeCount 2000). The REST comparison the same work
//     needs is one core request per branch. One live fork has 723 branches:
//     8 REST pages plus 723 core requests against 8 plus 29 GraphQL requests
//     of cost 1 each. GraphQL is not an optimisation here, it is what makes
//     checking every branch affordable at all. The refs page also carries
//     refs.totalCount, so a fork with more branches than are read still
//     reports its true branch count; the REST branch listing gives no count,
//     only a Link header saying there is more.
//   - The REST comparison is still used, for one branch at a time, when
//     GraphQL answers null for a branch. Only GitHub's own 404 message tells
//     a branch that is gone from one that shares no commit with the parent.
//
// What is deliberately NOT used: the fork's pushed_at against its created_at,
// offered as a free first filter from data already held. It was measured and
// it is unsound in both directions. A live fork of a public repository has
// pushed_at two days BEFORE its created_at and still holds two branches its
// parent does not, because the parent deleted those branches after the fork
// was taken and the fork kept them; their commits predate the fork by six
// months. A filter built on pushed_at would rule that fork out and hide
// exactly the work this collector exists to find. In the other direction a
// "Sync fork" click is a push, so a later pushed_at never means a fork was
// changed either. It is used for nothing, not even for ordering, because an
// ordering under a cap decides what goes unchecked.
//
// No address is recorded here at all. The commits that put a fork ahead are
// counted and attributed by login only: a fork keeps whatever its owner
// pulled in, and on the live fork above every ahead commit was written by
// somebody else.
type Forks struct{}

// Name implements Collector.
func (Forks) Name() string { return "forks" }

const (
	forkSource = "graphql:repository.parent.defaultBranchRef.compare(headRef:\"{fork_owner}:{branch}\")"
	// forkRESTSource is the one branch at a time fallback, asked only when
	// GraphQL would not say what happened.
	forkRESTSource = "GET /repos/{parent}/compare/{parent_default}...{fork_owner}:{branch}"

	// forkRefPage is how many branch names one refs page returns, the GraphQL
	// maximum, and forkRefPages how many such pages are read per fork.
	forkRefPage  = 100
	forkRefPages = 3

	// forkCompareBatch is how many branches one GraphQL request compares.
	// Measured at twenty with a hundred commits each: cost 1, nodeCount 2000.
	// Twenty five keeps the node count far inside what GitHub allows while
	// holding the query text short.
	forkCompareBatch = 25

	// forkCommitPage is how many of a comparison's commits are listed and
	// attributed. GitHub states the true number alongside either way, so past
	// this the count stays right and only the attribution is partial.
	forkCommitPage = 100

	// forkReasonLookups caps the REST comparisons spent across a whole scan
	// on finding out why GraphQL would not compare a branch. They are one
	// core request each and are only ever needed for an odd branch.
	forkReasonLookups = 10
)

// forkRepoQuery reads what is needed before any comparison: whether the fork
// is private now, what it was forked from, and the names of its branches.
//
// isPrivate is asked although the inventory already refuses private
// repositories: GitHub answers relative to the caller, the inventory may come
// from a saved scan, and a repository made private since must not be compared
// with a token and written into a report about what the public can see.
const forkRepoQuery = `query($o:String!,$n:String!,$after:String){
  repository(owner:$o,name:$n){
    isPrivate
    parent{
      nameWithOwner
      isPrivate
      defaultBranchRef{ name }
    }
    refs(refPrefix:"refs/heads/",first:100,after:$after){
      totalCount
      pageInfo{ hasNextPage endCursor }
      nodes{ name }
    }
  }
}`

// forkRepoReply is the answer to forkRepoQuery.
type forkRepoReply struct {
	Repository *struct {
		IsPrivate bool `json:"isPrivate"`
		Parent    *struct {
			NameWithOwner    string `json:"nameWithOwner"`
			IsPrivate        bool   `json:"isPrivate"`
			DefaultBranchRef *struct {
				Name string `json:"name"`
			} `json:"defaultBranchRef"`
		} `json:"parent"`
		Refs struct {
			TotalCount int `json:"totalCount"`
			PageInfo   struct {
				HasNextPage bool   `json:"hasNextPage"`
				EndCursor   string `json:"endCursor"`
			} `json:"pageInfo"`
			Nodes []struct {
				Name string `json:"name"`
			} `json:"nodes"`
		} `json:"refs"`
	} `json:"repository"`
}

// forkCompareReply is the answer to a batch of comparisons. The aliases are
// built from an index, so the parent's branch ref is decoded as a map: a
// struct cannot have one field per branch.
type forkCompareReply struct {
	Repository *struct {
		Parent *struct {
			DefaultBranchRef map[string]*forkCompare `json:"defaultBranchRef"`
		} `json:"parent"`
	} `json:"repository"`
}

// forkCompare is one comparison. aheadBy is GitHub's count of the commits the
// branch holds and the parent's default branch does not, and it is the truth:
// the commit list stops at what was asked for, the count never does.
type forkCompare struct {
	AheadBy int `json:"aheadBy"`
	Commits struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			// Author.User is null for a commit whose address GitHub never
			// matched to an account. Such a commit counts towards the branch
			// and not towards the account.
			Author *struct {
				User *struct {
					Login string `json:"login"`
				} `json:"user"`
			} `json:"author"`
		} `json:"nodes"`
	} `json:"commits"`
}

// forkRun carries one run's records and counters, so the walk below does not
// thread a dozen named returns through itself.
type forkRun struct {
	target string
	out    []model.Fork
	// compared is how many forks a comparison was actually run on.
	compared int
	// ahead is how many of those hold commits their parent does not, with
	// commits and byTarget the totals over them.
	ahead, commits, byTarget int
	// unknown counts forks whose record says they could not be compared, in
	// whole or on some of their branches.
	unknown int
	// privateFork and privateParent count what was dropped for being private.
	privateFork, privateParent int
	// cappedBranches counts forks with more branches than are read, and
	// uncounted the branches of theirs that were never compared.
	cappedBranches, uncounted int
	// unrelated counts branches that share no commit with the parent at all.
	unrelated int
	// unlisted counts branches holding more ahead commits than were listed,
	// so the account's share of them is a floor.
	unlisted int
	// reasonSpent is how many REST comparisons have gone on finding out why
	// GraphQL would not compare a branch, and unexplained how many branches
	// were left without an answer.
	reasonSpent, unexplained int
	// stopped is how many forks were left when the walk was cut short.
	stopped int
}

// Collect implements Collector.
func (f Forks) Collect(ctx context.Context, t *Task) error {
	limit := t.Opts.ForkRepos
	if limit <= 0 {
		t.Warn(f.Name(), "the account's own forks were not compared with the repositories they were forked from in this scan, so commits that exist only in a fork, which the contribution calendar never counts, are missing from this report")
		return nil
	}
	if t.Anonymous() {
		// Measured: GitHub answers an anonymous caller 403 at the GraphQL
		// endpoint, and the REST comparison that would replace it costs one
		// core request per branch out of the sixty an hour every visitor of a
		// deployment shares, of which a scan already spends about 28.
		t.Warn(f.Name(), "the account's own forks were not compared with their parents: the comparison needs GraphQL, which GitHub refuses a caller with no token, and the request by request alternative costs one request per branch out of the sixty an hour this deployment shares between all its visitors. Commits that exist only in a fork are missing from this report")
		return nil
	}

	forks, inventoryPrivate := f.own(t)
	if inventoryPrivate > 0 {
		t.Withheld(f.Name(), "%d fork(s) the inventory marks as private were not compared: only the scanning token can see them", inventoryPrivate)
	}
	if len(forks) == 0 {
		t.Note(f.Name(), "this account owns no forks, so there is nothing here to compare: this section is only ever about a fork the account itself owns")
		return nil
	}
	owned := len(forks)
	// The cap keeps the inventory's own order and nothing cleverer, because
	// no cheap signal ranks forks soundly. pushed_at is the obvious candidate
	// and it was measured and rejected (see the comment on this collector), so
	// ranking by it would decide which forks go unchecked with a number that
	// is wrong in both directions.
	skipped := 0
	if len(forks) > limit {
		skipped = len(forks) - limit
		forks = forks[:limit]
	}

	run := &forkRun{target: t.Target}
	for i, repo := range forks {
		if ctx.Err() != nil {
			run.stopped = len(forks) - i
			break
		}
		t.Say(f.Name(), "comparing fork %d of %d", i+1, len(forks))
		// one records something for every fork it is given. An error from it
		// means the walk itself cannot go on: the scan was cancelled, or the
		// request allowance is spent and every later request would be refused
		// the same way.
		if err := f.one(ctx, t, repo, run); err != nil {
			run.stopped = len(forks) - i
			break
		}
	}

	// Written whatever happened, cancellation included: what was read is true,
	// and the runner records that the collector was cut short.
	if len(run.out) > 0 {
		t.SetForks(run.out)
	}

	if skipped > 0 {
		t.Warn(f.Name(), "%d fork(s) of this account were not compared with their parents: this scan compares the first %d of the %d it owns, in inventory order. Commits that exist only in those forks are missing from this report", skipped, limit, owned)
	}
	if run.stopped > 0 {
		t.Warn(f.Name(), "the walk stopped with %d fork(s) still to compare, so commits that exist only in them are missing from this report", run.stopped)
	}
	if run.privateFork > 0 {
		t.Withheld(f.Name(), "%d fork(s) GitHub now reports as private were not compared: only the scanning token can see them", run.privateFork)
	}
	if run.privateParent > 0 {
		t.Withheld(f.Name(), "%d fork(s) were not compared because the repository they were forked from is private now: the comparison would be answered from what the scanning token can see, and no outside observer can see any of it", run.privateParent)
	}
	if run.cappedBranches > 0 {
		t.Warn(f.Name(), "%d fork(s) have more branches than this scan reads (%d each): %d branch(es) were not compared, and those forks are reported as not comparable rather than as holding nothing", run.cappedBranches, forkRefPage*forkRefPages, run.uncounted)
	}
	if run.unrelated > 0 {
		t.Note(f.Name(), "%d branch(es) share no commit at all with the parent's default branch, which GitHub refuses to compare and explains as \"No common ancestor\". Every commit on such a branch is the fork's own; how many that is was not counted, so those branches are listed and add nothing to the commit totals", run.unrelated)
	}
	if run.unlisted > 0 {
		t.Warn(f.Name(), "%d branch(es) hold more commits than the newest %d that were listed. The commit counts are GitHub's own and stand, but the share written by this account was worked out from the commits listed, so on those branches it is a floor and not a total", run.unlisted, forkCommitPage)
	}
	if run.unexplained > 0 {
		t.Warn(f.Name(), "%d branch(es) could not be compared, so what they hold is missing from this report and the forks they belong to are not described by their branches alone", run.unexplained)
	}

	// The sentence that keeps "holds nothing of its own" honest. Without it a
	// reader takes it for "this account never changed this fork", which is a
	// different and much stronger claim than anything that was measured.
	t.Note(f.Name(), "a fork reported as holding nothing of its own holds nothing on the branches it has right now, which is what was compared. A branch deleted after its pull request was merged leaves nothing behind on the fork, so work that was once on such a branch cannot appear here at all: the pull request list is the only trace of it")

	t.AddStats(
		model.Stat{Label: "Forks compared with their parent", Value: run.compared,
			Note: fmt.Sprintf("of %d fork(s) this account owns. %d could not be compared, or not on every branch they have", owned, run.unknown)},
		model.Stat{Label: "Forks holding commits their parent does not", Value: run.ahead,
			Note: "a fork the account changed and never merged upstream. GitHub does not count such a commit in the contribution calendar, so none of this is in the calendar or in the commit walk that is ranked by it"},
		model.Stat{Label: "Commits held only in a fork", Value: run.commits,
			Note: fmt.Sprintf("GitHub's own count over the branches compared, of which %d are attributed to this account and the rest to other people: a fork keeps whatever its owner pulled in, and branches the parent later deleted stay on the fork with their original authors", run.byTarget)},
	)
	return ctx.Err()
}

// own returns the forks the account itself owns, in inventory order, and how
// many of them the inventory itself marks private.
func (f Forks) own(t *Task) ([]model.Repo, int) {
	owner := strings.ToLower(t.Target) + "/"
	var out []model.Repo
	private := 0
	for _, r := range t.SnapshotRepos() {
		if !r.Fork || !ValidRepoName(r.FullName) {
			continue
		}
		// Somebody else's fork of the same repository is not this account's
		// work, and a login that merely starts with the target's is another
		// account: the slash is what makes the test exact.
		if !strings.HasPrefix(strings.ToLower(r.FullName), owner) {
			continue
		}
		if r.Private {
			private++
			continue
		}
		out = append(out, r)
	}
	return out, private
}

// one compares a single fork with its parent and always records a row for it.
// An error means the walk cannot go on at all.
func (f Forks) one(ctx context.Context, t *Task, repo model.Repo, run *forkRun) error {
	owner, name, _ := strings.Cut(repo.FullName, "/")

	parent, parentDefault, branches, seen, err := f.describe(ctx, t, owner, name, run)
	switch {
	case err != nil && (ctx.Err() != nil || errors.Is(err, limiter.ErrExhausted)):
		return err
	case err != nil:
		f.notComparable(run, repo.FullName, fmt.Sprintf("GitHub would not describe it (%v), so the repository it was forked from and the branches it has are both unknown", err))
		return nil
	case parent == "":
		// describe recorded why and counted it.
		return nil
	}

	rec := model.Fork{
		Repo: repo.FullName, Parent: parent, ParentDefault: parentDefault,
		BranchesSeen: seen, State: model.ForkSame,
		Prov: Prov(forkSource, model.Verified,
			fmt.Sprintf("every branch of %s that was read was compared with %s of %s. Ahead is GitHub's own count of commits the branch holds and the parent does not: a comparison, never a listing, because a fork carries the parent's whole history", repo.FullName, parentDefault, parent)),
	}
	if seen > len(branches) {
		run.cappedBranches++
		run.uncounted += seen - len(branches)
	}

	var stop error
	for start := 0; start < len(branches) && stop == nil; start += forkCompareBatch {
		if ctx.Err() != nil {
			stop = ctx.Err()
			break
		}
		end := min(start+forkCompareBatch, len(branches))
		stop = f.compare(ctx, t, owner, name, parent, parentDefault, branches[start:end], &rec, run)
	}

	switch {
	case len(rec.Branches) > 0:
		rec.State = model.ForkAhead
	case rec.BranchesChecked < rec.BranchesSeen:
		// Nothing was found and not everything was looked at. Calling that
		// "holds nothing of its own" would be the lie this collector exists
		// to prevent.
		rec.State = model.ForkUnknown
		rec.Reason = fmt.Sprintf("%d of its %d branches were compared and none of those held anything the parent does not, so what the other %d hold is unknown",
			rec.BranchesChecked, rec.BranchesSeen, rec.BranchesSeen-rec.BranchesChecked)
	}
	if rec.State == model.ForkUnknown {
		run.unknown++
	}
	run.compared++
	if rec.State == model.ForkAhead {
		run.ahead++
		run.commits += rec.Ahead
		run.byTarget += rec.ByTarget
	}
	run.out = append(run.out, rec)
	return stop
}

// describe reads the fork's parent and the names of its branches. seen is
// GitHub's own count of the branches it has, which can be larger than the
// names returned. An empty parent means the fork was already recorded as not
// comparable and the caller is done with it.
func (f Forks) describe(ctx context.Context, t *Task, owner, name string, run *forkRun) (parent, parentDefault string, branches []string, seen int, err error) {
	full := owner + "/" + name
	cursor := ""
	for page := 0; page < forkRefPages; page++ {
		vars := map[string]any{"o": owner, "n": name}
		if cursor != "" {
			vars["after"] = cursor
		}
		var reply forkRepoReply
		if err := t.Client.GraphQL(ctx, forkRepoQuery, vars, &reply); err != nil {
			// A partial answer still carries the repository, so what arrived
			// is used and what did not is said. Anything else goes back up.
			var partial *ghclient.PartialError
			if !errors.As(err, &partial) || reply.Repository == nil {
				return "", "", nil, 0, err
			}
			t.Warn(f.Name(), "%s was described only in part (%v), so branches of it may be missing from the comparison", full, err)
		}
		if reply.Repository == nil {
			if page > 0 {
				// The parent and some branches are already in hand. They stay,
				// and the fork's own record says fewer branches were compared
				// than it has, which is what keeps it out of "holds nothing".
				t.Warn(f.Name(), "the branch list of %s broke off after %d of its %d branches, so the rest were not compared", full, len(branches), seen)
				break
			}
			f.notComparable(run, full, "GitHub returned nothing for it: it is gone, renamed, or no longer public")
			return "", "", nil, 0, nil
		}
		if page == 0 {
			r := reply.Repository
			switch {
			case r.IsPrivate:
				run.privateFork++
				return "", "", nil, 0, nil
			case r.Parent == nil:
				// The inventory calls it a fork and GitHub names no parent for
				// it: the parent was deleted or made private, and GitHub
				// promotes what is left of the network. There is nothing to
				// compare against, which is not the same as nothing to find.
				f.notComparable(run, full, "GitHub no longer names a repository it was forked from, so the parent is gone or private now and there is nothing to compare it against")
				return "", "", nil, 0, nil
			case r.Parent.IsPrivate:
				run.privateParent++
				return "", "", nil, 0, nil
			case r.Parent.DefaultBranchRef == nil || r.Parent.DefaultBranchRef.Name == "":
				f.notComparable(run, full, "the repository it was forked from has no default branch to compare against, which is what an empty repository looks like")
				return "", "", nil, 0, nil
			}
			parent, parentDefault = r.Parent.NameWithOwner, r.Parent.DefaultBranchRef.Name
			seen = r.Refs.TotalCount
		}
		for _, node := range reply.Repository.Refs.Nodes {
			if node.Name != "" {
				branches = append(branches, node.Name)
			}
		}
		if !reply.Repository.Refs.PageInfo.HasNextPage {
			break
		}
		cursor = reply.Repository.Refs.PageInfo.EndCursor
	}
	// totalCount is GitHub's and is what the fork's record reports, but a
	// count below the names actually handed over would make the record say
	// fewer branches exist than were compared.
	if seen < len(branches) {
		seen = len(branches)
	}
	return parent, parentDefault, branches, seen, nil
}

// notComparable records a fork that nothing could be compared on, with why.
func (f Forks) notComparable(run *forkRun, full, reason string) {
	run.unknown++
	run.out = append(run.out, model.Fork{
		Repo: full, State: model.ForkUnknown, Reason: reason,
		Prov: Prov(forkSource, model.Verified,
			"the comparison with the parent could not be made, so nothing at all is claimed about what this fork holds"),
	})
}

// compare runs one batch of branch comparisons and folds the answers into rec.
// An error means the walk cannot go on.
func (f Forks) compare(ctx context.Context, t *Task, owner, name, parent, parentDefault string, branches []string, rec *model.Fork, run *forkRun) error {
	query, vars := forkCompareQuery(owner, name, branches)
	var reply forkCompareReply
	if err := t.Client.GraphQL(ctx, query, vars, &reply); err != nil {
		// A branch GitHub will not compare comes back as a null alias beside
		// a NOT_FOUND error naming it. That is the ordinary case here and not
		// a failure of the request: the nulls are picked up one at a time
		// below, where GitHub is asked what it meant.
		var partial *ghclient.PartialError
		if !errors.As(err, &partial) {
			if ctx.Err() != nil || errors.Is(err, limiter.ErrExhausted) {
				return err
			}
			run.unexplained += len(branches)
			t.Warn(f.Name(), "%d branch(es) of %s could not be compared with %s (%v), so what they hold is missing from this report", len(branches), rec.Repo, parent, err)
			return nil
		}
	}
	if reply.Repository == nil || reply.Repository.Parent == nil {
		run.unexplained += len(branches)
		t.Warn(f.Name(), "GitHub answered the comparison of %d branch(es) of %s with %s without naming the parent at all, so what those branches hold is missing from this report", len(branches), rec.Repo, parent)
		return nil
	}
	answers := reply.Repository.Parent.DefaultBranchRef

	for i, branch := range branches {
		cmp := answers[forkAlias(i)]
		if cmp == nil {
			// The only step left that sends anything, so the only one a
			// cancelled scan has to stop at. The answers already in hand are
			// read whatever happens: they were paid for, and dropping them
			// would lose a finding to a stop that did not reach GitHub.
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := f.unresolved(ctx, t, owner, parent, parentDefault, branch, rec, run); err != nil {
				return err
			}
			continue
		}
		rec.BranchesChecked++
		if cmp.AheadBy <= 0 {
			continue
		}
		listed, byTarget := 0, 0
		for _, node := range cmp.Commits.Nodes {
			listed++
			if node.Author != nil && node.Author.User != nil && strings.EqualFold(node.Author.User.Login, run.target) {
				byTarget++
			}
		}
		f.ahead(rec, run, parent, parentDefault, owner, branch, cmp.AheadBy, listed, byTarget)
	}
	return nil
}

// ahead records one branch that holds commits the parent does not.
func (f Forks) ahead(rec *model.Fork, run *forkRun, parent, parentDefault, owner, branch string, count, listed, byTarget int) {
	if listed < count {
		run.unlisted++
	}
	rec.Ahead += count
	rec.ByTarget += byTarget
	rec.Branches = append(rec.Branches, model.ForkBranch{
		Name: branch, Ahead: count, Listed: listed, ByTarget: byTarget,
		URL: forkCompareURL(parent, parentDefault, owner, branch),
	})
}

// unresolved asks REST why GraphQL would not compare one branch.
//
// Only GitHub's own 404 message tells the two cases apart. "No common
// ancestor" is a branch that shares no commit with the parent at all, so every
// commit on it is the fork's own: the most complete change there is, and
// filing it as a failed comparison would hide it. Any other 404 is a branch
// that is gone or a parent that is not served. removed.go measured the exact
// wording on 381 live pushes and it was the same every time, which is why
// there is one spelling of it in this package and not two.
func (f Forks) unresolved(ctx context.Context, t *Task, owner, parent, parentDefault, branch string, rec *model.Fork, run *forkRun) error {
	if run.reasonSpent >= forkReasonLookups {
		run.unexplained++
		t.Warn(f.Name(), "the branch %s of %s could not be compared and GitHub was not asked why: this scan spends at most %d requests on that question. What that branch holds is missing from this report", branch, rec.Repo, forkReasonLookups)
		return nil
	}
	run.reasonSpent++

	var cmp struct {
		AheadBy      int `json:"ahead_by"`
		TotalCommits int `json:"total_commits"`
		Commits      []struct {
			Author *struct {
				Login string `json:"login"`
			} `json:"author"`
		} `json:"commits"`
	}
	path := fmt.Sprintf("/repos/%s/compare/%s...%s:%s", parent, forkRefPath(parentDefault), owner, forkRefPath(branch))
	err := t.Client.GetJSON(ctx, path, &cmp)
	switch {
	case err != nil && ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, limiter.ErrExhausted):
		return err
	case errors.Is(err, ghclient.ErrNotFound):
		if msg, _ := ghclient.NotFoundMessage(err); strings.Contains(msg, removedNoAncestor) {
			run.unrelated++
			rec.BranchesChecked++
			rec.Branches = append(rec.Branches, model.ForkBranch{
				Name: branch, Unrelated: true,
				URL: forkCompareURL(parent, parentDefault, owner, branch),
			})
			return nil
		}
		run.unexplained++
		t.Warn(f.Name(), "the branch %s of %s could not be compared with %s: GitHub answered 404 without saying the two sides share no commit, so the branch is gone or the parent is not served now. What it holds is missing from this report", branch, rec.Repo, parent)
		return nil
	case err != nil:
		run.unexplained++
		t.Warn(f.Name(), "the branch %s of %s could not be compared with %s (%v), so what it holds is missing from this report", branch, rec.Repo, parent, err)
		return nil
	}

	// GraphQL would not answer and REST did. The counts are GitHub's either
	// way, so the branch is recorded from this answer, with its own source.
	rec.BranchesChecked++
	count := max(cmp.AheadBy, cmp.TotalCommits)
	if count <= 0 {
		return nil
	}
	listed, byTarget := 0, 0
	for _, c := range cmp.Commits {
		listed++
		if c.Author != nil && strings.EqualFold(c.Author.Login, run.target) {
			byTarget++
		}
	}
	f.ahead(rec, run, parent, parentDefault, owner, branch, count, listed, byTarget)
	// Said once however many branches took this road, so the note does not
	// grow a sentence per branch.
	if rec.Prov.Source != forkRESTSource {
		rec.Prov = Prov(forkRESTSource, model.Verified, rec.Prov.Note+". At least one branch was compared one at a time, because GitHub would not compare it in a batch")
	}
	return nil
}

// forkCompareQuery builds the batched comparison. Every branch name travels as
// a GraphQL variable and never as query text: a branch name is whatever its
// author typed, and only the aliases are built here, from an index.
func forkCompareQuery(owner, name string, branches []string) (string, map[string]any) {
	var b strings.Builder
	vars := map[string]any{"o": owner, "n": name}
	b.WriteString("query($o:String!,$n:String!")
	for i := range branches {
		fmt.Fprintf(&b, ",$h%d:String!", i)
	}
	b.WriteString("){repository(owner:$o,name:$n){parent{defaultBranchRef{")
	for i, branch := range branches {
		fmt.Fprintf(&b, "%s: compare(headRef:$h%d){aheadBy commits(first:%d){totalCount nodes{author{user{login}}}}} ",
			forkAlias(i), i, forkCommitPage)
		vars[fmt.Sprintf("h%d", i)] = owner + ":" + branch
	}
	b.WriteString("}}}}")
	return b.String(), vars
}

// forkAlias names one comparison in a batch.
func forkAlias(i int) string { return fmt.Sprintf("b%d", i) }

// forkRefPath escapes a branch name for a REST path. A branch name may hold a
// per cent or a hash, which would otherwise end the path or start a fragment,
// and it very often holds a slash, which the comparison endpoint wants left
// alone: measured against a live branch named with one.
func forkRefPath(ref string) string {
	return strings.ReplaceAll(url.PathEscape(ref), "%2F", "/")
}

// forkCompareURL is the page a reader opens to see the comparison for
// themselves. It is built and not read back from an answer: GitHub writes the
// same address, and this one cannot point anywhere else.
func forkCompareURL(parent, parentDefault, owner, branch string) string {
	return "https://github.com/" + parent + "/compare/" + parentDefault + "..." + owner + ":" + branch
}
