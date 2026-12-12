package pgstore

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// This file is the store's ceiling: how much it may hold, what it gives up as
// it fills, and what an operator is shown when something has to go.
//
// Measured for issue #47: a report of an active account is 337 KB stored,
// after gzip, from 1.8 MB of JSON. A thousand accounts with only their newest
// scan are 0.35 GB, and with ten scans each 3.5 GB. The store kept ten scans
// of every account and had no limit on accounts, and nothing in the code knew
// how large the database is allowed to be. So the first sign of trouble would
// have been the database refusing a write in the middle of somebody's scan,
// for a reason nobody reading the message could act on.
//
// What is here instead, in the order it is applied to a write:
//
//   - The store asks what it holds before it writes, in one statement that
//     reads no report (room).
//   - A scan of an account it does not already keep is refused when it would
//     not fit, with ErrFull, and nothing is removed to make it fit. What goes
//     is a person's decision, never a side effect of somebody else's scan.
//   - A scan of an account it already keeps is always written. The older
//     scans of that same account make the room, by the rule in keepFor, in
//     the same transaction as the write.
//   - What would go first, if the operator chose to make room, is a listing
//     (Candidates) and nothing more. Nothing in this package removes an
//     account on its own.
//
// The question is asked before the transaction and not inside it: a batch is
// sent whole, so nothing in it can depend on an answer from earlier in it.
// Two writers at the same moment can therefore each be told there is room,
// and the ceiling can be passed by one report. It is a ceiling for planning,
// set well under what the database allows (see DefaultMaxMB), not a lock.

// EnvMaxMB names the most megabytes of stored reports the store may hold.
// Unset is DefaultMaxMB. 0 is no ceiling at all, for a database whose size is
// looked after somewhere else. Anything that is not a whole number of
// megabytes is read as unset: a ceiling nobody could read must not turn into
// no ceiling, and whoever set it finds out from the number the store reports.
//
// It belongs wherever something writes: on the deployment, and in the
// environment `gosint publish` runs in. Each applies the ceiling it was
// given, so the two can disagree about the number and never about the rule.
const EnvMaxMB = "GOSINT_STORE_MAX_MB"

// DefaultMaxMB is the ceiling when none is set: 384 MB of stored reports.
//
// Measured, not taken from the issue: the largest finished scan in a real run
// history, a full 24 collector scan of an active account, is 1,958,609 bytes
// of JSON and 370,362 bytes stored, after gzip at best compression. Issue #47
// measured 337 KB before the newer collectors; a scan is 362 KB now. At that
// size 384 MB is about 1,080 stored reports, so a thousand accounts with
// their newest scan fit, which is the first line of that issue's table. The
// other scans in that history, of quieter accounts, were 12 KB to 38 KB
// stored, so the ceiling is set by the few busy accounts and not the many.
//
// It is also three quarters of half a gigabyte, the allowance small managed
// Postgres plans have long started at (the provider this transport speaks to
// documents 1 GB a project today, and there it simply leaves more). The spare
// room is for what a sum of report bytes does not count. Measured on the live
// database, Postgres 18: two reports of 345,593 bytes each took 827,392 bytes
// of table, TOAST and index, so the whole is about a fifth larger than the
// reports in it, and 384 MB of reports is around 460 MB of database. Rows a
// trim deleted keep their pages until a vacuum. A refreshed account's new
// report can be larger than the one it replaces. And two writers can pass the
// check at the same moment.
//
// The margin has to be real for one more reason. That provider's
// documentation says a project past its allowance has inserts, updates and
// deletes refused alike, so a store that found its limit there could not
// even be pruned.
const DefaultMaxMB = 384

const (
	// maxMB is the largest ceiling taken at its word, a petabyte. Past it the
	// number is a typing mistake, and the arithmetic in keepFor is never
	// asked to hold more than it can.
	maxMB = 1 << 30
	// keepMost is how many scans of one account are kept while there is room
	// to spare. It is what the store kept of every account before it had a
	// ceiling, and more history than the page shows at once.
	keepMost = 10
	// keepLeast is how many are kept once the store is at its ceiling: the
	// least that still shows change, which is the whole reason for keeping
	// more than the newest. One scan beside the one before it.
	keepLeast = 2
	// roomyPart is the part of the ceiling under which nothing is given up:
	// a quarter. The first accounts of a deployment are the ones its operator
	// named and reads, and at ten scans each they are a small part of any
	// ceiling: a quarter of the default is about thirty of them.
	roomyPart = 4
)

