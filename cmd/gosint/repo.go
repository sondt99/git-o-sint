package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/collect"
	"github.com/sondt99/gosint/internal/export"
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
	timeout := c.fs.Duration("timeout", 30*time.Minute, "overall deadline")
	c.fs.Usage = func() {
		fmt.Fprint(c.fs.Output(), "usage: gosint repo <owner>/<name> [--author <login>] [flags]\n\n"+
			"Reads one repository's commit history to the end. With --author it is one account's\n"+
			"commits there, every one of them, with the names and addresses it committed under.\n"+
			"Without, it is who committed to the repository, how much and when. Other people are\n"+
			"counted by account and their addresses are not listed.\n\n")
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
	history, err := collect.ReadRepoHistory(ctx, client, full, collect.RepoHistoryOptions{Author: *author, MaxCommits: *limit},
		func(msg string) { fmt.Fprintf(os.Stderr, "  %s\n", msg) })
	if err != nil {
		return err
	}

	render := func(buf *bytes.Buffer) error {
		if strings.EqualFold(*format, "json") {
			return export.RepoHistoryJSON(buf, &history)
		}
		return export.RepoHistoryMarkdown(buf, &history)
	}
	// Rendered in full before anything is written, so a failure cannot
	// leave half a file behind.
	var buf bytes.Buffer
	if err := render(&buf); err != nil {
		return err
	}
	return writeDiff(*outPath, buf.Bytes())
}
