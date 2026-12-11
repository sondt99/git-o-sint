package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/ghclient"
)

// The transport only ever sees the store through this interface. If a method
// drifted, the client would lose its cache at the one place that assigns it,
// far from here, so the fit is checked where the methods live.
var _ ghclient.Cache = (*Store)(nil)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// openAt opens a store and closes it when the test ends. The close is
// registered after t.TempDir by every caller, so it runs before the directory
// is removed.
func openAt(t *testing.T, path string) *Store {
	t.Helper()
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func openTemp(t *testing.T) *Store {
	t.Helper()
	return openAt(t, filepath.Join(t.TempDir(), "cache.db"))
}

// The store reads the wall clock directly (time.Now in PutCache, TouchCache,
// PurgeCache, StartRun, FinishRun and SaveProgress) and offers no seam for a
// test clock. Tests that need time to have passed therefore move the stored
// timestamp instead of waiting: the SQL under test still runs unchanged.

func setFetchedAt(t *testing.T, st *Store, url string, at time.Time) {
	t.Helper()
	res, err := st.db.Exec(`UPDATE http_cache SET fetched_at = ? WHERE url = ?`, at.Unix(), url)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("backdating %q touched %d rows, want 1", url, n)
	}
}

func setStartedAt(t *testing.T, st *Store, id, unix int64) {
	t.Helper()
	res, err := st.db.Exec(`UPDATE runs SET started_at = ? WHERE id = ?`, unix, id)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("moving the start of run %d touched %d rows, want 1", id, n)
	}
}

func count(t *testing.T, st *Store, table string) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mustPut(t *testing.T, st *Store, e *ghclient.CacheEntry) {
	t.Helper()
	if err := st.PutCache(e); err != nil {
		t.Fatalf("PutCache(%q): %v", e.URL, err)
	}
}

func mustGet(t *testing.T, st *Store, key string) *ghclient.CacheEntry {
	t.Helper()
	e, err := st.GetCache(key)
	if err != nil {
		t.Fatalf("GetCache(%q): %v", key, err)
	}
	return e
}

// wroteJustNow reports whether a timestamp the store produced falls between
// the moment a test noted before the call and the present. The store keeps
// whole seconds, so the lower bound is truncated the same way.
func wroteJustNow(got, before time.Time) bool {
	return got.Unix() >= before.Unix() && !got.After(time.Now())
}

// patterned returns n bytes that cover every byte value, so a body built from
// it has NUL bytes and sequences that are not valid UTF-8 at every scale.
func patterned(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31 + i>>8)
	}
	return b
}

// fakeReport stands in for model.Report: the store takes any value and keeps
// its JSON, so the shape does not matter, only that it comes back intact.
type fakeReport struct {
	Target string   `json:"target"`
	Note   string   `json:"note"`
	Items  []string `json:"items,omitempty"`
}

func finishedRun(t *testing.T, st *Store, target, note string) int64 {
	t.Helper()
	id, err := st.StartRun(target)
	if err != nil {
		t.Fatalf("StartRun(%q): %v", target, err)
	}
	if err := st.FinishRun(id, fakeReport{Target: target, Note: note}); err != nil {
		t.Fatalf("FinishRun(%d): %v", id, err)
	}
	return id
}

func noteOf(t *testing.T, blob []byte) string {
	t.Helper()
	var r fakeReport
	if err := json.Unmarshal(blob, &r); err != nil {
		t.Fatalf("stored report does not decode: %v (%q)", err, blob)
	}
	return r.Note
}

func idsOf(runs []RunInfo) []int64 {
	out := make([]int64, len(runs))
	for i, r := range runs {
		out[i] = r.ID
	}
	return out
}

func sameIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// HTTP cache
// ---------------------------------------------------------------------------

// A cached body is replayed to the caller as if GitHub had just sent it, so
// anything the store alters on the way through becomes wrong data with no
// error. Bodies are not always tidy JSON: a raw file fetch can be any bytes.
func TestCacheReturnsWhatWasPutByteForByte(t *testing.T) {
	st := openTemp(t)
	cases := []struct {
		name string
		e    ghclient.CacheEntry
	}{
		{"json", ghclient.CacheEntry{ETag: `"abc"`, LastMod: "Mon, 02 Jan 2006 15:04:05 GMT", Status: 200, Body: []byte(`{"login":"octocat"}`)}},
		// io.ReadAll hands the client a non nil empty slice for an empty body.
		{"empty body", ghclient.CacheEntry{ETag: `"empty"`, Status: 200, Body: []byte{}}},
		{"several megabytes", ghclient.CacheEntry{ETag: `"big"`, Status: 200, Body: patterned(5 << 20)}},
		{"not valid UTF-8", ghclient.CacheEntry{ETag: `"bin"`, Status: 200, Body: []byte{0xff, 0xfe, 0xc3, 0x28, 0x80, 0xe2, 0x82}}},
		{"NUL bytes", ghclient.CacheEntry{ETag: `"nul"`, Status: 200, Body: []byte("before\x00after\x00\x00")}},
		{"only a NUL", ghclient.CacheEntry{Status: 200, Body: []byte{0}}},
		{"every byte value", ghclient.CacheEntry{Status: 200, Body: patterned(256)}},
		{"weak validator", ghclient.CacheEntry{ETag: `W/"0815"`, Status: 200, Body: []byte("[]")}},
		// No ETag at all is common on the HTML surface. It must come back
		// empty, because the client only revalidates when it is non empty.
		{"no validators", ghclient.CacheEntry{Status: 200, Body: []byte("<html></html>")}},
		{"validators with quotes and unicode", ghclient.CacheEntry{ETag: `"it's \"quoted\" ✓"`, LastMod: "o'clock", Status: 203, Body: []byte("x")}},
		{"status zero", ghclient.CacheEntry{Status: 0, Body: []byte("x")}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := tc.e
			e.URL = fmt.Sprintf("https://api.github.com/case/%d", i)
			want := append([]byte(nil), e.Body...)
			// The store stamps the time itself. A caller's value, here one
			// from long ago, must not make a fresh entry look stale.
			e.FetchedAt = time.Unix(1, 0)

			before := time.Now()
			mustPut(t, st, &e)
			got := mustGet(t, st, e.URL)

			if got.URL != e.URL {
				t.Errorf("URL = %q, want %q", got.URL, e.URL)
			}
			if got.ETag != e.ETag {
				t.Errorf("ETag = %q, want %q", got.ETag, e.ETag)
			}
			if got.LastMod != e.LastMod {
				t.Errorf("LastMod = %q, want %q", got.LastMod, e.LastMod)
			}
			if got.Status != e.Status {
				t.Errorf("Status = %d, want %d", got.Status, e.Status)
			}
			if !bytes.Equal(got.Body, want) {
				t.Errorf("body changed in the store: got %d bytes, want %d (first difference at %d)",
					len(got.Body), len(want), firstDiff(got.Body, want))
			}
			if !wroteJustNow(got.FetchedAt, before) {
				t.Errorf("FetchedAt = %v, want the time of the put (about %v)", got.FetchedAt, before)
			}
		})
	}
}

func firstDiff(a, b []byte) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

// In Go a nil slice and an empty one are the same empty body, and the zero
// CacheEntry has the nil one. The client throws away the error from PutCache,
// so a store that refuses it leaves the response uncached with nothing to
// show for it. Today the client always passes what io.ReadAll returned, which
// is never nil, so this bites the next caller and not the current one.
func TestCacheAcceptsANilBodyAsEmpty(t *testing.T) {
	st := openTemp(t)
	if err := st.PutCache(&ghclient.CacheEntry{URL: "k", ETag: `"nil"`, Status: 200, Body: nil}); err != nil {
		t.Fatalf("PutCache with a nil body: %v", err)
	}
	got := mustGet(t, st, "k")
	if len(got.Body) != 0 || got.ETag != `"nil"` || got.Status != 200 {
		t.Errorf("got %+v, want an empty body with its validator", got)
	}
}

// The caller owns the slice it passed and the slice it got. If either were
// shared with the store, a collector trimming a body in place would rewrite
// what the next scan reads.
func TestCacheEntriesAreCopies(t *testing.T) {
	st := openTemp(t)
	body := []byte(`{"login":"octocat"}`)
	mustPut(t, st, &ghclient.CacheEntry{URL: "k", Status: 200, Body: body})
	for i := range body {
		body[i] = 'X'
	}
	first := mustGet(t, st, "k")
	for i := range first.Body {
		first.Body[i] = 'Y'
	}
	if got := mustGet(t, st, "k"); string(got.Body) != `{"login":"octocat"}` {
		t.Errorf("the stored body followed the caller's slice: %q", got.Body)
	}
}

// When GitHub answers 200 for a URL already cached, every field of the old
// entry is out of date. A leftover ETag in particular would be sent with the
// next request and could bring back a 304 for a body that is not the one
// stored.
func TestCachePutReplacesTheWholeEntry(t *testing.T) {
	st := openTemp(t)
	const key = "https://api.github.com/users/octocat"
	mustPut(t, st, &ghclient.CacheEntry{URL: key, ETag: `"v1"`, LastMod: "yesterday", Status: 200, Body: []byte("a much longer first body")})
	setFetchedAt(t, st, key, time.Now().Add(-48*time.Hour))

	before := time.Now()
	mustPut(t, st, &ghclient.CacheEntry{URL: key, Status: 203, Body: []byte("v2")})

	got := mustGet(t, st, key)
	if got.ETag != "" || got.LastMod != "" {
		t.Errorf("validators of the replaced entry survived: ETag %q, LastMod %q", got.ETag, got.LastMod)
	}
	if got.Status != 203 || string(got.Body) != "v2" {
		t.Errorf("got status %d body %q, want the second put", got.Status, got.Body)
	}
	if !wroteJustNow(got.FetchedAt, before) {
		t.Errorf("FetchedAt = %v, want the time of the second put", got.FetchedAt)
	}
	if n := count(t, st, "http_cache"); n != 1 {
		t.Errorf("replacing an entry left %d rows, want 1", n)
	}
}

