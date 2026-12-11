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
	// pausedUntil is a pause GitHub asked for: a Retry-After, or a
	// secondary limit. It is kept apart from the allowance on purpose. A
	// pause used to be recorded by emptying the allowance, which lasted
	// until the window reset: a two second Retry-After closed the bucket
	// for the rest of the hour, and the next response that reported the
	// real allowance opened it again at once.
	pausedUntil time.Time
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
	// Sleep is swappable so tests do not actually wait. A Sleep that returns
	// nil is taken at its word: the limiter counts the time as passed
	// whether or not the wall clock agrees, so a stub is called once for a
	// wait and not in a loop until the wall clock catches up.
	Sleep func(context.Context, time.Duration) error
	// MaxWait bounds how long Acquire sleeps for a refill. Zero means wait
	// however long it takes.
	MaxWait time.Duration

	// ahead is how far the limiter's own clock runs ahead of the wall
	// clock. It is zero for as long as Sleep really sleeps, which is always
	// outside tests. See wait.
	clock sync.Mutex
	ahead time.Duration
}

// now is the limiter's clock: the wall clock, plus whatever time a Sleep has
// claimed to have spent without the wall clock moving.
func (l *Limiter) now() time.Time {
	l.clock.Lock()
	defer l.clock.Unlock()
	return time.Now().Add(l.ahead)
}

// wait sleeps for d and then holds Sleep to its word. If Sleep returned
// sooner than d, as a test's stub does, the difference is added to the
// limiter's clock, so the wait counts as served. Reading the wall clock again
// instead made a stub spin: a wait of a minute became hundreds of thousands
// of calls to Sleep, each asked for a little less, until a real minute had
// passed.
func (l *Limiter) wait(ctx context.Context, d time.Duration) error {
	before := time.Now()
	if err := l.Sleep(ctx, d); err != nil {
		return err
	}
	if short := d - time.Since(before); short > 0 {
		l.clock.Lock()
		l.ahead += short
		l.clock.Unlock()
	}
	return nil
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
//
// What it waits for, in this order: a pause GitHub asked for, the allowance
// refilling, and the gap that spaces calls out. The first two are checked
// before the gap so that a bucket that cannot be used fails at once, instead
// of pacing politely first and then failing.
func (l *Limiter) Acquire(ctx context.Context, name Bucket) error {
	b, ok := l.buckets[name]
	if !ok {
		return fmt.Errorf("limiter: unknown bucket %q", name)
	}
	for {
		// Checked on every pass, so a cancelled caller is never handed a
		// slot, including one that needed no wait.
		if err := ctx.Err(); err != nil {
			return err
		}
		b.mu.Lock()
		now := l.now()
		b.refillLocked(now)

		if b.limit <= 0 {
			// No allowance at all, which is what an anonymous caller has
			// for GraphQL. Waiting cannot help, whatever MaxWait says.
			b.mu.Unlock()
			return fmt.Errorf("%w: the %s bucket has no allowance for this caller", ErrExhausted, name)
		}

		// A pause and an empty allowance can both be in force. The longer
		// of the two is what has to be sat out, and it is weighed against
		// MaxWait as one wait: a short pause must not make an hour long
		// refill look like something worth sleeping towards.
		var closed time.Duration
		why := ""
		if d := b.pausedUntil.Sub(now); d > 0 {
			closed, why = d, "is paused at GitHub's request for"
		}
		if b.remaining <= 0 {
			if d := b.resetAt.Sub(now); d >= closed {
				closed, why = d, "refills in"
			}
		}
		if why != "" {
			b.mu.Unlock()
			// Never less than a second, so a client whose clock runs a
			// little ahead of GitHub's does not come back early.
			if closed < time.Second {
				closed = time.Second
			}
			if l.MaxWait > 0 && closed > l.MaxWait {
				return fmt.Errorf("%w: %s bucket %s %s", ErrExhausted, name, why, closed.Round(time.Second))
			}
			if err := l.wait(ctx, closed); err != nil {
				return err
			}
			continue
		}

		// Pacing is never a reason to give up: it is at most a few seconds,
		// and it is ours, not GitHub's.
		if gap := b.minGap - now.Sub(b.lastAt); gap > 0 && !b.lastAt.IsZero() {
			b.mu.Unlock()
			if err := l.wait(ctx, gap); err != nil {
				return err
			}
			continue
		}
		b.remaining--
		b.lastAt = now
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
		b.resetAt = l.now().Add(window)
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

// Penalise pauses a bucket for d, used when GitHub returns a secondary rate
// limit or a Retry-After header. The pause lasts as long as was asked and no
// longer, it leaves the allowance alone, and a later response reporting the
// allowance does not lift it. A second pause never shortens the first.
func (l *Limiter) Penalise(name Bucket, d time.Duration) {
	b, ok := l.buckets[name]
	if !ok || d <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if until := l.now().Add(d); until.After(b.pausedUntil) {
		b.pausedUntil = until
	}
}

// Snapshot reports remaining capacity, for the status bar in the UIs.
type Snapshot struct {
	Bucket    Bucket    `json:"bucket"`
	Limit     int       `json:"limit"`
	Remaining int       `json:"remaining"`
	ResetAt   time.Time `json:"reset_at"`
}

// Adopt takes over what an earlier process learned about the buckets.
//
// A hosted scan runs one collector per invocation, and each invocation
// starts with a limiter that believes every bucket is full. One scan with no
// token makes about ten searches against an allowance of ten a minute, spread
// over five invocations that each thought they had all ten: the pacing that
// keeps a single process inside the allowance did nothing, and the scan found
// the limit by running into it. The page carries the view from one step to
// the next, and this is where the next step takes it up.
//
// The view comes back from the client, so it is not trusted to grant
// anything. It can only lower an allowance, to a state that is possible: a
// remaining count within the limit, a reset that is ahead and no further
// than one window. Whoever sends a false one slows their own scan and
// nobody else's. A bucket it lowers is also treated as just used, so the
// first call of the step is paced like any other.
func (l *Limiter) Adopt(view []Snapshot) {
	now := l.now()
	for _, s := range view {
		b, ok := l.buckets[s.Bucket]
		if !ok {
			continue
		}
		b.mu.Lock()
		b.refillLocked(now)
		plausible := s.Remaining >= 0 && s.Remaining < b.remaining &&
			s.ResetAt.After(now) && !s.ResetAt.After(now.Add(b.window))
		if plausible {
			b.remaining = s.Remaining
			b.resetAt = s.ResetAt
			b.lastAt = now
		}
		b.mu.Unlock()
	}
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
