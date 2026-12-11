package pgstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// This file is the transport: how a statement reaches the database.
//
// It speaks the database's HTTPS endpoint rather than the Postgres wire
// protocol on port 5432, for three measured reasons.
//
//  1. It was the only one that could be verified. Port 5432 is refused from
//     the network this was built on, inside its sandbox and outside it, so a
//     wire protocol driver could not be run against the real database even
//     once. Shipping a storage layer whose every statement is a guess is the
//     opposite of what this project is for.
//  2. A serverless function has no connection to pool. Every instance that
//     wakes would open its own pool, use it for one request and be killed;
//     over HTTPS there is nothing to open, nothing to leak and no cold start
//     spent connecting.
//  3. Everything needed was measured and works: parameters are bound and not
//     interpolated, a batch runs as one transaction and a failure inside it
//     rolls the whole batch back, and bytea round trips through hex.
//
// What it gives up is portability to a Postgres that is not this one. The
// seam is here: another transport implements the same two methods and
// nothing above this file changes.

const (
	// isolation is asked for on every batch. A batch is the only
	// transaction this transport has, and it is short.
	isolation = "ReadCommitted"
	// maxAnswer caps one answer. A listing is small and a report comes back
	// as one hex string, which is twice the stored bytes.
	maxAnswer = 48 << 20
	// httpTimeout bounds one request end to end.
	httpTimeout = 20 * time.Second
)

// row is one row of an answer, every value as text. Raw text output is asked
// for on purpose: a value whose Go type depends on what the server felt like
// sending is a value that breaks in production and not in a test.
type row map[string]*string

// text returns a column as a string, empty when it is null or absent.
func (r row) text(col string) string {
	if v, ok := r[col]; ok && v != nil {
		return *v
	}
	return ""
}

// num returns a column as an int. A value that is not a number is zero:
// every caller of this is a count or an id read back from a column the
// schema declares as an integer.
func (r row) num(col string) int {
	n, _ := strconv.Atoi(r.text(col))
	return n
}

func (r row) int64(col string) int64 {
	n, _ := strconv.ParseInt(r.text(col), 10, 64)
	return n
}

// boolean reads Postgres's text form of a boolean, which is "t" or "f".
func (r row) boolean(col string) bool { return r.text(col) == "t" }