// The key decides whose body a request gets. The client appends the media
// type to the URL for exactly this reason (the starred list has two shapes),
// so the store must not treat near identical keys as one: not by ignoring
// case, not by pattern, not by stopping at a NUL.
func TestCacheKeysAreExact(t *testing.T) {
	st := openTemp(t)
	const base = "https://api.github.com/users/octocat/starred?per_page=100&page=2"
	keys := []string{
		base,
		base + "#accept=" + ghclient.AcceptStar,
		base + "#accept=" + strings.ToUpper(ghclient.AcceptStar),
		"https://api.github.com/users/octocat/starred?page=2&per_page=100",
		"https://api.github.com/users/Octocat/starred?per_page=100&page=2",
		"HTTPS://API.GITHUB.COM/users/octocat/starred?per_page=100&page=2",
		"https://api.github.com/users/octocat/starred",
		"https://api.github.com/users/octocat/starred/",
		"https://api.github.com/users/octocat/starre_",
		"https://api.github.com/users/octocat/starre%",
		"https://api.github.com/users/octocat/%73tarred",
		base + " ",
		base + "\x00",
		base + "\x00tail",
		base + "'",
		base + `"; DROP TABLE http_cache; --`,
		"",
	}
	for i, k := range keys {
		mustPut(t, st, &ghclient.CacheEntry{URL: k, ETag: fmt.Sprintf(`"etag-%d"`, i), Status: 200 + i, Body: []byte(fmt.Sprintf("body of key %d", i))})
	}
	if n := count(t, st, "http_cache"); n != len(keys) {
		t.Fatalf("%d distinct keys became %d entries: some were merged", len(keys), n)
	}
	for i, k := range keys {
		got := mustGet(t, st, k)
		if want := fmt.Sprintf("body of key %d", i); string(got.Body) != want {
			t.Errorf("key %d (%q) returned %q, want %q", i, k, got.Body, want)
		}
		if want := fmt.Sprintf(`"etag-%d"`, i); got.ETag != want || got.Status != 200+i {
			t.Errorf("key %d (%q) returned ETag %q status %d, want %q and %d", i, k, got.ETag, got.Status, want, 200+i)
		}
		if got.URL != k {
			t.Errorf("key %d came back as %q, want %q", i, got.URL, k)
		}
	}
	for _, k := range []string{
		base + "#accept=application/vnd.github.raw+json",
		"https://api.github.com/users/octocat/starre",
		"https://api.github.com/users/octocat/starredX",
		base + "\x00other",
		"%",
		"_",
	} {
		if e, err := st.GetCache(k); !errors.Is(err, ErrMiss) {
			t.Errorf("GetCache(%q) = %+v, %v: a key that was never stored must miss", k, e, err)
		}
	}
}

// The client reads a miss as "any error" (if e, err := GetCache(k); err ==
// nil), so the only thing that must hold is: no entry, non nil error. ErrMiss
// is the documented value and is what lets other callers tell a miss from a
// broken database.
func TestCacheMissIsErrMiss(t *testing.T) {
	st := openTemp(t)
	e, err := st.GetCache("https://api.github.com/users/octocat")
	if !errors.Is(err, ErrMiss) || e != nil {
		t.Fatalf("empty store: GetCache = %+v, %v, want nil and ErrMiss", e, err)
	}
	mustPut(t, st, &ghclient.CacheEntry{URL: "https://api.github.com/users/a-friend", Status: 200, Body: []byte("{}")})
	e, err = st.GetCache("https://api.github.com/users/octocat")
	if !errors.Is(err, ErrMiss) || e != nil {
		t.Fatalf("store with another entry: GetCache = %+v, %v, want nil and ErrMiss", e, err)
	}
}

// The validator columns are nullable, and GetCache reads them through
// sql.NullString. A row with NULL there must read as "no validator", which
// the client turns into an unconditional request, and not as an error that
// hides a perfectly good body.
func TestCacheRowWithNullValidatorsIsReadable(t *testing.T) {
	st := openTemp(t)
	if _, err := st.db.Exec(`INSERT INTO http_cache (url, etag, last_mod, status, body, fetched_at) VALUES ('k', NULL, NULL, 200, x'6f6b', 1700000000)`); err != nil {
		t.Fatal(err)
	}
	got := mustGet(t, st, "k")
	if got.ETag != "" || got.LastMod != "" || string(got.Body) != "ok" || got.Status != 200 {
		t.Errorf("got %+v, want empty validators, status 200 and body ok", got)
	}
	if !got.FetchedAt.Equal(time.Unix(1700000000, 0)) {
		t.Errorf("FetchedAt = %v, want the stored second", got.FetchedAt)
	}
}

// A 304 means the stored body is still right, so the touch must change the
// fetch time and nothing else, and only for the key that was revalidated.
func TestTouchCacheRefreshesOnlyTheFetchTime(t *testing.T) {
	st := openTemp(t)
	const plain = "https://api.github.com/users/octocat/starred"
	const star = plain + "#accept=" + ghclient.AcceptStar
	old := time.Now().Add(-72 * time.Hour)
	mustPut(t, st, &ghclient.CacheEntry{URL: plain, ETag: `"p"`, LastMod: "lm-p", Status: 200, Body: []byte("plain\x00body")})
	mustPut(t, st, &ghclient.CacheEntry{URL: star, ETag: `"s"`, LastMod: "lm-s", Status: 203, Body: []byte("star body")})
	setFetchedAt(t, st, plain, old)
	setFetchedAt(t, st, star, old)

	before := time.Now()
	if err := st.TouchCache(star); err != nil {
		t.Fatalf("TouchCache: %v", err)
	}

	touched := mustGet(t, st, star)
	if !wroteJustNow(touched.FetchedAt, before) {
		t.Errorf("the touched entry still says it was fetched at %v", touched.FetchedAt)
	}
	if touched.ETag != `"s"` || touched.LastMod != "lm-s" || touched.Status != 203 || string(touched.Body) != "star body" {
		t.Errorf("touching changed more than the time: %+v", touched)
	}
	other := mustGet(t, st, plain)
	if other.FetchedAt.Unix() != old.Unix() {
		t.Errorf("touching %q also moved %q from %v to %v", star, plain, old, other.FetchedAt)
	}
	if other.ETag != `"p"` || other.LastMod != "lm-p" || other.Status != 200 || string(other.Body) != "plain\x00body" {
		t.Errorf("touching one key changed another: %+v", other)
	}
}

// A touch for a key that is not there must not invent an entry: a row with no
// body would be served as an empty answer on the next 304.
func TestTouchCacheOfAMissingKeyCreatesNothing(t *testing.T) {
	st := openTemp(t)
	if err := st.TouchCache("https://api.github.com/users/octocat"); err != nil {
		t.Fatalf("TouchCache of a missing key: %v", err)
	}
	if n := count(t, st, "http_cache"); n != 0 {
		t.Fatalf("touching a missing key left %d rows", n)
	}
	if _, err := st.GetCache("https://api.github.com/users/octocat"); !errors.Is(err, ErrMiss) {
		t.Errorf("GetCache after touching a missing key = %v, want ErrMiss", err)
	}
}

// `gosint cache purge -older-than 1h` prints the count PurgeCache returns, and
// the user trusts that number to say what is gone.
func TestPurgeCacheDropsOnlyWhatIsOlderAndCountsIt(t *testing.T) {
	st := openTemp(t)
	now := time.Now()
	ages := map[string]time.Duration{
		"three hours":   3 * time.Hour,
		"ninety minute": 90 * time.Minute,
		"ten minutes":   10 * time.Minute,
		"fresh":         0,
	}
	for k, age := range ages {
		mustPut(t, st, &ghclient.CacheEntry{URL: k, Status: 200, Body: []byte(k)})
		setFetchedAt(t, st, k, now.Add(-age))
	}

	n, err := st.PurgeCache(time.Hour)
	if err != nil {
		t.Fatalf("PurgeCache: %v", err)
	}
	if n != 2 {
		t.Errorf("PurgeCache(1h) reported %d, want 2", n)
	}
	for k, age := range ages {
		_, err := st.GetCache(k)
		gone := errors.Is(err, ErrMiss)
		if want := age > time.Hour; gone != want {
			t.Errorf("entry %q aged %v: gone = %v, want %v (err %v)", k, age, gone, want, err)
		}
	}

	// Purging again with the same age has nothing left to take.
	if n, err := st.PurgeCache(time.Hour); err != nil || n != 0 {
		t.Errorf("second PurgeCache(1h) = %d, %v, want 0", n, err)
	}
	// An age longer than anything stored removes nothing.
	if n, err := st.PurgeCache(1000 * time.Hour); err != nil || n != 0 {
		t.Errorf("PurgeCache(1000h) = %d, %v, want 0", n, err)
	}
	if got := count(t, st, "http_cache"); got != 2 {
		t.Errorf("%d entries left, want the 2 younger than an hour", got)
	}
}

