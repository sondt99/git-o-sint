// Package ghclient is the single transport every collector goes through.
//
// It owns authentication, rate limit buckets, ETag revalidation, retries and
// the two non API surfaces this tool needs: GraphQL and plain github.com HTML.
// No collector may construct its own HTTP request.
package ghclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/limiter"
)

// CacheEntry is one previously fetched response.
type CacheEntry struct {
	URL       string
	ETag      string
	LastMod   string
	Status    int
	Body      []byte
	FetchedAt time.Time
}

// Cache is the subset of the store this package needs.
//
// It is an interface rather than a concrete type so the transport does not
// drag a SQLite driver into builds that have no disk to write to, such as a
// serverless function. A nil Cache simply disables revalidation.
type Cache interface {
	GetCache(url string) (*CacheEntry, error)
	PutCache(e *CacheEntry) error
	TouchCache(url string) error
}

const (
	apiHost   = "api.github.com"
	webHost   = "github.com"
	apiBase   = "https://" + apiHost
	webBase   = "https://" + webHost
	userAgent = "gosint"
	// defaultAccept is the media type every ordinary REST call asks for.
	defaultAccept = "application/vnd.github+json"
	// AcceptStar makes the starred list include when each star was given.
	AcceptStar = "application/vnd.github.star+json"
)

// ErrSearchCapped is returned when GitHub refuses to page past its 1000 result
// ceiling. Callers must respond by narrowing the query, not by retrying.
var ErrSearchCapped = errors.New("ghclient: search result ceiling reached (1000)")

// ErrPaginationCapped is returned when an endpoint refuses deep pagination,
// which is how users/{u}/events/public behaves past 300 records.
var ErrPaginationCapped = errors.New("ghclient: endpoint pagination limit reached")

// ErrNotFound is returned for a 404.
var ErrNotFound = errors.New("ghclient: not found")

// NotFound carries what GitHub said along with the 404. The same status
// covers answers that mean different things: a repository that is gone or
// private, and a comparison GitHub cannot make because the two commits share
// no history at all. Only the message tells them apart, and a caller that
// acts on the difference needs it. It wraps ErrNotFound, so errors.Is still
// matches for every caller that only wants to know there was nothing there.
type NotFound struct {
	// Message is GitHub's own wording, cut to a line.
	Message string
	URL     string
}

func (e *NotFound) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("%s: %s", ErrNotFound.Error(), e.URL)
	}
	return fmt.Sprintf("%s: %s: %s", ErrNotFound.Error(), e.URL, e.Message)
}

func (e *NotFound) Unwrap() error { return ErrNotFound }

// NotFoundMessage returns what GitHub said with a 404, and whether the error
// is a 404 at all.
func NotFoundMessage(err error) (string, bool) {
	var nf *NotFound
	if errors.As(err, &nf) {
		return nf.Message, true
	}
	return "", errors.Is(err, ErrNotFound)
}

// errorMessage pulls the "message" field out of an error body. GitHub sends
// one on every REST error. Anything else, including HTML from a proxy, gives
// nothing rather than a line of markup.
func errorMessage(b []byte) string {
	var body struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		return ""
	}
	return snippet([]byte(body.Message))
}

// ErrForbidden is a 403 that is a refusal and not a rate limit: a list too
// large to serve, an organization behind SAML, a repository under a block.
// Asking again gets the same answer, so it is returned at once and says
// nothing about the caller's allowance.
var ErrForbidden = errors.New("ghclient: forbidden")

// ErrNotGitHub is returned for an address that is not GitHub's. Every address
// this client requests is one it built, or one GitHub handed it as the next
// page, so anything else is a mistake or an attempt to send it somewhere.
var ErrNotGitHub = errors.New("ghclient: not a GitHub address")

// Client talks to GitHub.
type Client struct {
	HTTP    *http.Client
	Token   string
	Lim     *limiter.Limiter
	Store   Cache
	Verbose bool
	// ForceAnonymous suppresses token discovery, for deliberately running
	// against only the surfaces that need no credential.
	ForceAnonymous bool

	// OnCall is an optional hook for UI progress reporting.
	OnCall func(bucket limiter.Bucket, method, url string, status int, cached bool)
}

// Option configures a Client.
type Option func(*Client)

// WithStore attaches a cache. Without one, every call hits the network.
func WithStore(s Cache) Option { return func(c *Client) { c.Store = s } }

// WithToken sets the token explicitly, bypassing discovery.
func WithToken(t string) Option { return func(c *Client) { c.Token = t } }

