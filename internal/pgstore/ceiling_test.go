package pgstore

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

/* ------------------------------------------------- how large it may grow --- */

func TestTheCeilingIsReadFromTheEnvironment(t *testing.T) {
	const mb = 1 << 20
	for _, c := range []struct {
		raw  string
		want int64
		why  string
	}{
		{"", DefaultMaxMB * mb, "unset is the default"},
		{"   ", DefaultMaxMB * mb, "blank is unset"},
		{"512", 512 * mb, "a number of megabytes"},
		{" 64 ", 64 * mb, "spaces around it are not part of it"},
		{"0", 0, "zero is no ceiling at all, for a database looked after elsewhere"},
		{"-1", DefaultMaxMB * mb, "a negative ceiling is not one"},
		{"512MB", DefaultMaxMB * mb, "a unit nobody parses is not a number"},
		{"1e6", DefaultMaxMB * mb, "nor is that"},
		{"99999999999999", DefaultMaxMB * mb, "past a petabyte it is a typing mistake"},
	} {
		if got := ceilingFrom(c.raw); got != c.want {
			t.Errorf("ceilingFrom(%q) = %d, want %d: %s", c.raw, got, c.want, c.why)
		}
	}
}

// TestTheDefaultCeilingFitsAThousandAccounts holds the arithmetic the default
// was chosen by (issue #47) against the number itself, so that changing one
// without the other shows up here.
func TestTheDefaultCeilingFitsAThousandAccounts(t *testing.T) {
	// Measured from a real run history: the largest full scan is 370,362
	// bytes stored, after gzip.
	const measured = 370362
	fits := (DefaultMaxMB << 20) / measured
	if fits < 1000 {
		t.Errorf("the default ceiling holds %d of the largest measured scans, want at least the thousand accounts issue #47 counts", fits)
	}
	// And it stays well under the gigabyte a small managed plan gives, with
	// room for the fifth that table, index and TOAST add on top.
	if whole := float64(DefaultMaxMB) * 1.2; whole > 700 {
		t.Errorf("%d MB of reports is about %.0f MB of database, which is not a safe share of a 1 GB plan", DefaultMaxMB, whole)
	}
}

// TestHowManyScansAreKeptFalls is the rule written out as a table, beside the
// one in keepFor's comment. Ten each is right for ten accounts and wrong for
// a thousand.
func TestHowManyScansAreKeptFalls(t *testing.T) {
	const ceiling = 100
	for _, c := range []struct {
		after int64
		want  int
		why   string
	}{
		{0, keepMost, "an empty store keeps the most it ever does"},
		{25, keepMost, "a quarter full is still roomy"},
		{26, 9, "just past the quarter it gives up one, and not several at once"},
		{50, 7, "half full"},
		{75, 4, "three quarters"},
		{90, 3, "nine tenths"},
		{100, keepLeast, "at the ceiling, the least that still shows change"},
		{101, 1, "past it, only the newest, so a refresh takes away at least as much as it adds"},
		{1 << 40, 1, "however far past it"},
	} {
		if got := keepFor(c.after, ceiling); got != c.want {
			t.Errorf("keepFor(%d of %d) = %d, want %d: %s", c.after, ceiling, got, c.want, c.why)
		}
	}
	// No ceiling is no giving up.
	if got := keepFor(1<<40, 0); got != keepMost {
		t.Errorf("with no ceiling keepFor = %d, want %d", got, keepMost)
	}
	// The newest is always kept, whatever the numbers are.
	for after := int64(0); after <= 200; after++ {
		if n := keepFor(after, ceiling); n < 1 || n > keepMost {
			t.Fatalf("keepFor(%d of %d) = %d, want between 1 and %d", after, ceiling, n, keepMost)
		}
	}
	// And it never rises as the store fills: history that was dropped cannot
	// be brought back.
	last := keepMost
	for after := int64(0); after <= 200; after++ {
		n := keepFor(after, ceiling)
		if n > last {
			t.Fatalf("keepFor rose from %d to %d at %d bytes of %d", last, n, after, ceiling)
		}
		last = n
	}
}

/* ------------------------------------------------- a write against it --- */

