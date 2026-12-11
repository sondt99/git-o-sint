package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/collect"
	"github.com/sondt99/gosint/internal/export"
	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/store"
)

// cmdRepo reads one repository's commit history to the end.
func cmdRepo(ctx context.Context, args []string) error {
	c := &commonFlags{fs: flag.NewFlagSet("repo", flag.ContinueOnError)}
	c.fs.StringVar(&c.token, "token", "", "GitHub token (default: GITHUB_TOKEN, GH_TOKEN, or gh auth token)")
	c.fs.BoolVar(&c.anonymous, "anonymous", false, "run with no credential at all")
	c.fs.StringVar(&c.cachePath, "cache", "", "cache database path (default: user cache dir)")
	c.fs.BoolVar(&c.noCache, "no-cache", false, "ignore the cache and refetch everything")
	c.fs.BoolVar(&c.verbose, "verbose", false, "log every API call to stderr")
	author := c.fs.String("author", "", "read one account's commits in full, with the addresses it committed under")
	limit := c.fs.Int("max", 0, "the most commits to read (default 10000, or 3000 with no token)")
	format := c.fs.String("format", "md", "output format: md, json")
	outPath := c.fs.String("out", "", "write to this file instead of stdout")
	noStore := c.fs.Bool("no-store", false, "do not keep the result in the run history (the HTTP cache is still used)")
	timeout := c.fs.Duration("timeout", 30*time.Minute, "overall deadline")
	c.fs.Usage = func() {
		fmt.Fprint(c.fs.Output(), "usage: gosint repo <owner>/<name> [--author <login>] [flags]\n\n"+
			"Reads one repository's commit history to the end. With --author it is one account's\n"+
			"commits there, every one of them, with the names and addresses it committed under.\n"+
			"Without, it is who committed to the repository, how much and when. Other people are\n"+
			"counted by account and their addresses are not listed.\n\n"+
			"The result is kept in the same run history as a scan, under the repository's name,\n"+
			"so `gosint runs` lists it and `gosint show` re-renders it.\n\n")
		c.fs.PrintDefaults()
	}
	pos, err := parsePositional(c.fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(pos) != 1 {
		return errors.New("repo takes one repository, as owner/name")
	}
	// Accept the address as it is copied from a browser.
	full := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(pos[0]), "https://github.com/"), "/")
	full = strings.TrimSuffix(full, ".git")
	if !collect.ValidRepoName(full) {
		return fmt.Errorf("%q is not a repository name: it has to be owner/name", pos[0])
	}
	switch strings.ToLower(*format) {
	case "md", "markdown", "json":
	default:
		return fmt.Errorf("unknown format %q: repo writes md or json", *format)
	}

	client, st, err := c.build()
	if err != nil {
		return err
	}
	if st != nil {
		defer st.Close()
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	fmt.Fprintf(os.Stderr, "gosint %s reading %s\n", version, full)

	// The run is opened before the read, the way a scan is, so a read that
	// never finishes leaves a row saying so instead of leaving no trace.
	var runID int64
	keep := st != nil && !*noStore
	if keep {
		id, startErr := st.StartRunKind(full, store.KindRepoHistory)
		if startErr != nil {
			// Not fatal: the history is what was asked for, and it is still
			// printed. The operator is told the run was not recorded.
			fmt.Fprintf(os.Stderr, "warning: this history will not be kept in the run history: %v\n", startErr)
			keep = false
		}
		runID = id
	}

	history, err := collect.ReadRepoHistory(ctx, client, full, collect.RepoHistoryOptions{Author: *author, MaxCommits: *limit},
		func(msg string) { fmt.Fprintf(os.Stderr, "  %s\n", msg) })
	if err != nil {
		return err
	}
	if keep {
		if err := st.FinishRun(runID, history); err != nil {
			fmt.Fprintf(os.Stderr, "warning: this history was not kept in the run history: %v\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "  kept as run %d: gosint show %d re-renders it\n", runID, runID)
		}
	}
	return writeHistory(&history, *format, *outPath)
}

// writeHistory renders a repository history and writes it where it was asked
// for. It is shared with `gosint show`, so a stored history and a fresh one
// are written by the same code and cannot differ.
func writeHistory(h *model.RepoHistory, format, outPath string) error {
	// Rendered in full before anything is written, so a failure cannot leave
	// half a file behind.
	var buf bytes.Buffer
	var err error
	if strings.EqualFold(format, "json") {
		err = export.RepoHistoryJSON(&buf, h)
	} else {
		err = export.RepoHistoryMarkdown(&buf, h)
	}
	if err != nil {
		return err
	}
	return writeDiff(outPath, buf.Bytes())
}

// decodeHistory reads a stored repository history.
//
// A history written by a later version is refused for the reason model.Decode
// refuses a report written by one: it parses, because JSON ignores what it
// does not know, and whatever the newer format changed would be read as
// something it is not.
func decodeHistory(blob []byte) (model.RepoHistory, error) {
	var h model.RepoHistory
	if err := json.Unmarshal(blob, &h); err != nil {
		return model.RepoHistory{}, err
	}
	if h.Schema > model.SchemaVersion {
		return model.RepoHistory{}, fmt.Errorf("the history was written in format %d by a newer gosint, and this version reads up to format %d: upgrade gosint to open it", h.Schema, model.SchemaVersion)
	}
	return h, nil
}