// heldBytes is what the store holds, as the ceiling counts it: the bytes of
// every stored report, after gzip. It is in one place so the three queries
// that count cannot drift apart.
//
// octet_length reads the length a stored value carries, not the value.
// Measured on the live database: this sum over two 345 KB reports touched one
// buffer, where reading the reports themselves is more than eighty.
const heldBytes = `COALESCE(sum(octet_length(report_gzip)),0)`

// ErrFull is returned when a scan of an account the store does not already
// keep would take it past its ceiling. Nothing was written and nothing was
// removed. It always arrives as a *FullError, which carries the numbers.
var ErrFull = errors.New("pgstore: the store is full")

// FullError is ErrFull with what was measured behind it, so whoever words the
// refusal for a person can say how full, and of what.
type FullError struct {
	// Held is the bytes of stored reports the store held when it was asked.
	Held int64
	// Ceiling is the most it may hold.
	Ceiling int64
	// Asked is the size of the scan that was refused, after gzip.
	Asked int64
}

func (e *FullError) Error() string {
	return fmt.Sprintf("pgstore: the store is full: it holds %s of the %s it may, and a scan of %s of an account it does not already keep would not fit",
		Megabytes(e.Held), Megabytes(e.Ceiling), Megabytes(e.Asked))
}

// Unwrap makes errors.Is(err, ErrFull) true for every FullError.
func (e *FullError) Unwrap() error { return ErrFull }

// Megabytes words a count of bytes in the unit the ceiling is set in.
func Megabytes(n int64) string {
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

// ceilingFrom reads a ceiling as the environment gives it and returns it in
// bytes. Zero is no ceiling.
func ceilingFrom(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultMaxMB << 20
	}
	mb, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || mb < 0 || mb > maxMB {
		return DefaultMaxMB << 20
	}
	return mb << 20
}

// keepFor is the whole rule for how many scans of one account are kept: the
// number a write trims that account to, for a store that would hold `after`
// bytes once the write is done, against its ceiling.
//
//	no ceiling                      10
//	up to a quarter of the ceiling  10
//	half                             7
//	three quarters                   4
//	nine tenths                      3
//	the ceiling                      2
//	past the ceiling                 1, the newest
//
// Ten each is right for ten accounts and wrong for a thousand, so the number
// falls as the store fills. It falls in a straight line with the room that is
// left, from keepMost at a quarter full to keepLeast at the ceiling, rounded
// down. A line and not a few steps, so that crossing a threshold by one
// report never costs an account several scans at once: history that was
// dropped cannot be brought back when the store empties again.
//
// Past the ceiling only the newest is kept. That is what lets an account the
// store already holds go on being refreshed when there is no room: the write
// removes every older scan of that account, so it takes away at least as
// many as it adds, and the store shrinks or stays where it was. It also
// bounds what such writes can do. Without it a store that reached its ceiling
// holding one scan of each account could double as each was refreshed once.
//
// The newest scan is always kept: the number never goes below one. And the
// rule only ever touches the account being written. An account nobody
// refreshes keeps what it has until a person removes it.
func keepFor(after, ceiling int64) int {
	switch {
	case ceiling <= 0:
		return keepMost
	case after > ceiling:
		return 1
	case after <= ceiling/roomyPart:
		return keepMost
	}
	// The line runs over the part of the ceiling above the roomy quarter.
	span := ceiling - ceiling/roomyPart
	left := ceiling - after
	return keepLeast + int(int64(keepMost-keepLeast)*left/span)
}

// room asks what the store holds and whether it already keeps a scan of this
// account, in one statement that reads no report.
func (s *Store) room(ctx context.Context, login string) (held int64, kept bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	r, err := s.c.QueryOne(ctx, `SELECT (SELECT `+heldBytes+` FROM scans) AS held,
		EXISTS (SELECT 1 FROM scans WHERE login = $1) AS kept`, login)
	if err != nil {
		return 0, false, err
	}
	return r.int64("held"), r.boolean("kept"), nil
}

