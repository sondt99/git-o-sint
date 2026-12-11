package dedupe

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

const (
	target = "target"
	shaA   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// sighting is one arrival of a commit at the set: the repository it was seen
// in and whether GitHub flags that repository as a fork. Those two facts are
// everything Add is told about where a commit lives.
type sighting struct {
	repo string
	fork bool
}

func (s sighting) String() string {
	if s.fork {
		return s.repo + " (fork)"
	}
	return s.repo
}

// The cast, two of each kind of home, best kind first. Within a kind the
// first of the pair has the smaller name, and across kinds the names run the
// other way where they can ("a-friend" sorts before "acme-corp", which sorts
// before "target"), so no case can pass by comparing names alone.
var (
	ownRepo       = sighting{repo: "target/engine-core"}
	ownRepo2      = sighting{repo: "target/engine-legacy"}
	upstream      = sighting{repo: "acme-corp/engine"}
	otherUpstream = sighting{repo: "octo-labs/engine"}
	ownFork       = sighting{repo: "target/engine", fork: true}
	ownFork2      = sighting{repo: "target/engine-next", fork: true}
	strangerFork  = sighting{repo: "a-friend/engine", fork: true}
	strangerFork2 = sighting{repo: "octocat/engine", fork: true}
)

func commitIn(sha string, s sighting) model.Commit {
	return model.Commit{
		SHA:  sha,
		Repo: s.repo,
		URL:  "https://github.com/" + s.repo + "/commit/" + sha,
	}
}

// attribute feeds the sightings of one commit to a fresh set, in order, and
// returns the single commit that comes out.
func attribute(t *testing.T, owner string, arrivals []sighting) model.Commit {
	t.Helper()
	set := NewCommitSet(owner)
	for _, s := range arrivals {
		set.Add(commitIn(shaA, s), s.fork)
	}
	got := set.Commits()
	if len(got) != 1 {
		t.Fatalf("%d sightings of one SHA produced %d commits, want 1", len(arrivals), len(got))
	}
	return got[0]
}

// permutations returns every ordering of xs. The sets here hold at most four
// sightings, so exhaustive beats sampled: no arrival order can hide.
func permutations[T any](xs []T) [][]T {
	if len(xs) <= 1 {
		return [][]T{slices.Clone(xs)}
	}
	var out [][]T
	for i := range xs {
		rest := slices.Concat(xs[:i], xs[i+1:])
		for _, p := range permutations(rest) {
			out = append(out, append([]T{xs[i]}, p...))
		}
	}
	return out
}

func shas(commits []model.Commit) []string {
	out := make([]string, len(commits))
	for i, c := range commits {
		out[i] = c.SHA
	}
	return out
}

func repoNames(repos []model.Repo) []string {
	out := make([]string, len(repos))
	for i, r := range repos {
		out[i] = r.FullName
	}
	return out
}

// TestCommitSetCountsEachSHAOnce pins the reason the package exists: however
// many repositories carry a commit it is one commit, and the number of
// repositories it was seen in is a separate figure that never leaks into the
// commit count.
func TestCommitSetCountsEachSHAOnce(t *testing.T) {
	type add struct {
		sha string
		in  sighting
	}
	tests := []struct {
		name       string
		adds       []add
		wantUnique int
		wantReach  int
	}{
		{
			name: "nothing added is an empty corpus",
		},
		{
			name:       "one commit in one repository is one commit seen once",
			adds:       []add{{shaA, upstream}},
			wantUnique: 1,
			wantReach:  1,
		},
		{
			name:       "the same SHA in an upstream and three forks is one commit seen four times",
			adds:       []add{{shaA, upstream}, {shaA, strangerFork}, {shaA, strangerFork2}, {shaA, ownFork}},
			wantUnique: 1,
			wantReach:  4,
		},
		{
			name:       "the same SHA in forks only is still one commit",
			adds:       []add{{shaA, strangerFork}, {shaA, strangerFork2}},
			wantUnique: 1,
			wantReach:  2,
		},
		{
			name:       "the same SHA seen twice in the same repository is one sighting",
			adds:       []add{{shaA, upstream}, {shaA, upstream}, {shaA, strangerFork}, {shaA, strangerFork}},
			wantUnique: 1,
			wantReach:  2,
		},
		{
			name:       "different SHAs in the same repository stay separate commits",
			adds:       []add{{shaA, upstream}, {shaB, upstream}},
			wantUnique: 2,
			wantReach:  2,
		},
		{
			name: "reach adds up across commits",
			adds: []add{
				{shaA, upstream}, {shaA, strangerFork}, {shaA, ownFork},
				{shaB, upstream}, {shaB, strangerFork2},
			},
			wantUnique: 2,
			wantReach:  5,
		},
		{
			name: "a commit with no SHA is ignored and leaves no sighting",
			adds: []add{{"", upstream}, {"", strangerFork}},
		},
		{
			name:       "a commit with no SHA does not disturb the ones that have one",
			adds:       []add{{shaA, upstream}, {"", strangerFork}, {shaA, ownFork}},
			wantUnique: 1,
			wantReach:  2,
		},
		{
			// GitHub does not tell names apart by letter case, so two
			// spellings are one repository and must not read as pollution.
			name: "one repository spelled in two letter cases is one sighting",
			adds: []add{
				{shaA, sighting{repo: "Acme-Corp/Engine"}},
				{shaA, sighting{repo: "acme-corp/engine"}},
				{shaA, sighting{repo: "ACME-CORP/ENGINE"}},
			},
			wantUnique: 1,
			wantReach:  1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			set := NewCommitSet(target)
			for _, a := range tc.adds {
				set.Add(commitIn(a.sha, a.in), a.in.fork)
			}
			if got := set.Unique(); got != tc.wantUnique {
				t.Errorf("Unique() = %d, want %d", got, tc.wantUnique)
			}
			if got := len(set.Commits()); got != tc.wantUnique {
				t.Errorf("Commits() returned %d commits, want %d", got, tc.wantUnique)
			}
			if got := set.ForkReach(); got != tc.wantReach {
				t.Errorf("ForkReach() = %d, want %d", got, tc.wantReach)
			}
		})
	}
}