// WithVerbose logs every call to stderr.
func WithVerbose(v bool) Option { return func(c *Client) { c.Verbose = v } }

// WithAnonymous runs with no credential at all, using only the surfaces that
// need none.
func WithAnonymous(v bool) Option { return func(c *Client) { c.ForceAnonymous = v } }

// New builds a client, discovering a token if one was not supplied.
func New(opts ...Option) *Client {
	c := &Client{
		HTTP: &http.Client{Timeout: 45 * time.Second},
		Lim:  limiter.New(),
	}
	for _, o := range opts {
		o(c)
	}
	if c.ForceAnonymous {
		// "No credential at all" has to hold whatever else was passed in. A
		// token given alongside used to be kept, and sent.
		c.Token = ""
	} else if c.Token == "" {
		c.Token = DiscoverToken()
	}
	if c.Token == "" {
		// GitHub answers an unauthenticated caller with a far smaller budget,
		// so the limiter has to be told before the first call rather than
		// discovering it through 403s.
		c.Lim.SetAnonymous()
	}
	return c
}

// Anonymous reports whether this client has no credential. Collectors use it
// to skip surfaces that cannot work at all without one, instead of generating
// a storm of 403s.
func (c *Client) Anonymous() bool { return c.Token == "" }

// DiscoverToken looks for a token in the environment, then falls back to the
// gh CLI. Running unauthenticated is 60 calls per hour and makes this tool
// useless, so callers should treat an empty result as a hard error.
func DiscoverToken() string {
	// GITOSINT_TOKEN is the name from before the project was renamed. It is
	// still read so an existing setup keeps working.
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "GOSINT_TOKEN", "GITOSINT_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	if err == nil {
		return strings.TrimSpace(string(out))
	}
	return ""
}

// target is where a request is going, worked out once from its address.
type target struct {
	// api is true for the REST and GraphQL host, false for github.com pages.
	api    bool
	bucket limiter.Bucket
}

// classify reads an address into the host it is for and the rate limit pool
// it spends from, and refuses one that is not GitHub's.
//
// The pool is decided by the endpoint, which is the path on the API host. It
// used to be decided by looking for "/graphql" and "/search/" anywhere in the
// address, so the releases of a repository called graphql-js were charged to
// the GraphQL pool, which an anonymous caller does not have: the request was
// refused without being sent.
func classify(rawURL string) (target, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return target{}, fmt.Errorf("%w: %q", ErrNotGitHub, rawURL)
	}
	switch strings.ToLower(u.Host) {
	case apiHost:
		switch {
		case u.Path == "/graphql":
			return target{api: true, bucket: limiter.GraphQL}, nil
		case u.Path == "/search/code":
			return target{api: true, bucket: limiter.CodeSearch}, nil
		case strings.HasPrefix(u.Path, "/search/"):
			return target{api: true, bucket: limiter.Search}, nil
		}
		return target{api: true, bucket: limiter.Core}, nil
	case webHost:
		return target{bucket: limiter.HTML}, nil
	}
	return target{}, fmt.Errorf("%w: %q", ErrNotGitHub, rawURL)
}

// bucketFor is the rate limit pool an address spends from. An address that
// is not GitHub's spends from none, and is never requested.
func bucketFor(rawURL string) limiter.Bucket {
	to, err := classify(rawURL)
	if err != nil {
		return ""
	}
	return to.bucket
}

// rateLimited tells a 403 or 429 that means "slow down" from a 403 that means
// "no". GitHub uses 403 for both. A refusal treated as a rate limit closed
// the whole pool: one repository whose contributor list is too large to
// serve, and every later request in the scan failed unsent, reported as the
// token being used up.
func rateLimited(status int, h http.Header, body []byte) bool {
	if status == http.StatusTooManyRequests || h.Get("Retry-After") != "" {
		return true
	}
	if h.Get("X-RateLimit-Remaining") == "0" {
		return true
	}
	text := strings.ToLower(string(body))
	return strings.Contains(text, "rate limit") || strings.Contains(text, "abuse detection")
}

// rawResponse is one completed HTTP exchange.
type rawResponse struct {
	Status int
	Body   []byte
	Header http.Header
	Cached bool
}

