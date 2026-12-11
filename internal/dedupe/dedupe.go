// Package dedupe removes the single largest source of false data in GitHub
// reconnaissance: fork pollution.
//
// Measured on 2026-12-11, search/commits?q=author:<login> reported 410364
// results for a target whose real authored commit count is in the low
// thousands. The inflation is forks. A commit that lands in Linux is counted
// again in every fork of Linux that contains it. A tool that reports the raw
// number is worthless, so every commit corpus must pass through here.
package dedupe

import (
	"sort"
	"strconv"
	"strings"

	"github.com/sondt99/gosint/internal/model"
)

// CommitSet deduplicates commits by SHA and tracks fork reachability
// separately from authorship.
type CommitSet struct {
	bySHA map[string]*held
	// reach counts how many distinct repos each SHA was seen in.
	reach map[string]map[string]struct{}
	// owner is the target login, whose own forks are not treated as pollution.
	owner string
}

// held is a commit as it was seen in the repository it is currently
// attributed to, with how good a home that repository is.
type held struct {
	commit model.Commit
	rank   int
	// repo is the repository name folded to lower case. GitHub does not
	// tell names apart by case, and neither may the comparison.
	repo string
	// verdict is GitHub's verdict on the signature, taken from the best
	// home that measured one, which need not be the home the commit is
	// attributed to. verdictRank and verdictRepo say which home that was,
	// so a better one arriving later can replace it and a worse one cannot.
	verdict     *bool
	verdictRank int
	verdictRepo string
}

// The homes a commit can be seen in, best first. A commit is attributed to
// the best one it was seen in.
const (
	// The target's own repository that is not a fork: where their work
	// starts.
	rankOwnSource = iota
	// Somebody else's repository that is not a fork: the upstream the
	// target contributed to.
	rankUpstream
	// The target's own fork, kept above a stranger's because that is where
	// their branch of the work lives.
	rankOwnFork
	// A stranger's fork: a copy that says nothing about the target.
	rankForeignFork
)

// NewCommitSet creates a set for the given target login.
func NewCommitSet(owner string) *CommitSet {
	return &CommitSet{
		bySHA: make(map[string]*held),
		reach: make(map[string]map[string]struct{}),
		owner: strings.ToLower(owner),
	}
}

// Add records a commit. isFork reports whether the containing repo is a fork.
//
// The same commit turns up in many repositories, and it is attributed to the
// best home it was seen in: the target's own repository first, then an
// upstream, then the target's fork, and a stranger's fork only when nothing
// else carries it. Between two homes of the same kind the name decides, so
// the answer never depends on the order the sightings arrived in. It used to:
// a stranger's fork seen first kept a commit that the target's own
// repository also carried, and two scans of one account could attribute the
// same commit to different repositories.
func (s *CommitSet) Add(c model.Commit, isFork bool) {
	if c.SHA == "" {
		return
	}
	repo := strings.ToLower(c.Repo)
	if s.reach[c.SHA] == nil {
		s.reach[c.SHA] = make(map[string]struct{})
	}
	s.reach[c.SHA][repo] = struct{}{}

	incoming := &held{commit: c, rank: s.rank(repo, isFork), repo: repo}
	if c.Verified != nil {
		// A copy: the set must not share a pointer with its caller.
		v := *c.Verified
		incoming.verdict, incoming.verdictRank, incoming.verdictRepo = &v, incoming.rank, repo
	}
	existing, seen := s.bySHA[c.SHA]
	if !seen {
		s.bySHA[c.SHA] = incoming
		return
	}
	// The record is kept whole from whichever sighting wins. Seen twice in
	// the same repository, the first record stays.
	winner := existing
	if incoming.rank < existing.rank || (incoming.rank == existing.rank && incoming.repo < existing.repo) {
		winner = incoming
		s.bySHA[c.SHA] = incoming
	}
	// With one exception. A signature belongs to the commit, not to the
	// place it was seen, and only some sightings measure it: search does
	// not, the walk of a repository does. So the verdict is kept apart from
	// the record, and it is the verdict of the best home that measured one,
	// by the same ordering that picks the home. Without this every commit
	// the search sample saw first read as unsigned for good. Choosing by
	// home, and not by which measurement arrived first, keeps the answer
	// the same in every order.
	from := existing
	if incoming.verdict != nil && (existing.verdict == nil ||
		incoming.verdictRank < existing.verdictRank ||
		(incoming.verdictRank == existing.verdictRank && incoming.verdictRepo < existing.verdictRepo)) {
		from = incoming
	}
	winner.verdict, winner.verdictRank, winner.verdictRepo = from.verdict, from.verdictRank, from.verdictRepo
}

func (s *CommitSet) rank(repo string, isFork bool) int {
	own := strings.HasPrefix(repo, s.owner+"/")
	switch {
	case own && !isFork:
		return rankOwnSource
	case !isFork:
		return rankUpstream
	case own:
		return rankOwnFork
	default:
		return rankForeignFork
	}
}

// Commits returns the deduplicated corpus, newest first. Commits with the
// same author date are ordinary (a rebase or a cherry pick keeps the date),
// so the hash settles their order and two calls always agree.
func (s *CommitSet) Commits() []model.Commit {
	out := make([]model.Commit, 0, len(s.bySHA))
	for _, h := range s.bySHA {
		c := h.commit
		c.Verified = nil
		if h.verdict != nil {
			// Each caller gets its own copy, as it does of the commit.
			v := *h.verdict
			c.Verified = &v
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].AuthoredAt.Equal(out[j].AuthoredAt) {
			return out[i].AuthoredAt.After(out[j].AuthoredAt)
		}
		return out[i].SHA < out[j].SHA
	})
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

// parseNoReply recognises GitHub's privacy addresses, whose numeric prefix is
// the immutable account id. That id survives username changes, which makes it
// the strongest identity anchor the platform leaks.
func parseNoReply(addr string) (int64, bool) {
	lower := strings.ToLower(addr)
	if !strings.HasSuffix(lower, "@users.noreply.github.com") {
		return 0, false
	}
	local := strings.TrimSuffix(lower, "@users.noreply.github.com")
	if i := strings.Index(local, "+"); i > 0 {
		// An account id is a positive number. ParseInt also reads a sign,
		// and "-5+name" is not an id.
		if id, err := strconv.ParseInt(local[:i], 10, 64); err == nil && id > 0 {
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

// CoAuthors extracts Co-authored-by trailers from a commit message.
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
