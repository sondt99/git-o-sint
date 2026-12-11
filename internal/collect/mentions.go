package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/limiter"
	"github.com/sondt99/gosint/internal/model"
)

// Mentions finds the public threads in which somebody else names the account.
//
// Everything else in a report is what the account did. This is the other
// direction: a maintainer thanking it in release notes, a report crediting it
// for a finding, a reviewer asking for it by name. Being named is evidence of
// standing that the account cannot write for itself.
//
// Two surfaces, measured on 2026-12-11, and they are not alike:
//
//   - Issues and pull requests. The search API has a mentions: qualifier fed
//     by GitHub's own index of @mentions, and it answers a caller with no
//     token. What it returns is a fact stated by GitHub.
//   - Discussions. There is no such qualifier: mentions:<login> returns
//     nothing there, for any account. All that exists is a text search for
//     the login, so a hit is a thread in which that word appears. It is
//     recorded as inferred unless the matching passage shows "@login".
//
// Both answer relative to the caller. Searched with a privileged token, four
// of the first six discussions found for one account sat in private
// repositories. Every query here asks for public threads by name.
type Mentions struct{}

// Name implements Collector.
func (Mentions) Name() string { return "mentions" }

const (
	mentionSearchSource = "GET /search/issues?q=mentions:{login} is:public"
	mentionGraphSource  = "graphql search(type: DISCUSSION)"
	mentionPageSource   = "github.com/search?type=discussions"
	// mentionDiscussions is how many discussions are read. Search returns
	// them best match first, and one page is what the page route serves.
	mentionDiscussions = 50
	mentionExcerptMax  = 240
)

