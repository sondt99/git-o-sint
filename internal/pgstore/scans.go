package pgstore

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// loginShape is GitHub's own rule for a login: letters and digits, single
// hyphens allowed between them and never leading or trailing. The length is
// checked apart from the pattern because Go's regexp has no lookahead, so
// the pattern cannot both forbid a doubled hyphen and count characters.
//
// The database holds the same rule as a constraint, written in Postgres's
// own regexp which does have lookahead. This one is here so a bad name is
// refused before a request is made at all, and because a row can be written
// by anything holding the credential.
var loginShape = regexp.MustCompile(`^[A-Za-z0-9](?:-?[A-Za-z0-9])*$`)

// ValidLogin reports whether a name can be a GitHub login.
func ValidLogin(s string) bool {
	return len(s) >= 1 && len(s) <= 39 && loginShape.MatchString(s)
}

// ScanInfo is what a listing knows about a stored scan, without inflating
// the report. Everything here is read from its own column.
type ScanInfo struct {
	ID          int64     `json:"id"`
	Login       string    `json:"login"`
	Kind        string    `json:"kind"`
	StartedAt   time.Time `json:"started_at"`
	FinishedAt  time.Time `json:"finished_at"`
	CreatedAt   time.Time `json:"created_at"`
	Anonymous   bool      `json:"anonymous"`
	Collectors  []string  `json:"collectors"`
	Gaps        int       `json:"gaps"`
	ReportBytes int       `json:"report_bytes"`
	Summary     Summary   `json:"summary"`
	Published   bool      `json:"published"`
	DisplayName string    `json:"display_name,omitempty"`
}

// Summary is the handful of numbers a listing shows. It is written beside
// the report so that listing a hundred scans does not mean inflating a
// hundred reports.
type Summary struct {
	Name         string `json:"name,omitempty"`
	AvatarURL    string `json:"avatar_url,omitempty"`
	Repos        int    `json:"repos,omitempty"`
	Commits      int    `json:"commits,omitempty"`
	PRs          int    `json:"pull_requests,omitempty"`
	Issues       int    `json:"issues,omitempty"`
	Relations    int    `json:"relations,omitempty"`
	Orgs         int    `json:"orgs,omitempty"`
	Emails       int    `json:"emails,omitempty"`
	Elsewhere    int    `json:"elsewhere,omitempty"`
	Advisories   int    `json:"advisories,omitempty"`
	Collectors   int    `json:"collectors,omitempty"`
	Gaps         int    `json:"gaps,omitempty"`
	AccountSince string `json:"account_since,omitempty"`
}

// summarise reads the counts a listing needs out of a report.
func summarise(r *model.Report) Summary {
	s := Summary{
		Repos: len(r.Repos), Commits: len(r.Commits), PRs: len(r.PRs),
		Issues: len(r.Issues), Relations: len(r.Relations), Orgs: len(r.Orgs),
		Emails: len(r.Emails), Elsewhere: len(r.Presence), Advisories: len(r.Advisories),
		Gaps: r.Gaps(),
	}
	if r.Plan != nil {
		s.Collectors = len(r.Plan.Collectors)
	}
	if r.Profile != nil {
		s.Name = r.Profile.Name
		s.AvatarURL = r.Profile.AvatarURL
		if !r.Profile.CreatedAt.IsZero() {
			s.AccountSince = r.Profile.CreatedAt.UTC().Format("2006-01-02")
		}
	}
	return s
}