// TestCommitSetBestHome walks the rule Add promises: a commit is attributed
// to the best home it was seen in,
//
//	the target's own repository  >  an upstream  >  the target's own fork  >  a stranger's fork
//
// and between two homes of the same kind to the one whose lower cased name is
// smaller. Search results and worker pools deliver sightings in no particular
// order, so every case is run in every arrival order its sightings can take:
// the answer has to be a property of the set, never of the order.
func TestCommitSetBestHome(t *testing.T) {
	tests := []struct {
		name      string
		owner     string // target when empty
		sightings []sighting
		want      sighting
	}{
		{
			name:      "a lone sighting keeps the commit even when it is a stranger's fork",
			sightings: []sighting{strangerFork},
			want:      strangerFork,
		},

		// One case per pair of kinds: the better kind wins.
		{
			// The everyday case: the target wrote the commit in their own
			// repository, somebody forked it, and search listed the fork first.
			name:      "the target's own repository beats a stranger's fork",
			sightings: []sighting{strangerFork, ownRepo},
			want:      ownRepo,
		},
		{
			name:      "the target's own repository beats the target's own fork",
			sightings: []sighting{ownFork, ownRepo},
			want:      ownRepo,
		},
		{
			name:      "the target's own repository beats an upstream",
			sightings: []sighting{upstream, ownRepo},
			want:      ownRepo,
		},
		{
			name:      "an upstream beats the target's own fork",
			sightings: []sighting{ownFork, upstream},
			want:      upstream,
		},
		{
			name:      "an upstream beats a stranger's fork",
			sightings: []sighting{strangerFork, upstream},
			want:      upstream,
		},
		{
			name:      "the target's own fork beats a stranger's fork",
			sightings: []sighting{strangerFork, ownFork},
			want:      ownFork,
		},

		// The whole ladder, losing its top rung one case at a time.
		{
			name:      "with every kind present the target's own repository wins",
			sightings: []sighting{strangerFork, ownFork, upstream, ownRepo},
			want:      ownRepo,
		},
		{
			name:      "with no repository of the target's own the upstream wins",
			sightings: []sighting{strangerFork, strangerFork2, ownFork, upstream},
			want:      upstream,
		},
		{
			name:      "with only forks the target's own fork wins",
			sightings: []sighting{strangerFork, strangerFork2, ownFork},
			want:      ownFork,
		},

		// Same kind: the smaller lower cased name wins, in either order.
		{
			name:      "between two of the target's own repositories the smaller name wins",
			sightings: []sighting{ownRepo2, ownRepo},
			want:      ownRepo,
		},
		{
			name:      "between two upstreams the smaller name wins",
			sightings: []sighting{otherUpstream, upstream},
			want:      upstream,
		},
		{
			name:      "between two of the target's own forks the smaller name wins",
			sightings: []sighting{ownFork2, ownFork},
			want:      ownFork,
		},
		{
			name:      "between two strangers' forks the smaller name wins",
			sightings: []sighting{strangerFork2, strangerFork},
			want:      strangerFork,
		},
		{
			name:      "among three strangers' forks the smallest name wins",
			sightings: []sighting{strangerFork2, {repo: "octo-labs/engine", fork: true}, strangerFork},
			want:      strangerFork,
		},
		{
			// In byte order "Octo-Labs" sorts before "acme-corp", because
			// capitals come first. Folded to lower case it sorts after.
			name:      "names are compared in lower case, so a capital letter cannot win the tie",
			sightings: []sighting{{repo: "Octo-Labs/engine"}, upstream},
			want:      upstream,
		},

		// Who counts as the target. Each case is built so that getting the
		// login match wrong turns it into a tie the wrong name would win.
		{
			name:      "the target's login is matched whatever its letter case",
			owner:     "Target",
			sightings: []sighting{strangerFork, {repo: "TARGET/engine", fork: true}},
			want:      sighting{repo: "TARGET/engine", fork: true},
		},
		{
			// "target-labs" starts with "target" and is somebody else.
			name:      "a fork under a login that only starts with the target's is a stranger's fork",
			sightings: []sighting{{repo: "target-labs/engine", fork: true}, ownFork},
			want:      ownFork,
		},
		{
			name:      "a repository under a login that only starts with the target's is an upstream",
			sightings: []sighting{{repo: "target-labs/engine-core"}, ownRepo},
			want:      ownRepo,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			owner := tc.owner
			if owner == "" {
				owner = target
			}
			for _, order := range permutations(tc.sightings) {
				got := attribute(t, owner, order)
				if got.Repo != tc.want.repo {
					t.Errorf("arrival order %v: commit attributed to %q, want %q", order, got.Repo, tc.want.repo)
				}
				// The record has to come whole from one sighting. A repo from
				// one and a URL from another would send the reader to the
				// wrong copy.
				if want := commitIn(shaA, sighting{repo: got.Repo}).URL; got.URL != want {
					t.Errorf("arrival order %v: commit in %q carries URL %q, want %q", order, got.Repo, got.URL, want)
				}
			}
		})
	}
}

