package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sondt99/gosint/internal/diff"
	"github.com/sondt99/gosint/internal/history"
	"github.com/sondt99/gosint/internal/store"
)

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

	runs, err := st.AllRuns()
	if err != nil {
		return err
	}
	var older, newer store.RunInfo
	if given["from"] {
		older, newer, err = history.Named(runs, user, *fromID, *toID)
	} else {
		older, newer, err = history.Latest(runs, user)
	}
	if err != nil {
		return err
	}
	res, err := history.Compare(st, older, newer)
	if err != nil {
		return err
	}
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