// roomRule answers the question Save asks before it writes.
func roomRule(held int64, kept bool) rule {
	keptText := "f"
	if kept {
		keptText = "t"
	}
	return rule{has: "EXISTS", reply: func(map[string]any) string {
		return someRows(map[string]any{"held": strconv.FormatInt(held, 10), "kept": keptText})
	}}
}

// trimLimit reads how many scans the write told the database to keep.
func trimLimit(t *testing.T, body map[string]any) int64 {
	t.Helper()
	params := paramsOf(body, 2)
	if len(params) != 2 {
		t.Fatalf("the trim was sent with %d parameters", len(params))
	}
	n, ok := params[1].(float64)
	if !ok {
		t.Fatalf("the trim limit is %T, want a number", params[1])
	}
	return int64(n)
}

func TestAStoreWithRoomKeepsTheMostItEverDoes(t *testing.T) {
	f := newFakeDB(t)
	f.route(roomRule(0, false), rule{has: "INSERT INTO profiles", body: saved("42", 0)})
	s := f.store(madeUp)
	s.ceiling = 1 << 30

	wrote, err := s.Save(context.Background(), aScan("octocat"))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if wrote.ID != 42 || wrote.Keeps != keepMost || wrote.Dropped != 0 {
		t.Errorf("wrote = %+v, want the id, %d kept and nothing dropped", wrote, keepMost)
	}
	writes := f.sent("INSERT INTO profiles")
	if len(writes) != 1 {
		t.Fatalf("%d writes, want one", len(writes))
	}
	if got := trimLimit(t, writes[0]); got != int64(keepMost) {
		t.Errorf("the trim kept %d, want %d", got, keepMost)
	}
	// The question that decided it reads no report: it is the sum of the
	// lengths, not of the values.
	asked := f.sent("EXISTS")
	if len(asked) != 1 {
		t.Fatalf("%d questions about room, want one", len(asked))
	}
	if q := statements(asked[0])[0]; strings.Contains(q, "encode(") {
		t.Errorf("the question about room reads reports: %s", q)
	}
}

func TestAHalfFullStoreKeepsFewerOfEach(t *testing.T) {
	f := newFakeDB(t)
	// Half of a megabyte ceiling, so the handful of bytes this small report
	// adds cannot move the answer.
	f.route(roomRule(500_000, true), rule{has: "INSERT INTO profiles", body: saved("43", 2)})
	s := f.store(madeUp)
	s.ceiling = 1_000_000

	wrote, err := s.Save(context.Background(), aScan("octocat"))
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if wrote.Keeps != 7 || wrote.Dropped != 2 {
		t.Errorf("wrote = %+v, want 7 kept and the 2 the database said it dropped", wrote)
	}
	if got := trimLimit(t, f.sent("INSERT INTO profiles")[0]); got != 7 {
		t.Errorf("the trim kept %d, want 7: a store half full keeps fewer of each account", got)
	}
}

// TestAFullStoreTakesNoNewAccount is the ceiling itself. Nothing is written
// and nothing is removed: what goes is a person's decision, never a side
// effect of somebody else's scan.
func TestAFullStoreTakesNoNewAccount(t *testing.T) {
	f := newFakeDB(t)
	f.route(roomRule(1_000, false))
	s := f.store(madeUp)
	s.ceiling = 1_000

	_, err := s.Save(context.Background(), aScan("octocat"))
	if !errors.Is(err, ErrFull) {
		t.Fatalf("Save into a full store = %v, want ErrFull", err)
	}
	var full *FullError
	if !errors.As(err, &full) {
		t.Fatalf("the refusal carries no numbers: %v", err)
	}
	if full.Held != 1_000 || full.Ceiling != 1_000 || full.Asked <= 0 {
		t.Errorf("the refusal says %+v", full)
	}
	if n := len(f.sent("INSERT INTO profiles")); n != 0 {
		t.Errorf("%d writes were made by a refused save", n)
	}
	if n := len(f.sent("DELETE")); n != 0 {
		t.Errorf("a refused save removed something")
	}
	// The words a person reads say what is full and how full, and nothing
	// about where the database is.
	for _, want := range []string{"full", "MB"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %s", want, err)
		}
	}
}

