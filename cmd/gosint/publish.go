package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/pgstore"
	"github.com/sondt99/gosint/internal/store"
)

// cmdPublish pushes the newest local scan of one account to the shared
// database a deployment reads, or takes it down again.
//
// It is the trustworthy end of the write path. A hosted scan is driven from
// the page and hands its earlier parts back with every step, so what a
// deployment stores from one is only as good as what a visitor posted. A scan
// run here was collected by this machine from end to end, and this is how one
// gets onto a public page without opening the deployment up to everybody.
//
// The connection string is read from the environment and from nowhere else.
// It is never printed, never written to a file, and never put in an error.
func cmdPublish(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("publish", flag.ContinueOnError)
	cachePath := fs.String("cache", "", "cache database path (default: user cache dir)")
	remove := fs.Bool("remove", false, "take the account down: delete it and every scan of it from the shared database")
	prune := fs.Bool("prune", false, "name no account: list what would go first if the store had to make room")
	yes := fs.Bool("yes", false, "with --prune, really remove: the fewest accounts that bring the store back under its ceiling")
	timeout := fs.Duration("timeout", 2*time.Minute, "deadline for the whole operation")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "usage: gosint publish <user> [--remove] [flags]\n"+
			"       gosint publish --prune [--yes] [flags]\n\n"+
			"Pushes the newest scan of that account held on this machine to the shared database a\n"+
			"deployment serves at /<user>, and marks the page as published, so it may be listed and\n"+
			"indexed. With --remove it does the opposite: the account and every scan of it are\n"+
			"deleted from the shared database. Nothing on this machine is touched either way.\n\n"+
			"The store has a ceiling, "+pgstore.EnvMaxMB+" in megabytes, and refuses a new account\n"+
			"once it is full rather than finding out from the database mid write. --prune shows how\n"+
			"full it is and which accounts would go first: the ones nobody published, least recently\n"+
			"read. It removes nothing until you add --yes, and nothing is ever removed on its own.\n\n"+
			"The database is named by "+pgstore.EnvURL+" in the environment. There is no flag for it:\n"+
			"a connection string is a credential, and a credential on a command line ends up in a\n"+
			"shell history.\n\n")
		fs.PrintDefaults()
	}
	pos, err := parsePositional(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	// What was asked for, settled before anything is opened, so a command
	// that cannot mean anything costs nothing.
	login := ""
	switch {
	case *prune:
		if len(pos) != 0 {
			return errors.New("--prune works on the whole store and takes no account: " +
				"run it on its own to see what would go first, and `gosint publish --remove <user>` to remove one by name")
		}
		if *remove {
			return errors.New("--prune and --remove are two different things: --remove takes down one account by name, --prune lists what would go first")
		}
	case *yes:
		return errors.New("--yes only means something with --prune, which is the one thing here that removes more than the account you named")
	default:
		if len(pos) != 1 {
			return errors.New("publish takes one account, as a username")
		}
		// The same spelling the scanner accepts: "@name" and "name" are one account.
		login = strings.TrimPrefix(strings.TrimSpace(pos[0]), "@")
		if !pgstore.ValidLogin(login) {
			return fmt.Errorf("%q is not a GitHub username: letters, digits and single hyphens, up to 39 characters", pos[0])
		}
	}

	// Read before anything is opened: a missing variable is the ordinary case
	// on a machine that was never set up for this, and it has to say what to
	// do rather than fail somewhere deeper.
	if strings.TrimSpace(os.Getenv(pgstore.EnvURL)) == "" {
		return errors.New("no shared database is configured: set " + pgstore.EnvURL +
			" in the environment to the connection string of the Postgres database the deployment reads. " +
			"It is a credential, so it belongs in the environment and not in a file in this repository")
	}

	// The scan is read first, so a machine that has nothing to publish is told
	// so before a single request is made to the database.
	var report *model.Report
	if !*remove && !*prune {
		rep, readErr := newestScan(*cachePath, login)
		if readErr != nil {
			return readErr
		}
		report = rep
	}

	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	shared, err := pgstore.Open(ctx, os.Getenv(pgstore.EnvURL))
	if err != nil {
		return fmt.Errorf("the shared database could not be opened: %s", pgstore.Safe(err))
	}
	defer shared.Close()
	if err := shared.Migrate(ctx); err != nil {
		return fmt.Errorf("the shared database is not ready: %s", pgstore.Safe(err))
	}

	if *prune {
		return runPrune(ctx, shared, *yes)
	}

	if *remove {
		switch err := shared.Delete(ctx, login); {
		case errors.Is(err, pgstore.ErrNoRow):
			fmt.Printf("nothing is published for %s: the shared database holds no scan of that account\n", login)
			return nil
		case err != nil:
			return fmt.Errorf("%s could not be removed: %s", login, pgstore.Safe(err))
		}
		fmt.Printf("%s is removed: the account and every scan of it are gone from the shared database\n", login)
		return nil
	}

	wrote, err := shared.Save(ctx, report)
	if err != nil {
		if errors.Is(err, pgstore.ErrFull) {
			// Said as what it is and what to do, because this one is not a
			// failure of the database: the store is at the size somebody set
			// for it, nothing was removed to make room, and the next move is
			// a person's.
			return fmt.Errorf("%s was not published: %s.\n"+
				"Nothing was removed and nothing on this machine changed. To make room, run `gosint publish --prune` to see\n"+
				"which accounts would go first and `gosint publish --prune --yes` to remove them, or raise %s if the database\n"+
				"has room to spare. An account already in the store can still be refreshed while it is full",
				login, pgstore.Safe(err), pgstore.EnvMaxMB)
		}
		return fmt.Errorf("that scan could not be published: %s", pgstore.Safe(err))
	}
	// Published after it is stored, so a failure here leaves a scan that is
	// kept and carries noindex, rather than a page announced before it exists.
	if err := shared.SetPublished(ctx, login, true); err != nil {
		return fmt.Errorf("the scan was stored as %d but its page was not marked as published, so it is not listed and carries noindex: %s",
			wrote.ID, pgstore.Safe(err))
	}
	fmt.Printf("published %s as scan %d, scanned %s\n", login, wrote.ID, report.FinishedAt.Format(time.RFC3339))
	// The trim is the one thing the store removes by itself, and how many
	// scans it keeps falls as the store fills, so a write that dropped
	// history says so rather than letting it go quietly.
	if wrote.Dropped > 0 {
		fmt.Printf("%d older scan(s) of %s were dropped: this store keeps %d of each account at the size it is now\n",
			wrote.Dropped, login, wrote.Keeps)
	}
	fmt.Println("a deployment reading that database serves it at /" + login)
	return nil
}