// pgArray renders a Go slice as the literal a text[] parameter takes. Every
// element is quoted and escaped, so a collector name is a value and never
// part of the syntax around it.
func pgArray(in []string) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, v := range in {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		b.WriteString(strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

// Save writes a finished report and returns the id it was stored under. The
// account's row is created if it is new, and the scans past keepPerLogin are
// dropped in the same transaction, so the database does not grow without
// bound with history nobody reads.
//
// A report whose target is not a login is refused: the address a stored scan
// is served at is its login, and a row that cannot be addressed is a row
// nobody can reach or ask to have removed.
func (s *Store) Save(ctx context.Context, r *model.Report) (int64, error) {
	if !s.ready() {
		return 0, ErrNotConfigured
	}
	login := strings.TrimSpace(r.Target)
	if !ValidLogin(login) {
		return 0, fmt.Errorf("pgstore: %q is not a login a scan can be stored under", clip(login, 40))
	}
	plain, err := json.Marshal(r)
	if err != nil {
		return 0, fmt.Errorf("pgstore: the report could not be encoded: %w", err)
	}
	if len(plain) > maxReportPlain {
		return 0, ErrTooLarge
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if _, err := zw.Write(plain); err != nil {
		return 0, fmt.Errorf("pgstore: the report could not be compressed: %w", err)
	}
	if err := zw.Close(); err != nil {
		return 0, fmt.Errorf("pgstore: the report could not be compressed: %w", err)
	}
	if buf.Len() > maxReportGzip {
		return 0, ErrTooLarge
	}
	summary, err := json.Marshal(summarise(r))
	if err != nil {
		return 0, fmt.Errorf("pgstore: the summary could not be encoded: %w", err)
	}

	collectors, anonymous := []string{}, false
	if r.Plan != nil {
		if r.Plan.Collectors != nil {
			collectors = r.Plan.Collectors
		}
		anonymous = r.Plan.Anonymous
	}
	started, finished := r.StartedAt, r.FinishedAt
	if started.IsZero() {
		started = time.Now().UTC()
	}
	if finished.IsZero() {
		finished = started
	}
	name, avatar := "", ""
	if r.Profile != nil {
		name, avatar = r.Profile.Name, r.Profile.AvatarURL
	}

	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	// One batch, so a half written scan cannot exist: either the account
	// row, the scan and the trim all happen, or none of them does.
	results, err := s.c.Batch(ctx, []statement{
		// COALESCE keeps the name already there when this scan has none,
		// so an older scan written after a newer one cannot blank it.
		{Query: `INSERT INTO profiles (login, display_name, avatar_url, scan_count)
		         VALUES ($1, NULLIF($2,''), NULLIF($3,''), 1)
		         ON CONFLICT (login) DO UPDATE SET
		           display_name = COALESCE(NULLIF(EXCLUDED.display_name,''), profiles.display_name),
		           avatar_url   = COALESCE(NULLIF(EXCLUDED.avatar_url,''),   profiles.avatar_url),
		           scan_count   = profiles.scan_count + 1,
		           updated_at   = now()`,
			Params: []any{login, name, avatar}},
		{Query: `INSERT INTO scans (login, kind, schema_ver, started_at, finished_at, anonymous,
		                            collectors, gap_count, report_gzip, report_bytes, summary)
		         VALUES ($1,'scan',$2,$3,$4,$5,$6::text[],$7,decode($8,'hex'),$9,$10::jsonb)
		         RETURNING id`,
			Params: []any{login, r.Schema, started.UTC().Format(time.RFC3339Nano), finished.UTC().Format(time.RFC3339Nano),
				anonymous, pgArray(collectors), r.Gaps(), hex.EncodeToString(buf.Bytes()), len(plain), string(summary)}},
		{Query: `DELETE FROM scans WHERE login = $1 AND id NOT IN (
		           SELECT id FROM scans WHERE login = $1 ORDER BY created_at DESC, id DESC LIMIT $2)`,
			Params: []any{login, keepPerLogin}},
	})
	if err != nil {
		return 0, err
	}
	if len(results) < 2 || len(results[1].Rows) == 0 {
		return 0, fmt.Errorf("pgstore: the scan was written but its id did not come back")
	}
	return results[1].Rows[0].int64("id"), nil
}

// infoColumns is every column a ScanInfo is built from, in one place so the
// queries that read one cannot drift apart.
const infoColumns = `s.id, s.login::text AS login, s.kind, s.started_at, s.finished_at, s.created_at,
	s.anonymous, s.collectors::text AS collectors, s.gap_count, s.report_bytes, s.summary::text AS summary,
	COALESCE(p.published,false) AS published, COALESCE(p.display_name,'') AS display_name`

func readInfo(r row) ScanInfo {
	in := ScanInfo{
		ID: r.int64("id"), Login: r.text("login"), Kind: r.text("kind"),
		StartedAt: r.stamp("started_at"), FinishedAt: r.stamp("finished_at"),
		CreatedAt: r.stamp("created_at"), Anonymous: r.boolean("anonymous"),
		Collectors: r.textArray("collectors"), Gaps: r.num("gap_count"),
		ReportBytes: r.num("report_bytes"), Published: r.boolean("published"),
		DisplayName: r.text("display_name"),
	}
	// A summary that cannot be read is not a failure: it is a listing
	// detail, and the scan itself is still there to be opened.
	_ = json.Unmarshal([]byte(r.text("summary")), &in.Summary)
	return in
}

// Latest returns the newest stored scan for a login, with its report.
func (s *Store) Latest(ctx context.Context, login string) (ScanInfo, *model.Report, error) {
	return s.one(ctx, `WHERE s.login = $1 ORDER BY s.created_at DESC, s.id DESC LIMIT 1`, login)
}

// One returns a particular stored scan. The login is part of the lookup, so
// an id on its own cannot be used to walk the table.
func (s *Store) One(ctx context.Context, login string, id int64) (ScanInfo, *model.Report, error) {
	return s.one(ctx, `WHERE s.login = $1 AND s.id = $2`, login, id)
}

func (s *Store) one(ctx context.Context, where string, args ...any) (ScanInfo, *model.Report, error) {
	if !s.ready() {
		return ScanInfo{}, nil, ErrNotConfigured
	}
	if login, ok := args[0].(string); !ok || !ValidLogin(login) {
		return ScanInfo{}, nil, ErrNoRow
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()

	r, err := s.c.QueryOne(ctx, `SELECT `+infoColumns+`, encode(s.report_gzip,'hex') AS report
		FROM scans s LEFT JOIN profiles p ON p.login = s.login `+where, args...)
	if err != nil {
		return ScanInfo{}, nil, err
	}
	in := readInfo(r)
	blob, err := hex.DecodeString(r.text("report"))
	if err != nil {
		return in, nil, fmt.Errorf("pgstore: the stored report could not be read back")
	}
	report, err := inflate(blob)
	if err != nil {
		return in, nil, err
	}
	return in, report, nil
}

// inflate reads a stored report back. The reader is capped, so a row that
// inflates to something enormous, however it came to be there, cannot
// exhaust the process reading it.
func inflate(blob []byte) (*model.Report, error) {
	zr, err := gzip.NewReader(bytes.NewReader(blob))
	if err != nil {
		return nil, fmt.Errorf("pgstore: the stored report could not be read: %w", err)
	}
	defer zr.Close()
	plain, err := io.ReadAll(io.LimitReader(zr, maxReportPlain+1))
	if err != nil {
		return nil, fmt.Errorf("pgstore: the stored report could not be read: %w", err)
	}
	if len(plain) > maxReportPlain {
		return nil, ErrTooLarge
	}
	report, err := model.Decode(plain)
	if err != nil {
		return nil, fmt.Errorf("pgstore: the stored report could not be read: %w", err)
	}
	return &report, nil
}

// ListScans returns the stored scans of one login, newest first, without
// their reports.
func (s *Store) ListScans(ctx context.Context, login string, limit int) ([]ScanInfo, error) {
	if !s.ready() {
		return nil, ErrNotConfigured
	}
	if !ValidLogin(login) {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := s.c.Query(ctx, `SELECT `+infoColumns+`
		FROM scans s LEFT JOIN profiles p ON p.login = s.login
		WHERE s.login = $1 ORDER BY s.created_at DESC, s.id DESC LIMIT $2`, login, limit)
	if err != nil {
		return nil, err
	}
	out := make([]ScanInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, readInfo(r))
	}
	return out, nil
}

// Profile is one account the store knows about.
type Profile struct {
	Login       string    `json:"login"`
	DisplayName string    `json:"display_name,omitempty"`
	AvatarURL   string    `json:"avatar_url,omitempty"`
	FirstSeen   time.Time `json:"first_seen"`
	UpdatedAt   time.Time `json:"updated_at"`
	ScanCount   int       `json:"scan_count"`
	Published   bool      `json:"published"`
}

// ListProfiles returns the accounts the store holds, most recently updated
// first. publishedOnly leaves out the ones nobody published.
func (s *Store) ListProfiles(ctx context.Context, limit int, publishedOnly bool) ([]Profile, error) {
	if !s.ready() {
		return nil, ErrNotConfigured
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	q := `SELECT login::text AS login, COALESCE(display_name,'') AS display_name,
	             COALESCE(avatar_url,'') AS avatar_url,
	             first_seen, updated_at, scan_count, published
	      FROM profiles`
	if publishedOnly {
		q += ` WHERE published`
	}
	q += ` ORDER BY updated_at DESC LIMIT $1`
	rows, err := s.c.Query(ctx, q, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Profile, 0, len(rows))
	for _, r := range rows {
		out = append(out, Profile{
			Login: r.text("login"), DisplayName: r.text("display_name"),
			AvatarURL: r.text("avatar_url"), FirstSeen: r.stamp("first_seen"),
			UpdatedAt: r.stamp("updated_at"), ScanCount: r.num("scan_count"),
			Published: r.boolean("published"),
		})
	}
	return out, nil
}

// SetPublished marks an account's page as one that may be linked and
// indexed, or takes that back.
func (s *Store) SetPublished(ctx context.Context, login string, published bool) error {
	if !s.ready() {
		return ErrNotConfigured
	}
	if !ValidLogin(login) {
		return ErrNoRow
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	n, err := s.c.Exec(ctx, `UPDATE profiles SET published = $2, updated_at = now() WHERE login = $1`, login, published)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNoRow
	}
	return nil
}

// Delete removes an account and every scan of it. This is the removal route
// a published page has to have, so it really deletes rather than hiding: the
// foreign key takes the scans with the profile.
func (s *Store) Delete(ctx context.Context, login string) error {
	if !s.ready() {
		return ErrNotConfigured
	}
	if !ValidLogin(login) {
		return ErrNoRow
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	n, err := s.c.Exec(ctx, `DELETE FROM profiles WHERE login = $1`, login)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNoRow
	}
	return nil
}

// clip shortens a string for an error message.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
