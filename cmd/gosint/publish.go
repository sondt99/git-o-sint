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
	timeout := fs.Duration("timeout", 2*time.Minute, "deadline for the whole operation")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "usage: gosint publish <user> [--remove] [flags]\n\n"+
			"Pushes the newest scan of that account held on this machine to the shared database a\n"+
			"deployment serves at /<user>, and marks the page as published, so it may be listed and\n"+
			"indexed. With --remove it does the opposite: the account and every scan of it are\n"+
			"deleted from the shared database. Nothing on this machine is touched either way.\n\n"+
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
	if len(pos) != 1 {
		return errors.New("publish takes one account, as a username")
	}
	// The same spelling the scanner accepts: "@name" and "name" are one account.
	login := strings.TrimPrefix(strings.TrimSpace(pos[0]), "@")
	if !pgstore.ValidLogin(login) {
		return fmt.Errorf("%q is not a GitHub username: letters, digits and single hyphens, up to 39 characters", pos[0])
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
	if !*remove {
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

	id, err := shared.Save(ctx, report)
	if err != nil {
		return fmt.Errorf("that scan could not be published: %s", pgstore.Safe(err))
	}
	// Published after it is stored, so a failure here leaves a scan that is
	// kept and carries noindex, rather than a page announced before it exists.
	if err := shared.SetPublished(ctx, login, true); err != nil {
		return fmt.Errorf("the scan was stored as %d but its page was not marked as published, so it is not listed and carries noindex: %s",
			id, pgstore.Safe(err))
	}
	fmt.Printf("published %s as scan %d, scanned %s\n", login, id, report.FinishedAt.Format(time.RFC3339))
	fmt.Println("a deployment reading that database serves it at /" + login)
	return nil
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