// runPrune shows how full the store is and which accounts would go first,
// and with yes removes the fewest of them that bring it back under its
// ceiling.
//
// It is the only thing in this tool that removes an account nobody named, so
// it says what it would do, does nothing without --yes, and stops the moment
// there is room. Nothing is removed automatically anywhere else: a store that
// quietly dropped somebody's page to make room for a stranger's would be
// doing the one thing a stable address must not do.
func runPrune(ctx context.Context, shared *pgstore.Store, yes bool) error {
	usage, err := shared.Usage(ctx)
	if err != nil {
		return fmt.Errorf("the store could not be measured: %s", pgstore.Safe(err))
	}
	if usage.Ceiling <= 0 {
		fmt.Printf("the store holds %s in %d scan(s) of %d account(s), and has no ceiling set\n",
			pgstore.Megabytes(usage.Bytes), usage.Scans, usage.Accounts)
	} else {
		fmt.Printf("the store holds %s of the %s it may, in %d scan(s) of %d account(s)\n",
			pgstore.Megabytes(usage.Bytes), pgstore.Megabytes(usage.Ceiling), usage.Scans, usage.Accounts)
	}

	candidates, err := shared.Candidates(ctx)
	if err != nil {
		return fmt.Errorf("the accounts could not be listed: %s", pgstore.Safe(err))
	}
	if len(candidates) == 0 {
		fmt.Println("there is nothing in it to remove")
		return nil
	}

	over := overBy(usage)
	// Decided before anything is removed, so that what is printed and what
	// is done come from one answer and cannot disagree.
	take := 0
	if yes {
		take = enoughToFree(over, candidates)
	}

	fmt.Println()
	fmt.Println("what would go first, in order: an account nobody published before one somebody did,")
	fmt.Println("and within each the one that has gone longest without a reader.")
	freed := int64(0)
	for i, c := range candidates {
		fmt.Printf("  %2d. %-39s %-11s %2d scan(s)  %9s  %s\n",
			i+1, c.Login, publishedWord(c.Published), c.Scans, pgstore.Megabytes(c.Bytes), lastUseWord(c))
		if i >= take {
			continue
		}
		if err := shared.Delete(ctx, c.Login); err != nil && !errors.Is(err, pgstore.ErrNoRow) {
			return fmt.Errorf("%s could not be removed: %s", c.Login, pgstore.Safe(err))
		}
		freed += c.Bytes
		fmt.Println("      removed: the account and every scan of it are gone")
	}
	fmt.Println()

	switch {
	case over == 0:
		fmt.Println("nothing needs to go: the store is within its ceiling. Nothing was removed.")
		fmt.Println("To take one account down by name, run `gosint publish --remove <user>`.")
	case !yes:
		fmt.Printf("%s would have to go for the store to be back under its ceiling. Nothing was removed.\n", pgstore.Megabytes(over))
		fmt.Println("Run `gosint publish --prune --yes` to remove the accounts above, in that order, until there is room.")
	default:
		fmt.Printf("%d account(s) removed, %s freed\n", take, pgstore.Megabytes(freed))
	}
	return nil
}

