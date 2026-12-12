package collect

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/slice"
)

// PullRequests collects every pull request the target authored, across every
// public repository, by walking the issue search API.
//
// The search API dies at page 1001 with HTTP 422 (verified live), so a target
// with more than 1000 PRs cannot be read with one query. The fix is date
// slicing: ask for a total_count per date window, bisect until every window
// fits under the ceiling, then page each window normally.
type PullRequests struct{}

// Name identifies this collector in warnings and progress output.
func (PullRequests) Name() string { return "prs" }

const (
	// prPerPage is the maximum page size the search API accepts. Search is
	// capped at 30 calls per MINUTE, so every page must carry 100 records.
	prPerPage = 100
	// prMaxPages is 1000 / 100: the ceiling expressed in pages. Asking for
	// page 11 at per_page=100 is the 422 described above.
	prMaxPages = 10
	// prFallbackYears bounds the slice plan when the profile is missing, which
	// happens when the profile collector failed or was skipped.
	prFallbackYears = 15
	// prPlanCounts bounds what planning the date windows may spend: 240
	// counts is eight minutes of the search allowance. A person's history
	// plans in a few dozen. Only an account opening thousands of pull
	// requests a day gets near it, and without a bound such an account
	// would be planned for hours before a single pull request was read.
	prPlanCounts = 240
	// prSource is the provenance source string for every record here.
	prSource = "search/issues"
)

// prSearchResult is the search/issues envelope. Only the fields this collector
// maps are declared.
type prSearchResult struct {
	TotalCount        int           `json:"total_count"`
	IncompleteResults bool          `json:"incomplete_results"`
	Items             []prIssueItem `json:"items"`
}

// prIssueItem is one hit. The issue search returns issues and PRs in the same
// shape, so the pull_request sub object is the only place merge state lives.
type prIssueItem struct {
	RepositoryURL string `json:"repository_url"`
	Number        int    `json:"number"`
	Title         string `json:"title"`
	State         string `json:"state"`
	Draft         bool   `json:"draft"`
	HTMLURL       string `json:"html_url"`
	Comments      int    `json:"comments"`
	Labels        []struct {
		Name string `json:"name"`
	} `json:"labels"`
	CreatedAt time.Time  `json:"created_at"`
	ClosedAt  *time.Time `json:"closed_at"`
	// PullRequest.MergedAt is non null only for a merged PR. There is no
	// "merged" boolean anywhere in the search payload.
	PullRequest *struct {
		MergedAt *time.Time `json:"merged_at"`
	} `json:"pull_request"`
	// AuthorAssociation is the author's standing in the repository. Measured
	// on 2026-12-12: every row carries it, for a caller with no token too.
	AuthorAssociation string `json:"author_association"`
	// User is who opened the pull request, the one the standing is about.
	User *struct {
		Login string `json:"login"`
	} `json:"user"`
}

