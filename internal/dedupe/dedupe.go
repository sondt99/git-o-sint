// Package dedupe removes the single largest source of false data in GitHub
// reconnaissance: fork pollution.
//
// Measured on 2026-12-11, search/commits?q=author:example-user reported 410364
// results for a target whose real authored commit count is in the low
// thousands. The inflation is forks. A commit that lands in Linux is counted
// again in every fork of Linux that contains it. A tool that reports the raw
// number is worthless, so every commit corpus must pass through here.
package dedupe

import (
	"sort"
	"strconv"
	"strings"

	"github.com/sondt99/git-o-sint/internal/model"
)

// CommitSet deduplicates commits by SHA and tracks fork reachability
// separately from authorship.
type CommitSet struct {
	bySHA map[string]*model.Commit
	// reach counts how many distinct repos each SHA was seen in.
	reach map[string]map[string]struct{}
	// owner is the target login, whose own forks are not treated as pollution.
	owner string
}

// NewCommitSet creates a set for the given target login.
func NewCommitSet(owner string) *CommitSet {
	return &CommitSet{
		bySHA: make(map[string]*model.Commit),
		reach: make(map[string]map[string]struct{}),
		owner: strings.ToLower(owner),
	}
}

// Add records a commit. isFork reports whether the containing repo is a fork.
// The first non fork sighting wins as the canonical repo for the commit.
func (s *CommitSet) Add(c model.Commit, isFork bool) {
	if c.SHA == "" {
		return
	}
	if s.reach[c.SHA] == nil {
		s.reach[c.SHA] = make(map[string]struct{})
	}
	s.reach[c.SHA][c.Repo] = struct{}{}

	existing, seen := s.bySHA[c.SHA]
	if !seen {
		clone := c
		s.bySHA[c.SHA] = &clone
		return
	}
	// Prefer a canonical (non fork) home over a fork, and prefer the target's
	// own repo over a third party fork.
	existingIsOwn := strings.HasPrefix(strings.ToLower(existing.Repo), s.owner+"/")
	incomingIsOwn := strings.HasPrefix(strings.ToLower(c.Repo), s.owner+"/")
	if !isFork && (existingIsOwn != incomingIsOwn || existing.Repo != c.Repo) {
		if !incomingIsOwn || existingIsOwn {
			clone := c
			s.bySHA[c.SHA] = &clone
		}
	}
}

// Commits returns the deduplicated corpus, newest first.
func (s *CommitSet) Commits() []model.Commit {
	out := make([]model.Commit, 0, len(s.bySHA))
	for _, c := range s.bySHA {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AuthoredAt.After(out[j].AuthoredAt) })
	return out
}

// Unique reports the deduplicated commit count, the number worth showing.
func (s *CommitSet) Unique() int { return len(s.bySHA) }

// ForkReach reports how many repo sightings the corpus produced in total. The
// gap between this and Unique is exactly the fork pollution, and the UI shows
// both so the two are never conflated.
func (s *CommitSet) ForkReach() int {
	total := 0
	for _, repos := range s.reach {
		total += len(repos)
	}
	return total
}

// FilterRepos drops third party forks from a repo list while keeping the
// target's own forks, which are often where their real work lives.
func FilterRepos(repos []model.Repo, owner string, keepForks bool) []model.Repo {
	owner = strings.ToLower(owner)
	out := make([]model.Repo, 0, len(repos))
	seen := make(map[string]struct{}, len(repos))
	for _, r := range repos {
		key := strings.ToLower(r.FullName)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if r.Fork && !keepForks && !strings.HasPrefix(key, owner+"/") {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Stars != out[j].Stars {
			return out[i].Stars > out[j].Stars
		}
		return out[i].FullName < out[j].FullName
	})
	return out
}

// EmailSet merges observations of the same address from different sources.
type EmailSet struct {
	byAddr map[string]*model.Email
}

// NewEmailSet creates an empty set.
func NewEmailSet() *EmailSet { return &EmailSet{byAddr: make(map[string]*model.Email)} }

// noreplyPattern matches GitHub's privacy addresses, whose numeric prefix is
// the immutable account id. That id survives username changes, which makes it
// the strongest identity anchor the platform leaks.
func parseNoReply(addr string) (int64, bool) {
	lower := strings.ToLower(addr)
	if !strings.HasSuffix(lower, "@users.noreply.github.com") {
		return 0, false
	}
	local := strings.TrimSuffix(lower, "@users.noreply.github.com")
	if i := strings.Index(local, "+"); i > 0 {
		if id, err := strconv.ParseInt(local[:i], 10, 64); err == nil {
			return id, true
		}
	}
	return 0, true
}

// Observe records one sighting of an address.
func (s *EmailSet) Observe(addr, name string, src model.EmailSource, when *model.Commit) {
	addr = strings.TrimSpace(strings.ToLower(addr))
	if addr == "" || !strings.Contains(addr, "@") {
		return
	}
	e, ok := s.byAddr[addr]
	if !ok {
		id, isNoReply := parseNoReply(addr)
		e = &model.Email{Address: addr, NoReply: isNoReply, UserID: id}
		s.byAddr[addr] = e
	}
	e.Count++
	if name != "" && !contains(e.Names, name) {
		e.Names = append(e.Names, name)
	}
	if src.Kind != "" && !containsSource(e.Sources, src) {
		e.Sources = append(e.Sources, src)
	}
	if when != nil && !when.AuthoredAt.IsZero() {
		t := when.AuthoredAt
		if e.FirstAt == nil || t.Before(*e.FirstAt) {
			e.FirstAt = &t
		}
		if e.LastAt == nil || t.After(*e.LastAt) {
			e.LastAt = &t
		}
	}
}

// Emails returns the merged set, most frequently observed first.
func (s *EmailSet) Emails() []model.Email {
	out := make([]model.Email, 0, len(s.byAddr))
	for _, e := range s.byAddr {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Address < out[j].Address
	})
	return out
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func containsSource(xs []model.EmailSource, v model.EmailSource) bool {
	for _, x := range xs {
		if x.Kind == v.Kind && x.Ref == v.Ref {
			return true
		}
	}
	return false
}

// CoAuthorPattern extracts Co-authored-by trailers from a commit message.
// There is no global index for these, so they are only visible on commits we
// already fetched.
func CoAuthors(message string) []string {
	var out []string
	for _, line := range strings.Split(message, "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 16 {
			continue
		}
		if strings.EqualFold(line[:16], "co-authored-by: ") {
			v := strings.TrimSpace(line[16:])
			if v != "" && !contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return out
}