// do performs one request with limiter, cache, retry and error mapping.
func (c *Client) do(ctx context.Context, method, rawURL string, body []byte, accept string) (*rawResponse, error) {
	to, err := classify(rawURL)
	if err != nil {
		return nil, err
	}
	bucket := to.bucket
	cacheable := method == http.MethodGet && c.Store != nil
	// The same URL answers with a different body under a different media
	// type: /users/{u}/starred only includes starred_at when asked for the
	// star media type. Caching by URL alone would hand one shape back to a
	// caller that asked for the other, so anything but the default media
	// type becomes part of the cache key.
	cacheKey := rawURL
	if accept != "" && accept != defaultAccept {
		cacheKey = rawURL + "#accept=" + accept
	}

	var cached *CacheEntry
	if cacheable {
		if e, err := c.Store.GetCache(cacheKey); err == nil {
			cached = e
		}
	}

	const maxAttempts = 4
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := c.Lim.Acquire(ctx, bucket); err != nil {
			// When GitHub itself closed the bucket (a 403 on the previous
			// attempt), keep its message: "budget exhausted" alone does not
			// say whether the limit was ours or the server's.
			if lastErr != nil && errors.Is(err, limiter.ErrExhausted) {
				return nil, fmt.Errorf("%w (GitHub said: %v)", err, lastErr)
			}
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", userAgent)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		// The token goes to the API host and nowhere else. It used to go to
		// anything that did not start with the address of github.com.
		if c.Token != "" && to.api {
			req.Header.Set("Authorization", "Bearer "+c.Token)
		}
		if to.api {
			req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if cached != nil && cached.ETag != "" {
			req.Header.Set("If-None-Match", cached.ETag)
		}

		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = err
			if sleepErr := c.pause(ctx, attempt, maxAttempts); sleepErr != nil {
				return nil, sleepErr
			}
			continue
		}
		data, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}

		c.observeLimits(bucket, resp.Header)
		if c.Verbose {
			fmt.Fprintf(os.Stderr, "[gosint] %s %s -> %d (%s)\n", method, rawURL, resp.StatusCode, bucket)
		}
		if c.OnCall != nil {
			c.OnCall(bucket, method, rawURL, resp.StatusCode, resp.StatusCode == http.StatusNotModified)
		}

		switch {
		case resp.StatusCode == http.StatusNotModified && cached != nil:
			_ = c.Store.TouchCache(cacheKey)
			return &rawResponse{Status: http.StatusOK, Body: cached.Body, Header: resp.Header, Cached: true}, nil

		case resp.StatusCode == http.StatusNotFound:
			return nil, &NotFound{Message: errorMessage(data), URL: rawURL}

		case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
			if !rateLimited(resp.StatusCode, resp.Header, data) {
				return nil, fmt.Errorf("%w: %s: %s", ErrForbidden, rawURL, snippet(data))
			}
			wait := retryAfter(resp.Header)
			if wait == 0 {
				wait = backoff(attempt)
			}
			c.Lim.Penalise(bucket, wait)
			lastErr = fmt.Errorf("ghclient: %d from %s: %s", resp.StatusCode, rawURL, snippet(data))
			if attempt == maxAttempts {
				return nil, lastErr
			}
			continue

		case resp.StatusCode == http.StatusUnprocessableEntity:
			msg := string(data)
			if strings.Contains(msg, "first 1000 search results") {
				return nil, ErrSearchCapped
			}
			if strings.Contains(msg, "pagination is limited") {
				return nil, ErrPaginationCapped
			}
			return nil, fmt.Errorf("ghclient: 422 from %s: %s", rawURL, snippet(data))

		case resp.StatusCode >= 500:
			lastErr = fmt.Errorf("ghclient: %d from %s", resp.StatusCode, rawURL)
			if sleepErr := c.pause(ctx, attempt, maxAttempts); sleepErr != nil {
				return nil, sleepErr
			}
			continue

		case resp.StatusCode >= 400:
			return nil, fmt.Errorf("ghclient: %d from %s: %s", resp.StatusCode, rawURL, snippet(data))
		}

		if cacheable {
			_ = c.Store.PutCache(&CacheEntry{
				URL:     cacheKey,
				ETag:    resp.Header.Get("ETag"),
				LastMod: resp.Header.Get("Last-Modified"),
				Status:  resp.StatusCode,
				Body:    data,
			})
		}
		return &rawResponse{Status: resp.StatusCode, Body: data, Header: resp.Header}, nil
	}
	return nil, fmt.Errorf("ghclient: giving up after %d attempts: %w", maxAttempts, lastErr)
}

// pause backs off before another attempt. After the last attempt there is no
// other, and nothing to wait for: it used to sleep sixteen seconds and then
// return the error it already had.
func (c *Client) pause(ctx context.Context, attempt, maxAttempts int) error {
	if attempt >= maxAttempts {
		return nil
	}
	return c.Lim.Sleep(ctx, backoff(attempt))
}

