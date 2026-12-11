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

// Repos builds the owned repository inventory.
//
// It runs after Orgs, so the report already holds org repositories by the time
// this collector writes. The final SetRepos therefore has to merge rather than
// replace, and the fork filter has to be applied in a way that does not take
// the org inventory down with it.
type Repos struct{}

// Name identifies this collector in warnings and progress output.
func (Repos) Name() string { return "repos" }

// languageWorkers bounds the per repo languages fan out. The limiter is
// concurrency safe and enforces the core bucket on its own, so this number is
// about not opening a burst of sockets, not about rate limiting.
const languageWorkers = 6

// licensePayload is the nullable license object GitHub attaches to a
// repository. spdx_id is itself nullable and is often the string
// "NOASSERTION" for a licence GitHub could not classify, which is information
// worth keeping verbatim rather than blanking.
type licensePayload struct {
	SPDXID string `json:"spdx_id"`
}

// userRepoPayload mirrors one entry of GET /users/{login}/repos.
type userRepoPayload struct {
	ID          int64    `json:"id"`
	FullName    string   `json:"full_name"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Homepage    string   `json:"homepage"`
	Private     bool     `json:"private"`
	Fork        bool     `json:"fork"`
	Archived    bool     `json:"archived"`
	Disabled    bool     `json:"disabled"`
	Stars       int      `json:"stargazers_count"`
	Watchers    int      `json:"watchers_count"`
	Forks       int      `json:"forks_count"`
	OpenIssues  int      `json:"open_issues_count"`
	SizeKB      int      `json:"size"`
	Language    string   `json:"language"`
	Topics      []string `json:"topics"`
	Owner       struct {
		Login string `json:"login"`
	} `json:"owner"`
	License       *licensePayload `json:"license"`
	DefaultBranch string          `json:"default_branch"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
	PushedAt      time.Time       `json:"pushed_at"`
}

// Collect pulls every repository the target owns, optionally enriches each one
// with its language breakdown, then merges the result with whatever the Orgs
// collector already deposited.
func (c Repos) Collect(ctx context.Context, t *Task) error {
	login := url.PathEscape(t.Target)
	// sort=pushed puts the live work first, which matters when MaxRepos caps
	// the walk: a truncated list of the most recently pushed repositories is
	// far more useful than a truncated list ordered by creation date.
	path := "/users/" + login + "/repos?type=all&sort=pushed"

	// MaxRepos is translated into a page cap as well as a slice cap so a hard
	// limit does not still pay for every page of a 173 repo account.
	maxPages := 0
	if t.Opts.MaxRepos > 0 {
		maxPages = (t.Opts.MaxRepos + 99) / 100
	}

	t.Say(c.Name(), "listing owned repositories")
	raw, more, err := readList[userRepoPayload](ctx, t, c.Name(), "the repository list", path, maxPages)
	if err != nil {
		return fmt.Errorf("repos: cannot list %s: %w", path, err)
	}

	// The list was cut when GitHub had another page to give, or when the
	// last page read ran past the cap. Counting rows alone misses the first
	// case whenever the cap is a whole number of pages, which it is in every
	// scan with no token (100), so those scans cut a larger account off
	// without a word.
	capped := more
	if t.Opts.MaxRepos > 0 && len(raw) > t.Opts.MaxRepos {
		raw = raw[:t.Opts.MaxRepos]
		capped = true
	}

	owned := make([]model.Repo, 0, len(raw))
	for _, r := range raw {
		owner := r.Owner.Login
		if owner == "" {
			// Fall back to the full name so a repo is never filed under an
			// empty owner, which would break the fork filter's prefix test.
			if o, _, ok := splitRepo(r.FullName); ok {
				owner = o
			}
		}
		license := ""
		if r.License != nil {
			license = r.License.SPDXID
		}
		// The listing is asked for with type=all, which is the repositories
		// the account owns and the ones it was added to as a collaborator.
		// Only the first kind is the account's own: filed as owned, another
		// person's repository lent its stars and its language to the target.
		relation, note := "owned", "repository owned by the target account"
		if !strings.EqualFold(owner, t.Target) {
			relation = "collaborator"
			note = "listed among the account's repositories as one it was added to. It belongs to " + owner
		}
		owned = append(owned, model.Repo{
			ID:            r.ID,
			FullName:      r.FullName,
			Owner:         owner,
			Name:          r.Name,
			Description:   r.Description,
			Homepage:      r.Homepage,
			Private:       r.Private,
			Fork:          r.Fork,
			Archived:      r.Archived,
			Disabled:      r.Disabled,
			Stars:         r.Stars,
			Watchers:      intPtr(r.Watchers),
			Forks:         r.Forks,
			OpenIssues:    intPtr(r.OpenIssues),
			SizeKB:        r.SizeKB,
			Language:      r.Language,
			Topics:        r.Topics,
			License:       license,
			DefaultBranch: r.DefaultBranch,
			CreatedAt:     r.CreatedAt,
			UpdatedAt:     r.UpdatedAt,
			PushedAt:      r.PushedAt,
			Relation:      relation,
			Prov:          Prov("GET /users/"+t.Target+"/repos", model.Verified, note),
		})
	}
	if capped {
		t.Warn(c.Name(), "owned repository list truncated to %d by MaxRepos: the inventory is incomplete", t.Opts.MaxRepos)
	}
	t.Say(c.Name(), "%d owned repositories", len(owned))

	if t.Opts.FetchLanguages {
		c.fetchLanguages(ctx, t, owned)
	}

	t.SetRepos(c.merge(t, owned))
	// Counted from what the report now holds, not from what was handed to
	// it. The report refuses private repositories, and counting the list as
	// it stood before gave a private repository's stars and language to the
	// public totals.
	c.emitStats(t, t.SnapshotRepos())
	return nil
}

