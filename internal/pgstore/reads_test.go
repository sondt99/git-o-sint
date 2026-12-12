package pgstore

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
)

// This file is the two things issue #45 and issue #47 added to the read
// side: asking which scan a read would return without reading it, and
// writing down that an account was read without turning every read into a
// write.

const headRow = "s.id, COALESCE(p.published,false)"

// headRule answers the question Head asks.
func headRule(id, revision string, published bool) rule {
	flag := "f"
	if published {
		flag = "t"
	}
	return rule{has: headRow, body: someRows(
		map[string]any{"id": id, "published": flag, "revision": revision})}
}

func TestTheHeadOfAScanReadsNoReport(t *testing.T) {
	f := newFakeDB(t)
	f.route(headRule("7", "1765440000000000", true))
	s := f.store(madeUp)

	head, err := s.Head(context.Background(), "octocat", 0)
	if err != nil {
		t.Fatalf("Head: %v", err)
	}
	if head.ID != 7 || !head.Published || head.Revision != 1765440000000000 {
		t.Errorf("head = %+v", head)
	}
	q := statements(f.sent(headRow)[0])[0]
	// The whole point: the megabytes are not fetched, inflated or sent.
	for _, must := range []string{"report_gzip", "encode(", "summary", "collectors"} {
		if strings.Contains(q, must) {
			t.Errorf("the head of a scan reads %q: %s", must, q)
		}
	}
	// The newest is the one a read with no id would return, by the same
	// order the read itself uses.
	if !strings.Contains(q, "ORDER BY s.created_at DESC, s.id DESC LIMIT 1") {
		t.Errorf("the newest is not chosen the way a read chooses it: %s", q)
	}
}

func TestTheHeadOfOneScanByItsIDIsThatScan(t *testing.T) {
	f := newFakeDB(t)
	f.route(headRule("4", "1765440000000000", true))
	s := f.store(madeUp)

	if _, err := s.Head(context.Background(), "octocat", 4); err != nil {
		t.Fatalf("Head: %v", err)
	}
	q := statements(f.sent(headRow)[0])[0]
	if !strings.Contains(q, "s.id = $2") {
		t.Errorf("an id was asked for and the newest was looked up: %s", q)
	}
	// The login is part of the lookup, so an id on its own cannot be used to
	// walk the table.
	if !strings.Contains(q, "s.login = $1") {
		t.Errorf("the lookup is not bound to the login: %s", q)
	}
}

func TestANameThatCannotBeALoginIsNotAsked(t *testing.T) {
	f := newFakeDB(t)
	s := f.store(madeUp)
	for _, bad := range []string{"", "not a login", "a--b", "-x", "'; DROP TABLE scans; --"} {
		if _, err := s.Head(context.Background(), bad, 0); err != ErrNoRow {
			t.Errorf("Head(%q) = %v, want ErrNoRow", bad, err)
		}
	}
	if _, err := s.Head(context.Background(), "octocat", -1); err != ErrNoRow {
		t.Errorf("Head of a negative id = %v, want ErrNoRow", err)
	}
	if len(f.seen) != 0 {
		t.Errorf("%d requests were made for names and ids that cannot be ones", len(f.seen))
	}
}

// TestOneWithNoIDIsNotTheNewest: One answers about a particular scan, and a
// caller holding no id must not be handed the newest as though it were the
// one they asked for.
func TestOneWithNoIDIsNotTheNewest(t *testing.T) {
	f := newFakeDB(t)
	s := f.store(madeUp)
	for _, id := range []int64{0, -1} {
		if _, _, err := s.One(context.Background(), "octocat", id); err != ErrNoRow {
			t.Errorf("One(id %d) = %v, want ErrNoRow", id, err)
		}
	}
	if len(f.seen) != 0 {
		t.Errorf("%d requests were made for an id that is not one", len(f.seen))
	}
}

/* ------------------------------------------- a read, written down once --- */

func TestAReadIsWrittenDownAtMostOnceADay(t *testing.T) {
	now := time.Now().UTC()
	for _, c := range []struct {
		name     string
		lastRead time.Time
		want     bool
	}{
		{"an account no read was ever recorded for", time.Time{}, true},
		{"read a moment ago", now.Add(-time.Minute), false},
		{"read this morning", now.Add(-6 * time.Hour), false},
		{"read just under a day ago", now.Add(-23 * time.Hour), false},
		{"read over a day ago", now.Add(-25 * time.Hour), true},
		{"read months ago", now.Add(-90 * 24 * time.Hour), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeDB(t)
			f.route(rule{has: "last_read_at = now()", body: touched(1)})
			s := f.store(madeUp)

			if err := s.MarkRead(context.Background(), ScanInfo{Login: "octocat", LastReadAt: c.lastRead}); err != nil {
				t.Fatalf("MarkRead: %v", err)
			}
			if got := len(f.seen) > 0; got != c.want {
				t.Errorf("%d requests made, want written down: %v", len(f.seen), c.want)
			}
		})
	}
}

