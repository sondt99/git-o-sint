// Package pgstore keeps finished scans in a managed Postgres database, so a
// deployment can serve one later at its own address without running a scan
// and without spending any GitHub quota.
//
// It is separate from internal/store, which is a SQLite file on the machine
// that ran the scan. That one is a cache and a work log: it holds every HTTP
// response and the cursor of a scan that was cut short. This one holds only
// finished reports, is shared by every instance of a deployment, and is read
// by strangers.
//
// Three things shape everything here:
//
//   - The connection string is a credential. It is held in one field of one
//     struct, sent in one header, and never written to a log, an error or an
//     answer. Everything that can reach a visitor goes through scrubErr,
//     because the transport writes the address it was asking into its own
//     error text.
//   - A serverless function may start at any moment and is killed without
//     warning, so there is no connection to pool and no state to keep: see
//     conn.go for why the transport is what it is.
//   - A report is large. One real report is 2.1 MB of JSON and 0.33 MB
//     gzipped, so a report is stored compressed and a listing never inflates
//     one: that is what the summary column is for.
package pgstore

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"time"
)

// EnvURL is the one name the connection string reaches a process under. It
// is written out here, once, so that nothing else has to spell it and so
// that there is a single place to look for where the credential comes from.
// There is deliberately no flag and no configuration file for it: a
// connection string on a command line ends up in a shell history.
const EnvURL = "GOSINT_DATABASE_URL"

// ErrNoRow is returned when nothing is stored under the name asked for. It
// is an answer, not a failure: an account nobody has scanned here is not an
// account with nothing to find.
var ErrNoRow = errors.New("pgstore: nothing stored under that name")

// ErrTooLarge is returned for a report past maxReportGzip.
var ErrTooLarge = errors.New("pgstore: the report is too large to store")

// ErrNotConfigured is returned when no database is configured. Every caller
// must treat it as "storing is off", never as a failure: a scan that cannot
// be saved is still a scan.
var ErrNotConfigured = errors.New("pgstore: no database is configured")

const (
	// maxReportGzip caps one stored report. The schema holds the same
	// number as a constraint, so a report past it is refused by the
	// database too and not only by this code.
	maxReportGzip = 8 << 20
	// maxReportPlain caps the report before compression and after
	// inflation, so nothing enormous is ever held whole.
	maxReportPlain = 64 << 20
	// queryTimeout bounds one statement. A serverless function has its own
	// limit and must not spend all of it waiting on a database.
	queryTimeout = 15 * time.Second
)

// Store is a handle on the database.
type Store struct {
	c *conn
	// ceiling is the most bytes of stored reports this store may hold. Zero
	// means there is no ceiling. See ceiling.go for what it decides.
	ceiling int64
}

// Open prepares the store from a connection string and checks that the
// database answers. An empty string is ErrNotConfigured, which is how a
// deployment with no database is told apart from one whose database is down.
//
// The ceiling is read from the environment here and not handed in. The
// connection string is handed in because it is a credential and its path
// should be visible at every step. The ceiling is not one, and reading it in
// the one place a store is made is what keeps the deployment and `gosint
// publish` from each parsing it their own way.
func Open(ctx context.Context, connString string) (*Store, error) {
	c, err := newConn(connString)
	if err != nil {
		return nil, err
	}
	s := &Store{c: c, ceiling: ceilingFrom(os.Getenv(EnvMaxMB))}
	ping, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	if _, err := s.c.Query(ping, `SELECT 1`); err != nil {
		return nil, err
	}
	return s, nil
}

// Close releases what the store holds. There is no connection to close, so
// this exists for the caller's sake and to drop the credential.
func (s *Store) Close() {
	if s != nil && s.c != nil {
		s.c.secret = ""
		s.c = nil
	}
}

// ready reports whether the store can be used at all.
func (s *Store) ready() bool { return s != nil && s.c != nil && s.c.secret != "" }

// Safe is how a database error is worded for somebody who is not the
// operator. Everything that can reach a visitor has to go through it.
//
// Errors raised inside this package are already clean: every one of them
// passes through scrubErr on the way out, because the transport writes the
// address it was asking into its own error text. This is the same path, named
// for callers outside the package, and it runs the pattern again rather than
// trusting that: the cost is one regexp over a short string, and the thing it
// guards against is a connection string in an HTTP response body.
func Safe(err error) string {
	if err == nil {
		return ""
	}
	return scrubErr(err, "").Error()
}

// SafeURL reports whether a connection string is one this package will use,
// and returns a form of it fit for a log line. Nothing anywhere else may
// print a connection string, and even this cuts the host to its last two
// labels so a log does not name the project.
func SafeURL(connString string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(connString))
	if err != nil || u.Host == "" {
		return "", false
	}
	switch u.Scheme {
	case "postgres", "postgresql":
	default:
		return "", false
	}
	labels := strings.Split(u.Hostname(), ".")
	if len(labels) > 2 {
		labels = labels[len(labels)-2:]
	}
	return "a postgres database at ..." + strings.Join(labels, "."), true
}
