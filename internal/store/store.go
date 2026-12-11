// Package store is the on disk cache and run history.
//
// It exists for three reasons that are not optional in a rate limited tool:
//
//  1. ETag revalidation. A 304 response costs zero rate limit quota, so a
//     warm cache makes repeat scans nearly free.
//  2. Resume. A scan that stalls on a rate limit can pick up where it stopped
//     instead of burning the quota again.
//  3. Diffing. Keeping finished reports lets the user ask what changed since
//     the last scan of the same target.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/ghclient"
	_ "modernc.org/sqlite"
)

// Store wraps the SQLite database.
type Store struct {
	db   *sql.DB
	path string
}

const schema = `
CREATE TABLE IF NOT EXISTS http_cache (
  url         TEXT PRIMARY KEY,
  etag        TEXT,
  last_mod    TEXT,
  status      INTEGER NOT NULL,
  body        BLOB    NOT NULL,
  fetched_at  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS runs (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  target      TEXT    NOT NULL,
  started_at  INTEGER NOT NULL,
  finished_at INTEGER,
  report      BLOB
);
CREATE INDEX IF NOT EXISTS runs_target_idx ON runs(target, started_at DESC);
CREATE TABLE IF NOT EXISTS progress (
  run_target  TEXT NOT NULL,
  collector   TEXT NOT NULL,
  cursor      TEXT NOT NULL,
  updated_at  INTEGER NOT NULL,
  PRIMARY KEY (run_target, collector)
);
`

// legacyDir is the cache directory name from before the project was renamed.
const legacyDir = "git-o-sint"

// DefaultPath returns the per user cache location.
//
// The project used to be called git-o-sint and kept its cache under that
// name. A cache found there is moved to the new name the first time this
// runs, so stored scans and cached responses survive the rename instead of
// being silently orphaned.
func DefaultPath() string {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		return filepath.Join(os.TempDir(), "gosint", "cache.db")
	}
	dir := filepath.Join(base, "gosint")
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		if old := filepath.Join(base, legacyDir); dirExists(old) {
			// Best effort. If the move fails the tool starts a fresh cache,
			// which costs requests but loses nothing that cannot be refetched.
			_ = os.Rename(old, dir)
		}
	}
	return filepath.Join(dir, "cache.db")
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// Open creates or opens the store at path. An empty path uses DefaultPath.
func Open(path string) (*Store, error) {
	if path == "" {
		path = DefaultPath()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("store: create dir: %w", err)
	}
	// Two processes opening a new database at the same moment both try to
	// switch it to write ahead logging, and SQLite answers the loser "busy"
	// at once, without consulting the busy timeout. It is a matter of
	// milliseconds, so the open is tried again a few times before the
	// command is failed for it.
	var lastErr error
	for attempt := 0; attempt < 40; attempt++ {
		db, err := sql.Open("sqlite", dsn(path))
		if err != nil {
			return nil, fmt.Errorf("store: open: %w", err)
		}
		db.SetMaxOpenConns(1)
		if _, err = db.Exec(schema); err == nil {
			return &Store{db: db, path: path}, nil
		}
		db.Close()
		lastErr = err
		if !strings.Contains(err.Error(), "SQLITE_BUSY") && !strings.Contains(err.Error(), "database is locked") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	return nil, fmt.Errorf("store: schema: %w", lastErr)
}

// dsn is how the driver is told which file to open and with what settings.
//
// The settings ride behind a question mark, so the file has to be given as
// an escaped address. Given raw, a path containing a question mark was cut
// there: the data went to a different file than Path reports, and the
// settings, the busy timeout among them, were not applied at all.
func dsn(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	slashed := filepath.ToSlash(abs)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed // a Windows path with a drive letter
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String() + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
}

// Path reports where the database lives, for display.
func (s *Store) Path() string { return s.path }

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// ErrNoRun is returned for a run id that is not in the store.
var ErrNoRun = errors.New("store: no such run")

// ErrUnfinished is returned for a run that was started and never finished,
// which holds no report.
var ErrUnfinished = errors.New("store: the run never finished and holds no report")

// ErrMiss is returned when a URL has never been fetched.
var ErrMiss = errors.New("store: cache miss")

// GetCache looks up a previous response for url.
func (s *Store) GetCache(url string) (*ghclient.CacheEntry, error) {
	row := s.db.QueryRow(`SELECT url, etag, last_mod, status, body, fetched_at FROM http_cache WHERE url = ?`, url)
	var e ghclient.CacheEntry
	var ts int64
	var etag, lastMod sql.NullString
	if err := row.Scan(&e.URL, &etag, &lastMod, &e.Status, &e.Body, &ts); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrMiss
		}
		return nil, err
	}
	e.ETag = etag.String
	e.LastMod = lastMod.String
	e.FetchedAt = time.Unix(ts, 0)
	return &e, nil
}