// TestTheWriteItselfCannotBeMadeMoreThanOnceADay. The caller's idea of when
// the account was last read comes from the read it just did, and two
// instances can be holding the same one, so the condition is in the
// statement as well.
func TestTheWriteItselfCannotBeMadeMoreThanOnceADay(t *testing.T) {
	f := newFakeDB(t)
	f.route(rule{has: "last_read_at = now()", body: touched(0)})
	s := f.store(madeUp)

	if err := s.MarkRead(context.Background(), ScanInfo{Login: "octocat"}); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	body := f.sent("last_read_at = now()")[0]
	q := statements(body)[0]
	if !strings.Contains(q, "last_read_at IS NULL OR last_read_at <") {
		t.Errorf("the statement would write on every read: %s", q)
	}
	// updated_at is the account row's revision and the order of the
	// published listing. A read must not move either, or every copy of the
	// page would look out of date the moment somebody looked at it.
	if strings.Contains(q, "updated_at") {
		t.Errorf("marking a read moves the revision: %s", q)
	}
	params := paramsOf(body, 0)
	if len(params) != 2 || params[0] != "octocat" || params[1] != readEvery.Seconds() {
		t.Errorf("params = %v, want the login and how long a day is", params)
	}
	if isBatch(body) {
		t.Error("one small update was sent as a transaction")
	}
}

func TestMarkingAReadOfANameThatCannotBeOneAsksNothing(t *testing.T) {
	f := newFakeDB(t)
	s := f.store(madeUp)
	for _, bad := range []string{"", "not a login", "a--b"} {
		if err := s.MarkRead(context.Background(), ScanInfo{Login: bad}); err != nil {
			t.Errorf("MarkRead(%q) = %v", bad, err)
		}
	}
	if len(f.seen) != 0 {
		t.Errorf("%d requests were made for names that cannot be logins", len(f.seen))
	}
}

func TestWhatAReadReturnsIsWhatHeadAsksAbout(t *testing.T) {
	in := ScanInfo{ID: 7, Published: true, Revision: 1765440000000000, Login: "octocat",
		LastReadAt: time.Now().UTC()}
	if got := in.Head(); got.ID != 7 || !got.Published || got.Revision != in.Revision {
		t.Errorf("Head() = %+v, want the same answer Head asks the database for", got)
	}
	// When a page was last read, and what revision its account row is at,
	// are the store's business and nobody else's.
	blob, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"last_read", "revision", "Revision", "LastReadAt"} {
		if strings.Contains(string(blob), leak) {
			t.Errorf("a stored scan carries %q to whoever reads it: %s", leak, blob)
		}
	}
}

/* ----------------------------------------------------------- the step --- */

// TestTheNewStepIsAppliedAndTheOldOneIsNot. A step is never edited once it
// has run anywhere, so a correction is a new step and a database that has
// step 1 gets only what came after it.
func TestTheNewStepIsAppliedAndTheOldOneIsNot(t *testing.T) {
	f := newFakeDB(t)
	f.route(
		rule{has: "SELECT version FROM schema_migrations", body: someRows(map[string]any{"version": "1"})},
		rule{has: "pg_advisory_xact_lock", reply: func(body map[string]any) string {
			return applied(len(statements(body)))
		}},
	)
	s := f.store(madeUp)

	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	batches := f.sent("pg_advisory_xact_lock")
	if len(batches) != 1 {
		t.Fatalf("%d steps were applied, want only the one that was missing", len(batches))
	}
	whole := strings.Join(statements(batches[0]), "\n")
	if !strings.Contains(whole, "ADD COLUMN IF NOT EXISTS last_read_at timestamptz") {
		t.Errorf("the step did not add the column: %s", whole)
	}
	// Step 1's own statements must not be sent again to a database that has
	// them: a CREATE TABLE IF NOT EXISTS is harmless, a rewrite would not be.
	if strings.Contains(whole, "CREATE TABLE") || strings.Contains(whole, "CREATE EXTENSION") {
		t.Errorf("a step that was already applied was sent again: %s", whole)
	}
	// The column is added nullable and with no default, so the table is not
	// rewritten and no row is given a date nobody recorded.
	if strings.Contains(whole, "NOT NULL") || strings.Contains(whole, "DEFAULT") {
		t.Errorf("the new column would rewrite the table or invent a date: %s", whole)
	}
	// It is recorded as applied, in the same transaction.
	if !strings.Contains(whole, "INSERT INTO schema_migrations") {
		t.Errorf("the step was applied without being written down: %s", whole)
	}
	if !isBatch(batches[0]) {
		t.Error("the step was not sent as one transaction")
	}
}

func TestADatabaseThatIsCurrentIsNotMigrated(t *testing.T) {
	f := newFakeDB(t)
	rows := make([]map[string]any, 0, len(migrations))
	for _, m := range migrations {
		rows = append(rows, map[string]any{"version": strconv.Itoa(m.version)})
	}
	f.route(rule{has: "SELECT version FROM schema_migrations", body: someRows(rows...)})
	s := f.store(madeUp)

	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if n := len(f.sent("pg_advisory_xact_lock")); n != 0 {
		t.Errorf("%d steps were applied to a database that has them all", n)
	}
}
