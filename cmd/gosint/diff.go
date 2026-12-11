package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/sondt99/git-o-sint/internal/diff"
	"github.com/sondt99/git-o-sint/internal/model"
	"github.com/sondt99/git-o-sint/internal/store"
)

// everyRun is the limit that asks ListRuns for the whole history. ListRuns
// has no unlimited mode, and a personal cache holds nowhere near this many.
const everyRun = 1 << 30

// cmdDiff shows what changed between two stored scans of one account.
func cmdDiff(args []string) error {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	cachePath := fs.String("cache", "", "cache database path")
	fromID := fs.Int64("from", 0, "id of the older run, given together with --to")
	toID := fs.Int64("to", 0, "id of the newer run, given together with --from")
	format := fs.String("format", "md", "output format: md, json")
	outPath := fs.String("out", "", "write to this file instead of stdout")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "usage: gosint diff <user> [--from <run-id> --to <run-id>] [flags]\n\n"+
			"Shows what changed between two stored scans of one account. With no run ids it\n"+
			"compares the two most recent completed scans. `gosint runs <user>` lists the ids.\n\n")
		fs.PrintDefaults()
	}
	pos, err := parsePositional(fs, args)
	if err != nil {
		// Asking for help is not a failure, and the flag package has already
		// printed what was asked for.
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	// The format is checked before any work is done, so a typo cannot cost a
	// comparison or leave an empty file behind.
	render, err := diffRenderer(*format)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return errors.New("diff compares scans of one account, so it takes a single username")
	}
	user := ""
	if len(pos) == 1 {
		// The same spelling the scanner accepts: "@name" and "name" are one account.
		user = strings.TrimPrefix(strings.TrimSpace(pos[0]), "@")
	}
	// A flag left out and a flag set to 0 are different requests, and only
	// Visit can tell them apart.
	given := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	switch {
	case given["from"] != given["to"]:
		return errors.New("--from and --to go together: give both run ids, or neither to compare the two most recent scans")
	case !given["from"] && user == "":
		return errors.New("diff needs a username, or two run ids given with --from and --to")
	}

	st, err := store.Open(*cachePath)
	if err != nil {
		return err
	}
	defer st.Close()

	runs, err := st.ListRuns("", everyRun)
	if err != nil {
		return err
	}
	var older, newer store.RunInfo
	if given["from"] {
		older, newer, err = namedRuns(runs, user, *fromID, *toID)
	} else {
		older, newer, err = latestRuns(runs, user)
	}
	if err != nil {
		return err
	}
	from, err := loadReport(st, older.ID)
	if err != nil {
		return err
	}
	to, err := loadReport(st, newer.ID)
	if err != nil {
		return err
	}

	res := diff.Compare(from, to)
	// The run is named by the store's record of it, which is also what
	// `gosint runs` prints. The report cannot stand in for that: it does not
	// know its own id, and a resumed scan keeps the start time of the scan it
	// continued, so two runs can carry the same time in their reports.
	res.From.ID, res.From.StartedAt = older.ID, older.StartedAt.UTC()
	res.To.ID, res.To.StartedAt = newer.ID, newer.StartedAt.UTC()

	// Rendered in full before anything is written, so a failure cannot leave
	// half a report on disk.
	var buf bytes.Buffer
	if err := render(&buf, res); err != nil {
		return err
	}
	return writeDiff(*outPath, buf.Bytes())
}

func diffRenderer(format string) (func(io.Writer, diff.Result) error, error) {
	switch strings.ToLower(format) {
	case "md", "markdown":
		return diff.Markdown, nil
	case "json":
		return diff.JSON, nil
	}
	return nil, fmt.Errorf("unknown format %q: diff writes md or json", format)
}

// latestRuns picks the two most recent completed scans of user, older first.
//
// Usernames are matched without regard to case because GitHub treats them
// that way, while the store files a run under whatever spelling was typed.
func latestRuns(runs []store.RunInfo, user string) (older, newer store.RunInfo, err error) {
	var done []store.RunInfo
	unfinished := 0
	for _, r := range runs {
		switch {
		case !strings.EqualFold(r.Target, user):
		case r.Complete:
			done = append(done, r)
		default:
			unfinished++
		}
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

// namedRuns resolves the two run ids given on the command line.
func namedRuns(runs []store.RunInfo, user string, fromID, toID int64) (older, newer store.RunInfo, err error) {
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

func loadReport(st *store.Store, id int64) (*model.Report, error) {
	blob, err := st.LoadRun(id)
	if err != nil {
		return nil, err
	}
	var r model.Report
	if err := unmarshalReport(blob, &r); err != nil {
		return nil, fmt.Errorf("run %d holds a report this version of gosint cannot read: %w", id, err)
	}
	return &r, nil
}

func writeDiff(path string, data []byte) error {
	if path == "" {
		_, err := os.Stdout.Write(data)
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	// Some filesystems only report a failed write when the file is closed,
	// so the close decides whether the report was saved.
	return f.Close()
}