// "Zero age drops all" is the documented meaning of the flag's default, and
// the count still has to be the real number: SQLite takes a shortcut for a
// DELETE with no WHERE, and a shortcut that reported 0 would print "purged 0".
func TestPurgeCacheZeroOrNegativeDropsEverything(t *testing.T) {
	for _, age := range []time.Duration{0, -time.Hour} {
		t.Run(age.String(), func(t *testing.T) {
			st := openTemp(t)
			for i := 0; i < 7; i++ {
				mustPut(t, st, &ghclient.CacheEntry{URL: fmt.Sprintf("k%d", i), Status: 200, Body: []byte("x")})
			}
			// One entry dated in the future, as a clock that was set back
			// leaves behind. "Everything" includes it.
			setFetchedAt(t, st, "k0", time.Now().Add(240*time.Hour))
			n, err := st.PurgeCache(age)
			if err != nil || n != 7 {
				t.Fatalf("PurgeCache(%v) = %d, %v, want 7", age, n, err)
			}
			if got := count(t, st, "http_cache"); got != 0 {
				t.Errorf("%d entries survived a full purge", got)
			}
			if n, err := st.PurgeCache(age); err != nil || n != 0 {
				t.Errorf("purging an empty cache = %d, %v, want 0", n, err)
			}
		})
	}
}

// The purge command is offered as a way to free the HTTP cache. The run
// history is what `gosint diff` compares and a checkpoint is a scan in
// progress: neither is a cached response and neither may go with it.
func TestPurgeCacheLeavesRunsAndCheckpoints(t *testing.T) {
	st := openTemp(t)
	id := finishedRun(t, st, "octocat", "kept")
	if err := st.SaveProgress("octocat", "checkpoint", "cursor"); err != nil {
		t.Fatal(err)
	}
	mustPut(t, st, &ghclient.CacheEntry{URL: "k", Status: 200, Body: []byte("x")})

	if n, err := st.PurgeCache(0); err != nil || n != 1 {
		t.Fatalf("PurgeCache(0) = %d, %v, want 1", n, err)
	}
	blob, err := st.LoadRun(id)
	if err != nil || noteOf(t, blob) != "kept" {
		t.Errorf("the run did not survive a cache purge: %q, %v", blob, err)
	}
	if cur, err := st.LoadProgress("octocat", "checkpoint"); err != nil || cur != "cursor" {
		t.Errorf("the checkpoint did not survive a cache purge: %q, %v", cur, err)
	}
}

// This is what the touch is for: an entry GitHub confirmed a minute ago is
// not "older than a day" just because its body was first fetched last week.
func TestPurgeCacheSparesAnEntryThatWasJustRevalidated(t *testing.T) {
	st := openTemp(t)
	for _, k := range []string{"revalidated", "forgotten"} {
		mustPut(t, st, &ghclient.CacheEntry{URL: k, ETag: `"e"`, Status: 200, Body: []byte(k)})
		setFetchedAt(t, st, k, time.Now().Add(-7*24*time.Hour))
	}
	if err := st.TouchCache("revalidated"); err != nil {
		t.Fatal(err)
	}
	if n, err := st.PurgeCache(24 * time.Hour); err != nil || n != 1 {
		t.Fatalf("PurgeCache(24h) = %d, %v, want only the entry that was not revalidated", n, err)
	}
	if got := mustGet(t, st, "revalidated"); string(got.Body) != "revalidated" {
		t.Errorf("the revalidated entry lost its body: %q", got.Body)
	}
}

// The store has no expiry and no size limit of its own: an entry stays until
// it is replaced or purged, whatever its age. That is safe only because the
// client revalidates every hit with the ETag, and it is why FetchedAt has to
// come back true: it is the one way a caller can see how old a body is.
func TestCacheEntriesDoNotExpireOnTheirOwn(t *testing.T) {
	st := openTemp(t)
	longAgo := time.Now().Add(-10 * 365 * 24 * time.Hour)
	mustPut(t, st, &ghclient.CacheEntry{URL: "k", ETag: `"e"`, Status: 200, Body: []byte("old but stored")})
	setFetchedAt(t, st, "k", longAgo)
	got := mustGet(t, st, "k")
	if string(got.Body) != "old but stored" || got.ETag != `"e"` {
		t.Errorf("a ten year old entry came back as %+v", got)
	}
	if got.FetchedAt.Unix() != longAgo.Unix() {
		t.Errorf("FetchedAt = %v, want the real age %v", got.FetchedAt, longAgo)
	}
}

// cannedGitHub answers like the starred endpoint: one URL, two shapes chosen
// by the Accept header. It uses the same ETag for both on purpose, the worst
// case for the cache: only the key keeps the two bodies apart.
type cannedGitHub struct {
	mu          sync.Mutex
	fresh       int
	notModified int
}

const cannedETag = `"same-for-both-shapes"`

func (g *cannedGitHub) RoundTrip(req *http.Request) (*http.Response, error) {
	body := `[{"shape":"plain"}]`
	if req.Header.Get("Accept") == ghclient.AcceptStar {
		body = `[{"shape":"with starred_at"}]`
	}
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: req}
	g.mu.Lock()
	defer g.mu.Unlock()
	if req.Header.Get("If-None-Match") == cannedETag {
		g.notModified++
		resp.StatusCode = http.StatusNotModified
		resp.Body = io.NopCloser(strings.NewReader(""))
		return resp, nil
	}
	g.fresh++
	resp.Header.Set("ETag", cannedETag)
	resp.Body = io.NopCloser(strings.NewReader(body))
	return resp, nil
}

// The real store behind the real client, across two processes. The second
// scan is the one that matters: every request is answered 304, so each body
// the caller sees comes out of SQLite, and a store that mixed up the two keys
// or altered a body would show here and nowhere in the HTTP log.
func TestRealStoreBehindTheClientAcrossTwoProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.db")
	gh := &cannedGitHub{}

	scan := func() (plain, star string) {
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		c := ghclient.New(ghclient.WithToken("t"), ghclient.WithStore(st))
		c.HTTP = &http.Client{Transport: gh}
		c.Lim.Sleep = func(context.Context, time.Duration) error { return nil }
		grab := func(accept string) string {
			var got string
			err := c.PaginateAccept(context.Background(), "/users/octocat/starred", accept, 1, func(page []byte) (bool, error) {
				got = string(page)
				return true, nil
			})
			if err != nil {
				t.Fatalf("fetch with accept %q: %v", accept, err)
			}
			return got
		}
		return grab(""), grab(ghclient.AcceptStar)
	}

	plain1, star1 := scan()
	plain2, star2 := scan()

	if gh.fresh != 2 || gh.notModified != 2 {
		t.Errorf("GitHub served %d full and %d not modified answers, want 2 and 2: the second scan should cost nothing", gh.fresh, gh.notModified)
	}
	if plain1 != `[{"shape":"plain"}]` || star1 != `[{"shape":"with starred_at"}]` {
		t.Fatalf("first scan got %q and %q", plain1, star1)
	}
	if plain2 != plain1 {
		t.Errorf("the default media type was served %q from the store, want %q", plain2, plain1)
	}
	if star2 != star1 {
		t.Errorf("the star media type was served %q from the store, want %q", star2, star1)
	}
}

// ---------------------------------------------------------------------------
// Run history
// ---------------------------------------------------------------------------

