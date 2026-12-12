package collect

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/slice"
)

// Contribs walks the GraphQL contributions calendar year by year.
//
// This is the backbone of the whole tool: it is the only surface that answers
// "which repositories did this person actually commit to, including ones they
// do not own". We use GraphQL and not search/commits because:
//
//   - GraphQL has no 1000 result ceiling, so nothing is silently dropped.
//   - The answer is already deduplicated per repository, so forks do not
//     re-count the same commit (search/commits reported 410364 hits for a
//     target with low thousands of real commits, measured 2026-12-11).
//   - contributionsCollection excludes fork noise by construction.
//
// The cost is one GraphQL call per calendar year, plus one per bisection when
// a year saturates the repository cap.
type Contribs struct{}

// Name implements Collector.
func (Contribs) Name() string { return "contribs" }

const (
	contribSource      = "graphql:user.contributionsCollection"
	contribRepoSource  = "graphql:user.repositoriesContributedTo"
	contribFallbackAge = 10

	// contribRepoCap must stay in sync with the maxRepositories argument in
	// contribYearQuery. GraphQL caps it at 100 and gives NO signal that it
	// truncated, so a full page is the only evidence of saturation we get.
	contribRepoCap = 100

	// contribMaxDepth bounds the bisection. Depth 0 is the whole year, 1 is
	// halves, 2 is quarters. Deeper than that the GraphQL quota cost stops
	// being worth the handful of extra repositories it recovers.
	contribMaxDepth = 2
)

// contribYearQuery is the verified working shape. Every scalar in it is a
// lifetime-safe counter for the window, independent of the repository cap.
const contribYearQuery = `query($u:String!,$from:DateTime!,$to:DateTime!){
  user(login:$u){
    contributionsCollection(from:$from,to:$to){
      totalCommitContributions
      restrictedContributionsCount
      totalPullRequestContributions
      totalPullRequestReviewContributions
      totalIssueContributions
      totalRepositoryContributions
      contributionCalendar{
        totalContributions
        weeks{ contributionDays{ date contributionCount } }
      }
      commitContributionsByRepository(maxRepositories:100){
        repository{ nameWithOwner isFork isPrivate owner{__typename login} }
        contributions{ totalCount }
      }
      pullRequestContributionsByRepository(maxRepositories:100){
        repository{ nameWithOwner isFork isPrivate owner{__typename login} }
        contributions{ totalCount }
      }
    }
  }
}`

// contribReposQuery is the cross check. It is cheap (one call) and it
// sometimes names a repository the year walk missed, typically when a year
// saturated and the bisection still could not reach everything.
const contribReposQuery = `query($u:String!){
  user(login:$u){
    repositoriesContributedTo(first:100, includeUserRepositories:false, contributionTypes:[COMMIT,PULL_REQUEST,REPOSITORY]){
      totalCount
      nodes{
        databaseId
        nameWithOwner
        description
        homepageUrl
        isFork
        isPrivate
        isArchived
        isDisabled
        stargazerCount
        forkCount
        diskUsage
        createdAt
        updatedAt
        pushedAt
        owner{ login }
        primaryLanguage{ name }
        licenseInfo{ spdxId }
        defaultBranchRef{ name }
      }
    }
  }
}`

// contribRepoEdge is one repository bucket of a contributions collection.
type contribRepoEdge struct {
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
		IsFork        bool   `json:"isFork"`
		IsPrivate     bool   `json:"isPrivate"`
		Owner         struct {
			Typename string `json:"__typename"`
			Login    string `json:"login"`
		} `json:"owner"`
	} `json:"repository"`
	Contributions struct {
		TotalCount int `json:"totalCount"`
	} `json:"contributions"`
}

