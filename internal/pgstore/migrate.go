package pgstore

import (
	"context"
	"fmt"
	"time"
)

// migration is one numbered step. Steps are applied in order, each inside a
// transaction, and a step that has already been applied is skipped.
//
// A step is never edited once it has run anywhere: a database that applied
// the old text would not be fixed by changing it here. A correction is a new
// step.
type migration struct {
	version int
	note    string
	stmts   []string
}

// migrations is the whole schema, as the steps that build it.
var migrations = []migration{
	{
		version: 1,
		note:    "profiles and scans",
		stmts: []string{
			`CREATE EXTENSION IF NOT EXISTS citext`,

			`CREATE TABLE IF NOT EXISTS schema_migrations (
			  version     integer PRIMARY KEY,
			  applied_at  timestamptz NOT NULL DEFAULT now(),
			  note        text NOT NULL
			)`,

			// A login is case insensitive, as GitHub's own are, so citext
			// and not text: "SondT99" and "sondt99" are one account and
			// must not become two rows.
			//
			// The check is GitHub's own rule for a login, written out: one
			// to thirty nine characters, letters and digits, hyphens
			// allowed between them but never doubled, leading or trailing.
			// It is in the database and not only in Go because a row can
			// be written by anything holding the credential.
			`CREATE TABLE IF NOT EXISTS profiles (
			  login        citext PRIMARY KEY,
			  display_name text,
			  avatar_url   text,
			  first_seen   timestamptz NOT NULL DEFAULT now(),
			  updated_at   timestamptz NOT NULL DEFAULT now(),
			  scan_count   integer NOT NULL DEFAULT 0,
			  published    boolean NOT NULL DEFAULT false,
			  CONSTRAINT profiles_login_shape CHECK (
			    length(login::text) BETWEEN 1 AND 39
			    AND login::text ~ '^[A-Za-z0-9](?:[A-Za-z0-9]|-(?=[A-Za-z0-9])){0,38}$'
			  )
			)`,

			// The report is stored gzipped. Measured on a real scan: 2.1 MB
			// of JSON, 0.33 MB compressed, and a listing never needs any of
			// it, which is what summary is for.
			`CREATE TABLE IF NOT EXISTS scans (
			  id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
			  login         citext NOT NULL REFERENCES profiles(login) ON DELETE CASCADE,
			  kind          text NOT NULL DEFAULT 'scan',
			  schema_ver    integer NOT NULL,
			  started_at    timestamptz NOT NULL,
			  finished_at   timestamptz NOT NULL,
			  anonymous     boolean NOT NULL DEFAULT false,
			  collectors    text[] NOT NULL DEFAULT '{}',
			  gap_count     integer NOT NULL DEFAULT 0,
			  report_gzip   bytea NOT NULL,
			  report_bytes  integer NOT NULL,
			  summary       jsonb NOT NULL DEFAULT '{}'::jsonb,
			  created_at    timestamptz NOT NULL DEFAULT now(),
			  CONSTRAINT scans_kind CHECK (kind IN ('scan','repo_history')),
			  CONSTRAINT scans_size CHECK (report_bytes > 0 AND octet_length(report_gzip) <= 8388608)
			)`,

			`CREATE INDEX IF NOT EXISTS scans_login_newest ON scans (login, created_at DESC, id DESC)`,
			`CREATE INDEX IF NOT EXISTS scans_newest ON scans (created_at DESC)`,
		},
	},
	{
		// The store has to be able to say which account to let go of first
		// when it is full (issue #47), and until this step it recorded
		// nothing about reads at all.
		//
		// The column is nullable and has no default, on purpose twice over.
		// Added that way it is a change to the catalogue alone: no row is
		// rewritten and the table is locked only for the instant that takes,
		// which is what makes it safe on a database that is serving readers
		// and already holds real rows. And null is the true value for every
		// row that was there before: nobody wrote down when those accounts
		// were last read, so "not recorded" must not be stored as a date.
		//
		// Nothing older breaks either. A build from before this step names
		// its columns in every statement, so it reads and writes a table with
		// one more column exactly as it did.
		version: 2,
		note:    "when an account was last read",
		stmts: []string{
			`ALTER TABLE profiles ADD COLUMN IF NOT EXISTS last_read_at timestamptz`,
		},
	},
}

// migrateLock is the advisory lock two instances contend for. Two serverless
// functions can start at the same moment and must not both migrate: the
// second waits, then finds the step already applied and does nothing.
const migrateLock = 8163412977001

// Migrate brings the database up to the newest step. It is safe to call from
// every instance at every start: it takes an advisory lock, applies only the
// steps that are missing, and does nothing at all when there are none.
//
// Every step is one batch, which the transport runs as one transaction: if
// any statement of a step fails, none of that step is applied and the step
// is not recorded. The lock is taken inside the same batch and released by
// the transaction ending, so an instance that dies mid step leaves neither a
// half applied step nor a lock nobody will release.
func (s *Store) Migrate(ctx context.Context) error {
	if !s.ready() {
		return ErrNotConfigured
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	done, err := s.applied(ctx)
	if err != nil {
		// The first run has no table to read, which is not a failure: the
		// first step creates it, and a real failure shows up there.
		done = map[int]bool{}
	}
	for _, m := range migrations {
		if done[m.version] {
			continue
		}
		stmts := make([]statement, 0, len(m.stmts)+2)
		// pg_advisory_xact_lock releases when the transaction ends, however
		// it ends. A plain pg_advisory_lock would outlive a function that
		// was killed.
		stmts = append(stmts, statement{Query: `SELECT pg_advisory_xact_lock($1)`, Params: []any{migrateLock}})
		for _, q := range m.stmts {
			stmts = append(stmts, statement{Query: q})
		}
		stmts = append(stmts, statement{
			Query:  `INSERT INTO schema_migrations (version, note) VALUES ($1, $2) ON CONFLICT (version) DO NOTHING`,
			Params: []any{m.version, m.note},
		})
		if _, err := s.c.Batch(ctx, stmts); err != nil {
			return fmt.Errorf("pgstore: step %d (%s) was not applied: %w", m.version, m.note, err)
		}
	}
	return nil
}

// applied reads which steps the database already has.
func (s *Store) applied(ctx context.Context) (map[int]bool, error) {
	rows, err := s.c.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, err
	}
	out := make(map[int]bool, len(rows))
	for _, r := range rows {
		out[r.num("version")] = true
	}
	return out, nil
}

// Applied returns the steps the database has, newest first. It is for a
// status line and for tests, not for deciding anything.
func (s *Store) Applied(ctx context.Context) ([]int, error) {
	if !s.ready() {
		return nil, ErrNotConfigured
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := s.c.Query(ctx, `SELECT version FROM schema_migrations ORDER BY version DESC`)
	if err != nil {
		return nil, err
	}
	out := make([]int, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.num("version"))
	}
	return out, nil
}

// Newest is the step this build expects the database to have.
func Newest() int {
	if len(migrations) == 0 {
		return 0
	}
	return migrations[len(migrations)-1].version
}