// Collect runs the sliced PR search and writes the results into the task.
func (p PullRequests) Collect(ctx context.Context, t *Task) error {
	// Rule 6: the sliced search is expensive in the scarce search bucket, so it
	// only runs when the scan explicitly asked for depth. Rule 5: say so,
	// otherwise an empty PR section looks like a target with no PRs.
	// The complete history needs date window bisection, which can spend dozens
	// of search requests. Runs without Deep, and runs without a token, read
	// the newest pull requests instead and still report the exact total.
	if !t.Opts.Deep || t.Anonymous() {
		if t.Opts.PRSearchPages > 0 {
			return p.sampleNewest(ctx, t)
		}
		t.Warn(p.Name(), "pull requests were not collected in this scan, so that section is empty by choice and not by evidence")
		return nil
	}

	login := t.Target
	base := prQuery(login)

	from, to, dated := prRange(t)
	if !dated {
		t.Warn(p.Name(), "profile creation date unavailable, so the PR search window falls back to the last %d years and anything older is unreachable", prFallbackYears)
	}

	// counts memoises total_count per window. slice.Plan counts a window before
	// deciding to split it, and the windows it hands back were already counted.
	// Re paying for those counts would burn the 30 per minute bucket twice.
	counts := make(map[string]int)
	countFn := func(ctx context.Context, w slice.Window) (int, error) {
		if n, ok := counts[w.String()]; ok {
			return n, nil
		}
		res, err := prSearchPage(ctx, t, base+" "+w.Qualifier("created"), 1, 1)
		if err != nil {
			return 0, err
		}
		counts[w.String()] = res.TotalCount
		return res.TotalCount, nil
	}

	t.Say(p.Name(), "planning date windows for author:%s", login)
	windows, soft, err := slice.Plan(ctx, from, to, countFn, prPlanCounts)
	for _, s := range soft {
		switch {
		case errors.Is(s, slice.ErrTooNarrow):
			// More than 1000 pull requests in a single second. The window
			// loop below reads such a window from both ends and reports
			// only what is still out of reach after that.
		case errors.Is(s, slice.ErrBudget):
			// Said once here. The windows it left too wide are each
			// reported below with what could and could not be read.
			t.Warn(p.Name(), "planning the search stopped at its budget of %d counts, which an account opening pull requests at the rate of automation exhausts. Some date windows were left holding more than one query can return, so the list is incomplete", prPlanCounts)
		default:
			t.Warn(p.Name(), "slice planner: %v", s)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		// Partial results beat no results. Whatever windows the planner did
		// produce are still valid and still worth paging.
		t.Warn(p.Name(), "slice planner stopped early (%v), so PR coverage is partial", err)
	}
	if len(windows) == 0 {
		if err == nil {
			t.Say(p.Name(), "no pull requests found for %s", login)
		}
		return nil
	}

	seen := make(map[string]struct{})
	repos := make(map[string]struct{})
	var out []model.PullRequest
	merged := 0
	capped := 0
	shown := newStandings(t)

	for _, w := range windows {
		q := base + " " + w.Qualifier("created")
		want, sized := counts[w.String()]
		if !sized {
			// The planner ran out of budget before it sized this window.
			// One count here says whether it needs reading from both ends.
			n, err := countFn(ctx, w)
			if err != nil {
				if ctx.Err() != nil {
					return err
				}
				t.Warn(p.Name(), "window %s could not be sized (%v), so that slice is missing", w, err)
				continue
			}
			want = n
		}
		if want == 0 {
			continue
		}
		got := 0
		before := len(out)

		// Search will not page past 1000 results. The planner cuts a window
		// until it holds fewer, down to a single second, so one that still
		// holds more is either a second in which over 1000 pull requests
		// were opened, or a window the planner had no budget left to cut.
		// Either way it is read twice, oldest first and then newest first:
		// each pass reaches 1000 from its own end, which doubles what can
		// be recovered. Whatever lies between stays out of reach.
		orders := []string{""}
		saturated := want > slice.Ceiling
		if saturated {
			orders = []string{"asc", "desc"}
		}
	passes:
		for _, order := range orders {
			got = 0
			for page := 1; page <= prMaxPages; page++ {
				res, err := prSearchOrdered(ctx, t, q, prPerPage, page, order)
				if err != nil {
					if errors.Is(err, ghclient.ErrSearchCapped) {
						// Should not happen since the planner sized the window, but
						// the count and the paging are two separate observations of
						// a moving target.
						capped++
						break
					}
					if ctx.Err() != nil {
						return err
					}
					t.Warn(p.Name(), "window %s page %d failed (%v), so that slice is incomplete", w, page, err)
					break
				}
				if res.IncompleteResults {
					t.Warn(p.Name(), "GitHub flagged window %s as an incomplete search, so some PRs in it are missing", w)
				}
				for _, it := range res.Items {
					pr, ok := prToModel(it, login, shown)
					if !ok {
						continue
					}
					key := pr.Repo + "#" + strconv.Itoa(pr.Number)
					if _, dup := seen[key]; dup {
						continue
					}
					seen[key] = struct{}{}
					if pr.Repo != "" {
						repos[pr.Repo] = struct{}{}
					}
					if pr.Merged {
						merged++
					}
					out = append(out, pr)
				}
				got += len(res.Items)
				if len(res.Items) < prPerPage || (want > 0 && got >= want) {
					break
				}
				if page == prMaxPages && !saturated {
					capped++
				}
			}
			if ctx.Err() != nil {
				break passes
			}
		}
		reached := len(out) - before
		if saturated && reached < want {
			t.Warn(p.Name(), "%s holds %d pull requests and %d could be reached, reading it from both ends: search stops at 1000 results a query, and this window was not cut any smaller", w, want, reached)
		}
		t.Say(p.Name(), "window %s: %d of %d", w, reached, want)
	}

	if capped > 0 {
		t.Warn(p.Name(), "%d window(s) hit the 1000 result ceiling during paging, so their tail is missing", capped)
	}
	if len(out) > 0 {
		t.AddPRs(out...)
	}
	shown.withheld(t, p.Name(), "pull requests")
	t.AddStats(
		model.Stat{Label: "Pull requests", Value: len(out), Note: "authored, deduplicated across " + strconv.Itoa(len(windows)) + " date windows"},
		model.Stat{Label: "Merged pull requests", Value: merged, Note: "pull_request.merged_at is set"},
		model.Stat{Label: "Repos touched by PRs", Value: len(repos), Note: "distinct repositories"},
	)
	return nil
}

// prRange returns the date range to slice, and whether it came from the
// profile rather than from the fallback.
func prRange(t *Task) (time.Time, time.Time, bool) {
	now := time.Now().UTC()
	if p := t.SnapshotProfile(); p != nil && !p.CreatedAt.IsZero() {
		return p.CreatedAt.UTC(), now, true
	}
	return now.AddDate(-prFallbackYears, 0, 0), now, false
}

// prSearchPage runs one search/issues call.
// sampleNewest reads the newest pull requests and the exact totals.
//
// total_count on a search is exact however few results are read, so two extra
// one row queries give the true number of pull requests and how many merged,
// even though only the newest pages are listed.
func (p PullRequests) sampleNewest(ctx context.Context, t *Task) error {
	login := t.Target
	base := prQuery(login)

	var out []model.PullRequest
	total := 0
	// answered is set once a search page came back.
	answered := false
	shown := newStandings(t)
	for page := 1; page <= t.Opts.PRSearchPages; page++ {
		v := url.Values{}
		v.Set("q", base)
		v.Set("sort", "created")
		v.Set("order", "desc")
		v.Set("per_page", "100")
		v.Set("page", strconv.Itoa(page))
		var res prSearchResult
		if err := t.Client.GetJSON(ctx, "/search/issues?"+v.Encode(), &res); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			t.Warn(p.Name(), "pull request search page %d failed (%v), so the list is shorter than planned", page, err)
			break
		}
		total, answered = res.TotalCount, true
		for _, it := range res.Items {
			if pr, ok := prToModel(it, login, shown); ok {
				out = append(out, pr)
			}
		}
		if len(res.Items) < 100 {
			break
		}
	}
	if len(out) > 0 {
		t.AddPRs(out...)
	}
	shown.withheld(t, p.Name(), "pull requests")

	if !answered {
		// The search never answered, so there is no total: the failure is
		// already on record, and "0, exact total" would be a second, false
		// statement on top of it.
		return nil
	}
	merged := -1
	if total > 0 {
		if res, err := prSearchPage(ctx, t, base+" is:merged", 1, 1); err == nil {
			merged = res.TotalCount
		}
	}
	if total > len(out) {
		t.Warn(p.Name(), "pull request list is a sample: the newest %d of %d. The totals are exact", len(out), total)
	}
	stats := []model.Stat{{Label: "Pull requests", Value: total, Note: "exact total, from search"}}
	if merged >= 0 {
		stats = append(stats, model.Stat{Label: "Merged pull requests", Value: merged, Note: "exact total, from search"})
	}
	t.AddStats(stats...)
	return nil
}

