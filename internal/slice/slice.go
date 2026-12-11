// Package slice defeats GitHub's 1000 result search ceiling.
//
// Every Search API query dies at page 1001 with HTTP 422. The only correct
// answer is to split the query's time range until each window holds 1000
// results or fewer, then page each window normally. There is no AI involved:
// it is a plain recursive bisection driven by total_count, by days first and
// by the clock inside a day that is still too full.
package slice

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"
)

// Ceiling is the hard cap GitHub enforces on search results per query.
const Ceiling = 1000

// Window is one range of time, inclusive at both ends.
//
// A window is one of two kinds. Most are spans of whole days: From and To are
// midnights in UTC, and the window runs through the end of its last day. A
// window cut inside a single day is the other kind, and its ends are instants
// to the second. The zero value of the flag is a window of whole days, so a
// window written out by hand is one.
type Window struct {
	From time.Time
	To   time.Time
	// clock marks a window cut inside one day.
	clock bool
}

const (
	dayForm   = "2006-01-02"
	clockForm = "2006-01-02T15:04:05Z"
)

// Qualifier renders the window as a GitHub search qualifier, for example
// "created:2024-01-01..2024-06-30", or with a time of day on each end for a
// window cut inside a day.
func (w Window) Qualifier(field string) string {
	return field + ":" + w.String()
}

func (w Window) String() string {
	form := dayForm
	if w.clock {
		form = clockForm
	}
	return w.From.UTC().Format(form) + ".." + w.To.UTC().Format(form)
}

// Days reports the window width in days. A window cut inside a day is one,
// which the same sum gives it: it spans less than twenty four hours.
func (w Window) Days() int {
	return int(w.To.Sub(w.From).Hours()/24) + 1
}

// split cuts a window in two. It reports false for a window of one second,
// which is as narrow as a search query can be made.
func (w Window) split() (Window, Window, bool) {
	if days := w.Days(); days > 1 {
		// Wider than a day: cut on a day boundary, so the halves stay
		// spans of whole days.
		mid := w.From.AddDate(0, 0, days/2)
		return Window{From: w.From, To: mid.AddDate(0, 0, -1)}, Window{From: mid, To: w.To}, true
	}
	from, to := w.From, w.To
	if !w.clock {
		// One whole day, about to be cut by the clock.
		to = from.Add(24*time.Hour - time.Second)
	}
	if !to.After(from) {
		return w, w, false
	}
	mid := from.Add(to.Sub(from) / 2).Truncate(time.Second)
	return Window{From: from, To: mid, clock: true}, Window{From: mid.Add(time.Second), To: to, clock: true}, true
}

// CountFn reports how many results a window holds.
type CountFn func(ctx context.Context, w Window) (int, error)

// ErrTooNarrow means a single second still exceeds the ceiling. A query
// cannot be made narrower than that, so some of its results are out of
// reach. The caller should record this as a known gap rather than pretend
// the data is complete.
//
// It used to be raised for a single day. That rested on a belief that a
// search range could only be given in days, and the belief was wrong:
// measured on 2026-12-11, a day holding 72,490 results split into halves of
// 36,965 and 35,525 by giving each end a time of day.
var ErrTooNarrow = errors.New("slice: a single second exceeds the 1000 result ceiling")

// ErrBudget means the plan ran out of counts before every window was sized.
// The windows it had not finished with are returned as they stood, and some
// of them may hold more than the ceiling.
var ErrBudget = errors.New("slice: the planning budget ran out")

// Plan returns windows that each hold at most Ceiling results, covering the
// UTC days of [from, to] with no overlap. Empty windows are dropped so no
// quota is spent paging them.
//
// A window over the ceiling is cut in half and each half counted again: by
// whole days while it is wider than a day, and by the clock below that. So a
// plan costs one count for the range, and two more for every cut.
//
// maxCounts bounds how many counts are spent, and 0 or less means no bound. Search
// allows 30 requests a minute, and an account that opens thousands of pull
// requests a day, which is automation, would otherwise be planned for hours.
// When the bound is reached the windows not yet settled are returned as they
// are, with ErrBudget among the soft errors, and the caller pages what it
// can of them.
func Plan(ctx context.Context, from, to time.Time, count CountFn, maxCounts int) ([]Window, []error, error) {
	from = truncDay(from)
	to = truncDay(to)
	if to.Before(from) {
		return nil, nil, fmt.Errorf("slice: range ends before it starts")
	}
	var out []Window
	var soft []error
	spent, unsized, oversized := 0, 0, 0
	var walk func(w Window) error
	walk = func(w Window) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if maxCounts > 0 && spent >= maxCounts {
			// Kept without knowing what it holds. Dropping it would lose
			// whatever is in it, and it may hold nothing at all.
			out = append(out, w)
			unsized++
			return nil
		}
		spent++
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
		left, right, ok := w.split()
		if !ok {
			// Cannot be cut further. Kept so the first 1000 are still read.
			out = append(out, w)
			soft = append(soft, fmt.Errorf("%w: %s holds %d results, only %d reachable", ErrTooNarrow, w, n, Ceiling))
			return nil
		}
		if maxCounts > 0 && spent >= maxCounts {
			// Known to be over the ceiling, with nothing left to size its
			// halves. Kept whole: one window the caller knows is too big
			// reads the same as two it knows nothing about, and costs the
			// caller less to reason about.
			out = append(out, w)
			oversized++
			return nil
		}
		// The later half first. When the budget runs out part way, what
		// has been cut finely is then the recent end of the range, and what
		// is left as one wide window is the distant past: the opposite
		// order planned the first seconds of the oldest day in detail and
		// handed back the last six months uncounted.
		if err := walk(right); err != nil {
			return err
		}
		return walk(left)
	}
	err := walk(Window{From: from, To: to})
	// Oldest first, whatever order they were settled in.
	sort.SliceStable(out, func(i, j int) bool { return out[i].From.Before(out[j].From) })
	if unsized+oversized > 0 {
		soft = append(soft, fmt.Errorf("%w after %d counts: %d window(s) are known to hold more than %d results and %d were never sized",
			ErrBudget, spent, oversized, Ceiling, unsized))
	}
	return out, soft, err
}

// Years splits a range into whole calendar year windows, which is what the
// GraphQL contributions API wants. GraphQL refuses windows wider than a year.
func Years(from, to time.Time) []Window {
	// The years are read off the instants in UTC, the zone the windows are
	// cut in. Read in the arguments' own zones, a range starting an hour
	// into New Year's Day in Hanoi began in the wrong year.
	from, to = from.UTC(), to.UTC()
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

// truncDay returns midnight at the start of the UTC day an instant falls in.
// The conversion comes first: taking the date as written in the instant's own
// zone and calling it UTC moved the range by up to a day at either end.
func truncDay(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}
