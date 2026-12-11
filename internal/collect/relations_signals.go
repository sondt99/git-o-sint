package collect

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/limiter"
)

// plainAddress is deliberately narrow. The address is written into a search
// query, so anything that could add a qualifier or split the query (a space,
// a colon, a quote) must not get through.
var plainAddress = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)

// relAddressFromTrailer returns the address of a Co-authored-by trailer when
// it is an ordinary one, lower cased, and "" otherwise.
func relAddressFromTrailer(trailer string) string {
	addr := strings.TrimSpace(trailer)
	if m := coAuthorTrailer.FindStringSubmatch(trailer); len(m) == 3 {
		addr = strings.TrimSpace(m[2])
	}
	if !plainAddress.MatchString(addr) {
		return ""
	}
	return strings.ToLower(addr)
}

// placeholderLogins are accounts GitHub attributes commits to when it cannot
// attribute them to a person. They are not collaborators.
var placeholderLogins = map[string]struct{}{
	"invalid-email-address": {},
	"web-flow":              {},
	"ghost":                 {},
}

// relResolveCoAuthors turns co-author addresses into accounts.
//
// The lookup asks which account GitHub attributes commits from that address
// to. GitHub only attributes a commit to an account that has verified the
// address, so the answer is evidence of ownership.
//
// The obvious alternative, searching profiles for the address, is not. It was
// measured: searching for one well known address returned seven accounts that
// all publish it on their profile. A profile address is whatever its owner
// typed, and scoring a co-author at the highest weight in the tool on that
// basis would manufacture close collaborators out of strangers.
//
// Each lookup is one search request, so the most frequent addresses go first
// and the rest are counted and reported. The addresses themselves are never
// written into the report: they belong to other people.
func relResolveCoAuthors(ctx context.Context, t *Task, b *relBuilder, pending map[string][]string) {
	if len(pending) == 0 {
		return
	}
	addrs := make([]string, 0, len(pending))
	for a := range pending {
		addrs = append(addrs, a)
	}
	sort.Slice(addrs, func(i, j int) bool {
		if len(pending[addrs[i]]) != len(pending[addrs[j]]) {
			return len(pending[addrs[i]]) > len(pending[addrs[j]])
		}
		return addrs[i] < addrs[j]
	})

	limit := t.Opts.CoAuthorLookups
	looked, matched, left := 0, 0, 0
	for _, addr := range addrs {
		if looked >= limit {
			left += len(pending[addr])
			continue
		}
		looked++
		v := url.Values{}
		v.Set("q", "author-email:"+addr+" is:public")
		v.Set("per_page", "1")
		var res struct {
			Items []struct {
				Author *struct {
					Login string `json:"login"`
					Type  string `json:"type"`
				} `json:"author"`
			} `json:"items"`
		}
		if err := t.Client.GetJSON(ctx, "/search/commits?"+v.Encode(), &res); err != nil {
			if ctx.Err() != nil {
				return
			}
			left += len(pending[addr])
			if errors.Is(err, limiter.ErrExhausted) {
				limit = looked // the search allowance is gone, stop asking
			}
			continue
		}
		login := ""
		if len(res.Items) > 0 && res.Items[0].Author != nil {
			login = res.Items[0].Author.Login
		}
		_, placeholder := placeholderLogins[strings.ToLower(login)]
		if login == "" || placeholder || strings.HasSuffix(login, "[bot]") || !validGitHubLogin(login) || !plainLogin(login) {
			left += len(pending[addr])
			continue
		}
		if strings.EqualFold(login, t.Target) {
			continue // the target's own second address, not a collaborator
		}
		matched++
		for _, repo := range pending[addr] {
			b.add(login, sigCoAuthor, 1, repo)
		}
	}
	if matched > 0 {
		t.Say("relations", "resolved %d co-author address(es) to accounts through commit attribution", matched)
	}
	if left > 0 {
		t.Warn("relations", "%d co-authored commit(s) name a co-author by an address that could not be tied to an account, so those collaborators are missing from the ranking", left)
	}
}