func (c *Client) observeLimits(bucket limiter.Bucket, h http.Header) {
	rem, err1 := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	reset, err2 := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	if err1 == nil && err2 == nil {
		c.Lim.Observe(bucket, rem, reset)
	}
}

func retryAfter(h http.Header) time.Duration {
	if v := h.Get("Retry-After"); v != "" {
		if secs, err := strconv.Atoi(v); err == nil {
			return time.Duration(secs) * time.Second
		}
	}
	// The reset is only how long to wait when the allowance is spent. Every
	// response carries it, and with allowance left it says when the hour
	// rolls over, not when to come back.
	if h.Get("X-RateLimit-Remaining") != "0" {
		return 0
	}
	if v := h.Get("X-RateLimit-Reset"); v != "" {
		if ts, err := strconv.ParseInt(v, 10, 64); err == nil {
			if d := time.Until(time.Unix(ts, 0)); d > 0 {
				return d
			}
		}
	}
	return 0
}

func backoff(attempt int) time.Duration {
	d := time.Duration(1<<uint(attempt)) * time.Second
	if d > 60*time.Second {
		d = 60 * time.Second
	}
	return d
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

// GetJSON fetches one REST resource and decodes it into out.
func (c *Client) GetJSON(ctx context.Context, path string, out any) error {
	resp, err := c.do(ctx, http.MethodGet, c.restURL(path), nil, defaultAccept)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(resp.Body, out)
}

// GetAcceptJSON fetches one REST resource asking for a media type of its
// own, and decodes it. Code search needs this: without its text match type
// the answer carries no passage to check a hit against.
func (c *Client) GetAcceptJSON(ctx context.Context, path, accept string, out any) error {
	if accept == "" {
		accept = defaultAccept
	}
	resp, err := c.do(ctx, http.MethodGet, c.restURL(path), nil, accept)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(resp.Body, out)
}

func (c *Client) restURL(path string) string {
	if strings.HasPrefix(path, "http") {
		return path
	}
	return apiBase + "/" + strings.TrimPrefix(path, "/")
}

var linkNext = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// Paginate walks every page of a list endpoint, calling fn with each page's
// raw JSON array. fn returning false stops the walk early.
//
// maxPages of 0 means no client side limit. Endpoints that refuse deep
// pagination return ErrPaginationCapped, which is reported but not fatal.
func (c *Client) Paginate(ctx context.Context, path string, maxPages int, fn func(page []byte) (bool, error)) error {
	return c.PaginateAccept(ctx, path, defaultAccept, maxPages, fn)
}

// PaginateAccept is Paginate with an explicit media type, for the few
// endpoints that only return a field when asked for it by name.
func (c *Client) PaginateAccept(ctx context.Context, path, accept string, maxPages int, fn func(page []byte) (bool, error)) error {
	_, err := c.PaginateMore(ctx, path, accept, maxPages, fn)
	return err
}

// PaginateMore is PaginateAccept that also reports whether the walk was
// stopped by maxPages while GitHub was offering another page.
//
// That is the one fact a caller needs to say honestly that a list was cut
// short, and it cannot be worked out from the rows. "The last page was full"
// is true of a list that ends exactly on a page boundary, and "more rows
// than the cap" is never true of a walk the cap itself stopped.
func (c *Client) PaginateMore(ctx context.Context, path, accept string, maxPages int, fn func(page []byte) (bool, error)) (more bool, err error) {
	if accept == "" {
		accept = defaultAccept
	}
	next := c.restURL(path)
	if !strings.Contains(next, "per_page=") {
		sep := "?"
		if strings.Contains(next, "?") {
			sep = "&"
		}
		next += sep + "per_page=100"
	}
	for page := 1; next != ""; page++ {
		if maxPages > 0 && page > maxPages {
			return true, nil
		}
		resp, err := c.do(ctx, http.MethodGet, next, nil, accept)
		if err != nil {
			return false, err
		}
		goOn, err := fn(resp.Body)
		if err != nil {
			return false, err
		}
		next = ""
		if m := linkNext.FindStringSubmatch(resp.Header.Get("Link")); len(m) == 2 {
			next = m[1]
		}
		if !goOn {
			// The caller had enough. Whether GitHub had more is still true
			// or false, and is reported either way.
			return next != "", nil
		}
	}
	return false, nil
}

// PaginateInto collects every page of a list endpoint into a single slice.
//
// An error does not mean nothing was read: the pages collected before it are
// returned with it, and ErrPaginationCapped in particular means the list is
// good as far as it goes and GitHub will not serve the rest. That one used to
// be swallowed here, which made a capped list look like a complete one.
func PaginateInto[T any](ctx context.Context, c *Client, path string, maxPages int) ([]T, error) {
	out, _, err := ListInto[T](ctx, c, path, maxPages)
	return out, err
}

// ListInto is PaginateInto that also reports whether maxPages stopped the
// walk while GitHub was offering another page.
func ListInto[T any](ctx context.Context, c *Client, path string, maxPages int) (out []T, more bool, err error) {
	more, err = c.PaginateMore(ctx, path, defaultAccept, maxPages, func(page []byte) (bool, error) {
		// No body is an empty list. GitHub answers 204 with nothing at all
		// for the contributors of a repository that has no commits, and
		// that was reported as a failure to parse.
		if len(bytes.TrimSpace(page)) == 0 {
			return false, nil
		}
		var chunk []T
		if err := json.Unmarshal(page, &chunk); err != nil {
			return false, err
		}
		out = append(out, chunk...)
		return len(chunk) > 0, nil
	})
	return out, more, err
}

// GraphQLError is one error entry returned by the GraphQL API.
type GraphQLError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// PartialError means GraphQL answered with data and with errors: part of
// what was asked for is missing, typically because an organization puts its
// repositories behind single sign on. The data that did arrive has been
// decoded. The caller decides whether it is enough to use, and has to say
// that something is missing.
type PartialError struct {
	Errors []GraphQLError
}

func (e *PartialError) Error() string {
	msgs := make([]string, 0, len(e.Errors))
	for _, one := range e.Errors {
		msgs = append(msgs, one.Message)
	}
	return "ghclient: graphql answered only in part: " + strings.Join(msgs, "; ")
}

// GraphQL runs a query and decodes the data field into out. When the answer
// carries errors beside its data, out is filled and a *PartialError returned.
func (c *Client) GraphQL(ctx context.Context, query string, vars map[string]any, out any) error {
	payload, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, http.MethodPost, apiBase+"/graphql", payload, "application/vnd.github+json")
	if err != nil {
		return err
	}
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []GraphQLError  `json:"errors"`
	}
	if err := json.Unmarshal(resp.Body, &envelope); err != nil {
		return err
	}
	if len(envelope.Errors) > 0 {
		msgs := make([]string, 0, len(envelope.Errors))
		for _, e := range envelope.Errors {
			msgs = append(msgs, e.Message)
		}
		if envelope.Data == nil || string(envelope.Data) == "null" {
			return fmt.Errorf("ghclient: graphql: %s", strings.Join(msgs, "; "))
		}
		// Data and errors together. The data is handed over and the errors
		// with it: returning nil here, as this once did, reported a year
		// with half its repositories missing as a complete year.
		if out != nil {
			if err := json.Unmarshal(envelope.Data, out); err != nil {
				return err
			}
		}
		return &PartialError{Errors: envelope.Errors}
	}
	if out == nil {
		return nil
	}
	if envelope.Data == nil || string(envelope.Data) == "null" {
		return errors.New("ghclient: graphql returned no data")
	}
	return json.Unmarshal(envelope.Data, out)
}

// GetHTML fetches a github.com page. This is used only where no API exists,
// currently the advisory credit search, and it is the one fragile surface in
// the tool.
func (c *Client) GetHTML(ctx context.Context, path string, query url.Values) ([]byte, error) {
	u := webBase + "/" + strings.TrimPrefix(path, "/")
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	resp, err := c.do(ctx, http.MethodGet, u, nil, "text/html,application/xhtml+xml")
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// GetRaw fetches an arbitrary absolute URL, used for .patch endpoints which
// cost no API quota at all.
func (c *Client) GetRaw(ctx context.Context, absURL string) ([]byte, error) {
	resp, err := c.do(ctx, http.MethodGet, absURL, nil, "*/*")
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// RateSnapshot exposes the limiter state for the status bar.
func (c *Client) RateSnapshot() []limiter.Snapshot { return c.Lim.Snapshot() }

// Whoami returns the login of the authenticated token holder, or "" when the
// client is unauthenticated.
func (c *Client) Whoami(ctx context.Context) string {
	if c.Token == "" {
		return ""
	}
	var u struct {
		Login string `json:"login"`
	}
	if err := c.GetJSON(ctx, "/user", &u); err != nil {
		return ""
	}
	return u.Login
}