// `gosint diff` and `gosint show` decode what LoadRun returns. The contract is
// the JSON of the value given to FinishRun, nothing added and nothing lost,
// including text that looks like markup, SQL or a control character.
func TestFinishedRunLoadsExactlyWhatWasStored(t *testing.T) {
	st := openTemp(t)
	reports := map[string]fakeReport{
		"plain":   {Target: "octocat", Note: "a note"},
		"awkward": {Target: "octocat", Note: "<script>&\"'\\ \x00   ✓ '; DROP TABLE runs; --", Items: []string{"", " ", "%", "_", "\n"}},
		"large":   {Target: "octocat", Note: strings.Repeat("0123456789abcdef", 3<<16)}, // 3 MiB
	}
	for name, rep := range reports {
		t.Run(name, func(t *testing.T) {
			before := time.Now()
			id, err := st.StartRun(rep.Target)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.FinishRun(id, rep); err != nil {
				t.Fatalf("FinishRun: %v", err)
			}
			want, err := json.Marshal(rep)
			if err != nil {
				t.Fatal(err)
			}
			got, err := st.LoadRun(id)
			if err != nil {
				t.Fatalf("LoadRun: %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("LoadRun returned %d bytes that differ from the %d stored (first difference at %d)", len(got), len(want), firstDiff(got, want))
			}

			runs, err := st.ListRuns("", 1)
			if err != nil || len(runs) != 1 || runs[0].ID != id {
				t.Fatalf("the newest run is not the one just stored: %+v, %v", runs, err)
			}
			r := runs[0]
			if !r.Complete {
				t.Error("a finished run is listed as incomplete")
			}
			if !wroteJustNow(r.StartedAt, before) || !wroteJustNow(r.FinishedAt, before) || r.FinishedAt.Before(r.StartedAt) {
				t.Errorf("times do not describe this run: started %v, finished %v", r.StartedAt, r.FinishedAt)
			}
			if r.Target != rep.Target {
				t.Errorf("Target = %q, want %q", r.Target, rep.Target)
			}
		})
	}
}

// A scan that was interrupted leaves a row with no report. It has to show as
// incomplete, because every reader of the history (diff, the web list) picks
// its runs by that flag.
func TestUnfinishedRunIsListedAsIncomplete(t *testing.T) {
	st := openTemp(t)
	before := time.Now()
	id, err := st.StartRun("octocat")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := st.ListRuns("octocat", 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("ListRuns = %+v, %v", runs, err)
	}
	r := runs[0]
	if r.ID != id || r.Target != "octocat" {
		t.Errorf("listed %+v, want run %d of octocat", r, id)
	}
	if r.Complete {
		t.Error("a run that never finished is listed as complete")
	}
	if !r.FinishedAt.IsZero() {
		t.Errorf("FinishedAt = %v for a run that never finished, want the zero time", r.FinishedAt)
	}
	if !wroteJustNow(r.StartedAt, before) {
		t.Errorf("StartedAt = %v, want about %v", r.StartedAt, before)
	}
}

// Whatever LoadRun says about a run with no report, it must never hand back
// bytes: there is no report, and another run's would be worse than none.
func TestLoadRunOfAnUnfinishedRunReturnsNoReport(t *testing.T) {
	st := openTemp(t)
	finishedRun(t, st, "octocat", "someone else's report")
	id, err := st.StartRun("octocat")
	if err != nil {
		t.Fatal(err)
	}
	finishedRun(t, st, "octocat", "another report")
	if blob, _ := st.LoadRun(id); len(blob) != 0 {
		t.Errorf("LoadRun of an unfinished run returned %q", blob)
	}
}

// A caller that asks for an unfinished run has to be told so. `gosint show 7`
// and history.Load pass the result straight to the JSON decoder, and with no
// error here the user reads "unexpected end of JSON input", or "a report this
// version of gosint cannot read", about a scan that was simply interrupted.
func TestLoadRunOfAnUnfinishedRunFailsAndSaysWhy(t *testing.T) {
	st := openTemp(t)
	id, err := st.StartRun("octocat")
	if err != nil {
		t.Fatal(err)
	}
	blob, err := st.LoadRun(id)
	if err == nil {
		t.Fatalf("LoadRun of an unfinished run returned %q and no error", blob)
	}
	_, missing := st.LoadRun(id + 1000)
	if missing == nil {
		t.Fatal("LoadRun of a run that does not exist returned no error")
	}
	// The two cases call for different advice (scan again, or check the id),
	// so the errors must not read the same.
	if strings.Contains(err.Error(), "not found") {
		t.Errorf("an unfinished run is reported like a missing one: %v", err)
	}
}

func TestLoadRunOfAMissingRunIsAnError(t *testing.T) {
	st := openTemp(t)
	finishedRun(t, st, "octocat", "the only run")
	for _, id := range []int64{0, -1, 2, 1 << 62} {
		blob, err := st.LoadRun(id)
		if err == nil || blob != nil {
			t.Errorf("LoadRun(%d) = %q, %v, want an error and no report", id, blob, err)
			continue
		}
		if !strings.Contains(err.Error(), fmt.Sprint(id)) {
			t.Errorf("the error for run %d does not name it: %v", id, err)
		}
	}
}

// A report that cannot be encoded must not mark the run complete: a complete
// run with no usable report is the one state every reader would trip over.
func TestFinishRunThatCannotEncodeLeavesTheRunUnfinished(t *testing.T) {
	st := openTemp(t)
	id, err := st.StartRun("octocat")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishRun(id, map[string]any{"bad": make(chan int)}); err == nil {
		t.Fatal("FinishRun accepted a value that has no JSON form")
	}
	runs, err := st.ListRuns("octocat", 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("ListRuns = %+v, %v", runs, err)
	}
	if runs[0].Complete {
		t.Error("the run is listed as complete although its report was never stored")
	}
}

// Each run's report is filed against its own id. A FinishRun that reached any
// other row would overwrite a finished scan with a different account's data.
func TestFinishRunWritesOnlyItsOwnRun(t *testing.T) {
	st := openTemp(t)
	first := finishedRun(t, st, "octocat", "first")
	pending, err := st.StartRun("octocat")
	if err != nil {
		t.Fatal(err)
	}
	third := finishedRun(t, st, "a-friend", "third")

	if err := st.FinishRun(pending, fakeReport{Target: "octocat", Note: "second"}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]string{first: "first", pending: "second", third: "third"} {
		blob, err := st.LoadRun(id)
		if err != nil {
			t.Fatalf("LoadRun(%d): %v", id, err)
		}
		if got := noteOf(t, blob); got != want {
			t.Errorf("run %d holds the report %q, want %q", id, got, want)
		}
	}
}

// The runner reports "could not persist run" only when FinishRun returns an
// error. An id that matches no row stores nothing, so it has to be an error:
// otherwise a report is lost and the scan says it was saved.
func TestFinishRunForAnUnknownRunIsAnError(t *testing.T) {
	st := openTemp(t)
	if err := st.FinishRun(4242, fakeReport{Target: "octocat", Note: "lost"}); err == nil {
		t.Errorf("FinishRun for a run that does not exist returned no error, and %d runs are stored", count(t, st, "runs"))
	}
}

func TestLatestRunReturnsTheNewestFinishedRun(t *testing.T) {
	st := openTemp(t)
	// Ids and start times are deliberately out of step: "newest" is about
	// when the scan started, the way the listing orders them.
	oldest := finishedRun(t, st, "octocat", "oldest")
	newest := finishedRun(t, st, "octocat", "newest")
	middle := finishedRun(t, st, "octocat", "middle")
	other := finishedRun(t, st, "a-friend", "another account")
	setStartedAt(t, st, oldest, 1000)
	setStartedAt(t, st, newest, 3000)
	setStartedAt(t, st, middle, 2000)
	setStartedAt(t, st, other, 9000)

	blob, err := st.LatestRun("octocat")
	if err != nil {
		t.Fatalf("LatestRun: %v", err)
	}
	if got := noteOf(t, blob); got != "newest" {
		t.Errorf("LatestRun returned the %q report, want the newest", got)
	}
}

// `gosint show octocat` right after an interrupted scan must show the last
// scan that finished, not fail and not return an empty report.
func TestLatestRunIgnoresUnfinishedRuns(t *testing.T) {
	st := openTemp(t)
	done := finishedRun(t, st, "octocat", "finished")
	setStartedAt(t, st, done, 1000)
	for i := int64(0); i < 3; i++ {
		id, err := st.StartRun("octocat")
		if err != nil {
			t.Fatal(err)
		}
		setStartedAt(t, st, id, 2000+i)
	}
	blob, err := st.LatestRun("octocat")
	if err != nil {
		t.Fatalf("LatestRun: %v", err)
	}
	if got := noteOf(t, blob); got != "finished" {
		t.Errorf("LatestRun returned %q, want the one finished run", blob)
	}
}

func TestLatestRunWithNothingFinishedIsAnError(t *testing.T) {
	st := openTemp(t)
	finishedRun(t, st, "a-friend", "another account")
	if _, err := st.StartRun("octocat"); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"octocat", "nobody", "", "%", "a-frien_"} {
		blob, err := st.LatestRun(target)
		if err == nil || blob != nil {
			t.Errorf("LatestRun(%q) = %q, %v, want an error: that target has no finished run", target, blob, err)
		}
	}
}

// ListRuns matches the target without regard to case, for the reason its
// comment gives: GitHub logins ignore case and a run is filed under whatever
// was typed. `gosint show Octocat` goes through LatestRun, so it has to agree,
// or the run that `gosint runs Octocat` lists cannot be shown by name.
func TestLatestRunIgnoresLetterCaseLikeListRuns(t *testing.T) {
	st := openTemp(t)
	older := finishedRun(t, st, "OctoCat", "typed with capitals")
	newer := finishedRun(t, st, "octocat", "typed in lower case")
	setStartedAt(t, st, older, 1000)
	setStartedAt(t, st, newer, 2000)

	for _, typed := range []string{"octocat", "OctoCat", "OCTOCAT"} {
		listed, err := st.ListRuns(typed, 10)
		if err != nil || len(listed) != 2 {
			t.Fatalf("ListRuns(%q) = %+v, %v, want both runs", typed, listed, err)
		}
		blob, err := st.LatestRun(typed)
		if err != nil {
			t.Errorf("LatestRun(%q): %v, although ListRuns(%q) finds %d finished runs", typed, err, typed, len(listed))
			continue
		}
		if got := noteOf(t, blob); got != "typed in lower case" {
			t.Errorf("LatestRun(%q) returned the %q report, want the newest of the account whatever its spelling", typed, got)
		}
	}
}

// Start times are whole seconds. The listing breaks a tie with the id, and
// says why in its comment. LatestRun has to break it the same way, or two
// scans in one second make `show` print the older of the two.
func TestLatestRunBreaksATieWithTheID(t *testing.T) {
	st := openTemp(t)
	first := finishedRun(t, st, "octocat", "first")
	second := finishedRun(t, st, "octocat", "second")
	setStartedAt(t, st, first, 5000)
	setStartedAt(t, st, second, 5000)

	listed, err := st.ListRuns("octocat", 1)
	if err != nil || len(listed) != 1 || listed[0].ID != second {
		t.Fatalf("ListRuns puts %+v first (err %v), want run %d", listed, err, second)
	}
	blob, err := st.LatestRun("octocat")
	if err != nil {
		t.Fatal(err)
	}
	if got := noteOf(t, blob); got != "second" {
		t.Errorf("LatestRun returned the %q report for two runs in the same second, want the one ListRuns lists first", got)
	}
}