// TestAFullStoreStillRefreshesWhatItHas: an account already kept is written
// whatever the fill, because its new scan replaces its oldest and the total
// barely moves. Past the ceiling only the newest is kept, so the write takes
// away at least as much as it adds.
func TestAFullStoreStillRefreshesWhatItHas(t *testing.T) {
	f := newFakeDB(t)
	f.route(roomRule(2_000, true), rule{has: "INSERT INTO profiles", body: saved("44", 9)})
	s := f.store(madeUp)
	s.ceiling = 1_000

	wrote, err := s.Save(context.Background(), aScan("octocat"))
	if err != nil {
		t.Fatalf("Save of an account the store already keeps = %v, want it written", err)
	}
	if wrote.Keeps != 1 {
		t.Errorf("a store past its ceiling kept %d scans of the account, want only the newest", wrote.Keeps)
	}
	if got := trimLimit(t, f.sent("INSERT INTO profiles")[0]); got != 1 {
		t.Errorf("the trim kept %d, want 1", got)
	}
}

func TestAStoreWithNoCeilingAsksNothingBeforeWriting(t *testing.T) {
	f := newFakeDB(t)
	f.route(rule{has: "INSERT INTO profiles", body: saved("45", 0)})
	s := f.store(madeUp)
	s.ceiling = 0

	if _, err := s.Save(context.Background(), aScan("octocat")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if n := len(f.sent("EXISTS")); n != 0 {
		t.Errorf("a store with no ceiling asked %d times what it holds", n)
	}
}

// TestAStoreThatCannotSayWhatItHoldsDoesNotWriteBlind. A failure reading the
// size is the same failure the write would hit a moment later, and writing
// anyway would be the one case that passes the ceiling silently.
func TestAStoreThatCannotSayWhatItHoldsDoesNotWriteBlind(t *testing.T) {
	f := newFakeDB(t)
	f.route(rule{has: "EXISTS", status: http.StatusInternalServerError,
		body: `{"message":"the server is not well","code":"57P03"}`})
	s := f.store(madeUp)
	s.ceiling = 1 << 30

	if _, err := s.Save(context.Background(), aScan("octocat")); err == nil {
		t.Fatal("a save went ahead with no idea how full the store is")
	}
	if n := len(f.sent("INSERT INTO profiles")); n != 0 {
		t.Errorf("%d writes were made after the size could not be read", n)
	}
}

/* ------------------------------------------------ what would go first --- */

func TestWhatWouldGoFirst(t *testing.T) {
	day := func(d int) string {
		return time.Date(2026, 12, d, 8, 0, 0, 0, time.UTC).Format("2006-01-02 15:04:05.999999-07")
	}
	f := newFakeDB(t)
	f.route(rule{has: "FROM profiles p LEFT JOIN scans s", body: someRows(
		map[string]any{"login": "read-often", "published": "t", "updated_at": day(1), "last_read_at": day(11), "scans": "3", "bytes": "300"},
		map[string]any{"login": "read-long-ago", "published": "t", "updated_at": day(1), "last_read_at": day(2), "scans": "1", "bytes": "100"},
		map[string]any{"login": "quiet-and-old", "published": "f", "updated_at": day(1), "last_read_at": day(3), "scans": "2", "bytes": "200"},
		map[string]any{"login": "quiet-and-read", "published": "f", "updated_at": day(1), "last_read_at": day(9), "scans": "2", "bytes": "200"},
		// No read on record: its clock starts at its last write instead, so
		// it falls among the others by that date rather than ahead of all of
		// them.
		map[string]any{"login": "never-read", "published": "f", "updated_at": day(4), "last_read_at": nil, "scans": "1", "bytes": "100"},
	)})
	s := f.store(madeUp)

	got, err := s.Candidates(context.Background())
	if err != nil {
		t.Fatalf("Candidates: %v", err)
	}
	want := []string{"quiet-and-old", "never-read", "quiet-and-read", "read-long-ago", "read-often"}
	if len(got) != len(want) {
		t.Fatalf("%d candidates, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Login != want[i] {
			t.Errorf("candidate %d is %q, want %q (order: %v)", i, got[i].Login, want[i], logins(got))
		}
	}
	// Unpublished before published, whatever the dates say.
	for i, c := range got {
		if c.Published && i < 3 {
			t.Errorf("a published account is at %d, before an unpublished one", i)
		}
	}
	if got[0].Scans != 2 || got[0].Bytes != 200 {
		t.Errorf("a candidate says %d scans and %d bytes, want what removing it would take away", got[0].Scans, got[0].Bytes)
	}
	// An account with no read on record is not simply first: the stamp is
	// new, and a page written a minute ago has had no chance to be read.
	if got[1].Login != "never-read" || !got[1].LastReadAt.IsZero() {
		t.Errorf("the account with no read on record is %+v", got[1])
	}
	// The listing reads no report.
	if q := statements(f.sent("FROM profiles p LEFT JOIN scans s")[0])[0]; strings.Contains(q, "encode(") {
		t.Errorf("the listing of what would go first reads reports: %s", q)
	}
}

func logins(in []Candidate) []string {
	out := make([]string, 0, len(in))
	for _, c := range in {
		out = append(out, c.Login)
	}
	return out
}

func TestTwoAccountsThatLookTheSameComeBackInTheSameOrder(t *testing.T) {
	same := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	a := Candidate{Login: "beta", UpdatedAt: same, LastReadAt: same}
	b := Candidate{Login: "alpha", UpdatedAt: same, LastReadAt: same}
	if goesBefore(a, b) || !goesBefore(b, a) {
		t.Error("a tie is not settled by the login, so the order would wander between runs")
	}
}

func TestUsageSaysWhatIsHeldAgainstWhatItMay(t *testing.T) {
	f := newFakeDB(t)
	f.route(rule{has: "count(DISTINCT login)", body: someRows(
		map[string]any{"held": "1048576", "scans": "4", "accounts": "2"})})
	s := f.store(madeUp)
	s.ceiling = 4 << 20

	got, err := s.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if got.Bytes != 1<<20 || got.Scans != 4 || got.Accounts != 2 || got.Ceiling != 4<<20 {
		t.Errorf("usage = %+v", got)
	}
	if Megabytes(got.Bytes) != "1.0 MB" {
		t.Errorf("Megabytes(%d) = %q", got.Bytes, Megabytes(got.Bytes))
	}
}

/* ------------------------------------------------------ nothing leaks --- */

// TestNothingAboutTheCeilingCarriesTheCredential. Every one of these errors
// can reach a visitor or a log, and the transport writes the address it was
// asking into its own error text.
func TestNothingAboutTheCeilingCarriesTheCredential(t *testing.T) {
	const secret = "postgresql://db-user:hunter2@db-host.example.neon.tech/the-db"
	f := newFakeDB(t)
	f.answer = func(map[string]any) (int, string) {
		return http.StatusBadGateway,
			`{"message":"could not reach db-host.example.neon.tech using ` + secret + `","code":"08006"}`
	}
	s := f.store(secret)
	s.ceiling = 1 << 20
	ctx := context.Background()

	_, saveErr := s.Save(ctx, aScan("octocat"))
	_, usageErr := s.Usage(ctx)
	_, listErr := s.Candidates(ctx)
	_, headErr := s.Head(ctx, "octocat", 0)
	markErr := s.MarkRead(ctx, ScanInfo{Login: "octocat"})

	for _, err := range []error{saveErr, usageErr, listErr, headErr, markErr} {
		if err == nil {
			t.Fatal("a failure went unreported")
		}
		for _, part := range []string{secret, "hunter2", "db-user", "db-host", "neon.tech"} {
			if strings.Contains(err.Error(), part) || strings.Contains(Safe(err), part) {
				t.Errorf("an error carries %q: %s", part, err)
			}
		}
	}
	// And the refusal a full store gives, which is built here and not by the
	// database, says only numbers.
	full := &FullError{Held: 2, Ceiling: 1, Asked: 1}
	if strings.Contains(full.Error(), "example") || strings.Contains(full.Error(), "://") {
		t.Errorf("the full store refusal says something about a host: %s", full.Error())
	}
}
