// Package outside reaches the public services that are not GitHub: package
// registries, Keybase, the Wayback Machine and the like.
//
// It is a separate client from the GitHub one on purpose. The GitHub client
// carries a token, and the surest way never to send that token anywhere else
// is for the code that talks to anywhere else not to have it.
package outside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrNotFound is what a service answers when it has nothing by that name.
// It is an answer, not a failure.
var ErrNotFound = errors.New("not found")

// ErrNotAllowed is returned for a URL this client will not fetch.
var ErrNotAllowed = errors.New("not a service this tool asks")

// StatusError is any other answer that is not a success.
type StatusError struct {
	Host string
	Code int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s answered %d %s", e.Host, e.Code, http.StatusText(e.Code))
}

// hosts is every host this client will talk to. The list is closed: an
// address read out of somebody's profile is never fetched, because the
// account being looked at chooses what it says, and a tool that fetches
// whatever it is pointed at can be pointed at the machine it runs on.
var hosts = map[string]bool{
	"keybase.io":         true,
	"crates.io":          true,
	"registry.npmjs.org": true,
	"pypi.org":           true,
	"gitlab.com":         true,
	"hub.docker.com":     true,
	"hn.algolia.com":     true,
	"web.archive.org":    true,
	"gravatar.com":       true,
	"api.gravatar.com":   true,
}

// Allowed reports whether a host is one this client asks.
func Allowed(host string) bool { return hosts[strings.ToLower(host)] }

const (
	// defaultMaxBody bounds one response. A registry record for a popular
	// package runs to a few megabytes.
	defaultMaxBody = 8 << 20
	// defaultGap is the least time between two requests to one host. These
	// services are free and asked without a key, and a scan has no need to
	// hurry them.
	defaultGap     = 400 * time.Millisecond
	defaultTimeout = 20 * time.Second
	// userAgent names the tool and nothing else. Some of these services ask
	// clients to identify themselves, and none of them is owed who runs it.
	userAgent = "gosint"
)

// Client fetches from the services in the closed list above.
type Client struct {
	// HTTP is replaceable so tests can serve canned answers.
	HTTP *http.Client
	// Sleep waits between requests to one host. Tests replace it.
	Sleep   func(ctx context.Context, d time.Duration) error
	Gap     time.Duration
	MaxBody int64

	mu   sync.Mutex
	last map[string]time.Time
	// asked counts requests made, by host.
	asked map[string]int
}

// New returns a client with the defaults.
func New() *Client {
	c := &Client{Gap: defaultGap, MaxBody: defaultMaxBody, last: map[string]time.Time{}, asked: map[string]int{}}
	c.HTTP = &http.Client{
		Timeout: defaultTimeout,
		// A redirect is followed only to another host in the list, and
		// never far.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" || !Allowed(req.URL.Hostname()) {
				return ErrNotAllowed
			}
			return nil
		},
	}
	c.Sleep = func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	return c
}

// Asked returns how many requests were made to each host so far.
func (c *Client) Asked() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int, len(c.asked))
	for h, n := range c.asked {
		out[h] = n
	}
	return out
}

// pace waits until the host may be asked again.
func (c *Client) pace(ctx context.Context, host string) error {
	c.mu.Lock()
	wait := time.Duration(0)
	if last, ok := c.last[host]; ok {
		wait = c.Gap - time.Since(last)
	}
	c.mu.Unlock()
	if wait > 0 {
		if err := c.Sleep(ctx, wait); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.last[host] = time.Now()
	c.asked[host]++
	c.mu.Unlock()
	return nil
}

// Get fetches one URL and returns its body. A 404 is ErrNotFound.
func (c *Client) Get(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotAllowed, err)
	}
	host := strings.ToLower(u.Hostname())
	// The port is part of the rule: a listed name on another port is some
	// other service.
	if u.Scheme != "https" || !Allowed(host) || u.Port() != "" || u.User != nil {
		return nil, fmt.Errorf("%w: %s", ErrNotAllowed, host)
	}
	if err := c.pace(ctx, host); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json, text/html;q=0.8, */*;q=0.5")
	res, err := c.HTTP.Do(req)
	if err != nil {
		// Name the host and not the URL: the URL holds what was asked.
		if errors.Is(err, ErrNotAllowed) {
			return nil, fmt.Errorf("%w: %s redirected elsewhere", ErrNotAllowed, host)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%s could not be reached: %w", host, unwrapURL(err))
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone {
		return nil, ErrNotFound
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, &StatusError{Host: host, Code: res.StatusCode}
	}
	max := c.MaxBody
	if max <= 0 {
		max = defaultMaxBody
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err != nil {
		return nil, fmt.Errorf("%s: reading the answer: %w", host, err)
	}
	if int64(len(body)) > max {
		return nil, fmt.Errorf("%s answered with more than %d bytes, which is not read", host, max)
	}
	return body, nil
}

// unwrapURL drops the *url.Error wrapper, whose text repeats the full URL.
func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// GetJSON fetches one URL and decodes its body. An empty body is ErrNotFound:
// at least one of these services answers 200 with nothing for a name it does
// not have.
func (c *Client) GetJSON(ctx context.Context, rawURL string, out any) error {
	body, err := c.Get(ctx, rawURL)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return ErrNotFound
	}
	if err := json.Unmarshal(body, out); err != nil {
		u, _ := url.Parse(rawURL)
		return fmt.Errorf("%s answered something that is not the expected JSON: %w", u.Hostname(), err)
	}
	return nil
}
