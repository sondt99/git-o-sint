package collect

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/limiter"
	"github.com/sondt99/gosint/internal/model"
)

// Issues reads the issues the account opened, and the issues it commented in
// without having opened them.
//
// An issue is where an account speaks in its own words to people it does not
// work with: what it uses, what broke for it, whose project it cares enough
// about to argue in. Pull requests are read by their own collector, so every
// query here asks for type:issue.
//
// Measured on 2026-12-11 against the issue search:
//
//   - It answers a caller with no token, out of the search allowance of ten
//     requests a minute. One page for each of the two questions is the whole
//     cost of a scan with no token.
//   - total_count is exact however few rows are read, so the report can say
//     how many issues exist even when it lists only the newest.
//   - A row says nothing about whether its repository is public: there is no
//     private flag on it and no repository record, only repository_url. So a
//     private row cannot be caught after the fact, and is:public in the query
//     is the only thing that keeps one out. The reason it is needed at all is
//     given on prQuery.
//   - With type:issue no row carried a pull_request key. One that does is
//     dropped all the same: it belongs to the other collector.
type Issues struct{}

// Name implements Collector.
func (Issues) Name() string { return "issues" }

const (
	issueRoleOpened    = "opened"
	issueRoleCommented = "commented"
	// issuePerPage is the largest page the search serves. Search is the
	// scarce allowance, so every request has to carry as much as it can.
	issuePerPage = 100
)

// issueSearch is the search/issues envelope.
type issueSearch struct {
	TotalCount        int        `json:"total_count"`
	IncompleteResults bool       `json:"incomplete_results"`
	Items             []issueRow `json:"items"`
}

// issueRow is one row of the search: the row the mentions collector already
// reads, opener and pull request marker included, and one field more.
type issueRow struct {
	mentionIssue
	// AuthorAssociation is the standing, in the repository, of whoever
	// opened the issue. On an issue the account only commented in, that is
	// somebody else. Measured on 2026-12-12: every row carries it, for a
	// caller with no token too.
	AuthorAssociation string `json:"author_association"`
}

// issueQuestion is one of the two searches, with the words the report uses
// for it.
type issueQuestion struct {
	role  string
	query string
	// sort is the field the newest rows are picked by. An issue the account
	// opened is dated by its creation. One it commented in is dated by its
	// last activity, the nearest thing the search has to when it commented.
	sort string
	// what names the rows in a warning: "issues the account opened".
	what string
	// newest is how the rows that were read are described when there are
	// more than were read.
	newest string
	source string
	note   string
}

func issueQuestions(login string) (opened, commented issueQuestion) {
	opened = issueQuestion{
		role:   issueRoleOpened,
		query:  fmt.Sprintf("author:%s type:issue is:public", login),
		sort:   "created",
		what:   "issues the account opened",
		newest: "newest",
		source: "GET /search/issues?q=author:{login} type:issue is:public",
		note:   "opened by the account, in a public repository",
	}
	// The account's own issues are left out of the second search. Nearly
	// everyone comments in the issues they open, so without that the two
	// lists would be the same list twice.
	commented = issueQuestion{
		role:   issueRoleCommented,
		query:  fmt.Sprintf("commenter:%s type:issue is:public -author:%s", login, login),
		sort:   "updated",
		what:   "issues the account commented in",
		newest: "most recently active",
		source: "GET /search/issues?q=commenter:{login} type:issue is:public -author:{login}",
		note:   "GitHub's search lists the account as a commenter in this issue, which someone else opened. The comment itself was not read",
	}
	return opened, commented
}

// issueAnswer is what one of the two searches came back with.
type issueAnswer struct {
	issues []model.Issue
	// answered is false when the search never returned a page. There is no
	// total then, and none may be published.
	answered bool
	// total is GitHub's count of the rows that exist.
	total int
	// rows is how many rows GitHub handed over, kept or not. It is what the
	// total is compared against: a row that was dropped was still read.
	rows int
	// incomplete is GitHub's own flag for a search it cut short.
	incomplete bool
	// foreign counts rows that are not what was asked for: a pull request,
	// an "opened" issue with another author, a "commented" issue the account
	// opened itself.
	foreign int
	// broken counts rows that name no issue: no repository or no number.
	broken int
}