// Run ids are how a diff names its two sides and how a report refers to the
// scan before it. An id that came back for a different scan would make an old
// reference point at the wrong report, so ids must never be reused, not even
// after the newest run is deleted and the database reopened.
func TestRunIDsOnlyEverGrow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.db")
	st := openAt(t, path)
	var last int64
	for i := 0; i < 20; i++ {
		id, err := st.StartRun([]string{"octocat", "a-friend", "acme-corp"}[i%3])
		if err != nil {
			t.Fatal(err)
		}
		if id <= last {
			t.Fatalf("StartRun returned id %d after %d", id, last)
		}
		last = id
	}
	// The store has no delete of its own, but a user pruning the file by
	// hand must not cause an id to be handed out twice.
	if _, err := st.db.Exec(`DELETE FROM runs WHERE id >= ?`, last-4); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = openAt(t, path)
	id, err := st.StartRun("octocat")
	if err != nil {
		t.Fatal(err)
	}
	if id <= last {
		t.Errorf("after deleting the newest runs, StartRun reused id %d (the highest ever given was %d)", id, last)
	}
}

func TestListRunsIsNewestFirstWithTheIDBreakingTies(t *testing.T) {
	st := openTemp(t)
	// id: target, start. Spellings are mixed so the filtered listing goes
	// through the same ordering as the full one.
	rows := []struct {
		target string
		start  int64
	}{
		{"octocat", 300},  // 1
		{"OctoCat", 100},  // 2
		{"a-friend", 300}, // 3
		{"OCTOCAT", 300},  // 4
		{"octocat", 200},  // 5
	}
	for _, row := range rows {
		id, err := st.StartRun(row.target)
		if err != nil {
			t.Fatal(err)
		}
		setStartedAt(t, st, id, row.start)
	}

	all, err := st.ListRuns("", 100)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{4, 3, 1, 5, 2}; !sameIDs(idsOf(all), want) {
		t.Errorf("ListRuns(\"\") order = %v, want %v", idsOf(all), want)
	}
	if !all[0].StartedAt.Equal(time.Unix(300, 0)) {
		t.Errorf("StartedAt = %v, want the stored second", all[0].StartedAt)
	}
	whole, err := st.AllRuns()
	if err != nil {
		t.Fatal(err)
	}
	if !sameIDs(idsOf(whole), idsOf(all)) {
		t.Errorf("AllRuns order = %v, ListRuns order = %v: they must agree", idsOf(whole), idsOf(all))
	}

	mine, err := st.ListRuns("octoCAT", 100)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{4, 1, 5, 2}; !sameIDs(idsOf(mine), want) {
		t.Errorf("ListRuns(octoCAT) order = %v, want %v", idsOf(mine), want)
	}
	// The spelling each run was filed under is kept, not folded: it is what
	// the user typed and what the listing shows them.
	if mine[0].Target != "OCTOCAT" || mine[3].Target != "OctoCat" {
		t.Errorf("targets were rewritten: %q and %q", mine[0].Target, mine[3].Target)
	}

	// A limit keeps the newest and cuts the oldest, never the other way.
	top, err := st.ListRuns("octocat", 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{4, 1}; !sameIDs(idsOf(top), want) {
		t.Errorf("ListRuns(octocat, 2) = %v, want the two newest %v", idsOf(top), want)
	}
}

func TestListRunsLimits(t *testing.T) {
	st := openTemp(t)
	if runs, err := st.ListRuns("", 10); err != nil || len(runs) != 0 {
		t.Fatalf("an empty store lists %+v, %v", runs, err)
	}
	if runs, err := st.AllRuns(); err != nil || len(runs) != 0 {
		t.Fatalf("an empty store has %+v, %v", runs, err)
	}
	for i := 0; i < 25; i++ {
		if _, err := st.StartRun("octocat"); err != nil {
			t.Fatal(err)
		}
	}
	for limit, want := range map[int]int{1: 1, 3: 3, 25: 25, 1000: 25, 0: 20, -1: 20, -1000: 20} {
		for _, target := range []string{"", "octocat"} {
			runs, err := st.ListRuns(target, limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(runs) != want {
				t.Errorf("ListRuns(%q, %d) returned %d runs, want %d", target, limit, len(runs), want)
			}
			if len(runs) > 0 && runs[0].ID != 25 {
				t.Errorf("ListRuns(%q, %d) starts at run %d, want the newest (25)", target, limit, runs[0].ID)
			}
		}
	}
	if runs, err := st.ListRuns("nobody", 10); err != nil || len(runs) != 0 {
		t.Errorf("an account never scanned lists %+v, %v", runs, err)
	}
}

// awkwardTargets are names no GitHub login can have, which is the point: the
// web UI passes its query string here unchecked, and the store must treat
// whatever arrives as a plain value. A quote must not end the statement, and
// a percent sign or underscore must not act as a pattern.
var awkwardTargets = []string{
	"octocat",
	"octo",
	"o'cat",
	`o"cat`,
	"octo%",
	"octo_at",
	"%",
	"_",
	`x'; DROP TABLE runs; --`,
	"octocat' OR '1'='1",
	`back\slash`,
	"octocat ",
	"oct ocat",
}

func TestRunTargetsAreStoredAndMatchedLiterally(t *testing.T) {
	st := openTemp(t)
	ids := make(map[string]int64)
	for i, target := range awkwardTargets {
		ids[target] = finishedRun(t, st, target, fmt.Sprintf("report %d", i))
	}
	if n := count(t, st, "runs"); n != len(awkwardTargets) {
		t.Fatalf("%d runs stored, want %d", n, len(awkwardTargets))
	}
	for i, target := range awkwardTargets {
		runs, err := st.ListRuns(target, 100)
		if err != nil {
			t.Errorf("ListRuns(%q): %v", target, err)
			continue
		}
		if len(runs) != 1 || runs[0].ID != ids[target] || runs[0].Target != target {
			t.Errorf("ListRuns(%q) = %+v, want exactly run %d filed under that name", target, runs, ids[target])
		}
		blob, err := st.LatestRun(target)
		if err != nil {
			t.Errorf("LatestRun(%q): %v", target, err)
			continue
		}
		if got, want := noteOf(t, blob), fmt.Sprintf("report %d", i); got != want {
			t.Errorf("LatestRun(%q) returned %q, want %q", target, got, want)
		}
	}
}

// A NUL cannot arrive from a command line, but it can from the web UI
// (?target=a%00b). The bytes after it are part of the name like any others.
func TestRunTargetWithANULIsStoredWhole(t *testing.T) {
	st := openTemp(t)
	const target = "octo\x00cat"
	id := finishedRun(t, st, target, "the NUL run")
	finishedRun(t, st, "octo", "the name up to the NUL")

	all, err := st.AllRuns()
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	for _, r := range all {
		if r.ID == id {
			stored = r.Target
		}
	}
	if stored != target {
		t.Errorf("the target came back as %q, want %q", stored, target)
	}
	blob, err := st.LatestRun(target)
	if err != nil {
		t.Fatalf("LatestRun: %v", err)
	}
	if got := noteOf(t, blob); got != "the NUL run" {
		t.Errorf("LatestRun returned %q, want the run filed under the whole name", got)
	}
	runs, err := st.ListRuns("octo", 10)
	if err != nil || len(runs) != 1 || runs[0].Target != "octo" {
		t.Errorf("ListRuns(octo) = %+v, %v: the name up to the NUL must not match the longer one", runs, err)
	}
}

// Two targets that differ only after a NUL are different targets. SQLite's
// NOCASE comparison stops reading at a NUL, which is how they come to match.
func TestListRunsTellsApartTargetsThatDifferAfterANUL(t *testing.T) {
	st := openTemp(t)
	cat := finishedRun(t, st, "octo\x00cat", "cat")
	finishedRun(t, st, "octo\x00dog", "dog")
	runs, err := st.ListRuns("octo\x00cat", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].ID != cat {
		t.Errorf("ListRuns(%q) = %+v, want only run %d", "octo\x00cat", runs, cat)
	}
}

// The web UI serves the listing as JSON and its script reads these names.
func TestRunInfoJSONFieldNames(t *testing.T) {
	blob, err := json.Marshal(RunInfo{ID: 7, Target: "octocat", Kind: KindScan, StartedAt: time.Unix(100, 0).UTC(), FinishedAt: time.Unix(200, 0).UTC(), Complete: true})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"id":7,"target":"octocat","kind":"scan","started_at":"1970-01-01T00:01:40Z","finished_at":"1970-01-01T00:03:20Z","complete":true}`
	if string(blob) != want {
		t.Errorf("RunInfo encodes as\n%s\nwant\n%s", blob, want)
	}
}

// ---------------------------------------------------------------------------
// Progress (checkpoints)
// ---------------------------------------------------------------------------

func TestProgressSaveLoadClear(t *testing.T) {
	st := openTemp(t)
	if err := st.SaveProgress("octocat", "checkpoint", `{"version":1}`); err != nil {
		t.Fatalf("SaveProgress: %v", err)
	}
	got, err := st.LoadProgress("octocat", "checkpoint")
	if err != nil || got != `{"version":1}` {
		t.Fatalf("LoadProgress = %q, %v", got, err)
	}
	if err := st.ClearProgress("octocat"); err != nil {
		t.Fatalf("ClearProgress: %v", err)
	}
	got, err = st.LoadProgress("octocat", "checkpoint")
	if err != nil || got != "" {
		t.Errorf("after ClearProgress, LoadProgress = %q, %v, want nothing", got, err)
	}
	// Clearing what is not there is the normal end of every finished scan.
	if err := st.ClearProgress("octocat"); err != nil {
		t.Errorf("ClearProgress with nothing saved: %v", err)
	}
}

// The scan code reads "" with a nil error as "no saved scan, start from the
// beginning", and any error as "the store could not be read", which it puts
// in the report. Nothing saved must therefore be the first and not the second.
func TestProgressLoadOfNothingIsEmptyAndNotAnError(t *testing.T) {
	st := openTemp(t)
	for _, key := range [][2]string{{"octocat", "checkpoint"}, {"", ""}, {"%", "%"}, {"_", "_"}} {
		got, err := st.LoadProgress(key[0], key[1])
		if err != nil || got != "" {
			t.Errorf("LoadProgress(%q, %q) on an empty store = %q, %v, want \"\" and nil", key[0], key[1], got, err)
		}
	}
	if err := st.SaveProgress("octocat", "checkpoint", "saved"); err != nil {
		t.Fatal(err)
	}
	for _, key := range [][2]string{{"octocat", "other"}, {"a-friend", "checkpoint"}, {"octoca_", "checkpoint"}, {"%", "checkpoint"}} {
		got, err := st.LoadProgress(key[0], key[1])
		if err != nil || got != "" {
			t.Errorf("LoadProgress(%q, %q) = %q, %v, want \"\" and nil", key[0], key[1], got, err)
		}
	}
}

// A checkpoint is rewritten after every collector. The newest must win, and
// the old one must be gone, not kept as a second row that a load could pick.
func TestProgressSaveReplacesThePreviousOne(t *testing.T) {
	st := openTemp(t)
	for _, cursor := range []string{"after profile", "after a much longer step: repos", "c"} {
		if err := st.SaveProgress("octocat", "checkpoint", cursor); err != nil {
			t.Fatal(err)
		}
		got, err := st.LoadProgress("octocat", "checkpoint")
		if err != nil || got != cursor {
			t.Fatalf("LoadProgress = %q, %v, want the cursor just saved %q", got, err, cursor)
		}
	}
	if n := count(t, st, "progress"); n != 1 {
		t.Errorf("three saves for one key left %d rows, want 1", n)
	}
	var stamped int64
	if err := st.db.QueryRow(`SELECT updated_at FROM progress`).Scan(&stamped); err != nil {
		t.Fatal(err)
	}
	if !wroteJustNow(time.Unix(stamped, 0), time.Now().Add(-time.Minute)) {
		t.Errorf("updated_at = %d, want the time of the last save", stamped)
	}
}

// A checkpoint holds a whole report. Loading the one saved for a different
// account, or for a different slot, would graft one scan onto another.
func TestProgressKeysDoNotCollide(t *testing.T) {
	st := openTemp(t)
	keys := [][2]string{
		{"octocat", "checkpoint"},
		{"octocat", "repos"},
		{"octocat", ""},
		{"a-friend", "checkpoint"},
		{"Octocat", "checkpoint"},
		{"octo", "catcheckpoint"},
		{"octocatcheckpoint", ""},
		{"", "octocatcheckpoint"},
		{"octo%", "checkpoint"},
		{"octo_at", "checkpoint"},
		{"octocat", "check%"},
		{"octocat", "checkpoin_"},
		{"octocat\x00", "checkpoint"},
		{"octocat\x00x", "checkpoint"},
		{"octocat", "checkpoint\x00"},
		{"o'cat", "check'point"},
		{`x'; DROP TABLE progress; --`, "checkpoint"},
	}
	cursor := func(i int) string { return fmt.Sprintf("cursor %d", i) }
	for i, k := range keys {
		if err := st.SaveProgress(k[0], k[1], cursor(i)); err != nil {
			t.Fatalf("SaveProgress(%q, %q): %v", k[0], k[1], err)
		}
	}
	if n := count(t, st, "progress"); n != len(keys) {
		t.Fatalf("%d distinct keys became %d rows: some were merged", len(keys), n)
	}
	for i, k := range keys {
		got, err := st.LoadProgress(k[0], k[1])
		if err != nil || got != cursor(i) {
			t.Errorf("LoadProgress(%q, %q) = %q, %v, want %q", k[0], k[1], got, err, cursor(i))
		}
	}

	// Clearing one target removes every slot of that target and of no other,
	// however alike the names are.
	if err := st.ClearProgress("octocat"); err != nil {
		t.Fatal(err)
	}
	for i, k := range keys {
		got, err := st.LoadProgress(k[0], k[1])
		if err != nil {
			t.Fatalf("LoadProgress(%q, %q): %v", k[0], k[1], err)
		}
		want := cursor(i)
		if k[0] == "octocat" {
			want = ""
		}
		if got != want {
			t.Errorf("after ClearProgress(octocat), LoadProgress(%q, %q) = %q, want %q", k[0], k[1], got, want)
		}
	}
}