// overBy is how much would have to go for the store to be back under its
// ceiling. A store with no ceiling, or one with room, is never over.
func overBy(usage pgstore.Usage) int64 {
	if usage.Ceiling <= 0 || usage.Bytes <= usage.Ceiling {
		return 0
	}
	return usage.Bytes - usage.Ceiling
}

// enoughToFree is how many accounts from the front of the list have to go to
// free `over` bytes: the fewest, and never one more than that. The order is
// the store's, and this only counts along it.
//
// It stops at the end of the list rather than trying to free what is not
// there: a store whose every account together is smaller than what has to go
// is one where removing everything would not help, and emptying it is not
// something to do by arithmetic.
func enoughToFree(over int64, candidates []pgstore.Candidate) int {
	if over <= 0 {
		return 0
	}
	freed := int64(0)
	for i, c := range candidates {
		freed += c.Bytes
		if freed >= over {
			return i + 1
		}
	}
	return len(candidates)
}

func publishedWord(published bool) string {
	if published {
		return "published"
	}
	return "unpublished"
}

// lastUseWord says when an account was last read, and says plainly when that
// is not on record: a store only began writing reads down at step 2 of its
// schema, and a reader served from a cache is never counted at all.
func lastUseWord(c pgstore.Candidate) string {
	if c.LastReadAt.IsZero() {
		return "no read on record, written " + c.UpdatedAt.UTC().Format("2006-01-02")
	}
	return "last read " + c.LastReadAt.UTC().Format("2006-01-02")
}

// newestScan reads the newest finished scan of one account out of the local
// run history. A repository history is not a scan of an account and is not
// published under a login.
func newestScan(cachePath, login string) (*model.Report, error) {
	st, err := store.Open(cachePath)
	if err != nil {
		return nil, err
	}
	defer st.Close()

	blob, kind, err := st.LatestRunKind(login)
	if err != nil {
		return nil, fmt.Errorf("no finished scan of %s is stored on this machine: run `gosint scan %s` first (%w)", login, login, err)
	}
	if kind == store.KindRepoHistory {
		return nil, fmt.Errorf("the newest run of %s on this machine is a repository commit history, not a scan of an account", login)
	}
	report, err := model.Decode(blob)
	if err != nil {
		return nil, err
	}
	// The address the scan is served at is its login, so a report filed under
	// another name cannot be published under this one.
	if !strings.EqualFold(strings.TrimSpace(report.Target), login) {
		return nil, fmt.Errorf("the newest stored scan under %s is a scan of %q", login, report.Target)
	}
	return &report, nil
}