// PutCache stores or replaces a response.
func (s *Store) PutCache(e *ghclient.CacheEntry) error {
	// A body that was never set is an empty body, and is stored as one. The
	// column does not take a missing value.
	body := e.Body
	if body == nil {
		body = []byte{}
	}
	_, err := s.db.Exec(
		`INSERT INTO http_cache (url, etag, last_mod, status, body, fetched_at)
		 VALUES (?,?,?,?,?,?)
		 ON CONFLICT(url) DO UPDATE SET etag=excluded.etag, last_mod=excluded.last_mod,
		   status=excluded.status, body=excluded.body, fetched_at=excluded.fetched_at`,
		e.URL, e.ETag, e.LastMod, e.Status, body, time.Now().Unix())
	return err
}

// TouchCache refreshes the fetch time after a 304, keeping the stored body.
func (s *Store) TouchCache(url string) error {
	_, err := s.db.Exec(`UPDATE http_cache SET fetched_at = ? WHERE url = ?`, time.Now().Unix(), url)
	return err
}

// PurgeCache drops cached responses older than maxAge. Zero age drops all.
func (s *Store) PurgeCache(maxAge time.Duration) (int64, error) {
	var res sql.Result
	var err error
	if maxAge <= 0 {
		res, err = s.db.Exec(`DELETE FROM http_cache`)
	} else {
		res, err = s.db.Exec(`DELETE FROM http_cache WHERE fetched_at < ?`, time.Now().Add(-maxAge).Unix())
	}
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return n, err
	}
	// Deleting a row only marks its pages as free. The responses stayed in
	// the file, readable by anyone who opened it, and the file stayed the
	// size it was. A purge that leaves the data on disk is not what the
	// command says it does, so the file is rewritten without it. This is
	// best effort: the rows are gone either way.
	_, _ = s.db.Exec(`VACUUM`)
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return n, nil
}

// StartRun records the beginning of a scan and returns its id.
func (s *Store) StartRun(target string) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO runs (target, started_at) VALUES (?,?)`, target, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// FinishRun stores the completed report against a run id.
func (s *Store) FinishRun(id int64, report any) error {
	blob, err := json.Marshal(report)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE runs SET finished_at = ?, report = ? WHERE id = ?`, time.Now().Unix(), blob, id)
	if err != nil {
		return err
	}
	// An update that matches no row is not an error to SQL. Here it means
	// the report was stored nowhere, and the caller has to be told.
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("store: run %d does not exist, so its report was not stored", id)
	}
	return nil
}

