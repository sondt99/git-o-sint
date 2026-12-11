package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/dedupe"
	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
)

// A scan spreads over an account and takes a little from each repository:
// the account's own commits, the newest 300, in 25 repositories. This reads
// one repository to the end.
//
// Two ways to read it:
//
//   - For one account. Every commit that account made in the repository,
//     with no cap of 300, and the addresses and names it committed under.
//     That is where an address used years ago, before the account switched
//     to a privacy address, is still written.
//   - For everyone. Who committed to the repository, how much, over what
//     period, and how much of it is signed. Other people are counted by the
//     account GitHub links their commits to. Their addresses are not
//     listed: the tool was not asked about them.
//
// The commits endpoint has no ceiling of the kind search has. It costs one
// core request for every hundred commits, so a history of 20,000 is 200
// requests: nothing with a token, and three times the hourly allowance
// without one. It also rewrites every date to UTC, so unlike a search result
// it does not say what time zone a commit was made in.

// RepoHistoryOptions says what to read.
type RepoHistoryOptions struct {
	// Author limits the read to one account's commits, and turns on the
	// detail that is only collected for an account that was asked about.
	Author string
	// MaxCommits caps the read. 0 means the default for the caller.
	MaxCommits int
}

const (
	// repoHistoryDefault is the cap with a token: a hundred requests.
	repoHistoryDefault = 10000
	// repoHistoryAnonymous is the cap without one: thirty of the sixty
	// requests an hour that an anonymous caller has.
	repoHistoryAnonymous = 3000
)

// repoFullName is owner/name as GitHub allows them. The name goes into a
// request path, so it is checked before anything is asked.
var repoFullName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)

// ValidRepoName reports whether s is shaped like a repository's full name.
func ValidRepoName(s string) bool { return repoFullName.MatchString(s) && !strings.Contains(s, "..") }