// contribCollection mirrors contributionsCollection for one window.
type contribCollection struct {
	TotalCommitContributions             int               `json:"totalCommitContributions"`
	RestrictedContributionsCount         int               `json:"restrictedContributionsCount"`
	TotalPullRequestContributions        int               `json:"totalPullRequestContributions"`
	TotalPullRequestReviewContributions  int               `json:"totalPullRequestReviewContributions"`
	TotalIssueContributions              int               `json:"totalIssueContributions"`
	TotalRepositoryContributions         int               `json:"totalRepositoryContributions"`
	ContributionCalendar                 contribCalendar   `json:"contributionCalendar"`
	CommitContributionsByRepository      []contribRepoEdge `json:"commitContributionsByRepository"`
	PullRequestContributionsByRepository []contribRepoEdge `json:"pullRequestContributionsByRepository"`
}

// contribCalendar is the day by day count GitHub draws the heat map from.
// It rides along on the query that was already being made for each year, so
// it costs nothing: one point either way, measured.
//
// The counts are GitHub's own and include private contributions when the
// account shows them on its profile, which is why nothing built on these
// days is called a count of public commits.
type contribCalendar struct {
	TotalContributions int `json:"totalContributions"`
	Weeks              []struct {
		ContributionDays []struct {
			Date  string `json:"date"`
			Count int    `json:"contributionCount"`
		} `json:"contributionDays"`
	} `json:"weeks"`
}

// contribYearResult is the envelope GraphQL returns for contribYearQuery.
type contribYearResult struct {
	User *struct {
		ContributionsCollection contribCollection `json:"contributionsCollection"`
	} `json:"user"`
}