// relReviews counts pull requests the target reviewed, by their author.
//
// Reviewing someone's code is a deliberate act of working with them, and
// before this it scored nothing. The data is in GraphQL only, so it needs a
// token. Repositories flagged private are skipped: this token may be able to
// see reviews an outside observer cannot.
func relReviews(ctx context.Context, t *Task, b *relBuilder) {
	years := t.Opts.ReviewYears
	if years <= 0 || t.Anonymous() {
		return
	}
	const q = `query($u:String!,$from:DateTime!,$to:DateTime!){user(login:$u){contributionsCollection(from:$from,to:$to){
  pullRequestReviewContributions(first:100){totalCount nodes{pullRequest{author{login} repository{nameWithOwner isPrivate}}}}}}}`

	now := time.Now().UTC()
	counted, truncated := 0, 0
	for i := 0; i < years; i++ {
		y := now.Year() - i
		from := time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC)
		to := time.Date(y, 12, 31, 23, 59, 59, 0, time.UTC)
		if to.After(now) {
			to = now
		}
		var out struct {
			User *struct {
				ContributionsCollection struct {
					Reviews struct {
						TotalCount int `json:"totalCount"`
						Nodes      []struct {
							PullRequest struct {
								Author *struct {
									Login string `json:"login"`
								} `json:"author"`
								Repository struct {
									NameWithOwner string `json:"nameWithOwner"`
									IsPrivate     bool   `json:"isPrivate"`
								} `json:"repository"`
							} `json:"pullRequest"`
						} `json:"nodes"`
					} `json:"pullRequestReviewContributions"`
				} `json:"contributionsCollection"`
			} `json:"user"`
		}
		vars := map[string]any{"u": t.Target, "from": from.Format(time.RFC3339), "to": to.Format(time.RFC3339)}
		if err := graphQL(ctx, t, "relations", fmt.Sprintf("the reviews given in %d", y), q, vars, &out); err != nil {
			if ctx.Err() == nil {
				t.Warn("relations", "reviews for %d could not be read (%v), so that year adds nothing to the ranking", y, err)
			}
			continue
		}
		if out.User == nil {
			continue
		}
		rv := out.User.ContributionsCollection.Reviews
		if rv.TotalCount > len(rv.Nodes) {
			truncated += rv.TotalCount - len(rv.Nodes)
		}
		for _, n := range rv.Nodes {
			pr := n.PullRequest
			if pr.Repository.IsPrivate || pr.Author == nil {
				continue
			}
			login := pr.Author.Login
			if strings.EqualFold(login, t.Target) || strings.HasSuffix(login, "[bot]") {
				continue
			}
			b.add(login, sigReviewed, 1, pr.Repository.NameWithOwner)
			counted++
		}
	}
	if truncated > 0 {
		t.Warn("relations", "%d review(s) beyond the first 100 of a year were not read, so the review signal is a floor for heavy reviewers", truncated)
	}
	if counted > 0 {
		t.Say("relations", "counted %d public review(s) over the last %d year(s)", counted, years)
	}
}

// relComments counts public threads the target commented on, by who opened
// them.
//
// This goes through search with is:public on purpose. The direct route,
// reading the account's newest comments through GraphQL, was measured with a
// privileged token: all 100 of the newest comments sat in private
// repositories. Used as is that leaks private work, and filtered it leaves
// nothing. Search asked for public threads returns exactly what an outside
// observer could see, and works without a token.
func relComments(ctx context.Context, t *Task, b *relBuilder) {
	pages := t.Opts.CommentPages
	if pages <= 0 {
		return
	}
	query := fmt.Sprintf("commenter:%s -author:%s is:public", t.Target, t.Target)
	counted := 0
	for page := 1; page <= pages; page++ {
		v := url.Values{}
		v.Set("q", query)
		v.Set("sort", "updated")
		v.Set("order", "desc")
		v.Set("per_page", "100")
		v.Set("page", strconv.Itoa(page))
		var res struct {
			Items []struct {
				RepositoryURL string `json:"repository_url"`
				User          *struct {
					Login string `json:"login"`
					Type  string `json:"type"`
				} `json:"user"`
			} `json:"items"`
		}
		if err := t.Client.GetJSON(ctx, "/search/issues?"+v.Encode(), &res); err != nil {
			if ctx.Err() == nil {
				t.Warn("relations", "threads the account commented on could not be read (%v), so conversation adds less to the ranking than it should", err)
			}
			return
		}
		for _, it := range res.Items {
			if it.User == nil || it.User.Type == "Bot" || strings.HasSuffix(it.User.Login, "[bot]") {
				continue
			}
			if strings.EqualFold(it.User.Login, t.Target) {
				continue
			}
			b.add(it.User.Login, sigCommented, 1, strings.TrimPrefix(it.RepositoryURL, "https://api.github.com/repos/"))
			counted++
		}
		if len(res.Items) < 100 {
			break
		}
	}
	if counted > 0 {
		t.Say("relations", "counted %d public thread(s) the account commented on", counted)
	}
}

// relThreads adds what the mentions and discussions collectors found. It
// makes no request: both ran before this one and their records are in the
// report.
//
// Two signals come out of it. A discussion the target commented in counts
// towards whoever opened it, exactly as an issue thread does. And a thread
// that names the target counts towards whoever opened that: someone who
// keeps thanking an account, crediting it or asking for its review has a
// relationship with it that shared repositories do not show.
func relThreads(t *Task, b *relBuilder) {
	skip := func(login string) bool {
		return login == "" || strings.EqualFold(login, t.Target) || strings.HasSuffix(login, "[bot]")
	}
	for _, d := range t.SnapshotDiscussions() {
		if d.Role != "commented" || skip(d.Author) {
			continue
		}
		b.add(d.Author, sigCommented, 1, d.Repo)
	}
	for _, m := range t.SnapshotMentions() {
		if skip(m.Author) {
			continue
		}
		b.add(m.Author, sigNamedBy, 1, m.Repo)
	}
}