// bestHome is the rule of TestCommitSetBestHome written out a second time, on
// its own, so generated sets can be checked against it.
func bestHome(owner string, sightings []sighting) sighting {
	kind := func(s sighting) int {
		own := strings.HasPrefix(strings.ToLower(s.repo), strings.ToLower(owner)+"/")
		switch {
		case own && !s.fork:
			return 0
		case !s.fork:
			return 1
		case own:
			return 2
		}
		return 3
	}
	best := sightings[0]
	for _, s := range sightings[1:] {
		if kind(s) < kind(best) || (kind(s) == kind(best) && strings.ToLower(s.repo) < strings.ToLower(best.repo)) {
			best = s
		}
	}
	return best
}

// TestCommitSetBestHomeIgnoresArrivalOrder is the same promise over generated
// sets of up to seven sightings, where ties between homes of one kind are the
// norm. The logins include the target in another letter case and a login
// that only starts with the target's.
func TestCommitSetBestHomeIgnoresArrivalOrder(t *testing.T) {
	logins := []string{"target", "Target", "target-labs", "a-friend", "acme-corp", "Octo-Labs", "octocat"}
	names := []string{"engine", "Engine-Core", "widget"}

	rng := rand.New(rand.NewPCG(43, 47))
	for round := 0; round < 300; round++ {
		// Distinct repositories only: the same repository seen twice keeps
		// its first record, which is a rule about records and has its own
		// test, not a rule about homes.
		var sightings []sighting
		taken := make(map[string]bool)
		for want := 2 + rng.IntN(6); len(sightings) < want; {
			repo := logins[rng.IntN(len(logins))] + "/" + names[rng.IntN(len(names))]
			if key := strings.ToLower(repo); !taken[key] {
				taken[key] = true
				sightings = append(sightings, sighting{repo: repo, fork: rng.IntN(2) == 0})
			}
		}
		want := bestHome(target, sightings)
		for shuffle := 0; shuffle < 8; shuffle++ {
			rng.Shuffle(len(sightings), func(i, j int) { sightings[i], sightings[j] = sightings[j], sightings[i] })
			if got := attribute(t, target, sightings); got.Repo != want.repo {
				t.Fatalf("round %d, arrival order %v: commit attributed to %q, want %q", round, sightings, got.Repo, want.repo)
			}
		}
	}
}

// A commit met again in the repository it is already attributed to keeps its
// first record whole. Callers lean on that when they feed an earlier
// collector's commits back in ahead of their own.
func TestCommitSetKeepsTheFirstRecordFromARepository(t *testing.T) {
	tests := []struct {
		name          string
		first, second string // the repository as spelled by each sighting
	}{
		{name: "the same spelling", first: "acme-corp/engine", second: "acme-corp/engine"},
		{name: "another letter case", first: "Acme-Corp/Engine", second: "acme-corp/engine"},
		// Byte order would rank the capitalised spelling first. Both are one
		// repository, so neither spelling may displace the other.
		{name: "another letter case, capitals second", first: "acme-corp/engine", second: "Acme-Corp/Engine"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := commitIn(shaA, sighting{repo: tc.first})
			a.Message = "first record"
			b := commitIn(shaA, sighting{repo: tc.second})
			b.Message = "second record"

			set := NewCommitSet(target)
			set.Add(a, false)
			set.Add(b, false)

			got := set.Commits()
			if len(got) != 1 {
				t.Fatalf("got %d commits, want 1", len(got))
			}
			if !reflect.DeepEqual(got[0], a) {
				t.Errorf("kept %+v, want the first record %+v", got[0], a)
			}
			if reach := set.ForkReach(); reach != 1 {
				t.Errorf("ForkReach() = %d, want 1: one repository, however it is spelled", reach)
			}
		})
	}
}

// verdict spells out the three things a commit can say about its signature.
// Unmeasured is not unsigned: a commit found by search comes without a
// verdict, and reading that as "unsigned" was the bug this rule replaced.
func verdict(v *bool) string {
	switch {
	case v == nil:
		return "unmeasured"
	case *v:
		return "signed"
	}
	return "unsigned"
}

var (
	unmeasured *bool
	signed     = func() *bool { v := true; return &v }
	unsigned   = func() *bool { v := false; return &v }
)

