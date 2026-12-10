// Package slice defeats GitHub's 1000 result search ceiling.
//
// Every Search API query dies at page 1001 with HTTP 422. The only correct
// answer is to split the query's date range until each window holds 1000
// results or fewer, then page each window normally. There is no AI involved:
// it is a plain recursive bisection driven by total_count.
package slice

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Ceiling is the hard cap GitHub enforces on search results per query.
const Ceiling = 1000

// Window is one half open date range, [From, To].
type Window struct {
	From time.Time
	To   time.Time
}

// Qualifier renders the window as a GitHub search qualifier, for example
// "created:2024-01-01..2024-06-30".
func (w Window) Qualifier(field string) string {
	return fmt.Sprintf("%s:%s..%s", field, w.From.Format("2006-01-02"), w.To.Format("2006-01-02"))
}

func (w Window) String() string {
	return w.From.Format("2006-01-02") + ".." + w.To.Format("2006-01-02")
}

// Days reports the window width.
func (w Window) Days() int { return int(w.To.Sub(w.From).Hours()/24) + 1 }

// CountFn reports how many results a window holds.
type CountFn func(ctx context.Context, w Window) (int, error)

// ErrTooNarrow means a single day still exceeds the ceiling, so some results
// are unreachable no matter how the query is split. The caller should record
// this as a known gap rather than pretend the data is complete.
var ErrTooNarrow = errors.New("slice: single day exceeds the 1000 result ceiling")

// Plan returns windows that each hold at most Ceiling results, covering
// [from, to] with no overlap. Empty windows are dropped so no quota is spent
// paging them.
//
// Cost is one count call per split. Budget against the 30 per minute search
// bucket.
func Plan(ctx context.Context, from, to time.Time, count CountFn) ([]Window, []error, error) {
	from = truncDay(from)
	to = truncDay(to)
	if to.Before(from) {
		return nil, nil, fmt.Errorf("slice: range ends before it starts")
	}
	var out []Window
	var soft []error
	var walk func(w Window) error
	walk = func(w Window) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := count(ctx, w)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		if n <= Ceiling {
			out = append(out, w)
			return nil
		}
		if w.Days() <= 1 {
			// Cannot split further. Keep the window so we still harvest the
			// first 1000, but tell the caller the rest is unreachable.
			out = append(out, w)
			soft = append(soft, fmt.Errorf("%w: %s holds %d results, only %d reachable", ErrTooNarrow, w, n, Ceiling))
			return nil
		}
		mid := w.From.AddDate(0, 0, w.Days()/2)
		if err := walk(Window{From: w.From, To: mid.AddDate(0, 0, -1)}); err != nil {
			return err
		}
		return walk(Window{From: mid, To: w.To})
	}
	if err := walk(Window{From: from, To: to}); err != nil {
		return out, soft, err
	}
	return out, soft, nil
}

// Years splits a range into whole calendar year windows, which is what the
// GraphQL contributions API wants. GraphQL refuses windows wider than a year.
func Years(from, to time.Time) []Window {
	var out []Window
	for y := from.Year(); y <= to.Year(); y++ {
		start := time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC)
		end := time.Date(y, 12, 31, 23, 59, 59, 0, time.UTC)
		if start.Before(from) {
			start = from
		}
		if end.After(to) {
			end = to
		}
		if !end.Before(start) {
			out = append(out, Window{From: start, To: end})
		}
	}
	return out
}

// Halves splits a window into two, used when a year saturates the 100 repo
// cap on commitContributionsByRepository.
func (w Window) Halves() (Window, Window) {
	mid := w.From.Add(w.To.Sub(w.From) / 2)
	return Window{From: w.From, To: mid}, Window{From: mid.Add(time.Second), To: w.To}
}

func truncDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}