// Usage is what the store holds against what it may.
type Usage struct {
	// Bytes is the stored reports, after gzip: what the ceiling counts.
	Bytes int64
	// Ceiling is the most Bytes may be. Zero means there is no ceiling.
	Ceiling  int64
	Scans    int
	Accounts int
}

// Usage reports how full the store is. It is for a status line: a write makes
// its own check, at the moment it is made.
func (s *Store) Usage(ctx context.Context) (Usage, error) {
	if !s.ready() {
		return Usage{}, ErrNotConfigured
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	r, err := s.c.QueryOne(ctx, `SELECT `+heldBytes+` AS held, count(*) AS scans,
		count(DISTINCT login) AS accounts FROM scans`)
	if err != nil {
		return Usage{}, err
	}
	return Usage{
		Bytes: r.int64("held"), Ceiling: s.ceiling,
		Scans: r.num("scans"), Accounts: r.num("accounts"),
	}, nil
}

// Candidate is one account as the listing of what would go first shows it.
type Candidate struct {
	Login     string
	Published bool
	// Scans and Bytes are what removing the account would take away.
	Scans int
	Bytes int64
	// UpdatedAt is when a scan of the account was last written here, or its
	// page published.
	UpdatedAt time.Time
	// LastReadAt is the last day a scan of the account was sent to a reader
	// in full. It is zero when no read is on record, which is not the same as
	// never read: the store has only written reads down since step 2 of its
	// schema, and never for a reader served from a cache or told the copy
	// they hold is still current.
	LastReadAt time.Time
}

// LastUse is when the account was last read, or, when no read is on record,
// when it was last written.
//
// An account with no read on record is not simply put ahead of every account
// that has one. The stamp is new, so every account starts without it, and an
// account written a minute ago has had no chance to be read. Its clock starts
// at its last write instead.
func (c Candidate) LastUse() time.Time {
	if !c.LastReadAt.IsZero() {
		return c.LastReadAt
	}
	return c.UpdatedAt
}

// goesBefore is the whole rule for the order accounts would go in, most
// droppable first.
//
// An account nobody published goes before one somebody did: publishing is a
// decision a person made by name, and a page that is linked and indexed is
// one somebody may be relying on. Within each, the one that has gone longest
// without a reader goes first: an account nobody has opened in months is a
// better candidate than one somebody reads daily. The login settles a tie,
// only so the order is the same every time it is asked for.
func goesBefore(a, b Candidate) bool {
	if a.Published != b.Published {
		return !a.Published
	}
	if ua, ub := a.LastUse(), b.LastUse(); !ua.Equal(ub) {
		return ua.Before(ub)
	}
	return strings.ToLower(a.Login) < strings.ToLower(b.Login)
}

// Candidates returns every account the store holds, in the order they would
// go if room had to be made: see goesBefore. It only lists. Removing is
// Delete, one account at a time, and is somebody's explicit decision.
//
// Every account comes back, not a first page: the order is decided here, in
// one place, rather than once in SQL and once in Go, and a store kept under
// its ceiling holds few enough rows for that. Each is a line of text, not a
// report.
func (s *Store) Candidates(ctx context.Context) ([]Candidate, error) {
	if !s.ready() {
		return nil, ErrNotConfigured
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := s.c.Query(ctx, `SELECT p.login::text AS login, p.published, p.updated_at, p.last_read_at,
		       count(s.id) AS scans, `+heldBytes+` AS bytes
		FROM profiles p LEFT JOIN scans s ON s.login = p.login
		GROUP BY p.login`)
	if err != nil {
		return nil, err
	}
	out := make([]Candidate, 0, len(rows))
	for _, r := range rows {
		out = append(out, Candidate{
			Login: r.text("login"), Published: r.boolean("published"),
			Scans: r.num("scans"), Bytes: r.int64("bytes"),
			UpdatedAt: r.stamp("updated_at"), LastReadAt: r.stamp("last_read_at"),
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return goesBefore(out[i], out[j]) })
	return out, nil
}