// TestCommitSetCarriesAMeasuredSignature pins the one field that crosses
// from a losing sighting to the winning one. A signature belongs to the
// commit, not to the place it was seen, and only some sightings measure it
// (search does not, the walk of a repository does). So a verdict that any
// sighting measured must survive whichever sighting arrives first and
// whichever wins, and everything else in the record must still be the
// winner's. Every case runs in every arrival order.
func TestCommitSetCarriesAMeasuredSignature(t *testing.T) {
	type seen struct {
		in      sighting
		verdict *bool
	}
	tests := []struct {
		name      string
		sightings []seen
		wantRepo  string
		want      string
	}{
		{
			name:      "an unmeasured winner takes the signed verdict a losing sighting measured",
			sightings: []seen{{ownRepo, unmeasured}, {strangerFork, signed()}},
			wantRepo:  ownRepo.repo,
			want:      "signed",
		},
		{
			// Measured and found unsigned is knowledge too, and must not fade
			// back to unmeasured because the record that carried it lost.
			name:      "an unmeasured winner takes the unsigned verdict a losing sighting measured",
			sightings: []seen{{ownRepo, unmeasured}, {strangerFork, unsigned()}},
			wantRepo:  ownRepo.repo,
			want:      "unsigned",
		},
		{
			name:      "a measured winner is not blanked by an unmeasured loser",
			sightings: []seen{{ownRepo, signed()}, {strangerFork, unmeasured}},
			wantRepo:  ownRepo.repo,
			want:      "signed",
		},
		{
			name:      "when both measured it, a signed winner stays signed",
			sightings: []seen{{upstream, signed()}, {ownFork, unsigned()}},
			wantRepo:  upstream.repo,
			want:      "signed",
		},
		{
			name:      "when both measured it, an unsigned winner stays unsigned",
			sightings: []seen{{upstream, unsigned()}, {ownFork, signed()}},
			wantRepo:  upstream.repo,
			want:      "unsigned",
		},
		{
			name:      "the same holds between two homes of one kind, where the name picks the winner",
			sightings: []seen{{strangerFork, unmeasured}, {strangerFork2, signed()}},
			wantRepo:  strangerFork.repo,
			want:      "signed",
		},
		{
			name:      "a commit nobody measured stays unmeasured",
			sightings: []seen{{ownRepo, unmeasured}, {upstream, unmeasured}, {strangerFork, unmeasured}},
			wantRepo:  ownRepo.repo,
			want:      "unmeasured",
		},
		{
			// The verdict has to be handed on each time the commit changes
			// home, not only from the sighting that held it first.
			name:      "a verdict measured only in the worst home follows the commit up to the best",
			sightings: []seen{{strangerFork, signed()}, {ownFork, unmeasured}, {upstream, unmeasured}, {ownRepo, unmeasured}},
			wantRepo:  ownRepo.repo,
			want:      "signed",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, order := range permutations(tc.sightings) {
				set := NewCommitSet(target)
				var arrivals []string
				for _, s := range order {
					c := commitIn(shaA, s.in)
					c.Verified = s.verdict
					set.Add(c, s.in.fork)
					arrivals = append(arrivals, s.in.String()+" "+verdict(s.verdict))
				}
				got := set.Commits()
				if len(got) != 1 {
					t.Fatalf("arrival order %v: got %d commits, want 1", arrivals, len(got))
				}
				if v := verdict(got[0].Verified); v != tc.want {
					t.Errorf("arrival order %v: commit is %s, want %s", arrivals, v, tc.want)
				}
				// Only the verdict crosses. The rest of the record is still
				// the winner's, whole.
				if want := commitIn(shaA, sighting{repo: tc.wantRepo}); got[0].Repo != want.Repo || got[0].URL != want.URL {
					t.Errorf("arrival order %v: commit in %q with URL %q, want %q with %q", arrivals, got[0].Repo, got[0].URL, want.Repo, want.URL)
				}
			}
		})
	}
}

// The case the rule was written for: the search sample records a commit with
// no verdict, and the walk of the same repository meets it again and measures
// it. The first record stays, whichever of the two that is, and the verdict
// is kept either way.
func TestCommitSetKeepsASignatureMeasuredInTheSameRepository(t *testing.T) {
	fromSearch := commitIn(shaA, ownRepo)
	fromSearch.Message = "as search returned it"
	fromWalk := commitIn(shaA, ownRepo)
	fromWalk.Message = "as the walk returned it"
	fromWalk.Verified = signed()

	for _, order := range [][]model.Commit{{fromSearch, fromWalk}, {fromWalk, fromSearch}} {
		set := NewCommitSet(target)
		for _, c := range order {
			set.Add(c, false)
		}
		got := set.Commits()
		if len(got) != 1 {
			t.Fatalf("got %d commits, want 1", len(got))
		}
		if !got[0].Signed() {
			t.Errorf("first arrival %q: commit is %s, want signed", order[0].Message, verdict(got[0].Verified))
		}
		if got[0].Message != order[0].Message {
			t.Errorf("first arrival %q: kept the record %q, want the first one", order[0].Message, got[0].Message)
		}
	}
}

func TestCommitsNewestFirst(t *testing.T) {
	// The zones are mixed on purpose: a commit carries its author's own UTC
	// offset, and ordering by wall clock instead of by instant would put
	// 10:00 +07:00 ahead of 05:00 UTC.
	east := time.FixedZone("", 7*3600)
	west := time.FixedZone("", -8*3600)
	commits := []model.Commit{
		{SHA: "c1", AuthoredAt: time.Date(2026, 3, 1, 10, 0, 0, 0, east)}, // 03:00 UTC
		{SHA: "c2", AuthoredAt: time.Date(2026, 3, 1, 5, 0, 0, 0, time.UTC)},
		{SHA: "c3", AuthoredAt: time.Date(2026, 2, 28, 23, 0, 0, 0, west)}, // 07:00 UTC, a day later
		{SHA: "c4", AuthoredAt: time.Date(2025, 12, 31, 23, 59, 59, 0, time.UTC)},
		// The same instant as c1, written in another zone: a tie, which the
		// hash settles, and not two different times.
		{SHA: "c0", AuthoredAt: time.Date(2026, 3, 1, 3, 0, 0, 0, time.UTC)},
		// Undated: must not be presented as newer than a dated commit.
		{SHA: "c6"},
		{SHA: "c5"},
	}
	want := []string{"c3", "c2", "c0", "c1", "c4", "c5", "c6"}

	rng := rand.New(rand.NewPCG(7, 11))
	for round := 0; round < 30; round++ {
		rng.Shuffle(len(commits), func(i, j int) { commits[i], commits[j] = commits[j], commits[i] })
		set := NewCommitSet(target)
		for _, c := range commits {
			c.Repo = ownRepo.repo
			set.Add(c, false)
		}
		if got := shas(set.Commits()); !slices.Equal(got, want) {
			t.Fatalf("round %d, arrival order %v: Commits() = %v, want %v", round, shas(commits), got, want)
		}
	}
}

