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
	apiBase   = "https://api.github.com"
	webBase   = "https://github.com"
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
	if c.Token == "" && !c.ForceAnonymous {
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

// bucketFor classifies a request path into its rate limit pool.
func bucketFor(rawURL string) limiter.Bucket {
	switch {
	case strings.Contains(rawURL, "/graphql"):
		return limiter.GraphQL
	case strings.Contains(rawURL, "/search/code"):
		return limiter.CodeSearch
	case strings.Contains(rawURL, "/search/"):
		return limiter.Search
	case strings.HasPrefix(rawURL, webBase):
		return limiter.HTML
	default:
		return limiter.Core
	}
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
	bucket := bucketFor(rawURL)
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
		if c.Token != "" && !strings.HasPrefix(rawURL, webBase) {
			req.Header.Set("Authorization", "Bearer "+c.Token)
		}
		if strings.HasPrefix(rawURL, apiBase) {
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
			if sleepErr := c.Lim.Sleep(ctx, backoff(attempt)); sleepErr != nil {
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
			return nil, fmt.Errorf("%w: %s", ErrNotFound, rawURL)

		case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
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
			if sleepErr := c.Lim.Sleep(ctx, backoff(attempt)); sleepErr != nil {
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
			return nil
		}
		resp, err := c.do(ctx, http.MethodGet, next, nil, accept)
		if err != nil {
			if errors.Is(err, ErrPaginationCapped) {
				return err
			}
			return err
		}
		goOn, err := fn(resp.Body)
		if err != nil {
			return err
		}
		if !goOn {
			return nil
		}
		next = ""
		if m := linkNext.FindStringSubmatch(resp.Header.Get("Link")); len(m) == 2 {
			next = m[1]
		}
	}
	return nil
}

// PaginateInto collects every page of a list endpoint into a single slice.
func PaginateInto[T any](ctx context.Context, c *Client, path string, maxPages int) ([]T, error) {
	var out []T
	err := c.Paginate(ctx, path, maxPages, func(page []byte) (bool, error) {
		var chunk []T
		if err := json.Unmarshal(page, &chunk); err != nil {
			return false, err
		}
		out = append(out, chunk...)
		return len(chunk) > 0, nil
	})
	if err != nil && !errors.Is(err, ErrPaginationCapped) {
		return out, err
	}
	return out, nil
}

// GraphQLError is one error entry returned by the GraphQL API.
type GraphQLError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// GraphQL runs a query and decodes the data field into out.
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
		// NOT_FOUND on a user lookup is a real answer, not a transport failure.
		joined := strings.Join(msgs, "; ")
		if envelope.Data == nil || string(envelope.Data) == "null" {
			return fmt.Errorf("ghclient: graphql: %s", joined)
		}
		// Partial data with errors: surface data, caller logs the warning.
	}
	if out == nil {
		return nil
	}
	if envelope.Data == nil {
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