// The store keeps progress under the exact target it is given. The scan code
// knows this and lower cases the target before every call (resume.go says:
// "GitHub logins are case insensitive and the store's keys are not"). If the
// store ever started folding, or the scan code stopped, a scan of "Octocat"
// could not be resumed as "octocat": this pins the store's half.
func TestProgressTargetIsNotCaseFolded(t *testing.T) {
	st := openTemp(t)
	// What the checkpointer does with a scan typed as "OctoCat".
	folded := strings.ToLower("OctoCat")
	if err := st.SaveProgress(folded, "checkpoint", "saved"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.LoadProgress(strings.ToLower("OCTOCAT"), "checkpoint"); got != "saved" {
		t.Errorf("a target folded by the caller was not found: %q", got)
	}
	for _, typed := range []string{"OctoCat", "OCTOCAT"} {
		if got, err := st.LoadProgress(typed, "checkpoint"); err != nil || got != "" {
			t.Errorf("LoadProgress(%q) = %q, %v: the store matched another spelling, so the folding in the scan code is no longer what keeps resume working", typed, got, err)
		}
		if err := st.ClearProgress(typed); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := st.LoadProgress(folded, "checkpoint"); got != "saved" {
		t.Errorf("clearing another spelling removed the checkpoint: %q", got)
	}
	// The slot name is exact as well.
	if got, _ := st.LoadProgress(folded, "CHECKPOINT"); got != "" {
		t.Errorf("the collector name was matched without regard to case: %q", got)
	}
}

// The cursor is a JSON document holding a whole report, so it is large and
// carries whatever text GitHub returned. It must come back unchanged.
func TestProgressCursorRoundTrips(t *testing.T) {
	st := openTemp(t)
	cursors := map[string]string{
		"json":         `{"version":1,"plan":"abc","done":["profile"],"report":{"target":"octocat"}}`,
		"quotes":       `'; DROP TABLE progress; -- " \ %s %d`,
		"unicode":      "café   ✓ \U0001F600",
		"NUL":          "before\x00after",
		"not UTF-8":    "\xff\xfe\xc3\x28",
		"several MiB":  strings.Repeat(`{"k":"0123456789"},`, 4<<20/19),
		"whitespace":   " \t\n ",
		"single space": " ",
	}
	for name, cursor := range cursors {
		t.Run(name, func(t *testing.T) {
			if err := st.SaveProgress("octocat", name, cursor); err != nil {
				t.Fatalf("SaveProgress: %v", err)
			}
			got, err := st.LoadProgress("octocat", name)
			if err != nil {
				t.Fatalf("LoadProgress: %v", err)
			}
			if got != cursor {
				t.Errorf("the cursor changed in the store: %d bytes in, %d bytes out (first difference at %d)",
					len(cursor), len(got), firstDiff([]byte(got), []byte(cursor)))
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Opening and closing
// ---------------------------------------------------------------------------

func TestOpenCreatesTheSchemaAndMissingDirectories(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "b", "cache.db")
	st := openAt(t, path)
	if st.Path() != path {
		t.Errorf("Path() = %q, want %q", st.Path(), path)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Open did not create the database file: %v", err)
	}
	for _, table := range []string{"http_cache", "runs", "progress"} {
		if n := count(t, st, table); n != 0 {
			t.Errorf("a new store has %d rows in %s", n, table)
		}
	}
	// The directory holds reports about people. Nobody else on the machine
	// has any business reading it.
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("the cache directory was created with mode %o, want no access for group or others", perm)
	}
}

// Everything the store is for (ETag reuse, resume, diff) happens in a later
// process than the one that wrote the data.
func TestReopenKeepsEverything(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	body := patterned(70000)
	mustPut(t, st, &ghclient.CacheEntry{URL: "k", ETag: `"e"`, LastMod: "lm", Status: 200, Body: body})
	done := finishedRun(t, st, "octocat", "kept")
	pending, err := st.StartRun("OctoCat")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveProgress("octocat", "checkpoint", "cursor"); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Twice, because the second open is the first one that runs the schema
	// against tables written by an earlier open.
	for round := 1; round <= 2; round++ {
		st, err = Open(path)
		if err != nil {
			t.Fatalf("reopen %d: %v", round, err)
		}
		got := mustGet(t, st, "k")
		if got.ETag != `"e"` || got.LastMod != "lm" || got.Status != 200 || !bytes.Equal(got.Body, body) {
			t.Errorf("reopen %d: the cache entry changed: ETag %q, LastMod %q, status %d, %d body bytes", round, got.ETag, got.LastMod, got.Status, len(got.Body))
		}
		blob, err := st.LoadRun(done)
		if err != nil || noteOf(t, blob) != "kept" {
			t.Errorf("reopen %d: the finished run changed: %q, %v", round, blob, err)
		}
		runs, err := st.ListRuns("octocat", 10)
		if err != nil || !sameIDs(idsOf(runs), []int64{pending, done}) || runs[0].Complete || !runs[1].Complete {
			t.Errorf("reopen %d: the history changed: %+v, %v", round, runs, err)
		}
		if cur, err := st.LoadProgress("octocat", "checkpoint"); err != nil || cur != "cursor" {
			t.Errorf("reopen %d: the checkpoint changed: %q, %v", round, cur, err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("close %d: %v", round, err)
		}
	}
}

// A wrong -cache path must not cost the user the file it points at. Open has
// to refuse, and the file has to be exactly as it was: starting a fresh
// database over it would destroy it without a word.
func TestOpenRefusesAFileThatIsNotADatabase(t *testing.T) {
	realDB := func(t *testing.T) []byte {
		path := filepath.Join(t.TempDir(), "real.db")
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		finishedRun(t, st, "octocat", "a real run")
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	cases := map[string]func(t *testing.T) []byte{
		"a short text file": func(*testing.T) []byte { return []byte("notes, not a database\n") },
		"pages of text":     func(*testing.T) []byte { return bytes.Repeat([]byte("this is not a database. "), 1024) },
		"binary noise":      func(*testing.T) []byte { return patterned(8192) },
		// A database whose first bytes were overwritten: the rest still
		// looks right, and must not be taken for a database all the same.
		"a database with a wrecked header": func(t *testing.T) []byte {
			data := realDB(t)
			copy(data, "definitely junk!")
			return data
		},
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			want := content(t)
			path := filepath.Join(t.TempDir(), "cache.db")
			if err := os.WriteFile(path, want, 0o600); err != nil {
				t.Fatal(err)
			}
			st, err := Open(path)
			if err == nil {
				st.Close()
				t.Error("Open accepted a file that is not a database")
			}
			got, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatalf("the file is gone: %v", readErr)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("Open changed a file it could not use: %d bytes before, %d after (first difference at %d)", len(want), len(got), firstDiff(got, want))
			}
		})
	}
}

func TestOpenFailsWhereNoDatabaseCanBe(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"the parent is a file":    filepath.Join(file, "cache.db"),
		"the path is a directory": dir,
	} {
		st, err := Open(path)
		if err == nil {
			st.Close()
			t.Errorf("%s: Open(%q) succeeded", name, path)
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "x" {
		t.Errorf("the file in the way was disturbed: %q, %v", data, err)
	}
}

// cacheHome points the per user cache directory at a temporary one. The
// existing tests do the same through XDG_CACHE_HOME, which only Unix systems
// other than macOS honour, so anywhere else these tests are skipped instead
// of touching a real cache.
func cacheHome(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", base)
	if got, err := os.UserCacheDir(); err != nil || got != base {
		t.Skipf("the cache directory cannot be redirected on this platform (%q, %v)", got, err)
	}
	return base
}

func TestOpenWithAnEmptyPathUsesTheDefault(t *testing.T) {
	base := cacheHome(t)
	st := openAt(t, "")
	want := filepath.Join(base, "gosint", "cache.db")
	if st.Path() != want {
		t.Errorf("Path() = %q, want %q", st.Path(), want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Errorf("the default database was not created: %v", err)
	}
}

// Asking where the cache lives must not create it: `gosint` prints the path
// in help and error text, and a read only command should leave no trace.
func TestDefaultPathCreatesNothing(t *testing.T) {
	base := cacheHome(t)
	if got, want := DefaultPath(), filepath.Join(base, "gosint", "cache.db"); got != want {
		t.Errorf("DefaultPath() = %q, want %q", got, want)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("DefaultPath created %d entries in the cache directory", len(entries))
	}
}

// Only a directory is a cache from before the rename. A plain file that
// happens to have the old name belongs to someone else and stays put.
func TestDefaultPathDoesNotMoveAFileWithTheOldName(t *testing.T) {
	base := cacheHome(t)
	old := filepath.Join(base, legacyDir)
	if err := os.WriteFile(old, []byte("not ours"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := DefaultPath(), filepath.Join(base, "gosint", "cache.db"); got != want {
		t.Errorf("DefaultPath() = %q, want %q", got, want)
	}
	if data, err := os.ReadFile(old); err != nil || string(data) != "not ours" {
		t.Errorf("the file with the old name was disturbed: %q, %v", data, err)
	}
	if dirExists(filepath.Join(base, "gosint")) {
		t.Error("a file with the old name was turned into the new cache directory")
	}
}

// The existing test moves a placeholder file. This one moves a database this
// code wrote and reads it back through Open(""), which is what a user who
// upgrades across the rename actually does.
func TestALegacyDatabaseIsStillReadableAfterTheMove(t *testing.T) {
	base := cacheHome(t)
	old, err := Open(filepath.Join(base, legacyDir, "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	mustPut(t, old, &ghclient.CacheEntry{URL: "k", ETag: `"e"`, Status: 200, Body: []byte("cached under the old name")})
	id := finishedRun(t, old, "octocat", "scanned under the old name")
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	st := openAt(t, "")
	if want := filepath.Join(base, "gosint", "cache.db"); st.Path() != want {
		t.Fatalf("Path() = %q, want %q", st.Path(), want)
	}
	if got := mustGet(t, st, "k"); string(got.Body) != "cached under the old name" || got.ETag != `"e"` {
		t.Errorf("the cached response did not survive the move: %+v", got)
	}
	blob, err := st.LoadRun(id)
	if err != nil || noteOf(t, blob) != "scanned under the old name" {
		t.Errorf("the stored scan did not survive the move: %q, %v", blob, err)
	}
	if dirExists(filepath.Join(base, legacyDir)) {
		t.Error("the old directory is still there after the move")
	}
}

// With no cache directory to be found (no HOME, as in some containers and
// service units) the store falls back to the temporary directory instead of
// failing the scan.
func TestDefaultPathFallsBackToTheTempDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("HOME", "")
	t.Setenv("TMPDIR", tmp)
	if dir, err := os.UserCacheDir(); err == nil {
		t.Skipf("this platform finds a cache directory without HOME (%q)", dir)
	}
	if os.TempDir() != tmp {
		t.Skipf("the temporary directory cannot be redirected on this platform (%q)", os.TempDir())
	}
	if got, want := DefaultPath(), filepath.Join(tmp, "gosint", "cache.db"); got != want {
		t.Errorf("DefaultPath() = %q, want %q", got, want)
	}
}

// The database must be at the path the caller gave and Path reports. A
// character that is ordinary in a file name must not send the data somewhere
// else: the user would purge, back up or delete the wrong file.
func TestOpenUsesExactlyThePathItWasGiven(t *testing.T) {
	for _, name := range []string{
		"with space.db",
		"hash#tag.db",
		"percent%41.db",
		"amp&and=equals.db",
		"quote'.db",
		"café.db",
		"file:colon.db",
	} {
		t.Run(name, func(t *testing.T) { checkOpenedWhereAsked(t, name) })
	}
}

// A question mark is a legal character in a file name on every Unix. Open
// builds the driver's address by appending "?_pragma=..." to the path, and
// the driver cuts the address at the first question mark.
func TestOpenUsesExactlyThePathItWasGivenQuestionMark(t *testing.T) {
	checkOpenedWhereAsked(t, "what?.db")
}

func checkOpenedWhereAsked(t *testing.T, name string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	mustPut(t, st, &ghclient.CacheEntry{URL: "k", Status: 200, Body: []byte("here")})
	var mode string
	if err := st.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	var busyTimeout int
	if err := st.db.QueryRow(`PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// The settings travel in the same address as the path, so a path that
	// confuses the address can silently lose them too. They are what lets
	// two processes share the file.
	if mode != "wal" {
		t.Errorf("journal mode is %q, want wal", mode)
	}
	if busyTimeout != 5000 {
		t.Errorf("busy timeout is %d ms, want 5000", busyTimeout)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		// SQLite keeps its write ahead log beside the database.
		if n := e.Name(); n != name && n != name+"-wal" && n != name+"-shm" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) != 0 {
		t.Errorf("Open(%q) wrote to other files: %q", name, names)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		t.Fatalf("there is no database at the path that was asked for: %v", err)
	}

	again := openAt(t, path)
	if got, err := again.GetCache("k"); err != nil || string(got.Body) != "here" {
		t.Errorf("reopening %q did not find the entry: %v", name, err)
	}
}

// openAtOnce opens one path from several goroutines released together, each
// standing in for a process, and writes one cache entry through each store.
func openAtOnce(path string, openers int) error {
	errs := make([]error, openers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < openers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			st, err := Open(path)
			if err != nil {
				errs[i] = fmt.Errorf("opener %d: %w", i, err)
				return
			}
			defer st.Close()
			if err := st.PutCache(&ghclient.CacheEntry{URL: fmt.Sprintf("k%d", i), Status: 200, Body: []byte("x")}); err != nil {
				errs[i] = fmt.Errorf("opener %d: PutCache: %w", i, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	return errors.Join(errs...)
}

// Several processes start on the same cache at the same moment whenever
// scans are run side by side from a script, or the web UI and a scan come up
// together. Every one of them runs the schema on open, and the CLI ends the
// command when Open fails, so none of them may lose that race with an error.
func TestManyStoresOpeningAnExistingFileAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id := finishedRun(t, st, "octocat", "kept")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	const openers = 8
	for round := 1; round <= 25; round++ {
		if err := openAtOnce(path, openers); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
	}
	st = openAt(t, path)
	if n := count(t, st, "http_cache"); n != openers {
		t.Errorf("%d cache entries in the file, want %d", n, openers)
	}
	if blob, err := st.LoadRun(id); err != nil || noteOf(t, blob) != "kept" {
		t.Errorf("the run stored before the openers did not survive them: %q, %v", blob, err)
	}
}

// The same, on a cache that does not exist yet: the first scans a user ever
// runs. Each opener now also creates the file, switches it to a write ahead
// log and creates the tables. The failure is rare for any one attempt (about
// one in a hundred and fifty where this was written, with two openers as
// well as with eight), so the test repeats on a new file each round and
// still passes about one time in ten while the bug is there.
func TestManyStoresOpeningANewFileAtOnce(t *testing.T) {
	dir := t.TempDir()
	const rounds, openers = 400, 8
	for round := 1; round <= rounds; round++ {
		path := filepath.Join(dir, fmt.Sprintf("cache-%d.db", round))
		if err := openAtOnce(path, openers); err != nil {
			t.Fatalf("round %d of %d: %v", round, rounds, err)
		}
	}
}

// Two processes share one file whenever a scan runs while the user lists
// runs or the web UI is open. The store opens with a write ahead log and a
// busy timeout so that this ordinary overlap never surfaces as "database is
// locked".
func TestTwoStoresOnOneFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.db")
	writer := openAt(t, path)
	reader := openAt(t, path)
	seeded := finishedRun(t, writer, "octocat", "seed")

	const rounds = 150
	errs := make(chan error, 4*rounds)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			if err := writer.PutCache(&ghclient.CacheEntry{URL: fmt.Sprintf("k%d", i), Status: 200, Body: patterned(2048)}); err != nil {
				errs <- fmt.Errorf("PutCache in one process: %w", err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			runs, err := reader.ListRuns("", 1000)
			if err != nil {
				errs <- fmt.Errorf("ListRuns in the other process: %w", err)
			} else if len(runs) == 0 {
				errs <- errors.New("ListRuns in the other process lost the seeded run")
			}
			if _, err := reader.LoadRun(seeded); err != nil {
				errs <- fmt.Errorf("LoadRun in the other process: %w", err)
			}
		}
	}()
	// Both sides writing at once is the harder case: a scan in each process.
	go func() {
		defer wg.Done()
		for i := 0; i < rounds; i++ {
			if _, err := reader.StartRun("a-friend"); err != nil {
				errs <- fmt.Errorf("StartRun in the other process: %w", err)
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	// Each side sees what the other wrote, without reopening.
	for i := 0; i < rounds; i++ {
		got, err := reader.GetCache(fmt.Sprintf("k%d", i))
		if err != nil || !bytes.Equal(got.Body, patterned(2048)) {
			t.Fatalf("the other process cannot read entry k%d: %v", i, err)
		}
	}
	runs, err := writer.ListRuns("a-friend", 1000)
	if err != nil || len(runs) != rounds {
		t.Errorf("the first process sees %d of the %d runs the other started (err %v)", len(runs), rounds, err)
	}
}

// After Close every call must fail with an error, not panic and not answer
// as if the store were merely empty. The empty answers all mean something
// (never fetched, no saved scan), and a closed store is none of them.
func TestUseAfterCloseFailsCleanly(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	mustPut(t, st, &ghclient.CacheEntry{URL: "k", Status: 200, Body: []byte("x")})
	id := finishedRun(t, st, "octocat", "note")
	if err := st.SaveProgress("octocat", "checkpoint", "cursor"); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// A deferred Close after an explicit one is common and must be harmless.
	if err := st.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}

	calls := map[string]func() error{
		"GetCache":      func() error { _, err := st.GetCache("k"); return err },
		"PutCache":      func() error { return st.PutCache(&ghclient.CacheEntry{URL: "k2", Body: []byte("x")}) },
		"TouchCache":    func() error { return st.TouchCache("k") },
		"PurgeCache":    func() error { _, err := st.PurgeCache(0); return err },
		"StartRun":      func() error { _, err := st.StartRun("octocat"); return err },
		"FinishRun":     func() error { return st.FinishRun(id, fakeReport{}) },
		"ListRuns":      func() error { _, err := st.ListRuns("", 10); return err },
		"AllRuns":       func() error { _, err := st.AllRuns(); return err },
		"LoadRun":       func() error { _, err := st.LoadRun(id); return err },
		"LatestRun":     func() error { _, err := st.LatestRun("octocat"); return err },
		"SaveProgress":  func() error { return st.SaveProgress("octocat", "checkpoint", "c") },
		"LoadProgress":  func() error { _, err := st.LoadProgress("octocat", "checkpoint"); return err },
		"ClearProgress": func() error { return st.ClearProgress("octocat") },
	}
	for name, call := range calls {
		err := call()
		if err == nil {
			t.Errorf("%s on a closed store returned no error", name)
			continue
		}
		if errors.Is(err, ErrMiss) {
			t.Errorf("%s on a closed store reported a cache miss", name)
		}
		if msg := err.Error(); strings.Contains(msg, "not found") || strings.Contains(msg, "no completed run") {
			t.Errorf("%s on a closed store says the data is absent, which is not known: %v", name, err)
		}
	}
	if st.Path() == "" {
		t.Error("Path() is empty after Close: it is still needed to tell the user which file failed")
	}
}

// ---------------------------------------------------------------------------
// Concurrency
// ---------------------------------------------------------------------------

// Collectors run requests in parallel through one client and one Store. Each
// writer here stamps its number into every field of the entry, so a reader
// that ever sees fields from two writers, or a torn body, can tell.
func TestConcurrentCacheUseThroughOneStore(t *testing.T) {
	st := openTemp(t)
	const workers, rounds, size = 16, 40, 4096
	const shared = "https://api.github.com/shared"

	check := func(e *ghclient.CacheEntry) error {
		w := e.Status - 200
		if w < 0 || w >= workers {
			return fmt.Errorf("status %d was written by nobody", e.Status)
		}
		if e.ETag != fmt.Sprintf(`"w%d"`, w) {
			return fmt.Errorf("status says writer %d, ETag says %s", w, e.ETag)
		}
		if len(e.Body) != size || bytes.Count(e.Body, []byte{byte(w)}) != size {
			return fmt.Errorf("the body is not the one writer %d stored (%d bytes)", w, len(e.Body))
		}
		return nil
	}

	errs := make(chan error, workers*rounds*4)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			own := fmt.Sprintf("https://api.github.com/own/%d", w)
			body := bytes.Repeat([]byte{byte(w)}, size)
			for i := 0; i < rounds; i++ {
				for _, key := range []string{shared, own} {
					if err := st.PutCache(&ghclient.CacheEntry{URL: key, ETag: fmt.Sprintf(`"w%d"`, w), Status: 200 + w, Body: body}); err != nil {
						errs <- fmt.Errorf("PutCache(%s): %w", key, err)
					}
				}
				e, err := st.GetCache(shared)
				if err != nil {
					errs <- fmt.Errorf("GetCache(shared): %w", err)
				} else if err := check(e); err != nil {
					errs <- fmt.Errorf("shared key: %w", err)
				}
				e, err = st.GetCache(own)
				if err != nil {
					errs <- fmt.Errorf("GetCache(%s): %w", own, err)
				} else if e.Status != 200+w {
					errs <- fmt.Errorf("worker %d read another worker's entry under its own key (status %d)", w, e.Status)
				} else if err := check(e); err != nil {
					errs <- fmt.Errorf("own key of worker %d: %w", w, err)
				}
				if err := st.TouchCache(shared); err != nil {
					errs <- fmt.Errorf("TouchCache: %w", err)
				}
				// A key nobody writes stays a miss however busy the store is.
				if _, err := st.GetCache("https://api.github.com/never"); !errors.Is(err, ErrMiss) {
					errs <- fmt.Errorf("GetCache of a key nobody wrote: %v", err)
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if n := count(t, st, "http_cache"); n != workers+1 {
		t.Errorf("%d entries after the run, want %d", n, workers+1)
	}
}

// The web UI can start scans in parallel. Two scans sharing an id would have
// the second report overwrite the first.
func TestConcurrentStartRunGivesDistinctIDs(t *testing.T) {
	st := openTemp(t)
	const workers, each = 12, 25
	ids := make(chan int64, workers*each)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			target := fmt.Sprintf("target-%d", w)
			for i := 0; i < each; i++ {
				id, err := st.StartRun(target)
				if err != nil {
					t.Errorf("StartRun: %v", err)
					return
				}
				if err := st.FinishRun(id, fakeReport{Target: target, Note: fmt.Sprintf("%d/%d", w, i)}); err != nil {
					t.Errorf("FinishRun: %v", err)
					return
				}
				blob, err := st.LoadRun(id)
				if err != nil {
					t.Errorf("LoadRun: %v", err)
					return
				}
				if got, want := noteOf(t, blob), fmt.Sprintf("%d/%d", w, i); got != want {
					t.Errorf("run %d holds the report %q, want %q: two scans shared an id", id, got, want)
				}
				ids <- id
			}
		}(w)
	}
	wg.Wait()
	close(ids)
	seen := make(map[int64]bool)
	for id := range ids {
		if seen[id] {
			t.Errorf("id %d was handed out twice", id)
		}
		seen[id] = true
	}
	if len(seen) != workers*each {
		t.Errorf("%d distinct ids for %d runs", len(seen), workers*each)
	}
}