// The set stores commits in a map, and a report that lists the same commits
// in a different order on every scan cannot be diffed against the last one.
// Equal authored times are ordinary (a rebase or a cherry pick keeps the
// author date, so both SHAs of one change share it), and the hash is what
// keeps map iteration order out of the result.
func TestCommitsWithOneAuthoredTimeAreOrderedBySHA(t *testing.T) {
	const n = 64
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	commits := make([]model.Commit, n)
	want := make([]string, n)
	for i := range n {
		want[i] = fmt.Sprintf("%040x", i+1)
		commits[i] = model.Commit{SHA: want[i], Repo: ownRepo.repo, AuthoredAt: at}
	}

	rng := rand.New(rand.NewPCG(3, 5))
	for run := 0; run < 20; run++ {
		rng.Shuffle(n, func(i, j int) { commits[i], commits[j] = commits[j], commits[i] })
		set := NewCommitSet(target)
		for _, c := range commits {
			set.Add(c, false)
		}
		if got := shas(set.Commits()); !slices.Equal(got, want) {
			t.Fatalf("run %d: %d commits with one authored time are not in hash order", run, n)
		}
		if again := shas(set.Commits()); !slices.Equal(again, want) {
			t.Fatalf("run %d: a second call on the unchanged set gave a different order", run)
		}
	}
}

// The set goes on answering Unique, ForkReach and Commits after it has handed
// a list out, so an edit to that list must not reach the set's own records.
func TestCommitsReturnsCopies(t *testing.T) {
	set := NewCommitSet(target)
	set.Add(commitIn(shaA, upstream), false)

	got := set.Commits()
	got[0].Repo = "a-friend/engine"
	got[0].SHA = shaB

	again := set.Commits()
	if len(again) != 1 || again[0].Repo != upstream.repo || again[0].SHA != shaA {
		t.Errorf("editing the returned commit changed the set: now %+v", again)
	}
}

// The verdict is the one field of a commit held by pointer, so a copy of the
// struct still shares it with the set, and with the commit the caller passed
// to Add.
func TestCommitsReturnsItsOwnCopyOfTheVerdict(t *testing.T) {
	c := commitIn(shaA, upstream)
	c.Verified = signed()
	set := NewCommitSet(target)
	set.Add(c, false)

	got := set.Commits()
	*got[0].Verified = false

	if again := set.Commits(); verdict(again[0].Verified) != "signed" {
		t.Errorf("after an edit to the returned commit the set says %s, want signed", verdict(again[0].Verified))
	}
}

// Every other answer of the set is a property of the sightings and not of
// their order. This is the one that is not: a winner with no verdict takes
// the verdict of whichever measured sighting it meets first. GitHub gives one
// verdict per hash, so the two losers here should never disagree in a single
// scan, but commits fed back from an earlier scan can.
func TestCommitSetVerdictIgnoresArrivalOrderWhenLosersDisagree(t *testing.T) {
	type seen struct {
		in      sighting
		verdict *bool
	}
	sightings := []seen{{ownRepo, unmeasured}, {ownFork, signed()}, {strangerFork, unsigned()}}
	results := make(map[string][]string)
	for _, order := range permutations(sightings) {
		set := NewCommitSet(target)
		var arrivals []string
		for _, s := range order {
			c := commitIn(shaA, s.in)
			c.Verified = s.verdict
			set.Add(c, s.in.fork)
			arrivals = append(arrivals, s.in.String()+" "+verdict(s.verdict))
		}
		v := verdict(set.Commits()[0].Verified)
		results[v] = append(results[v], fmt.Sprint(arrivals))
	}
	if len(results) != 1 {
		t.Errorf("the same three sightings gave different verdicts by arrival order: %v", results)
	}
}