// stamp reads a timestamptz as Postgres writes it in text form. A value that
// cannot be read comes back as the zero time rather than as an error: a
// listing with a missing date is still a listing.
func (r row) stamp(col string) time.Time {
	s := r.text(col)
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999-07",
		"2006-01-02 15:04:05.999999-07:00",
		"2006-01-02T15:04:05.999999Z07:00",
		time.RFC3339Nano,
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// textArray reads Postgres's text form of a one dimensional array, which is
// what a text[] column comes back as.
//
// It is walked rather than split on commas: a quoted element may hold a
// comma, a quote or a backslash, and splitting loses them. The data this
// reads today is collector names, which hold none of that, so the careful
// version is here for the column and not for the caller.
func (r row) textArray(col string) []string {
	s := strings.TrimSpace(r.text(col))
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return nil
	}
	s = s[1 : len(s)-1]
	if s == "" {
		return nil
	}
	var (
		out     []string
		cur     strings.Builder
		quoted  bool
		escaped bool
	)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			cur.WriteByte(c)
			escaped = false
		case c == '\\':
			escaped = true
		case c == '"':
			quoted = !quoted
		case c == ',' && !quoted:
			out = append(out, unquotedNULL(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	return append(out, unquotedNULL(cur.String()))
}

// unquotedNULL turns the bare word NULL, which Postgres writes for a null
// element, into the empty string. A quoted "NULL" is the text and reaches
// here already unquoted, so the two cannot be confused.
func unquotedNULL(s string) string {
	if s == "NULL" {
		return ""
	}
	return s
}

// statement is one query and its parameters.
type statement struct {
	Query  string `json:"query"`
	Params []any  `json:"params"`
}

// conn is the transport. It holds the credential and never gives it out.
type conn struct {
	client   *http.Client
	endpoint string
	secret   string
	host     string
}

// newConn builds the transport from a connection string.
func newConn(connString string) (*conn, error) {
	connString = strings.TrimSpace(connString)
	if connString == "" {
		return nil, ErrNotConfigured
	}
	u, err := url.Parse(connString)
	if err != nil || u.Host == "" {
		// Not wrapped: a parse error quotes the string it was given.
		return nil, errors.New("pgstore: the connection string could not be read")
	}
	switch u.Scheme {
	case "postgres", "postgresql":
	default:
		return nil, errors.New("pgstore: the connection string is not a postgres one")
	}
	host := u.Hostname()
	if host == "" || u.User == nil {
		return nil, errors.New("pgstore: the connection string names no host or no user")
	}
	return &conn{
		client:   &http.Client{Timeout: httpTimeout},
		endpoint: "https://" + host + "/sql",
		secret:   connString,
		host:     host,
	}, nil
}

// answer is one statement's result.
type answer struct {
	Rows     []row `json:"rows"`
	RowCount int   `json:"rowCount"`
}

// failure is what the endpoint sends with a status that is not success.
type failure struct {
	Message string `json:"message"`
	Code    string `json:"code"`
}

// post sends a body and reads the answer. It is the only place the
// credential is used, and the only place an error from the database is
// turned into one that may be shown.
func (c *conn) post(ctx context.Context, body any, batch bool) ([]byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("pgstore: the statement could not be encoded: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("pgstore: %w", scrubErr(err, c.host))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Neon-Connection-String", c.secret)
	// Every value comes back as text, so nothing depends on a type the
	// server chose.
	req.Header.Set("Neon-Raw-Text-Output", "true")
	req.Header.Set("Neon-Array-Mode", "false")
	if batch {
		req.Header.Set("Neon-Batch-Isolation-Level", isolation)
	}

	res, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("pgstore: the database could not be reached: %w", scrubErr(err, c.host))
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	if err != nil {
		return nil, fmt.Errorf("pgstore: the answer could not be read: %w", scrubErr(err, c.host))
	}
	if len(data) > maxAnswer {
		return nil, errors.New("pgstore: the answer is larger than this will read")
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var f failure
		_ = json.Unmarshal(data, &f)
		if f.Message == "" {
			// Not the body: it may be a proxy's HTML, or quote what was
			// sent, which includes a report.
			return nil, fmt.Errorf("pgstore: the database answered %d", res.StatusCode)
		}
		return nil, &DBError{Code: f.Code, Message: scrubErr(errors.New(f.Message), c.host).Error()}
	}
	return data, nil
}

// DBError is an error the database itself reported, with its SQLSTATE. The
// message has already had anything host shaped taken out of it.
type DBError struct {
	Code    string
	Message string
}

func (e *DBError) Error() string {
	if e.Code == "" {
		return "pgstore: " + e.Message
	}
	return fmt.Sprintf("pgstore: %s (%s)", e.Message, e.Code)
}

// Query runs one statement and returns its rows.
func (c *conn) Query(ctx context.Context, sql string, params ...any) ([]row, error) {
	if params == nil {
		params = []any{}
	}
	data, err := c.post(ctx, statement{Query: sql, Params: params}, false)
	if err != nil {
		return nil, err
	}
	var out answer
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, errors.New("pgstore: the database answered something that is not its own format")
	}
	return out.Rows, nil
}

// QueryOne returns the first row, or ErrNoRow when there is none.
func (c *conn) QueryOne(ctx context.Context, sql string, params ...any) (row, error) {
	rows, err := c.Query(ctx, sql, params...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrNoRow
	}
	return rows[0], nil
}

// Exec runs one statement and returns how many rows it touched.
func (c *conn) Exec(ctx context.Context, sql string, params ...any) (int, error) {
	if params == nil {
		params = []any{}
	}
	data, err := c.post(ctx, statement{Query: sql, Params: params}, false)
	if err != nil {
		return 0, err
	}
	var out answer
	if err := json.Unmarshal(data, &out); err != nil {
		return 0, errors.New("pgstore: the database answered something that is not its own format")
	}
	return out.RowCount, nil
}

// batchBody is what a transaction is sent as.
type batchBody struct {
	Queries []statement `json:"queries"`
}

// batchAnswer is what comes back from one.
type batchAnswer struct {
	Results []answer `json:"results"`
}

// Batch runs several statements as one transaction. Measured: a failure in
// any of them rolls back every one, and nothing is left behind.
func (c *conn) Batch(ctx context.Context, stmts []statement) ([]answer, error) {
	if len(stmts) == 0 {
		return nil, nil
	}
	for i := range stmts {
		if stmts[i].Params == nil {
			stmts[i].Params = []any{}
		}
	}
	data, err := c.post(ctx, batchBody{Queries: stmts}, true)
	if err != nil {
		return nil, err
	}
	var out batchAnswer
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, errors.New("pgstore: the database answered something that is not its own format")
	}
	if len(out.Results) != len(stmts) {
		return nil, fmt.Errorf("pgstore: %d statements were sent and %d results came back", len(stmts), len(out.Results))
	}
	return out.Results, nil
}

// hostLike matches anything shaped like a host or a whole connection string,
// so a message carrying one is cleaned even when scrubErr was not told which
// host to look for.
var hostLike = regexp.MustCompile(`(?i)postgres(?:ql)?://\S+|\b[a-z0-9][a-z0-9.-]*\.(?:neon\.tech|rds\.amazonaws\.com|supabase\.co|postgres\.database\.azure\.com|cockroachlabs\.cloud)\b(?::\d+)?`)

// scrubErr takes the database host, and anything else that could name it,
// out of an error. The transport writes the address it was asking into its
// own errors, and those errors reach a visitor.
func scrubErr(err error, host string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if host != "" {
		msg = strings.ReplaceAll(msg, host, "the database")
	}
	msg = hostLike.ReplaceAllString(msg, "the database")
	return errors.New(msg)
}