// Collect implements Collector.
func (i Issues) Collect(ctx context.Context, t *Task) error {
	pages := t.Opts.IssuePages
	if pages <= 0 {
		t.Warn(i.Name(), "the issues this account opened and commented in were not read in this scan")
		return nil
	}
	openedQ, commentedQ := issueQuestions(t.Target)
	shown := newStandings(t)

	// One search failing says nothing about the other, so each is read and
	// reported on its own. Only a cancelled scan stops the second.
	opened, err := i.read(ctx, t, openedQ, pages, shown)
	var commented issueAnswer
	if err == nil {
		commented, err = i.read(ctx, t, commentedQ, pages, shown)
	}

	// On a cancelled scan what was read is still kept. The runner records
	// that the collector was cut short.
	if all := append(opened.issues, commented.issues...); len(all) > 0 {
		t.SetIssues(all)
	}
	shown.withheld(t, i.Name(), "issues the account opened")
	i.report(t, openedQ, opened, "Issues opened")
	if opened.answered {
		repos := make(map[string]struct{})
		for _, is := range opened.issues {
			repos[strings.ToLower(is.Repo)] = struct{}{}
		}
		note := "distinct public repositories, over every issue the account opened"
		if opened.total > opened.rows {
			// Not the number of repositories the account ever opened an
			// issue in: only the issues that were read can be counted.
			note = fmt.Sprintf("distinct public repositories among the %d issues read, of %d opened: the real number can only be higher", len(opened.issues), opened.total)
		}
		t.AddStats(model.Stat{Label: "Repositories with issues opened", Value: len(repos), Note: note})
	}
	i.report(t, commentedQ, commented, "Issues commented in")
	return err
}

// read runs one of the two searches. A failure is recorded as a gap and what
// was read before it is returned. An error comes back only when the scan was
// cancelled.
func (i Issues) read(ctx context.Context, t *Task, q issueQuestion, pages int, shown *standings) (issueAnswer, error) {
	var a issueAnswer
	seen := make(map[string]struct{})
	for page := 1; page <= pages; page++ {
		v := url.Values{}
		v.Set("q", q.query)
		v.Set("sort", q.sort)
		v.Set("order", "desc")
		v.Set("per_page", strconv.Itoa(issuePerPage))
		v.Set("page", strconv.Itoa(page))

		var res issueSearch
		if err := t.Client.GetJSON(ctx, "/search/issues?"+v.Encode(), &res); err != nil {
			if ctx.Err() != nil {
				return a, ctx.Err()
			}
			switch {
			case errors.Is(err, limiter.ErrExhausted):
				t.Warn(i.Name(), "the search allowance ran out after %d page(s) of the %s, so the list is short or missing", page-1, q.what)
			case errors.Is(err, ghclient.ErrSearchCapped):
				// Past result 1000. The total is still exact, and the rows
				// out of reach are reported from it.
			default:
				t.Warn(i.Name(), "the search for the %s failed on page %d: %v", q.what, page, err)
			}
			break
		}
		a.answered = true
		a.total = res.TotalCount
		a.incomplete = a.incomplete || res.IncompleteResults
		a.rows += len(res.Items)
		for _, it := range res.Items {
			issue, verdict := issueFromRow(it.mentionIssue, q, t.Target)
			switch verdict {
			case issueRowForeign:
				a.foreign++
				continue
			case issueRowBroken:
				a.broken++
				continue
			}
			// A row can show up on two pages when the index moves between
			// the two requests.
			key := strings.ToLower(issue.Repo) + "#" + strconv.Itoa(issue.Number)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			// The standing is that of whoever opened the issue: the account
			// on an issue it opened, somebody else on one it commented in.
			// Either way it is kept as an outside observer is shown it.
			if q.role == issueRoleOpened {
				issue.Association, _ = shown.own(issue.Repo, it.AuthorAssociation)
			} else {
				issue.Association = shown.other(issue.Repo, issue.Author, it.AuthorAssociation)
			}
			issue.Prov = Prov(q.source, model.Verified, q.note)
			a.issues = append(a.issues, issue)
		}
		t.Say(i.Name(), "%s: %d of %d", q.what, a.rows, a.total)
		if len(res.Items) < issuePerPage || a.rows >= a.total {
			break
		}
	}
	return a, nil
}