func TestFilterRepos(t *testing.T) {
	tests := []struct {
		name      string
		repos     []model.Repo
		owner     string
		keepForks bool
		want      []string
	}{
		{
			name:  "no repositories in, none out",
			owner: target,
		},
		{
			name: "a stranger's fork is dropped when forks are not kept",
			repos: []model.Repo{
				{FullName: "a-friend/engine", Fork: true},
				{FullName: "target/widget"},
			},
			owner: target,
			want:  []string{"target/widget"},
		},
		{
			name: "the target's own fork is kept when forks are not kept",
			repos: []model.Repo{
				{FullName: "target/engine", Fork: true},
				{FullName: "a-friend/engine", Fork: true},
			},
			owner: target,
			want:  []string{"target/engine"},
		},
		{
			name: "every fork is kept when forks are kept",
			repos: []model.Repo{
				{FullName: "target/engine", Fork: true},
				{FullName: "a-friend/engine", Fork: true},
			},
			owner:     target,
			keepForks: true,
			want:      []string{"a-friend/engine", "target/engine"},
		},
		{
			name: "a repository that is not a fork is kept whoever owns it",
			repos: []model.Repo{
				{FullName: "octo-labs/platform"},
				{FullName: "acme-corp/engine"},
			},
			owner: target,
			want:  []string{"acme-corp/engine", "octo-labs/platform"},
		},
		{
			name: "the owner is matched whatever the letter case on either side",
			repos: []model.Repo{
				{FullName: "TARGET/engine", Fork: true},
				{FullName: "target/widget", Fork: true},
				{FullName: "a-friend/engine", Fork: true},
			},
			owner: "Target",
			want:  []string{"TARGET/engine", "target/widget"},
		},
		{
			// "target-labs" and "targets" both start with "target". Treating a
			// prefix as ownership would let their forks through as the target's.
			name: "a login that only starts with the owner's login is a stranger",
			repos: []model.Repo{
				{FullName: "target-labs/engine", Fork: true},
				{FullName: "targets/engine", Fork: true},
				{FullName: "target/engine", Fork: true},
			},
			owner: target,
			want:  []string{"target/engine"},
		},
		{
			name: "an empty owner owns nothing, so every fork is dropped",
			repos: []model.Repo{
				{FullName: "target/engine", Fork: true},
				{FullName: "acme-corp/engine"},
			},
			owner: "",
			want:  []string{"acme-corp/engine"},
		},
		{
			name: "a repository listed twice appears once",
			repos: []model.Repo{
				{FullName: "target/widget"},
				{FullName: "acme-corp/engine"},
				{FullName: "target/widget"},
			},
			owner: target,
			want:  []string{"acme-corp/engine", "target/widget"},
		},
		{
			name: "a repository listed in two letter cases appears once, as first spelled",
			repos: []model.Repo{
				{FullName: "Target/Widget"},
				{FullName: "target/widget"},
			},
			owner: target,
			want:  []string{"Target/Widget"},
		},
		{
			name: "more stars come first and equal stars fall back to the name",
			repos: []model.Repo{
				{FullName: "target/beta", Stars: 5},
				{FullName: "target/alpha", Stars: 5},
				{FullName: "target/gamma", Stars: 90},
				{FullName: "target/delta"},
			},
			owner: target,
			want:  []string{"target/gamma", "target/alpha", "target/beta", "target/delta"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := repoNames(FilterRepos(tc.repos, tc.owner, tc.keepForks))
			if !slices.Equal(got, tc.want) {
				t.Errorf("FilterRepos(owner=%q, keepForks=%v) = %v, want %v", tc.owner, tc.keepForks, got, tc.want)
			}
		})
	}
}

// Repos.merge in the collect package lists the owned records first and
// counts on them surviving the dedupe against an org listing of the same
// repository. Keeping the last record instead would silently swap them.
func TestFilterReposKeepsTheFirstRecordOfADuplicate(t *testing.T) {
	repos := []model.Repo{
		{FullName: "target/widget", Relation: "owned", Stars: 5},
		{FullName: "target/widget", Relation: "org", Stars: 500},
	}
	got := FilterRepos(repos, target, true)
	if len(got) != 1 {
		t.Fatalf("got %d repositories, want 1", len(got))
	}
	if got[0].Relation != "owned" || got[0].Stars != 5 {
		t.Errorf("kept the record with relation %q and %d stars, want the first one (owned, 5 stars)", got[0].Relation, got[0].Stars)
	}
}

// FilterRepos returns a filtered, sorted list. It must not get there by
// compacting or sorting the caller's slice in place: the caller still holds
// it, and Repos.merge reads it again to count what was dropped.
func TestFilterReposLeavesItsInputAlone(t *testing.T) {
	repos := []model.Repo{
		{FullName: "target/delta"},
		{FullName: "a-friend/engine", Fork: true, Stars: 3},
		{FullName: "target/gamma", Stars: 90},
		{FullName: "target/alpha", Stars: 5},
	}
	before := slices.Clone(repos)
	FilterRepos(repos, target, false)
	if !reflect.DeepEqual(repos, before) {
		t.Errorf("input was changed: now %v, was %v", repoNames(repos), repoNames(before))
	}
}

func TestFilterReposOrderIsRepeatable(t *testing.T) {
	// Few distinct star counts, so most of the order rests on the tie break.
	repos := make([]model.Repo, 40)
	for i := range repos {
		repos[i] = model.Repo{
			FullName: fmt.Sprintf("target/repo-%02d", i),
			Stars:    i % 4,
			Fork:     i%3 == 0,
		}
	}
	want := repoNames(FilterRepos(repos, target, false))
	if len(want) != len(repos) {
		t.Fatalf("got %d repositories, want all %d: the target's own forks are kept", len(want), len(repos))
	}

	rng := rand.New(rand.NewPCG(13, 17))
	for round := 0; round < 25; round++ {
		shuffled := slices.Clone(repos)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		if got := repoNames(FilterRepos(shuffled, target, false)); !slices.Equal(got, want) {
			t.Fatalf("round %d: the same repositories in a different input order came out as %v, want %v", round, got, want)
		}
	}
}