type mentionIssue struct {
	Number        int       `json:"number"`
	Title         string    `json:"title"`
	State         string    `json:"state"`
	HTMLURL       string    `json:"html_url"`
	RepositoryURL string    `json:"repository_url"`
	Comments      int       `json:"comments"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	User          *struct {
		Login string `json:"login"`
	} `json:"user"`
	PullRequest *json.RawMessage `json:"pull_request"`
}

type mentionIssueSearch struct {
	TotalCount int            `json:"total_count"`
	Items      []mentionIssue `json:"items"`
}

// Collect implements Collector.
func (m Mentions) Collect(ctx context.Context, t *Task) error {
	pages := t.Opts.MentionPages
	if pages <= 0 {
		t.Warn(m.Name(), "threads that mention this account were not looked for in this scan")
		return nil
	}

	threads, total, answered, err := m.threads(ctx, t, pages)
	if err != nil {
		return err
	}
	discussions, found, searched, err := m.discussions(ctx, t)
	if err != nil {
		return err
	}

	all := append(threads, discussions...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].UpdatedAt.After(all[j].UpdatedAt) })
	if len(all) > 0 {
		t.SetMentions(all)
	}

	if answered {
		if total > len(threads) {
			t.Warn(m.Name(), "read the newest %d of %d issues and pull requests that mention this account, so older ones are not listed. The total is exact", len(threads), total)
		}
		t.AddStats(model.Stat{Label: "Issues and pull requests mentioning the account", Value: total,
			Note: "opened by someone else, in public repositories. Exact total, from GitHub's index of mentions"})
	}
	if searched {
		if found > len(discussions) {
			t.Warn(m.Name(), "read %d of %d discussions that name this account, the best matches first, so the rest are not listed", len(discussions), found)
		}
		t.AddStats(model.Stat{Label: "Discussions naming the account", Value: found,
			Note: "opened by someone else, in public repositories. A text match: GitHub keeps no index of mentions for discussions"})
	}
	if len(all) > 0 {
		t.Note(m.Name(), "a mention is recorded as the thread it is in. A search result does not say where in the thread the account is named or who named it, so the author shown is whoever opened the thread")
	}
	return nil
}

// mentionQuery is the search for issues and pull requests. is:public is not
// optional, for the reason given on prQuery. The account's own threads are
// left out: a reply to something it wrote names it, and says nothing.
func mentionQuery(login string) string {
	return fmt.Sprintf("mentions:%s is:public -author:%s", login, login)
}

// threads reads issues and pull requests that mention the account. answered
// is false when the search never returned, in which case there is no total.
func (m Mentions) threads(ctx context.Context, t *Task, pages int) (out []model.Mention, total int, answered bool, err error) {
	query := mentionQuery(t.Target)
	for page := 1; page <= pages; page++ {
		v := url.Values{}
		v.Set("q", query)
		v.Set("sort", "updated")
		v.Set("order", "desc")
		v.Set("per_page", "100")
		v.Set("page", strconv.Itoa(page))

		var res mentionIssueSearch
		if err := t.Client.GetJSON(ctx, "/search/issues?"+v.Encode(), &res); err != nil {
			if ctx.Err() != nil {
				return out, total, answered, ctx.Err()
			}
			switch {
			case errors.Is(err, limiter.ErrExhausted):
				t.Warn(m.Name(), "the search allowance ran out after %d page(s) of issues and pull requests that mention this account, so the list is short", page-1)
			case errors.Is(err, ghclient.ErrSearchCapped):
				// Past result 1000. The total is still exact.
			default:
				t.Warn(m.Name(), "the search for issues and pull requests that mention this account failed on page %d: %v", page, err)
			}
			break
		}
		total, answered = res.TotalCount, true
		for _, it := range res.Items {
			repo := strings.TrimPrefix(it.RepositoryURL, "https://api.github.com/repos/")
			if repo == "" || repo == it.RepositoryURL || it.Number == 0 {
				continue
			}
			kind := "issue"
			if it.PullRequest != nil {
				kind = "pull_request"
			}
			author := ""
			if it.User != nil {
				author = it.User.Login
			}
			out = append(out, model.Mention{
				Kind: kind, Repo: repo, Number: it.Number, Title: it.Title, Author: author,
				State: it.State, Comments: it.Comments,
				CreatedAt: it.CreatedAt, UpdatedAt: it.UpdatedAt, URL: it.HTMLURL,
				Prov: Prov(mentionSearchSource, model.Verified,
					"GitHub's index of mentions lists this thread for the account"),
			})
		}
		if len(res.Items) < 100 {
			break
		}
	}
	return out, total, answered, nil
}

// discussions reads the discussions that name the account. searched is false
// when no source answered.
//
// The search page of github.com is asked first, with or without a token. It
// serves a visitor who is not signed in, so what it returns is public by
// construction, and it returns the passage that matched, which is what shows
// whether the account was addressed as @login or the word merely appears.
// The GraphQL search knows neither. It is the fallback for a caller with a
// token, because the page is not an API and can change without notice.
func (m Mentions) discussions(ctx context.Context, t *Task) (out []model.Mention, found int, searched bool, err error) {
	query := fmt.Sprintf("%q is:public -author:%s", t.Target, t.Target)
	out, found, err = m.discussionsFromPage(ctx, t, query)
	if err != nil && ctx.Err() == nil && !t.Anonymous() {
		pageErr := err
		if out, found, err = m.discussionsFromGraph(ctx, t, query); err == nil {
			t.Note(m.Name(), "discussions were read through the API because the search page could not be (%v). The API does not return the passage that matched, so these are listed without an excerpt", pageErr)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, false, ctx.Err()
		}
		t.Warn(m.Name(), "discussions that name this account could not be searched (%v), so an absence of them here means nothing", err)
		return nil, 0, false, nil
	}
	return out, found, true, nil
}

const mentionDiscussionQuery = `query($q:String!,$n:Int!){
  search(query:$q, type:DISCUSSION, first:$n){
    discussionCount
    nodes{ ... on Discussion{
      number title url createdAt updatedAt
      author{ login }
      comments{ totalCount }
      repository{ nameWithOwner isPrivate }
    } }
  }
}`

func (m Mentions) discussionsFromGraph(ctx context.Context, t *Task, query string) ([]model.Mention, int, error) {
	var res struct {
		Search struct {
			DiscussionCount int `json:"discussionCount"`
			Nodes           []struct {
				Number    int       `json:"number"`
				Title     string    `json:"title"`
				URL       string    `json:"url"`
				CreatedAt time.Time `json:"createdAt"`
				UpdatedAt time.Time `json:"updatedAt"`
				Author    *struct {
					Login string `json:"login"`
				} `json:"author"`
				Comments struct {
					TotalCount int `json:"totalCount"`
				} `json:"comments"`
				Repository struct {
					NameWithOwner string `json:"nameWithOwner"`
					IsPrivate     bool   `json:"isPrivate"`
				} `json:"repository"`
			} `json:"nodes"`
		} `json:"search"`
	}
	vars := map[string]any{"q": query, "n": mentionDiscussions}
	if err := graphQL(ctx, t, m.Name(), "the search for discussions that name this account", mentionDiscussionQuery, vars, &res); err != nil {
		return nil, 0, err
	}
	var out []model.Mention
	private := 0
	for _, n := range res.Search.Nodes {
		if n.Repository.NameWithOwner == "" || n.Number == 0 {
			continue
		}
		// The query asks for public threads. This is the backstop for the
		// day that qualifier stops doing what it says.
		if n.Repository.IsPrivate {
			private++
			continue
		}
		author := ""
		if n.Author != nil {
			author = n.Author.Login
		}
		out = append(out, model.Mention{
			Kind: "discussion", Repo: n.Repository.NameWithOwner, Number: n.Number, Title: n.Title,
			Author: author, Comments: n.Comments.TotalCount,
			CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt, URL: n.URL,
			Prov: Prov(mentionGraphSource, model.Inferred,
				"the account's name appears in this discussion or its comments. GitHub has no index of mentions for discussions, so this is a text match and could be another use of the same word"),
		})
	}
	if private > 0 {
		t.Withheld(m.Name(), "%d discussion(s) in private repositories were left out: only the scanning token can see them", private)
	}
	return out, res.Search.DiscussionCount - private, nil
}

// mentionPagePayload is the JSON the search page carries for its own script.
var mentionPagePayload = regexp.MustCompile(`(?s)<script type="application/json" data-target="react-app\.embeddedData">(.*?)</script>`)

// mentionTags strips the highlighting the page puts around a match.
var mentionTags = regexp.MustCompile(`<[^>]*>`)

func (m Mentions) discussionsFromPage(ctx context.Context, t *Task, query string) ([]model.Mention, int, error) {
	body, err := t.Client.GetHTML(ctx, "/search", url.Values{"q": {query}, "type": {"discussions"}})
	if err != nil {
		return nil, 0, err
	}
	// The page is not an API and can change shape without notice. Every way
	// it can stop being what this reads is an error, never an empty answer:
	// "no discussions name this account" must not be what a broken reader
	// says.
	found := mentionPagePayload.FindSubmatch(body)
	if found == nil {
		return nil, 0, errors.New("the search page no longer carries its results in the form this tool reads")
	}
	var page struct {
		Payload struct {
			Route *struct {
				Type        string `json:"type"`
				ResultCount *int   `json:"result_count"`
				Results     []struct {
					Number      int    `json:"number"`
					Title       string `json:"title"`
					URL         string `json:"url"`
					UserLogin   string `json:"user_login"`
					Created     string `json:"created"`
					Updated     string `json:"updated"`
					NumComments int    `json:"num_comments"`
					Excerpt     string `json:"hl_text"`
				} `json:"results"`
			} `json:"blackbirdSearchRoute"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(found[1], &page); err != nil {
		return nil, 0, fmt.Errorf("the search page's results could not be read: %w", err)
	}
	route := page.Payload.Route
	if route == nil || route.Type != "discussions" || route.ResultCount == nil {
		return nil, 0, errors.New("the search page answered with something other than discussion results, which is what it does when it wants a visitor to sign in")
	}

	var out []model.Mention
	for _, r := range route.Results {
		// "/owner/name/discussions/12", as the page links it.
		parts := strings.Split(strings.Trim(r.URL, "/"), "/")
		if len(parts) != 4 || parts[2] != "discussions" || r.Number == 0 {
			continue
		}
		excerpt := mentionExcerpt(r.Excerpt)
		conf, note := model.Inferred, "the account's name appears in this discussion or its comments. GitHub has no index of mentions for discussions, so this is a text match and could be another use of the same word"
		if strings.Contains(strings.ToLower(excerpt), "@"+strings.ToLower(t.Target)) {
			conf, note = model.Verified, "the matching passage, quoted in the excerpt, addresses the account as @"+t.Target
		}
		created, _ := time.Parse(time.RFC3339, r.Created)
		updated, _ := time.Parse(time.RFC3339, r.Updated)
		out = append(out, model.Mention{
			Kind: "discussion", Repo: parts[0] + "/" + parts[1], Number: r.Number, Title: r.Title,
			Author: r.UserLogin, Comments: r.NumComments, Excerpt: excerpt,
			CreatedAt: created, UpdatedAt: updated, URL: "https://github.com" + "/" + strings.Join(parts, "/"),
			Prov: Prov(mentionPageSource, conf, note),
		})
	}
	return out, *route.ResultCount, nil
}

// mentionExcerpt turns the page's highlighted passage into plain text of a
// bounded length. It is other people's writing, quoted only as far as it
// takes to show the account being named.
func mentionExcerpt(raw string) string {
	text := html.UnescapeString(mentionTags.ReplaceAllString(raw, ""))
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > mentionExcerptMax {
		text = string(r[:mentionExcerptMax]) + "..."
	}
	return text
}
