package collect

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sondt99/gosint/internal/dedupe"
	"github.com/sondt99/gosint/internal/model"
)

// Commits pulls per repository commit detail for the target.
//
// This is where the fork trap lives. search/commits?q=author:X reported 410364
// hits on 2026-12-11 for a target whose real authored commit count is in the
// low thousands, because every fork of a repository re-counts every commit it
// inherited. The raw number is not a commit count, it is a sighting count, and
// reporting it as a commit count makes the whole tool worthless.
//
// So every commit this collector sees goes through dedupe.CommitSet, which
// keys on SHA and tracks repository sightings separately. Both numbers are
// published, labelled so they can never be read as the same thing.
type Commits struct{}

// Name implements Collector.
func (Commits) Name() string { return "commits" }

const (
	commitSource = "rest:/repos/{full}/commits?author={login}"

	// commitWorkers bounds concurrency against the core bucket (5000/hour).
	commitWorkers = 6

	// commitPageSize is the REST maximum and what ghclient.Paginate requests.
	commitPageSize = 100
)

// commitTarget is one repository queued for a commit walk.
type commitTarget struct {
	full    string
	commits int
	isFork  bool
}

// commitJSON is the REST commit payload.
//
// author (top level) is the LINKED GitHub account and is nullable: a commit
// whose email never matched an account has commit.author.email but no login.
// commit.author is the git trailer, which is attacker controllable, so the two
// must stay separate fields in the report.
type commitJSON struct {
	SHA     string `json:"sha"`
	HTMLURL string `json:"html_url"`
	Commit  struct {
		Message string `json:"message"`
		Author  struct {
			Name  string    `json:"name"`
			Email string    `json:"email"`
			Date  time.Time `json:"date"`
		} `json:"author"`
		Committer struct {
			Date time.Time `json:"date"`
		} `json:"committer"`
		Verification struct {
			Verified bool `json:"verified"`
			// Reason is GitHub's own word for its verdict, and signature
			// is the signature itself, from which the key that made it is
			// read. Neither comes back on a commit found by search.
			Reason    string `json:"reason"`
			Signature string `json:"signature"`
		} `json:"verification"`
	} `json:"commit"`
	Author *struct {
		Login string `json:"login"`
	} `json:"author"`
}

// Collect implements Collector.
func (c Commits) Collect(ctx context.Context, t *Task) error {
	// The full walk costs one core request per page per repository. That is
	// fine with a token and Deep on, and impossible on the 60 an hour an
	// anonymous caller gets, so those runs take a sample through search.
	if !t.Opts.Deep || t.Anonymous() {
		if t.Opts.CommitSearchPages > 0 {
			err := c.sampleBySearch(ctx, t, false)
			// Says that signatures were not read, rather than leaving the
			// section empty: search returns neither the signature nor
			// GitHub's verdict on one.
			summariseSigning(ctx, t, c.Name())
			return err
		}
		// An empty commits section must never read as "this person wrote no
		// code", so the skip is recorded as loudly as a failure would be.
		t.Warn(c.Name(), "commit detail was not collected in this scan, so commits, co-authors and the addresses found in them are absent")
		return nil
	}

	// A full scan takes the search sample too, before the walk. The walk only
	// visits the most active repositories, and measured on a real account the
	// search sample held 176 commits the walk never reached, sitting in
	// repositories below that cut. The two are merged by hash further down.
	if t.Opts.CommitSearchPages > 0 {
		if err := c.sampleBySearch(ctx, t, true); err != nil {
			return err
		}
	}

	forks := commitForkFlags(t)
	targets, dropped := commitWorkList(t, forks)
	if len(targets) == 0 {
		t.Warn(c.Name(), "no repositories to walk, no commit detail was collected")
		return nil
	}
	if dropped > 0 {
		t.Warn(c.Name(), "walked the %d most active repositories commit by commit, %d others were not walked", len(targets), dropped)
	}

	jobs := make(chan commitTarget)
	var (
		mu  sync.Mutex
		all []model.Commit
		wg  sync.WaitGroup
	)
	for i := 0; i < commitWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tgt := range jobs {
				if ctx.Err() != nil {
					return
				}
				got, err := c.repoCommits(ctx, t, tgt.full)
				if err != nil {
					// 409 on an empty repository, 404 on a renamed one. Neither
					// is worth losing the other twenty four repositories over.
					t.Warn(c.Name(), "commits for %s failed: %v", tgt.full, err)
					continue
				}
				if len(got) == 0 {
					continue
				}
				mu.Lock()
				all = append(all, got...)
				mu.Unlock()
			}
		}()
	}

	queued := 0
feed:
	for _, tgt := range targets {
		select {
		case <-ctx.Done():
			break feed
		case jobs <- tgt:
			queued++
		}
	}
	close(jobs)
	wg.Wait()

	if queued < len(targets) {
		t.Warn(c.Name(), "cancelled after %d of %d repositories, the commit corpus is partial", queued, len(targets))
	}

	set := dedupe.NewCommitSet(t.Target)
	// Seed with whatever another collector already recorded. SetCommits
	// replaces the slice wholesale, so anything not fed back in here would be
	// silently destroyed.
	for _, prev := range t.SnapshotCommits() {
		set.Add(prev, forks[strings.ToLower(prev.Repo)])
	}
	for _, cm := range all {
		// An unknown repository defaults to not a fork: treating it as a fork
		// would let a real canonical sighting lose to a later one.
		set.Add(cm, forks[strings.ToLower(cm.Repo)])
	}

	t.SetCommits(set.Commits())
	t.AddStats(
		model.Stat{
			Label: "unique authored commits",
			Value: set.Unique(),
			Note:  "distinct commit SHAs authored by the target. This is the real number: it is what a human wrote",
		},
		model.Stat{
			Label: "fork reach (sightings)",
			Value: set.ForkReach(),
			Note:  "how many repository copies those same commits were seen in. Never conflate this with the commit count: the gap is fork pollution, which is why search/commits reports hundreds of thousands of hits for a target with thousands of commits",
		},
	)
	t.Say(c.Name(), "%d unique commits across %d repositories, %d sightings", set.Unique(), len(targets), set.ForkReach())
	// What the signatures on those commits say. Here rather than as a step
	// of its own: it reads commits this collector has just written, and the
	// two key lists it may ask for are one request each.
	summariseSigning(ctx, t, c.Name())
	return ctx.Err()
}

