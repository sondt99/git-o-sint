package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Searching discussions. There is no REST search for them. Two things can:
//
//   - The GraphQL search, which needs a token and answers relative to it, so
//     every query has to ask for public threads and every row is checked.
//   - The search page of github.com, which serves a visitor who is not signed
//     in. Its results are JSON inside the page, ten to a page, and public by
//     construction. It also returns the passage that matched.
//
// Both understand author:, commenter: and is:public. Neither understands
// mentions:, measured: it returns nothing for any account.

const (
	discussionGraphSource = "graphql search(type: DISCUSSION)"
	discussionPageSource  = "github.com/search?type=discussions"
	discussionExcerptMax  = 240
)

// discussionHit is one discussion a search returned, in the form both
// sources can fill. Excerpt is set by the page alone.
type discussionHit struct {
	Repo     string
	Number   int
	Title    string
	Opener   string
	Comments int
	Excerpt  string
	URL      string
	Created  time.Time
	Updated  time.Time
}

const discussionSearchQuery = `query($q:String!,$n:Int!){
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

// searchDiscussionsGraph asks the GraphQL search for up to n discussions. It
// returns the public ones, the total with the private ones taken off, and
// how many private ones it left out: the query asks for public threads, and
// this is the backstop for the day that qualifier stops doing what it says.
func searchDiscussionsGraph(ctx context.Context, t *Task, collector, what, query string, n int) (hits []discussionHit, total, private int, err error) {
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
	if n > 100 {
		n = 100 // the most one GraphQL page returns
	}
	if err := graphQL(ctx, t, collector, what, discussionSearchQuery, map[string]any{"q": query, "n": n}, &res); err != nil {
		return nil, 0, 0, err
	}
	for _, node := range res.Search.Nodes {
		if node.Repository.NameWithOwner == "" || node.Number == 0 {
			continue
		}
		if node.Repository.IsPrivate {
			private++
			continue
		}
		opener := ""
		if node.Author != nil {
			opener = node.Author.Login
		}
		hits = append(hits, discussionHit{
			Repo: node.Repository.NameWithOwner, Number: node.Number, Title: node.Title, Opener: opener,
			Comments: node.Comments.TotalCount, URL: node.URL, Created: node.CreatedAt, Updated: node.UpdatedAt,
		})
	}
	return hits, res.Search.DiscussionCount - private, private, nil
}

// discussionPagePayload is the JSON the search page carries for its own script.
var discussionPagePayload = regexp.MustCompile(`(?s)<script type="application/json" data-target="react-app\.embeddedData">(.*?)</script>`)

// discussionTags strips the highlighting the page puts around a match.
var discussionTags = regexp.MustCompile(`<[^>]*>`)

// searchDiscussionsPage reads one page of the search page's results: the
// hits, the total the page reports, and how many pages it offers.
//
// The page is not an API and can change shape without notice. Every way it
// can stop being what this reads is an error, never an empty answer: "there
// are none" must not be what a broken reader says.
func searchDiscussionsPage(ctx context.Context, t *Task, query string, pageNumber int) (hits []discussionHit, total, pages int, err error) {
	v := url.Values{"q": {query}, "type": {"discussions"}}
	if pageNumber > 1 {
		v.Set("p", strconv.Itoa(pageNumber))
	}
	body, err := t.Client.GetHTML(ctx, "/search", v)
	if err != nil {
		return nil, 0, 0, err
	}
	found := discussionPagePayload.FindSubmatch(body)
	if found == nil {
		return nil, 0, 0, errors.New("the search page no longer carries its results in the form this tool reads")
	}
	var page struct {
		Payload struct {
			Route *struct {
				Type        string `json:"type"`
				ResultCount *int   `json:"result_count"`
				PageCount   int    `json:"page_count"`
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
		return nil, 0, 0, fmt.Errorf("the search page's results could not be read: %w", err)
	}
	route := page.Payload.Route
	if route == nil || route.Type != "discussions" || route.ResultCount == nil {
		return nil, 0, 0, errors.New("the search page answered with something other than discussion results, which is what it does when it wants a visitor to sign in")
	}
	for _, r := range route.Results {
		// "/owner/name/discussions/12", as the page links it.
		parts := strings.Split(strings.Trim(r.URL, "/"), "/")
		if len(parts) != 4 || parts[2] != "discussions" || r.Number == 0 {
			continue
		}
		created, _ := time.Parse(time.RFC3339, r.Created)
		updated, _ := time.Parse(time.RFC3339, r.Updated)
		hits = append(hits, discussionHit{
			Repo: parts[0] + "/" + parts[1], Number: r.Number, Title: r.Title, Opener: r.UserLogin,
			Comments: r.NumComments, Excerpt: mentionExcerpt(r.Excerpt),
			URL: "https://github.com/" + strings.Join(parts, "/"), Created: created, Updated: updated,
		})
	}
	return hits, *route.ResultCount, route.PageCount, nil
}

// mentionExcerpt turns the page's highlighted passage into plain text of a
// bounded length. It is other people's writing, quoted only as far as it
// takes to show what matched.
func mentionExcerpt(raw string) string {
	text := html.UnescapeString(discussionTags.ReplaceAllString(raw, ""))
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > discussionExcerptMax {
		text = string(r[:discussionExcerptMax]) + "..."
	}
	return text
}