// prQuery is the search every pull request path uses.
//
// is:public is not optional. Search answers relative to the caller: measured
// on 2026-12-11 with a token holding the repo scope, "author:X type:pr"
// returned 608 pull requests and "author:X type:pr is:public" returned 99.
// The other 509 sat in private repositories that only that token could see,
// and without the qualifier their titles and repository names went straight
// into a report that claims to describe public exposure. A report must not
// change with who runs the scan, and private work is not ours to publish.
func prQuery(login string) string {
	return fmt.Sprintf("author:%s type:pr is:public", login)
}

// prSearchOrdered is prSearchPage with an explicit order by creation time.
// An empty order leaves the sort to GitHub.
func prSearchOrdered(ctx context.Context, t *Task, q string, perPage, page int, order string) (*prSearchResult, error) {
	if order == "" {
		return prSearchPage(ctx, t, q, perPage, page)
	}
	v := url.Values{}
	v.Set("q", q)
	v.Set("sort", "created")
	v.Set("order", order)
	v.Set("per_page", strconv.Itoa(perPage))
	v.Set("page", strconv.Itoa(page))
	var res prSearchResult
	if err := t.Client.GetJSON(ctx, "/search/issues?"+v.Encode(), &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func prSearchPage(ctx context.Context, t *Task, q string, perPage, page int) (*prSearchResult, error) {
	v := url.Values{}
	v.Set("q", q)
	v.Set("per_page", strconv.Itoa(perPage))
	v.Set("page", strconv.Itoa(page))
	var res prSearchResult
	if err := t.Client.GetJSON(ctx, "/search/issues?"+v.Encode(), &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// prRepoPrefix is the API form of a repository reference. The search payload
// never carries "owner/name", only this URL, so it has to be stripped.
const prRepoPrefix = "https://api.github.com/repos/"

// prStanding is the standing to keep on a pull request: the one GitHub stamps
// on the row, as an outside observer is shown it.
//
// The search is asked for the account's own pull requests, and it answers
// with more than that. Measured on 2026-12-12: of the newest 100 rows it
// returned for one account, 2 named a Bot as their user, an agent that opens
// pull requests in the account's name, and carried the agent's standing in
// the repository: NONE and CONTRIBUTOR. A row naming somebody else as its
// author carries their standing, and recorded here it would be read as the
// account's. A row that names nobody cannot be checked and is left to the
// query, as issues.go leaves it.
func prStanding(it prIssueItem, repo, target string, shown *standings) string {
	if it.User != nil && it.User.Login != "" && !strings.EqualFold(it.User.Login, target) {
		return ""
	}
	word, _ := shown.own(repo, it.AuthorAssociation)
	return word
}

// prToModel maps one search hit. It reports false for a hit that is not a pull
// request, which the type:pr qualifier should already exclude.
func prToModel(it prIssueItem, target string, shown *standings) (model.PullRequest, bool) {
	if it.PullRequest == nil {
		return model.PullRequest{}, false
	}
	labels := make([]string, 0, len(it.Labels))
	for _, l := range it.Labels {
		if l.Name != "" {
			labels = append(labels, l.Name)
		}
	}
	if len(labels) == 0 {
		labels = nil
	}
	merged := it.PullRequest.MergedAt != nil
	note := "author search hit"
	if merged {
		note = "merged, per pull_request.merged_at"
	}
	repo := strings.TrimPrefix(it.RepositoryURL, prRepoPrefix)
	return model.PullRequest{
		Repo:        repo,
		Number:      it.Number,
		Title:       it.Title,
		State:       it.State,
		Merged:      merged,
		Draft:       it.Draft,
		CreatedAt:   it.CreatedAt,
		ClosedAt:    it.ClosedAt,
		URL:         it.HTMLURL,
		Labels:      labels,
		Comments:    it.Comments,
		Association: prStanding(it, repo, target, shown),
		// Every field here is stated by the API, nothing is deduced. The one
		// exception is a standing only a token is shown: see standings.
		Prov: Prov(prSource, model.Verified, note),
	}, true
}
