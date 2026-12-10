// Package limiter enforces GitHub's independent rate limit buckets.
//
// GitHub does not run one limit, it runs several with different windows, and
// they were measured directly rather than taken from documentation:
//
//	core        5000 per hour
//	graphql     5000 points per hour
//	search      30 per MINUTE
//	code_search 10 per MINUTE
//
// The search bucket is the real bottleneck for this tool, so the collectors are
// designed to push work onto core and graphql wherever possible.
package limiter

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrExhausted is returned when a bucket is empty and will not refill within
// MaxWait. Callers should treat it as "this surface is done for now", record a
// warning and move on, rather than stalling the whole scan.
var ErrExhausted = errors.New("limiter: rate limit budget exhausted")

// DefaultMaxWait is how long Acquire will sleep for a refill before giving up.
// It is long enough to ride out the one minute search window and a typical
// Retry-After, and short enough that an empty hourly bucket fails fast instead
// of hanging a scan for most of an hour. The anonymous core budget is 60 calls
// per hour, so without this an anonymous run would simply appear to freeze.
const DefaultMaxWait = 90 * time.Second

// Bucket names a rate limit pool.
type Bucket string

const (
	Core       Bucket = "core"
	GraphQL    Bucket = "graphql"
	Search     Bucket = "search"
	CodeSearch Bucket = "code_search"
	// HTML covers github.com page fetches, which are not an API bucket at all.
	// We self throttle to stay a polite client.
	HTML Bucket = "html"
)

// bucket is one token bucket with a refill window.
type bucket struct {
	mu        sync.Mutex
	limit     int
	remaining int
	window    time.Duration
	resetAt   time.Time
	// minGap spaces calls out inside the window instead of bursting.
	minGap time.Duration
	lastAt time.Time
}

func (b *bucket) refillLocked(now time.Time) {
	if now.After(b.resetAt) {
		b.remaining = b.limit
		b.resetAt = now.Add(b.window)
	}
}

// Limiter holds every bucket and blocks callers until their bucket allows a call.
type Limiter struct {
	buckets map[Bucket]*bucket
	// Sleep is swappable so tests do not actually wait.
	Sleep func(context.Context, time.Duration) error
	// MaxWait bounds how long Acquire sleeps for a refill. Zero means wait
	// however long it takes.
	MaxWait time.Duration
}

// New builds a limiter preloaded with GitHub's measured limits.
func New() *Limiter {
	return &Limiter{
		buckets: map[Bucket]*bucket{
			Core:       {limit: 5000, remaining: 5000, window: time.Hour, minGap: 40 * time.Millisecond},
			GraphQL:    {limit: 5000, remaining: 5000, window: time.Hour, minGap: 60 * time.Millisecond},
			Search:     {limit: 30, remaining: 30, window: time.Minute, minGap: 2100 * time.Millisecond},
			CodeSearch: {limit: 10, remaining: 10, window: time.Minute, minGap: 6200 * time.Millisecond},
			HTML:       {limit: 60, remaining: 60, window: time.Minute, minGap: 900 * time.Millisecond},
		},
		Sleep:   sleepCtx,
		MaxWait: DefaultMaxWait,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Acquire blocks until one call against b is permitted, or ctx is cancelled.
func (l *Limiter) Acquire(ctx context.Context, name Bucket) error {
	b, ok := l.buckets[name]
	if !ok {
		return fmt.Errorf("limiter: unknown bucket %q", name)
	}
	for {
		b.mu.Lock()
		now := time.Now()
		b.refillLocked(now)

		if gap := b.minGap - now.Sub(b.lastAt); gap > 0 && !b.lastAt.IsZero() {
			b.mu.Unlock()
			if err := l.Sleep(ctx, gap); err != nil {
				return err
			}
			continue
		}
		if b.remaining <= 0 {
			wait := time.Until(b.resetAt)
			b.mu.Unlock()
			if wait < time.Second {
				wait = time.Second
			}
			if l.MaxWait > 0 && wait > l.MaxWait {
				return fmt.Errorf("%w: %s bucket refills in %s", ErrExhausted, name, wait.Round(time.Second))
			}
			if err := l.Sleep(ctx, wait); err != nil {
				return err
			}
			continue
		}
		b.remaining--
		b.lastAt = time.Now()
		b.mu.Unlock()
		return nil
	}
}

// SetAnonymous switches to the budgets GitHub gives an unauthenticated
// caller. Measured against the live API on 2026-12-11:
//
//	core     60 per hour   (an authenticated caller gets 5000)
//	search   10 per minute (authenticated gets 30)
//	graphql   0            GraphQL is entirely unavailable without a token
//
// Without this, an anonymous run would pace itself as if it had 5000 core
// calls, burn its 60 in seconds and then hammer a wall it cannot see.
func (l *Limiter) SetAnonymous() {
	set := func(name Bucket, limit int, window, gap time.Duration) {
		b, ok := l.buckets[name]
		if !ok {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		b.limit, b.remaining, b.window, b.minGap = limit, limit, window, gap
		b.resetAt = time.Now().Add(window)
	}
	set(Core, 60, time.Hour, 900*time.Millisecond)
	set(Search, 10, time.Minute, 6200*time.Millisecond)
	set(GraphQL, 0, time.Hour, time.Second)
}

// Observe folds the server's own accounting back into our local view. The
// server is authoritative, our counters are only a prediction.
func (l *Limiter) Observe(name Bucket, remaining int, resetUnix int64) {
	b, ok := l.buckets[name]
	if !ok {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if remaining >= 0 {
		b.remaining = remaining
	}
	if resetUnix > 0 {
		b.resetAt = time.Unix(resetUnix, 0)
	}
}

// Penalise forces a bucket closed for d, used when GitHub returns a secondary
// rate limit or a Retry-After header.
func (l *Limiter) Penalise(name Bucket, d time.Duration) {
	b, ok := l.buckets[name]
	if !ok {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.remaining = 0
	if until := time.Now().Add(d); until.After(b.resetAt) {
		b.resetAt = until
	}
}

// Snapshot reports remaining capacity, for the status bar in the UIs.
type Snapshot struct {
	Bucket    Bucket    `json:"bucket"`
	Limit     int       `json:"limit"`
	Remaining int       `json:"remaining"`
	ResetAt   time.Time `json:"reset_at"`
}

// Snapshot returns the current view of every bucket.
func (l *Limiter) Snapshot() []Snapshot {
	order := []Bucket{Core, GraphQL, Search, CodeSearch, HTML}
	out := make([]Snapshot, 0, len(order))
	for _, name := range order {
		b := l.buckets[name]
		b.mu.Lock()
		out = append(out, Snapshot{Bucket: name, Limit: b.limit, Remaining: b.remaining, ResetAt: b.resetAt})
		b.mu.Unlock()
	}
	return out
}