// RunInfo summarises a stored run.
type RunInfo struct {
	ID         int64     `json:"id"`
	Target     string    `json:"target"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Complete   bool      `json:"complete"`
}

// ListRuns returns recent runs, newest first. An empty target lists all. A
// limit of zero or less means the default of 20: for the whole history, ask
// for AllRuns.
//
// The target is matched without regard to case. GitHub treats logins that
// way, and a run is filed under whatever spelling was typed, so matching
// exactly made `gosint runs Octocat` miss the scans of octocat.
func (s *Store) ListRuns(target string, limit int) ([]RunInfo, error) {
	if limit <= 0 {
		limit = 20
	}
	return s.listRuns(target, limit)
}

// AllRuns returns every stored run, newest first. Picking the two most
// recent scans of an account, or the one before a given scan, needs the
// whole history and not a page of it.
func (s *Store) AllRuns() ([]RunInfo, error) {
	// SQLite reads a negative limit as no limit.
	return s.listRuns("", -1)
}

func (s *Store) listRuns(target string, limit int) ([]RunInfo, error) {
	var rows *sql.Rows
	var err error
	// The id breaks ties: start times are whole seconds, and two runs in
	// the same second would otherwise come back in no particular order.
	if target == "" {
		rows, err = s.db.Query(`SELECT id, target, started_at, COALESCE(finished_at,0) FROM runs ORDER BY started_at DESC, id DESC LIMIT ?`, limit)
	} else {
		rows, err = s.db.Query(`SELECT id, target, started_at, COALESCE(finished_at,0) FROM runs WHERE target = ? COLLATE NOCASE ORDER BY started_at DESC, id DESC LIMIT ?`, target, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunInfo
	for rows.Next() {
		var r RunInfo
		var st, fin int64
		if err := rows.Scan(&r.ID, &r.Target, &st, &fin); err != nil {
			return nil, err
		}
		// The collation SQLite matched with stops at a NUL, so two names
		// that differ only after one were both returned. The name is
		// compared again here, whole.
		if target != "" && !strings.EqualFold(r.Target, target) {
			continue
		}
		r.StartedAt = time.Unix(st, 0)
		if fin > 0 {
			r.FinishedAt = time.Unix(fin, 0)
			r.Complete = true
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LoadRun returns the raw stored report JSON for a run id.
func (s *Store) LoadRun(id int64) ([]byte, error) {
	var blob []byte
	err := s.db.QueryRow(`SELECT report FROM runs WHERE id = ?`, id).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: run %d", ErrNoRun, id)
	}
	if err == nil && blob == nil {
		// Started and never finished. It used to come back as no report
		// and no error, and the caller decoded nothing into an empty report.
		return nil, fmt.Errorf("%w: run %d", ErrUnfinished, id)
	}
	return blob, err
}

// LatestRun returns the most recent completed report for a target.
func (s *Store) LatestRun(target string) ([]byte, error) {
	var blob []byte
	// The same matching and the same order as ListRuns: any letter case, the
	// newest first, and the id settling two runs started in one second. The
	// two disagreed, so `gosint show Octocat` found nothing that `gosint
	// runs Octocat` listed.
	rows, err := s.db.Query(
		`SELECT target, report FROM runs WHERE target = ? COLLATE NOCASE AND report IS NOT NULL ORDER BY started_at DESC, id DESC`, target)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name, &blob); err != nil {
			return nil, err
		}
		if strings.EqualFold(name, target) {
			return blob, nil
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("store: no completed run for %q", target)
}

// SaveProgress persists a collector cursor so a stalled scan can resume.
func (s *Store) SaveProgress(target, collector, cursor string) error {
	_, err := s.db.Exec(
		`INSERT INTO progress (run_target, collector, cursor, updated_at) VALUES (?,?,?,?)
		 ON CONFLICT(run_target, collector) DO UPDATE SET cursor=excluded.cursor, updated_at=excluded.updated_at`,
		target, collector, cursor, time.Now().Unix())
	return err
}

// LoadProgress reads a collector cursor, returning "" when absent.
func (s *Store) LoadProgress(target, collector string) (string, error) {
	var cursor string
	err := s.db.QueryRow(`SELECT cursor FROM progress WHERE run_target = ? AND collector = ?`, target, collector).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return cursor, err
}

// ClearProgress removes resume state for a target.
func (s *Store) ClearProgress(target string) error {
	_, err := s.db.Exec(`DELETE FROM progress WHERE run_target = ?`, target)
	return err
}