func TestEmailSetMergesSightingsOfOneAddress(t *testing.T) {
	inEngine := model.EmailSource{Kind: "commit", Ref: "target/engine"}
	inWidget := model.EmailSource{Kind: "commit", Ref: "target/widget"}

	set := NewEmailSet()
	set.Observe("  User@Example.com ", "Octocat", inEngine, nil)
	set.Observe("user@example.com", "The Octocat", inEngine, nil)
	set.Observe("USER@EXAMPLE.COM", "Octocat", inWidget, nil)
	// Same ref under another kind is a different piece of evidence.
	set.Observe("user@example.com", "", model.EmailSource{Kind: "co-author", Ref: "target/engine"}, nil)
	// A source with no kind says nothing about where the address was seen.
	set.Observe("user@example.com", "", model.EmailSource{Ref: "target/engine"}, nil)

	got := set.Emails()
	if len(got) != 1 {
		t.Fatalf("got %d emails, want 1: %+v", len(got), got)
	}
	e := got[0]
	if e.Address != "user@example.com" {
		t.Errorf("Address = %q, want it trimmed and lower cased", e.Address)
	}
	if e.Count != 5 {
		t.Errorf("Count = %d, want 5: every sighting counts, named or not", e.Count)
	}
	if want := []string{"Octocat", "The Octocat"}; !slices.Equal(e.Names, want) {
		t.Errorf("Names = %q, want %q (each once, in order of first sighting)", e.Names, want)
	}
	wantSources := []model.EmailSource{inEngine, inWidget, {Kind: "co-author", Ref: "target/engine"}}
	if !slices.Equal(e.Sources, wantSources) {
		t.Errorf("Sources = %v, want %v", e.Sources, wantSources)
	}
	if e.NoReply || e.UserID != 0 {
		t.Errorf("an ordinary address was marked noreply=%v with account id %d", e.NoReply, e.UserID)
	}
}

func TestEmailSetIgnoresWhatIsNotAnAddress(t *testing.T) {
	for _, addr := range []string{"", "   ", "\t\n", "not-an-address", "users.noreply.github.com"} {
		t.Run(fmt.Sprintf("%q", addr), func(t *testing.T) {
			set := NewEmailSet()
			set.Observe(addr, "Octocat", model.EmailSource{Kind: "commit", Ref: "target/engine"}, nil)
			if got := set.Emails(); len(got) != 0 {
				t.Errorf("recorded %+v, want nothing", got)
			}
		})
	}
}

func TestEmailSetFirstAndLastSeen(t *testing.T) {
	early := time.Date(2021, 5, 1, 8, 0, 0, 0, time.UTC)
	middle := time.Date(2023, 1, 15, 12, 0, 0, 0, time.UTC)
	late := time.Date(2026, 11, 30, 23, 0, 0, 0, time.UTC)
	at := func(when time.Time) *model.Commit { return &model.Commit{AuthoredAt: when} }

	tests := []struct {
		name      string
		sightings []*model.Commit
		wantFirst *time.Time
		wantLast  *time.Time
	}{
		{
			name:      "sightings with no commit leave both dates unknown",
			sightings: []*model.Commit{nil, nil},
		},
		{
			// A zero time is a missing date. Recording it would claim the
			// address was first seen in the year 1.
			name:      "a commit with no authored date leaves both dates unknown",
			sightings: []*model.Commit{at(time.Time{})},
		},
		{
			name:      "one dated sighting is both the first and the last",
			sightings: []*model.Commit{at(middle)},
			wantFirst: &middle,
			wantLast:  &middle,
		},
		{
			name:      "the range spans the earliest and latest sighting whatever order they come in",
			sightings: []*model.Commit{at(middle), at(late), at(early), at(middle)},
			wantFirst: &early,
			wantLast:  &late,
		},
		{
			name:      "undated sightings among dated ones do not move the range",
			sightings: []*model.Commit{at(late), nil, at(time.Time{}), at(early)},
			wantFirst: &early,
			wantLast:  &late,
		},
	}
	same := func(got, want *time.Time) bool {
		if got == nil || want == nil {
			return got == want
		}
		return got.Equal(*want)
	}
	show := func(v *time.Time) string {
		if v == nil {
			return "unknown"
		}
		return v.Format(time.RFC3339)
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			set := NewEmailSet()
			for _, c := range tc.sightings {
				set.Observe("user@example.com", "", model.EmailSource{}, c)
			}
			got := set.Emails()
			if len(got) != 1 {
				t.Fatalf("got %d emails, want 1", len(got))
			}
			if !same(got[0].FirstAt, tc.wantFirst) {
				t.Errorf("FirstAt = %s, want %s", show(got[0].FirstAt), show(tc.wantFirst))
			}
			if !same(got[0].LastAt, tc.wantLast) {
				t.Errorf("LastAt = %s, want %s", show(got[0].LastAt), show(tc.wantLast))
			}
		})
	}
}

