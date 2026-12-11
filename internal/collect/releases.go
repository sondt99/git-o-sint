package collect

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
)

// Releases finds the tags and releases the target personally cut.
//
// There is no global index of releases by author: GitHub only exposes them per
// repository, so the only way to answer "what did this person ship" is to walk
// a bounded repository list and filter on the release author. Shipping a
// release is a strong signal of maintainer level trust, which is why it is
// worth the per repository cost.
type Releases struct{}

// Name implements Collector.
func (Releases) Name() string { return "releases" }

const (
	releaseSource = "rest:/repos/{full}/releases"

	// releaseWorkers bounds concurrency against the core bucket (5000/hour).
	releaseWorkers = 5

	// releaseMaxPages caps one repository at 500 releases. Anything deeper is
	// a release-per-commit robot repository, not a human signal.
	releaseMaxPages = 5
)

// releaseTarget is one repository queued for inspection, with the ranking that
// decided it made the cut.
type releaseTarget struct {
	full  string
	score int
	stars int
}

// releaseJSON is the REST release payload. author is nullable: a release cut
// by a deleted account, or imported by a migration, carries no author at all.
type releaseJSON struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	CreatedAt   time.Time `json:"created_at"`
	PublishedAt time.Time `json:"published_at"`
	HTMLURL     string    `json:"html_url"`
	Target      string    `json:"target_commitish"`
	Body        string    `json:"body"`
	Author      *struct {
		Login string `json:"login"`
	} `json:"author"`
}

// Collect implements Collector.
func (c Releases) Collect(ctx context.Context, t *Task) error {
	targets, dropped := releaseWorkList(t)
	if len(targets) == 0 {
		t.Warn(c.Name(), "no repositories to inspect, releases were not searched at all")
		return nil
	}
	if dropped > 0 {
		t.Warn(c.Name(), "checked the %d most active repositories for releases, %d others were not checked", len(targets), dropped)
	}

	// REST per repository rather than one aliased GraphQL query per batch: an
	// alias batch fails as a unit, so a single renamed or deleted repository
	// would cost us every other repository in the same call. Per repository
	// calls isolate that failure to one warning.
	jobs := make(chan releaseTarget)
	var (
		mu    sync.Mutex
		found []model.Release
		wg    sync.WaitGroup
	)
	for i := 0; i < releaseWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tgt := range jobs {
				if ctx.Err() != nil {
					return
				}
				rels, err := c.repoReleases(ctx, t, tgt.full)
				if err != nil {
					// One unreachable repository must not abort the sweep.
					t.Warn(c.Name(), "releases for %s failed: %v", tgt.full, err)
					continue
				}
				if len(rels) == 0 {
					continue
				}
				mu.Lock()
				found = append(found, rels...)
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
		t.Warn(c.Name(), "cancelled after %d of %d repositories, the release list is partial", queued, len(targets))
	}
	if len(found) == 0 {
		return ctx.Err()
	}

	sort.Slice(found, func(i, j int) bool {
		if !found[i].PublishedAt.Equal(found[j].PublishedAt) {
			return found[i].PublishedAt.After(found[j].PublishedAt)
		}
		if found[i].Repo != found[j].Repo {
			return found[i].Repo < found[j].Repo
		}
		return found[i].TagName < found[j].TagName
	})
	t.AddReleases(found...)
	t.Say(c.Name(), "%d releases cut by %s across %d repositories", len(found), t.Target, len(targets))
	return ctx.Err()
}

// repoReleases pulls one repository's releases and keeps only the target's.
func (c Releases) repoReleases(ctx context.Context, t *Task, full string) ([]model.Release, error) {
	path := fmt.Sprintf("/repos/%s/releases", full)
	all, more, err := readList[releaseJSON](ctx, t, c.Name(), "releases of "+full, path, releaseMaxPages)
	if err != nil {
		if errors.Is(err, ghclient.ErrNotFound) {
			// Renamed, deleted or made private since we listed it.
			return nil, fmt.Errorf("repository is no longer reachable: %w", err)
		}
		return nil, err
	}
	if more {
		t.Warn(c.Name(), "%s has more than the %d releases that were read, stopped at the %d page cap: older releases were not examined", full, len(all), releaseMaxPages)
	}

	out := make([]model.Release, 0, 4)
	drafts := 0
	for _, r := range all {
		// A draft is not published. GitHub lists it only to a caller who can
		// push to the repository, so it is here because of the token running
		// the scan, and an unannounced release is exactly what a report on
		// public exposure must not carry.
		if r.Draft {
			drafts++
			continue
		}
		// The author is the account that pressed publish. Matching it is the
		// whole point of this collector, so a release with no author is not
		// evidence of anything and is dropped.
		if r.Author == nil || !strings.EqualFold(r.Author.Login, t.Target) {
			continue
		}
		out = append(out, model.Release{
			Repo:            full,
			TagName:         r.TagName,
			Name:            r.Name,
			AuthorLogin:     r.Author.Login,
			Prerelease:      r.Prerelease,
			TargetCommitish: r.Target,
			Body:            releaseBody(r.Body),
			CreatedAt:       r.CreatedAt,
			PublishedAt:     r.PublishedAt,
			URL:             r.HTMLURL,
			Prov: Prov(releaseSource, model.Verified,
				fmt.Sprintf("release author.login on %s equals the target (case insensitive match)", full)),
		})
	}
	if drafts > 0 {
		t.Withheld(c.Name(), "%d draft release(s) of %s were left out: a draft is not published, and only a caller who can push to the repository is shown it", drafts, full)
	}
	return out, nil
}

// releaseWorkList ranks every repository we know of by how much the target
// contributed to it, then applies the Options.CommitRepos budget. It returns
// the chosen repositories and how many were dropped by the cap.
//
// The cap is shared with the commits collector on purpose: both spend one core
// call per repository, so they answer to the same budget.
func releaseWorkList(t *Task) ([]releaseTarget, int) {
	score := make(map[string]int)
	name := make(map[string]string)
	stars := make(map[string]int)

	for _, rc := range t.SnapshotRepoContribs() {
		if rc.Repo == "" {
			continue
		}
		key := strings.ToLower(rc.Repo)
		score[key] += rc.Commits + rc.PRs
		if _, ok := name[key]; !ok {
			name[key] = rc.Repo
		}
	}
	for _, r := range t.SnapshotRepos() {
		if r.FullName == "" {
			continue
		}
		key := strings.ToLower(r.FullName)
		if _, ok := name[key]; !ok {
			name[key] = r.FullName
		}
		stars[key] = r.Stars
	}

	out := make([]releaseTarget, 0, len(name))
	for key, full := range name {
		out = append(out, releaseTarget{full: full, score: score[key], stars: stars[key]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		if out[i].stars != out[j].stars {
			return out[i].stars > out[j].stars
		}
		return out[i].full < out[j].full
	})

	if limit := t.Opts.CommitRepos; limit > 0 && len(out) > limit {
		return out[:limit], len(out) - limit
	}
	return out, 0
}

// releaseBodyLimit bounds stored release notes. Some projects paste an entire
// changelog into every release, and a report holding hundreds of those would
// be mostly changelog.
const releaseBodyLimit = 2000

func releaseBody(body string) string {
	body = strings.TrimSpace(body)
	if len(body) <= releaseBodyLimit {
		return body
	}
	cut := releaseBodyLimit
	// Do not split a multi byte character.
	for cut > 0 && body[cut]&0xC0 == 0x80 {
		cut--
	}
	return body[:cut] + " [truncated]"
}