// ReadRepoHistory reads a repository's commit history. say receives progress
// and may be nil.
func ReadRepoHistory(ctx context.Context, c *ghclient.Client, full string, opts RepoHistoryOptions, say func(string)) (model.RepoHistory, error) {
	if say == nil {
		say = func(string) {}
	}
	if !ValidRepoName(full) {
		return model.RepoHistory{}, fmt.Errorf("%q is not a repository name: it has to be owner/name", full)
	}
	author := strings.TrimPrefix(strings.TrimSpace(opts.Author), "@")
	// Both checks: one is the rules on hyphens and length, the other is the
	// characters a login can be made of. The name goes into a query string.
	if author != "" && (!validGitHubLogin(author) || !plainLogin(author)) {
		return model.RepoHistory{}, fmt.Errorf("%q is not a GitHub username", author)
	}

	h := model.RepoHistory{
		Schema: model.SchemaVersion, Tool: "gosint", Repo: full, Author: author,
		StartedAt: time.Now().UTC(), Complete: true,
	}
	warn := func(kind model.WarningKind, format string, args ...any) {
		h.Warnings = append(h.Warnings, model.Warning{
			Collector: "repo", Kind: kind, Message: fmt.Sprintf(format, args...), At: time.Now().UTC(),
		})
	}

	// The repository itself first: that it exists, and that it is public.
	// A token can read a private repository, and this tool reports public
	// data only, whoever runs it.
	var repo struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
		Private  bool   `json:"private"`
		Fork     bool   `json:"fork"`
	}
	if err := c.GetJSON(ctx, "/repos/"+full, &repo); err != nil {
		if errors.Is(err, ghclient.ErrNotFound) {
			return h, fmt.Errorf("there is no public repository %s", full)
		}
		return h, err
	}
	if repo.Private {
		return h, fmt.Errorf("%s is a private repository, and gosint reads public data only", full)
	}
	if repo.FullName != "" {
		// The name as GitHub spells it, which may differ in letter case or
		// be the new name of a renamed repository.
		h.Repo = repo.FullName
	}
	h.RepoID, h.Fork = repo.ID, repo.Fork
	if repo.Fork && author == "" {
		warn(model.KindNote, "%s is a fork, so most of its history was written in the repository it was forked from", h.Repo)
	}

	limit := opts.MaxCommits
	if limit <= 0 {
		limit = repoHistoryDefault
		if c.Anonymous() {
			limit = repoHistoryAnonymous
		}
	}
	path := fmt.Sprintf("/repos/%s/commits?per_page=100", h.Repo)
	if author != "" {
		path += "&author=" + url.QueryEscape(author)
	}

	var raw []commitJSON
	more, err := c.PaginateMore(ctx, path, "", (limit+99)/100, func(page []byte) (bool, error) {
		if len(strings.TrimSpace(string(page))) == 0 {
			return false, nil
		}
		var chunk []commitJSON
		if err := json.Unmarshal(page, &chunk); err != nil {
			return false, err
		}
		raw = append(raw, chunk...)
		say(fmt.Sprintf("%d commits read", len(raw)))
		return len(chunk) > 0 && len(raw) < limit, nil
	})
	switch {
	case err == nil:
	case errors.Is(ctx.Err(), context.DeadlineExceeded) && len(raw) > 0:
		// Out of time with history already in hand. A deadline is how the
		// caller said how long it has, and on a server that is the function's
		// wall clock: returning nothing there would mean no history at all for
		// a large repository. What was read is kept and said to be partial.
		h.Complete = false
		warn(model.KindGap, "the time limit was reached after %d commits, so what is here is the newest of the history and not the whole of it", len(raw))
	case ctx.Err() != nil:
		return h, ctx.Err()
	case strings.Contains(err.Error(), "ghclient: 409"):
		// What GitHub answers for a repository with no commits at all.
		warn(model.KindNote, "%s has no commits", h.Repo)
	case len(raw) > 0:
		// What was read is kept, and said to be partial.
		h.Complete = false
		warn(model.KindGap, "the history stopped after %d commits (%v), so it is incomplete", len(raw), err)
	default:
		return h, err
	}
	if len(raw) > limit {
		raw, more = raw[:limit], true
	}
	if more {
		h.Complete = false
		warn(model.KindGap, "read the newest %d commits and stopped at the cap, with older history behind them. Raise --max to read further back", len(raw))
	}

	type tally struct {
		model.RepoAuthor
		names map[string]struct{}
	}
	authors := make(map[string]*tally)
	addresses := make(map[string]*model.RepoAddress)
	addressNames := make(map[string]map[string]struct{})
	for _, r := range raw {
		if r.SHA == "" {
			continue
		}
		h.CommitsRead++
		at := r.Commit.Author.Date
		if !at.IsZero() {
			if h.Oldest == nil || at.Before(*h.Oldest) {
				v := at
				h.Oldest = &v
			}
			if h.Newest == nil || at.After(*h.Newest) {
				v := at
				h.Newest = &v
			}
		}

		// An author is the account GitHub linked the commit to. With no
		// account linked there is only the name the committer typed, and
		// those are kept apart: the same name is not the same person.
		login := ""
		if r.Author != nil {
			login = r.Author.Login
		}
		key := "login:" + strings.ToLower(login)
		if login == "" {
			key = "name:" + strings.ToLower(strings.TrimSpace(r.Commit.Author.Name))
		}
		a, ok := authors[key]
		if !ok {
			a = &tally{RepoAuthor: model.RepoAuthor{Login: login, First: at, Last: at}, names: make(map[string]struct{})}
			authors[key] = a
		}
		a.Commits++
		if r.Commit.Verification.Verified {
			a.Signed++
		}
		if name := strings.TrimSpace(r.Commit.Author.Name); name != "" {
			a.names[name] = struct{}{}
		}
		if !at.IsZero() {
			if a.First.IsZero() || at.Before(a.First) {
				a.First = at
			}
			if at.After(a.Last) {
				a.Last = at
			}
		}

		if author == "" {
			continue
		}
		// Detail, for the account that was asked about and nobody else.
		cm := model.Commit{
			SHA: r.SHA, Repo: h.Repo, Message: r.Commit.Message,
			AuthorName: r.Commit.Author.Name, AuthorEmail: r.Commit.Author.Email, AuthorLogin: login,
			AuthoredAt: at, CommittedAt: r.Commit.Committer.Date,
			Verified:  boolPtr(r.Commit.Verification.Verified),
			CoAuthors: dedupe.CoAuthors(r.Commit.Message), URL: r.HTMLURL,
			Prov: Prov("GET /repos/{owner}/{repo}/commits?author={login}", model.Verified,
				"listed by the repository for this author. The name and address are what the committer wrote, the login is the account GitHub linked"),
		}
		h.Commits = append(h.Commits, cm)
		if addr := strings.ToLower(strings.TrimSpace(cm.AuthorEmail)); addr != "" {
			e, ok := addresses[addr]
			if !ok {
				e = &model.RepoAddress{Address: addr, First: at, Last: at,
					NoReply: strings.HasSuffix(addr, "@users.noreply.github.com")}
				addresses[addr], addressNames[addr] = e, make(map[string]struct{})
			}
			e.Commits++
			if name := strings.TrimSpace(cm.AuthorName); name != "" {
				addressNames[addr][name] = struct{}{}
			}
			if !at.IsZero() && (e.First.IsZero() || at.Before(e.First)) {
				e.First = at
			}
			if at.After(e.Last) {
				e.Last = at
			}
		}
	}

	for _, a := range authors {
		a.Names = sortedKeys(a.names)
		// A linked account is named by its login. The names its owner
		// typed are kept only where there is no login to go by.
		if a.Login != "" && len(a.Names) > 3 {
			a.Names = a.Names[:3]
		}
		h.Authors = append(h.Authors, a.RepoAuthor)
	}
	sort.Slice(h.Authors, func(i, j int) bool {
		x, y := h.Authors[i], h.Authors[j]
		if x.Commits != y.Commits {
			return x.Commits > y.Commits
		}
		if x.Login != y.Login {
			return strings.ToLower(x.Login) < strings.ToLower(y.Login)
		}
		return strings.Join(x.Names, "|") < strings.Join(y.Names, "|")
	})
	for addr, e := range addresses {
		e.Names = sortedKeys(addressNames[addr])
		h.Addresses = append(h.Addresses, *e)
	}
	sort.Slice(h.Addresses, func(i, j int) bool {
		if h.Addresses[i].Commits != h.Addresses[j].Commits {
			return h.Addresses[i].Commits > h.Addresses[j].Commits
		}
		return h.Addresses[i].Address < h.Addresses[j].Address
	})

	if author == "" {
		warn(model.KindWithheld, "other people's commit addresses are not listed: authors are counted by the account GitHub links their commits to. Name one account with --author to read its own commits, names and addresses in this repository")
	} else if h.CommitsRead == 0 && h.Complete {
		warn(model.KindNote, "GitHub links no commit in %s to %s. A commit made under an address the account never verified is not linked to it, and would not be found this way", h.Repo, author)
	}
	warn(model.KindNote, "dates here are in UTC: this endpoint rewrites them, so the time of day says nothing about where a commit was made")
	h.FinishedAt = time.Now().UTC()
	return h, nil
}