// The numeric prefix of a GitHub privacy address is the account id, the one
// identifier that survives a rename. Reading it out of an address that is not
// a privacy address, or reading a wrong number, would pin the wrong account.
func TestEmailSetNoReplyAddresses(t *testing.T) {
	tests := []struct {
		name        string
		addr        string
		wantNoReply bool
		wantID      int64
	}{
		{
			name:        "the current form carries the account id",
			addr:        "12345+octocat@users.noreply.github.com",
			wantNoReply: true,
			wantID:      12345,
		},
		{
			name:        "the form is recognised whatever the letter case",
			addr:        "12345+Octocat@Users.NoReply.GitHub.com",
			wantNoReply: true,
			wantID:      12345,
		},
		{
			name:        "the legacy form with no id is a privacy address with an unknown id",
			addr:        "octocat@users.noreply.github.com",
			wantNoReply: true,
		},
		{
			name:        "a prefix that is not a number gives no id",
			addr:        "abc+octocat@users.noreply.github.com",
			wantNoReply: true,
		},
		{
			name:        "an empty prefix gives no id",
			addr:        "+octocat@users.noreply.github.com",
			wantNoReply: true,
		},
		{
			name:        "a number too large to be an id gives no id",
			addr:        "99999999999999999999999+octocat@users.noreply.github.com",
			wantNoReply: true,
		},
		{
			// The address is whatever the committer typed into git, so the
			// prefix is attacker controlled text and not only ever a GitHub id.
			name:        "a negative number is not an account id",
			addr:        "-5+octocat@users.noreply.github.com",
			wantNoReply: true,
		},
		{
			name:        "zero is not an account id",
			addr:        "0+octocat@users.noreply.github.com",
			wantNoReply: true,
		},
		{
			name: "an ordinary address is not a privacy address",
			addr: "user@example.com",
		},
		{
			name: "a domain that only starts like the privacy domain is not one",
			addr: "12345+octocat@users.noreply.github.com.example.com",
		},
		{
			name: "a domain that only ends like the privacy domain is not one",
			addr: "12345+octocat@mail.users.noreply.github.com",
		},
		{
			name: "the bare noreply domain is not a user's privacy address",
			addr: "12345+octocat@noreply.github.com",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			set := NewEmailSet()
			set.Observe(tc.addr, "", model.EmailSource{}, nil)
			got := set.Emails()
			if len(got) != 1 {
				t.Fatalf("got %d emails, want 1", len(got))
			}
			if got[0].NoReply != tc.wantNoReply {
				t.Errorf("NoReply = %v, want %v", got[0].NoReply, tc.wantNoReply)
			}
			if got[0].UserID != tc.wantID {
				t.Errorf("UserID = %d, want %d", got[0].UserID, tc.wantID)
			}
		})
	}
}

func TestEmailsMostObservedFirst(t *testing.T) {
	// Two addresses tie on purpose, so the order has to come from the
	// address and not from the map the set keeps them in.
	sightings := []string{
		"b@example.com", "b@example.com", "b@example.com",
		"a@example.com", "a@example.com", "a@example.com",
		"z@example.com", "z@example.com", "z@example.com", "z@example.com",
		"once@example.com",
	}
	want := []string{"z@example.com", "a@example.com", "b@example.com", "once@example.com"}

	rng := rand.New(rand.NewPCG(19, 23))
	for round := 0; round < 25; round++ {
		rng.Shuffle(len(sightings), func(i, j int) { sightings[i], sightings[j] = sightings[j], sightings[i] })
		set := NewEmailSet()
		for _, addr := range sightings {
			set.Observe(addr, "", model.EmailSource{}, nil)
		}
		var got []string
		for _, e := range set.Emails() {
			got = append(got, e.Address)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("round %d: Emails() = %v, want %v", round, got, want)
		}
	}
}

func TestCoAuthors(t *testing.T) {
	tests := []struct {
		name    string
		message string
		want    []string
	}{
		{
			name:    "a message with no trailer has no co-authors",
			message: "fix the parser\n\nIt dropped the last token.",
		},
		{
			name:    "an empty message has no co-authors",
			message: "",
		},
		{
			name:    "one trailer is one co-author",
			message: "fix the parser\n\nCo-authored-by: A Friend <a-friend@example.com>",
			want:    []string{"A Friend <a-friend@example.com>"},
		},
		{
			name: "several trailers are returned in the order written",
			message: "fix the parser\n\n" +
				"Co-authored-by: Octocat <octocat@example.com>\n" +
				"Co-authored-by: A Friend <a-friend@example.com>\n",
			want: []string{"Octocat <octocat@example.com>", "A Friend <a-friend@example.com>"},
		},
		{
			name: "the same co-author named twice is returned once",
			message: "Co-authored-by: A Friend <a-friend@example.com>\n" +
				"Co-authored-by: A Friend <a-friend@example.com>",
			want: []string{"A Friend <a-friend@example.com>"},
		},
		{
			name: "the trailer key is matched whatever its letter case",
			message: "CO-AUTHORED-BY: Octocat <octocat@example.com>\n" +
				"co-authored-by: A Friend <a-friend@example.com>",
			want: []string{"Octocat <octocat@example.com>", "A Friend <a-friend@example.com>"},
		},
		{
			// A message written on Windows or pasted into a web form can carry
			// CRLF line endings, and an unstripped \r would end up inside the
			// co-author's address.
			name:    "indentation, padding and CRLF line endings are stripped",
			message: "fix the parser\r\n\r\n  Co-authored-by:   A Friend <a-friend@example.com>  \r\n",
			want:    []string{"A Friend <a-friend@example.com>"},
		},
		{
			name:    "a trailer with nothing after the key names nobody",
			message: "Co-authored-by: \nCo-authored-by:\nCo-authored-by:    ",
		},
		{
			name:    "the key in the middle of a sentence is prose, not a trailer",
			message: "remember to add Co-authored-by: A Friend <a-friend@example.com> next time",
		},
		{
			name:    "a quoted trailer in a reply is not a trailer",
			message: "> Co-authored-by: A Friend <a-friend@example.com>",
		},
		{
			// The key is compared on the first 16 bytes of the line. A line
			// whose 16th byte falls inside a multi byte character must be
			// rejected quietly, not sliced into a panic or a false match.
			name:    "a line with a multi byte character across the key boundary is not a trailer",
			message: "Co-authored-by:\u00e9 A Friend <a-friend@example.com>\n\u00e9\u00e9\u00e9\u00e9\u00e9\u00e9\u00e9\u00e9\u00e9\u00e9",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := CoAuthors(tc.message); !slices.Equal(got, tc.want) {
				t.Errorf("CoAuthors(%q) = %q, want %q", tc.message, got, tc.want)
			}
		})
	}
}
