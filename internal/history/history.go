// Package history picks stored scans of one account and compares them.
//
// The command line and the local web page both need to answer "which scan
// came before this one" and "what changed between these two". The rules are
// here once, so the two cannot disagree about which scan is the previous one.
package history

import (
	"fmt"
	"sort"
	"strings"

	"github.com/sondt99/gosint/internal/diff"
	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/store"
)

// Store is the part of the run store this package reads.
type Store interface {
	AllRuns() ([]store.RunInfo, error)
	LoadRunKind(id int64) ([]byte, store.RunKind, error)
}

// kindOf reads a run's kind, treating the empty one as a scan. A run stored
// before the store knew about kinds holds an account scan, which is all it
// could hold then.
func kindOf(r store.RunInfo) store.RunKind {
	if r.Kind == "" {
		return store.KindScan
	}
	return r.Kind
}

// describe names a run the way a refusal has to: what it holds and what of.
func describe(r store.RunInfo) string {
	if kindOf(r) == store.KindRepoHistory {
		return "a commit history of the repository " + r.Target
	}
	return "a scan of the account " + r.Target
}

// Latest picks the two most recent completed scans of user, older first.
//
// Usernames are matched without regard to case because GitHub treats them
// that way, while the store files a run under whatever spelling was typed.
func Latest(runs []store.RunInfo, user string) (older, newer store.RunInfo, err error) {
	var done []store.RunInfo
	unfinished, histories := 0, 0
	for _, r := range runs {
		switch {
		case !strings.EqualFold(r.Target, user):
		case kindOf(r) != store.KindScan:
			// Stored under the same name, but not the same thing. Counted so
			// that a repository asked for by name is answered with what is
			// actually stored under it, not with "nothing is stored".
			histories++
		case r.Complete:
			done = append(done, r)
		default:
			unfinished++
		}
	}
	if len(done) == 0 && histories > 0 {
		return older, newer, fmt.Errorf("%d run(s) stored under %s are repository commit histories, not scans of an account, and `gosint diff` compares two scans of one account. `gosint show` re-renders a stored history.", histories, user)
	}
	sort.SliceStable(done, func(i, j int) bool { return startedAfter(done[i], done[j]) })
	switch len(done) {
	case 0:
		if unfinished > 0 {
			return older, newer, fmt.Errorf("no completed scan of %s is stored, only %d that never finished, and an unfinished run holds no report. Run `gosint scan %s` to the end, twice, some time apart.", user, unfinished, user)
		}
		return older, newer, fmt.Errorf("no scan of %s is stored yet, so there is nothing to compare. Run `gosint scan %s` now, and again once some time has passed.", user, user)
	case 1:
		return older, newer, fmt.Errorf("only one completed scan of %s is stored, so there is nothing to compare it with yet. Run another scan first.", user)
	}
	return done[1], done[0], nil
}

// Named resolves two run ids a caller chose, and refuses a pair that cannot
// be compared.
func Named(runs []store.RunInfo, user string, fromID, toID int64) (older, newer store.RunInfo, err error) {
	if fromID == toID {
		return older, newer, fmt.Errorf("--from and --to both name run %d, and a scan cannot be compared with itself.", fromID)
	}
	find := func(id int64) (store.RunInfo, error) {
		for _, r := range runs {
			if r.ID != id {
				continue
			}
			if !r.Complete {
				return r, fmt.Errorf("run %d never finished, so it holds no report to compare. `gosint runs` shows which runs are complete.", id)
			}
			return r, nil
		}
		return store.RunInfo{}, fmt.Errorf("run %d does not exist. `gosint runs` lists the runs that are stored.", id)
	}
	if older, err = find(fromID); err != nil {
		return older, newer, err
	}
	if newer, err = find(toID); err != nil {
		return older, newer, err
	}
	switch {
	case kindOf(older) != kindOf(newer):
		// Comparing them would read one shape of report as the other, and
		// what came out would look like a result rather than a mistake.
		return older, newer, fmt.Errorf("run %d is %s and run %d is %s. They hold different kinds of report and cannot be compared. `gosint runs` says which kind each run is.",
			fromID, describe(older), toID, describe(newer))
	case kindOf(older) != store.KindScan:
		return older, newer, fmt.Errorf("runs %d and %d are commit histories of %s. `gosint diff` compares two scans of one account, and cannot compare two repository histories.",
			fromID, toID, older.Target)
	case !strings.EqualFold(older.Target, newer.Target):
		return older, newer, fmt.Errorf("run %d is a scan of %s and run %d is a scan of %s. Comparing them would describe the difference between two accounts, not a change in one. Pick two runs of the same account.",
			fromID, older.Target, toID, newer.Target)
	case user != "" && !strings.EqualFold(older.Target, user):
		return older, newer, fmt.Errorf("runs %d and %d are scans of %s, not of %s.", fromID, toID, older.Target, user)
	case startedAfter(older, newer):
		// Swapping them silently would turn every "added" into "removed"
		// without the reader knowing which way round they are reading.
		return older, newer, fmt.Errorf("run %d is the newer of the two. --from takes the older scan and --to the newer one: try --from %d --to %d.", fromID, toID, fromID)
	}
	return older, newer, nil
}