type issueRowVerdict int

const (
	issueRowKept issueRowVerdict = iota
	issueRowForeign
	issueRowBroken
)

// issueFromRow maps one search row, or says why it is not one of the rows
// that were asked for.
//
// The qualifiers in the query are what select the rows, and GitHub was
// measured to honour them. The checks here are the second lock on the same
// door: a row that slipped past a qualifier would be a pull request filed as
// an issue, or somebody else's issue filed as the account's.
func issueFromRow(it mentionIssue, q issueQuestion, target string) (model.Issue, issueRowVerdict) {
	if it.PullRequest != nil {
		return model.Issue{}, issueRowForeign
	}
	repo := strings.TrimPrefix(it.RepositoryURL, prRepoPrefix)
	if repo == it.RepositoryURL || !ValidRepoName(repo) || it.Number <= 0 {
		return model.Issue{}, issueRowBroken
	}
	author := ""
	if it.User != nil {
		author = it.User.Login
	}
	// A login is the same account in any case, and only then. A row that
	// names no author cannot be checked and is left to the query: none was
	// seen, but the field is one GitHub may leave empty.
	if author != "" {
		byTarget := strings.EqualFold(author, target)
		if (q.role == issueRoleOpened) != byTarget {
			return model.Issue{}, issueRowForeign
		}
	}
	return model.Issue{
		Repo: repo, Number: it.Number, Title: it.Title, Role: q.role,
		Author: author, State: it.State, Comments: it.Comments,
		CreatedAt: it.CreatedAt, UpdatedAt: it.UpdatedAt,
		// Built here and not taken from html_url. The two were the same on
		// every row measured, and a report is opened in a browser: this one
		// cannot be made to point anywhere but at the issue.
		URL: "https://github.com/" + repo + "/issues/" + strconv.Itoa(it.Number),
	}, issueRowKept
}

// report records what one search established and everything it fell short
// by. A search that never answered publishes nothing: its failure is already
// on record, and a count of zero on top of it would be a second statement,
// and a false one.
func (i Issues) report(t *Task, q issueQuestion, a issueAnswer, label string) {
	if !a.answered {
		return
	}
	// Rows that are not what was asked for are not part of the count either.
	total := a.total - a.foreign
	if total < len(a.issues) {
		total = len(a.issues)
	}
	if a.foreign > 0 {
		t.Warn(i.Name(), "%d row(s) the search returned for the %s were something else (a pull request, or an issue by the wrong author). They were left out and taken off the total, but a search that returns them may be wrong in other ways too", a.foreign, q.what)
	}
	if a.broken > 0 {
		t.Warn(i.Name(), "%d row(s) the search returned for the %s named no repository or no issue number, and are not listed", a.broken, q.what)
	}
	// GitHub sets the flag when its search timed out before it had looked
	// everywhere. Both the rows and the count are then a floor, and the
	// count may not be called exact.
	exact, note := ". The total is exact", "in public repositories. Exact total, from GitHub's search"
	if a.incomplete {
		t.Warn(i.Name(), "GitHub flagged the search for the %s as incomplete, so some may be missing from the list and from the total", q.what)
		exact, note = "", "in public repositories. At least this many: GitHub flagged the search as incomplete"
	}
	if a.total > a.rows {
		t.Warn(i.Name(), "read the %s %d of %d %s, so the others are not listed%s", q.newest, a.rows, a.total, q.what, exact)
	}
	t.AddStats(model.Stat{Label: label, Value: total, Note: note})
}