// repoCommits walks one repository's commits authored by the target.
func (c Commits) repoCommits(ctx context.Context, t *Task, full string) ([]model.Commit, error) {
	perRepo := t.Opts.CommitsPerRepo
	maxPages := 0
	if perRepo > 0 {
		maxPages = (perRepo + commitPageSize - 1) / commitPageSize
	}

	// author= accepts a login and makes GitHub do the author matching, which
	// is the only filter that does not cost us an extra call per commit.
	path := fmt.Sprintf("/repos/%s/commits?author=%s&per_page=%d", full, url.QueryEscape(t.Target), commitPageSize)
	raw, more, err := readList[commitJSON](ctx, t, c.Name(), "commits of "+full, path, maxPages)
	if err != nil {
		return nil, err
	}
	// Cut when GitHub had another page, or when the last page read ran past
	// the cap. The cap is 300 by default, a whole number of pages, so the
	// row count alone never showed it: a longer history ended at exactly 300
	// and nothing said so.
	if perRepo > 0 && (more || len(raw) > perRepo) {
		if len(raw) > perRepo {
			raw = raw[:perRepo]
		}
		t.Warn(c.Name(), "%s holds more commits by this account than were read: only the newest %d were read, and older commits were not examined", full, len(raw))
	}

	out := make([]model.Commit, 0, len(raw))
	for _, r := range raw {
		if r.SHA == "" {
			continue
		}
		cm := model.Commit{
			SHA:         r.SHA,
			Repo:        full,
			Message:     r.Commit.Message,
			AuthorName:  r.Commit.Author.Name,
			AuthorEmail: r.Commit.Author.Email,
			AuthoredAt:  r.Commit.Author.Date,
			CommittedAt: r.Commit.Committer.Date,
			Verified:    boolPtr(r.Commit.Verification.Verified),
			SigReason:   r.Commit.Verification.Reason,
			// Co-author trailers have no global index at all. They are only
			// ever visible on a commit body we already hold, so this is the
			// single chance to harvest them.
			CoAuthors: dedupe.CoAuthors(r.Commit.Message),
			URL:       r.HTMLURL,
			Prov: Prov(commitSource, model.Verified,
				fmt.Sprintf("listed by %s with author=%s; author_name and author_email are git trailers the committer chose, author_login is the account GitHub linked", full, t.Target)),
		}
		// The signature itself is not kept: it is large, and the key and
		// the kind are what anything downstream uses.
		cm.SigKind, cm.SigKey = signatureKey(r.Commit.Verification.Signature)
		if r.Author != nil {
			cm.AuthorLogin = r.Author.Login
		}
		out = append(out, cm)
	}
	return out, nil
}

// commitForkFlags indexes the fork status of every repository we inventoried,
// keyed lowercase. dedupe.CommitSet needs this to tell a canonical sighting
// from a fork echo.
func commitForkFlags(t *Task) map[string]bool {
	repos := t.SnapshotRepos()
	out := make(map[string]bool, len(repos))
	for _, r := range repos {
		if r.FullName == "" {
			continue
		}
		out[strings.ToLower(r.FullName)] = r.Fork
	}
	// The commit search says of every repository it names whether it is a
	// fork, and that is kept with the per repository counts. A stranger's
	// fork is not in the inventory, so without this it was read back as not
	// a fork, which promoted it over the target's own fork.
	for _, rc := range t.SnapshotRepoContribs() {
		if key := strings.ToLower(rc.Repo); rc.IsFork && key != "" {
			out[key] = true
		}
	}
	return out
}

// commitWorkList ranks repositories by how many commits the contributions
// walk attributed to them, because that is the best available predictor of
// where the commit budget pays off. It falls back to the plain repository
// inventory when the contributions collector produced nothing.
func commitWorkList(t *Task, forks map[string]bool) ([]commitTarget, int) {
	totals := make(map[string]int)
	name := make(map[string]string)
	for _, rc := range t.SnapshotRepoContribs() {
		if rc.Repo == "" {
			continue
		}
		key := strings.ToLower(rc.Repo)
		totals[key] += rc.Commits
		if _, ok := name[key]; !ok {
			name[key] = rc.Repo
		}
		if rc.IsFork {
			forks[key] = true
		}
	}

	if len(name) == 0 {
		// No contributions data: fall back to the inventory, best known first.
		for _, r := range t.SnapshotRepos() {
			if r.FullName == "" {
				continue
			}
			key := strings.ToLower(r.FullName)
			name[key] = r.FullName
			totals[key] = r.Stars
		}
	}

	out := make([]commitTarget, 0, len(name))
	for key, full := range name {
		out = append(out, commitTarget{full: full, commits: totals[key], isFork: forks[key]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].commits != out[j].commits {
			return out[i].commits > out[j].commits
		}
		return out[i].full < out[j].full
	})

	if limit := t.Opts.CommitRepos; limit > 0 && len(out) > limit {
		return out[:limit], len(out) - limit
	}
	return out, 0
}