// contribRepoNode is one node of repositoriesContributedTo.
type contribRepoNode struct {
	DatabaseID     int64     `json:"databaseId"`
	NameWithOwner  string    `json:"nameWithOwner"`
	Description    string    `json:"description"`
	HomepageURL    string    `json:"homepageUrl"`
	IsFork         bool      `json:"isFork"`
	IsPrivate      bool      `json:"isPrivate"`
	IsArchived     bool      `json:"isArchived"`
	IsDisabled     bool      `json:"isDisabled"`
	StargazerCount int       `json:"stargazerCount"`
	ForkCount      int       `json:"forkCount"`
	DiskUsage      int       `json:"diskUsage"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
	PushedAt       time.Time `json:"pushedAt"`
	Owner          struct {
		Login string `json:"login"`
	} `json:"owner"`
	PrimaryLanguage *struct {
		Name string `json:"name"`
	} `json:"primaryLanguage"`
	LicenseInfo *struct {
		SpdxID string `json:"spdxId"`
	} `json:"licenseInfo"`
	DefaultBranchRef *struct {
		Name string `json:"name"`
	} `json:"defaultBranchRef"`
}

// contribReposResult is the envelope GraphQL returns for contribReposQuery.
type contribReposResult struct {
	User *struct {
		RepositoriesContributedTo struct {
			TotalCount int               `json:"totalCount"`
			Nodes      []contribRepoNode `json:"nodes"`
		} `json:"repositoriesContributedTo"`
	} `json:"user"`
}

// contribTally accumulates one repository's counters across the windows that
// mention it.
type contribTally struct {
	name    string
	commits int
	prs     int
	isFork  bool
	// ownerType is GitHub's own answer to "is this owner an organization",
	// which costs nothing extra to ask for in the same query.
	ownerType string
	private   bool
	owner     string
}

// Collect implements Collector.
func (c Contribs) Collect(ctx context.Context, t *Task) error {
	// GraphQL is not merely rate limited for an anonymous caller, it is
	// unavailable: /rate_limit reports a graphql limit of 0 and every query
	// returns 403. Attempting it would only produce noise.
	if t.Anonymous() {
		t.Warn(c.Name(), "skipped entirely: the contributions calendar is GraphQL only and GitHub gives an "+
			"anonymous caller a GraphQL limit of 0. Without a token there is no way to enumerate which "+
			"repositories the target committed to, which is the single biggest loss in an anonymous scan")
		return nil
	}
	from, to, err := contribRange(t)
	if err != nil {
		return err
	}
	windows := slice.Years(from, to)
	if len(windows) == 0 {
		t.Warn(c.Name(), "no calendar years to walk between %s and %s", from.Format("2006-01-02"), to.Format("2006-01-02"))
		return nil
	}

	var (
		years          []model.ContribYear
		rows           []model.RepoContribution
		seenRepos      = make(map[string]struct{})
		privateSkipped = make(map[string]struct{})
		lifeCommits    int
		lifePrivate    int
		lifePRs        int
		lifeReviews    int
		walkedWindow   int
		// days is the calendar, by date, across every window.
		days            = make(map[string]int)
		badDays         int
		missingCalendar []string
	)

	for _, w := range windows {
		if err := ctx.Err(); err != nil {
			return err
		}
		t.Say(c.Name(), "contributions %s", w)

		tally := make(map[string]*contribTally)
		col, saturated, err := contribWalk(ctx, t, w, 0, tally)
		if err != nil {
			// One bad year must not cost us the other twenty.
			t.Warn(c.Name(), "contributions window %s failed: %v", w, err)
			continue
		}
		walkedWindow++
		// The whole window's days, taken here and not inside the walk: a
		// bisected half covers the same dates, and the cap that forces a
		// bisection is on repositories and never on days. A day that two
		// windows both cover keeps the larger count, which is the one read
		// from the window that holds the whole of it.
		for _, week := range col.ContributionCalendar.Weeks {
			for _, d := range week.ContributionDays {
				if !calendarDate(d.Date) || d.Count < 0 {
					badDays++
					continue
				}
				if was, seen := days[d.Date]; !seen || d.Count > was {
					days[d.Date] = d.Count
				}
			}
		}
		if n := len(col.ContributionCalendar.Weeks); n == 0 {
			missingCalendar = append(missingCalendar, w.String())
		}

		year := w.From.Year()
		lifeCommits += col.TotalCommitContributions
		lifePrivate += col.RestrictedContributionsCount
		lifePRs += col.TotalPullRequestContributions
		lifeReviews += col.TotalPullRequestReviewContributions

		years = append(years, model.ContribYear{
			Year:                 year,
			Commits:              col.TotalCommitContributions,
			PRs:                  col.TotalPullRequestContributions,
			Reviews:              col.TotalPullRequestReviewContributions,
			Issues:               col.TotalIssueContributions,
			ReposCreated:         col.TotalRepositoryContributions,
			PrivateContributions: col.RestrictedContributionsCount,
			Saturated:            saturated,
			Prov:                 Prov(contribSource, model.Verified, contribYearNote(w, col.RestrictedContributionsCount, saturated)),
		})

		for _, r := range contribSortedTally(tally) {
			// GraphQL also answers relative to the viewer: a token that can
			// see a private repository gets it listed here by name. It is
			// counted and left out, never carried into the report.
			if r.private {
				privateSkipped[strings.ToLower(r.name)] = struct{}{}
				continue
			}
			seenRepos[strings.ToLower(r.name)] = struct{}{}
			rows = append(rows, model.RepoContribution{
				Repo:      r.name,
				Year:      year,
				Commits:   r.commits,
				PRs:       r.prs,
				IsFork:    r.isFork,
				Owned:     strings.EqualFold(r.owner, t.Target),
				OwnerType: r.ownerType,
				Prov:      Prov(contribSource, model.Verified, "yearly total for this repository from the contributions calendar"),
			})
		}
	}

	if len(years) > 0 {
		t.AddContribYears(years...)
	}
	if len(rows) > 0 {
		t.AddRepoContribs(rows...)
	}
	if len(privateSkipped) > 0 {
		t.Withheld(c.Name(), "%d private repository/repositories were left out of the contribution list: they are visible only because of the token running this scan, and they are not public exposure", len(privateSkipped))
	}
	if walkedWindow < len(windows) {
		t.Warn(c.Name(), "walked %d of %d calendar years: the contribution totals below are a floor, not a total", walkedWindow, len(windows))
	}

	// What the days add up to. They rode along on the queries above, so
	// this costs nothing beyond the arithmetic.
	calendarReport(t, c.Name(), days, badDays, missingCalendar)

	// The cross check runs even when years failed, because it is one cheap
	// call and it is the only other place a non owned repository surfaces.
	crossed := c.crossCheck(ctx, t, seenRepos)

	t.AddStats(
		model.Stat{
			Label: "lifetime public commits",
			Value: lifeCommits,
			Note:  "sum of totalCommitContributions across every calendar year walked, deduplicated by GitHub per repository so forks do not inflate it",
		},
		model.Stat{
			Label: "lifetime private contributions",
			Value: lifePrivate,
			Note:  "restrictedContributionsCount: proves activity in repositories that cannot be enumerated, the API gives the number and never the repository",
		},
		model.Stat{
			Label: "lifetime PRs",
			Value: lifePRs,
			Note:  "sum of totalPullRequestContributions across every calendar year walked",
		},
		model.Stat{
			Label: "lifetime reviews",
			Value: lifeReviews,
			Note:  "sum of totalPullRequestReviewContributions across every calendar year walked",
		},
		model.Stat{
			Label: "distinct repos contributed to",
			Value: len(seenRepos),
			Note:  fmt.Sprintf("distinct repositories named by the year walk, including %d found only by the repositoriesContributedTo cross check", crossed),
		},
	)
	return nil
}

// contribRange decides which span of time to walk. The profile collector runs
// before us, so CreatedAt is normally available: starting earlier than the
// account exists only burns quota on empty years.
func contribRange(t *Task) (time.Time, time.Time, error) {
	now := time.Now().UTC()
	from := now.AddDate(-contribFallbackAge, 0, 0)

	if p := t.SnapshotProfile(); p != nil && !p.CreatedAt.IsZero() {
		from = p.CreatedAt.UTC()
	} else {
		t.Warn("contribs", "profile unavailable, defaulting the contributions walk to the last %d years: earlier activity may exist", contribFallbackAge)
	}

	if t.Opts.SinceYear != 0 {
		bound := time.Date(t.Opts.SinceYear, 1, 1, 0, 0, 0, 0, time.UTC)
		if bound.After(from) {
			from = bound
		}
	}
	if from.After(now) {
		return time.Time{}, time.Time{}, fmt.Errorf("contribs: start %s is in the future", from.Format("2006-01-02"))
	}
	return from, now, nil
}

// contribWalk fetches one window and merges its per repository rows into
// tally. It returns the window's scalar counters (which are never truncated)
// and whether the 100 repository cap bit.
//
// SATURATION: commitContributionsByRepository(maxRepositories:100) silently
// stops at 100 repositories. A year with more than that loses the overflow
// with no error and no flag, so a full page is treated as proof of truncation
// and the window is re-queried in halves. The halves' per repository counts
// sum back to the year, so we throw away the truncated page entirely rather
// than merging it, which would double count every repository present in both
// halves.
func contribWalk(ctx context.Context, t *Task, w slice.Window, depth int, tally map[string]*contribTally) (contribCollection, bool, error) {
	var out contribYearResult
	vars := map[string]any{
		"u":    t.Target,
		"from": w.From.UTC().Format(time.RFC3339),
		"to":   w.To.UTC().Format(time.RFC3339),
	}
	if err := graphQL(ctx, t, "contribs", "contributions for "+w.String(), contribYearQuery, vars, &out); err != nil {
		return contribCollection{}, false, err
	}
	if out.User == nil {
		return contribCollection{}, false, fmt.Errorf("contribs: no user node for %q in window %s", t.Target, w)
	}
	col := out.User.ContributionsCollection
	// Both lists are cut at the same cap with no sign of it but their
	// length. Only the commit list used to be looked at, so a year with a
	// hundred repositories of pull requests lost the rest unnoticed.
	saturated := len(col.CommitContributionsByRepository) >= contribRepoCap ||
		len(col.PullRequestContributionsByRepository) >= contribRepoCap
	capped := contribDistinct(col)

	if saturated && depth < contribMaxDepth {
		t.Note("contribs", "window %s hit the %d repository cap, bisecting to recover the overflow", w, contribRepoCap)
		left, right := w.Halves()
		sub := make(map[string]*contribTally)
		recovered := true
		for _, half := range []slice.Window{left, right} {
			if err := ctx.Err(); err != nil {
				return col, saturated, err
			}
			if _, _, err := contribWalk(ctx, t, half, depth+1, sub); err != nil {
				t.Warn("contribs", "bisected window %s failed: %v", half, err)
				recovered = false
				break
			}
		}
		// Only trust the bisection if it is at least as complete as the page
		// it replaces. A half that errored out would otherwise lose data.
		if recovered && len(sub) >= capped {
			contribMergeTally(tally, sub)
			return col, saturated, nil
		}
		t.Warn("contribs", "bisection of %s recovered %d repositories against %d in the capped page, keeping the capped page: repositories are missing from this window", w, len(sub), capped)
	} else if saturated {
		t.Warn("contribs", "window %s is still saturated at bisection depth %d, repositories are missing from this window", w, depth)
	}

	contribTallyCollection(tally, col)
	return col, saturated, nil
}

// contribDistinct counts the repositories one window names, across both of
// its lists. Private ones are left out, as they are from the tally a
// bisection is compared against.
func contribDistinct(col contribCollection) int {
	seen := make(map[string]struct{})
	for _, list := range [][]contribRepoEdge{col.CommitContributionsByRepository, col.PullRequestContributionsByRepository} {
		for _, e := range list {
			if e.Repository.NameWithOwner != "" && !e.Repository.IsPrivate {
				seen[strings.ToLower(e.Repository.NameWithOwner)] = struct{}{}
			}
		}
	}
	return len(seen)
}

// contribTallyCollection folds one window's repository buckets into tally.
func contribTallyCollection(tally map[string]*contribTally, col contribCollection) {
	for _, e := range col.CommitContributionsByRepository {
		if r := contribTallyFor(tally, e); r != nil {
			r.commits += e.Contributions.TotalCount
		}
	}
	for _, e := range col.PullRequestContributionsByRepository {
		if r := contribTallyFor(tally, e); r != nil {
			r.prs += e.Contributions.TotalCount
		}
	}
}

// contribTallyFor finds or creates the tally entry for an edge's repository.
func contribTallyFor(tally map[string]*contribTally, e contribRepoEdge) *contribTally {
	name := e.Repository.NameWithOwner
	if name == "" {
		return nil
	}
	key := strings.ToLower(name)
	r, ok := tally[key]
	if !ok {
		r = &contribTally{name: name, owner: e.Repository.Owner.Login, ownerType: e.Repository.Owner.Typename}
		tally[key] = r
	}
	// A repository is a fork or private if any window, or either list, said
	// so. Both lists are asked for isPrivate: the pull request list once was
	// not, and a private repository seen only there passed as public.
	r.isFork = r.isFork || e.Repository.IsFork
	r.private = r.private || e.Repository.IsPrivate
	if r.ownerType == "" {
		r.ownerType = e.Repository.Owner.Typename
	}
	if r.owner == "" {
		r.owner = e.Repository.Owner.Login
	}
	return r
}

// contribMergeTally folds src into dst, summing the counters.
func contribMergeTally(dst, src map[string]*contribTally) {
	for key, s := range src {
		d, ok := dst[key]
		if !ok {
			clone := *s
			dst[key] = &clone
			continue
		}
		d.commits += s.commits
		d.prs += s.prs
		d.isFork = d.isFork || s.isFork
		d.private = d.private || s.private
		if d.ownerType == "" {
			d.ownerType = s.ownerType
		}
		if d.owner == "" {
			d.owner = s.owner
		}
	}
}

// contribSortedTally gives the map a stable order so two runs produce identical
// reports.
func contribSortedTally(tally map[string]*contribTally) []*contribTally {
	out := make([]*contribTally, 0, len(tally))
	for _, r := range tally {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].commits != out[j].commits {
			return out[i].commits > out[j].commits
		}
		if out[i].prs != out[j].prs {
			return out[i].prs > out[j].prs
		}
		return out[i].name < out[j].name
	})
	return out
}

// contribYearNote spells out what the private counter does and does not say.
// A reader who sees a large number here must understand it is evidence of
// work, not a list of it.
func contribYearNote(w slice.Window, private int, saturated bool) string {
	note := fmt.Sprintf("contributionsCollection window %s; restrictedContributionsCount=%d is the count of PRIVATE contributions: it proves activity that cannot be enumerated, GitHub returns the number and never the repository", w, private)
	if saturated {
		note += fmt.Sprintf("; the %d repository cap truncated this window and it was re-queried in halves to recover the overflow", contribRepoCap)
	}
	return note
}

// crossCheck runs repositoriesContributedTo once and adds anything the year
// walk never named. It returns how many repositories only this query found.
func (c Contribs) crossCheck(ctx context.Context, t *Task, seen map[string]struct{}) int {
	if err := ctx.Err(); err != nil {
		return 0
	}
	var out contribReposResult
	if err := graphQL(ctx, t, c.Name(), "the cross check of repositories contributed to", contribReposQuery, map[string]any{"u": t.Target}, &out); err != nil {
		t.Warn(c.Name(), "repositoriesContributedTo cross check failed, the repository list is the year walk alone: %v", err)
		return 0
	}
	if out.User == nil {
		t.Warn(c.Name(), "repositoriesContributedTo returned no user node for %q", t.Target)
		return 0
	}
	list := out.User.RepositoriesContributedTo
	if list.TotalCount > len(list.Nodes) {
		t.Warn(c.Name(), "repositoriesContributedTo reports %d repositories but returns only the first %d", list.TotalCount, len(list.Nodes))
	}

	// Do not re-add anything the repos collector already inventoried.
	known := make(map[string]struct{}, len(seen))
	for k := range seen {
		known[k] = struct{}{}
	}
	for _, r := range t.SnapshotRepos() {
		known[strings.ToLower(r.FullName)] = struct{}{}
	}

	var add []model.Repo
	found := 0
	for _, n := range list.Nodes {
		if n.NameWithOwner == "" {
			continue
		}
		key := strings.ToLower(n.NameWithOwner)
		if _, dup := known[key]; dup {
			continue
		}
		known[key] = struct{}{}
		add = append(add, contribRepoToModel(n))
		// A private node is still handed to the report, which refuses it
		// and keeps the tally of what it refused. It is not counted as
		// found: counted, the number of repositories contributed to changed
		// with the token that ran the scan.
		if n.IsPrivate {
			continue
		}
		seen[key] = struct{}{}
		found++
	}
	if len(add) == 0 {
		return 0
	}
	t.AddRepos(add...)
	if found > 0 {
		t.Say(c.Name(), "cross check added %d repositories the year walk missed", found)
	}
	return found
}

// contribRepoToModel converts a GraphQL repository node into the report type.
func contribRepoToModel(n contribRepoNode) model.Repo {
	owner, name := contribSplitFullName(n.NameWithOwner)
	r := model.Repo{
		ID:          n.DatabaseID,
		FullName:    n.NameWithOwner,
		Owner:       owner,
		Name:        name,
		Description: n.Description,
		Homepage:    n.HomepageURL,
		Private:     n.IsPrivate,
		Fork:        n.IsFork,
		Archived:    n.IsArchived,
		Disabled:    n.IsDisabled,
		Stars:       n.StargazerCount,
		Forks:       n.ForkCount,
		SizeKB:      n.DiskUsage,
		CreatedAt:   n.CreatedAt,
		UpdatedAt:   n.UpdatedAt,
		PushedAt:    n.PushedAt,
		Relation:    "contributed",
		Prov: Prov(contribRepoSource, model.Verified,
			"named by repositoriesContributedTo with includeUserRepositories:false, so the target contributed here without owning the repository"),
	}
	if n.Owner.Login != "" {
		r.Owner = n.Owner.Login
	}
	if n.PrimaryLanguage != nil {
		r.Language = n.PrimaryLanguage.Name
	}
	if n.LicenseInfo != nil {
		r.License = n.LicenseInfo.SpdxID
	}
	if n.DefaultBranchRef != nil {
		r.DefaultBranch = n.DefaultBranchRef.Name
	}
	return r
}

// contribSplitFullName splits "owner/name" without pulling in a regexp.
func contribSplitFullName(full string) (string, string) {
	if i := strings.IndexByte(full, '/'); i > 0 {
		return full[:i], full[i+1:]
	}
	return "", full
}