// fetchLanguages fills Repo.Languages in place.
//
// This costs exactly one core call per repository, which on a 173 repo account
// is 173 of the 5000 hourly core calls. That is why it sits behind an option
// and why the user is warned about the spend rather than surprised by it.
func (c Repos) fetchLanguages(ctx context.Context, t *Task, repos []model.Repo) {
	if len(repos) == 0 {
		return
	}
	t.Note(c.Name(), "FetchLanguages is on: this spends %d extra core API calls, one per owned repository", len(repos))
	t.Say(c.Name(), "fetching language breakdown for %d repositories", len(repos))

	idx := make(chan int)
	var wg sync.WaitGroup
	var mu sync.Mutex
	failed := 0

	for w := 0; w < languageWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idx {
				if repos[i].FullName == "" {
					continue
				}
				var langs map[string]int
				p := "/repos/" + repos[i].FullName + "/languages"
				if err := t.Client.GetJSON(ctx, p, &langs); err != nil {
					mu.Lock()
					failed++
					mu.Unlock()
					continue
				}
				// Each worker owns a distinct index, so writing the slice
				// element here needs no lock.
				if len(langs) > 0 {
					repos[i].Languages = langs
				}
			}
		}()
	}

feed:
	for i := range repos {
		select {
		case <-ctx.Done():
			// Stop handing out work the moment the scan is cancelled. The
			// workers drain whatever is already in flight and exit.
			break feed
		case idx <- i:
		}
	}
	close(idx)
	wg.Wait()

	if failed > 0 {
		t.Warn(c.Name(), "language breakdown missing for %d repository(ies): those entries have no Languages map", failed)
	}
	if err := ctx.Err(); err != nil {
		t.Warn(c.Name(), "language fan out stopped early: %v", err)
	}
}

// merge folds the owned inventory into whatever the Orgs collector already
// wrote, without letting the fork filter delete the org side.
//
// dedupe.FilterRepos drops any fork not owned by the target, which is the
// right rule for the owned listing: a third party fork there is noise. Applied
// to the combined list it would also delete every fork an organization owns,
// and an org's forks are often exactly where the target's work lives (a
// vendored upstream, a maintained downstream). So the filter runs on the owned
// side only, and the org side is re-attached afterwards. The second pass runs
// with keepForks set so it only dedupes by full name and restores the shared
// stars ordering.
func (c Repos) merge(t *Task, owned []model.Repo) []model.Repo {
	existing := t.SnapshotRepos()

	var protected []model.Repo
	var filterable []model.Repo
	for _, r := range existing {
		if r.Relation == "org" {
			protected = append(protected, r)
			continue
		}
		filterable = append(filterable, r)
	}
	filterable = append(filterable, owned...)

	filtered := dedupe.FilterRepos(filterable, t.Target, t.Opts.IncludeForks)
	if dropped := len(filterable) - len(filtered); dropped > 0 && !t.Opts.IncludeForks {
		t.Withheld(c.Name(), "left out %d fork(s) of other people's repositories, since a fork with no work of the account's own says little about it. The --forks flag keeps them", dropped)
	}

	// Owned records come first so they win the dedupe against an org listing
	// of the same repository.
	combined := append(filtered, protected...)
	return dedupe.FilterRepos(combined, t.Target, true)
}

// emitStats summarises the inventory. Only owned repositories are counted so
// an organization's thousand repositories cannot masquerade as the target's
// own output.
func (c Repos) emitStats(t *Task, repos []model.Repo) {
	ownedCount, forkCount, stars := 0, 0, 0
	langCount := make(map[string]int)
	for _, r := range repos {
		if r.Relation != "owned" {
			continue
		}
		ownedCount++
		if r.Fork {
			forkCount++
		}
		stars += r.Stars
		if r.Language != "" {
			langCount[r.Language]++
		}
	}

	stats := []model.Stat{
		{Label: "Owned repos", Value: ownedCount, Note: "after fork filtering"},
		{Label: "Owned forks", Value: forkCount, Note: "forks the target owns, kept because their own work often lives there"},
		{Label: "Total stars", Value: stars, Note: "summed across owned repositories"},
	}
	if top, n := topLanguage(langCount); top != "" {
		stats = append(stats, model.Stat{
			Label: "Top language",
			Text:  top,
			Value: n,
			Note:  "owned repositories whose primary language is " + top,
		})
	}
	t.AddStats(stats...)
}

// topLanguage returns the most frequent primary language. Ties break on the
// language name so two runs over the same account never disagree.
func topLanguage(counts map[string]int) (string, int) {
	if len(counts) == 0 {
		return "", 0
	}
	names := make([]string, 0, len(counts))
	for k := range counts {
		names = append(names, k)
	}
	sort.Slice(names, func(i, j int) bool {
		if counts[names[i]] != counts[names[j]] {
			return counts[names[i]] > counts[names[j]]
		}
		return strings.ToLower(names[i]) < strings.ToLower(names[j])
	})
	return names[0], counts[names[0]]
}