// startedAfter orders runs by start time. The store keeps whole seconds, so
// two runs can tie, and the id, which only ever grows, settles it.
func startedAfter(a, b store.RunInfo) bool {
	if !a.StartedAt.Equal(b.StartedAt) {
		return a.StartedAt.After(b.StartedAt)
	}
	return a.ID > b.ID
}

// Previous returns the scan to compare a given scan against: the most recent
// completed scan of the same account that started before it. The second
// result is false when there is none, which is the ordinary state of an
// account scanned once.
func Previous(runs []store.RunInfo, of store.RunInfo) (store.RunInfo, bool) {
	var best store.RunInfo
	found := false
	for _, r := range runs {
		if r.ID == of.ID || !r.Complete || kindOf(r) != kindOf(of) ||
			!strings.EqualFold(r.Target, of.Target) || !startedAfter(of, r) {
			continue
		}
		if !found || startedAfter(r, best) {
			best, found = r, true
		}
	}
	return best, found
}

// Find returns the stored run with the given id.
func Find(runs []store.RunInfo, id int64) (store.RunInfo, bool) {
	for _, r := range runs {
		if r.ID == id {
			return r, true
		}
	}
	return store.RunInfo{}, false
}

// Load reads one stored account scan.
//
// A run of another kind is refused rather than decoded: a repository history
// read as a report parses, because JSON ignores what it does not know, and
// comes out as an empty scan of an account that was never scanned.
func Load(st Store, id int64) (*model.Report, error) {
	blob, kind, err := st.LoadRunKind(id)
	if err != nil {
		return nil, err
	}
	if kind != "" && kind != store.KindScan {
		return nil, fmt.Errorf("run %d is a commit history of a repository, not a scan of an account, so it cannot be read as one. `gosint show %d` renders it", id, id)
	}
	r, err := model.Decode(blob)
	if err != nil {
		return nil, fmt.Errorf("run %d holds a report this version of gosint cannot read: %w", id, err)
	}
	// A report stored before reports knew their own id is told it here.
	if r.RunID == 0 {
		r.RunID = id
	}
	return &r, nil
}

// Compare loads two stored scans and returns what changed from the older to
// the newer.
func Compare(st Store, older, newer store.RunInfo) (diff.Result, error) {
	from, err := Load(st, older.ID)
	if err != nil {
		return diff.Result{}, err
	}
	to, err := Load(st, newer.ID)
	if err != nil {
		return diff.Result{}, err
	}
	res := diff.Compare(from, to)
	// The runs are named by the store's record of them, which is also what
	// `gosint runs` prints. The reports cannot stand in for that: a resumed
	// scan keeps the start time of the scan it continued, so two runs can
	// carry the same time in their reports.
	res.From.ID, res.From.StartedAt = older.ID, older.StartedAt.UTC()
	res.To.ID, res.To.StartedAt = newer.ID, newer.StartedAt.UTC()
	return res, nil
}
