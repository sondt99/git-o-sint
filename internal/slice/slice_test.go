package slice

import (
	"context"
	"errors"
	"fmt"
	"math/bits"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	daySeconds = 24 * 60 * 60
	// clockLevels is how many times a day can be halved before a single
	// second is left: 2 to the 17th is the first power of two past 86400.
	clockLevels = 17
)

func day(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func instant(t *testing.T, rfc3339 string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		t.Fatalf("bad fixture time %q: %v", rfc3339, err)
	}
	return v
}

func clock(h, m, s int) int { return h*3600 + m*60 + s }

// onDay writes out the window a plan is expected to cut inside one day.
func onDay(date, from, to string) string {
	return date + "T" + from + "Z.." + date + "T" + to + "Z"
}

func windowStrings(ws []Window) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = w.String()
	}
	return out
}

// load is n results created evenly across the seconds lo to hi of one day.
// With lo equal to hi they all share a single second.
type load struct{ n, lo, hi int }

// before reports how many of the load's results were created earlier in the
// day than second x. Every count the calendar gives is a difference of two
// such values, which is what makes the halves of any cut add up to the whole,
// wherever the cut falls.
func (l load) before(x int) int {
	switch {
	case x <= l.lo:
		return 0
	case x > l.hi:
		return l.n
	}
	width := l.hi - l.lo + 1
	return ((x-l.lo)*l.n + width - 1) / width
}

func spread(n int) []load {
	if n == 0 {
		return nil
	}
	return []load{{n: n, lo: 0, hi: daySeconds - 1}}
}

func between(n, lo, hi int) []load { return []load{{n: n, lo: lo, hi: hi}} }

func atSecond(n, second int) []load { return between(n, second, second) }

// evenly builds a run of days, each holding the given number of results
// spread across its 24 hours.
func evenly(perDay ...int) [][]load {
	out := make([][]load, len(perDay))
	for i, n := range perDay {
		out[i] = spread(n)
	}
	return out
}

func each(days, n int) [][]load { return evenly(slices.Repeat([]int{n}, days)...) }

// calendar is the fake search index behind every Plan test. It holds results
// placed to the second, answers a window the way total_count does, never
// touches the network, and keeps every window it was asked about so a test
// can count what a plan cost.
type calendar struct {
	t      *testing.T
	start  time.Time // midnight UTC of the first day
	days   [][]load
	prefix []int // prefix[i] is how many results precede day i
	asked  []Window
	limit  int
}

func newCalendar(t *testing.T, start time.Time, days [][]load) *calendar {
	t.Helper()
	prefix := make([]int, len(days)+1)
	for i, loads := range days {
		prefix[i+1] = prefix[i]
		for _, l := range loads {
			prefix[i+1] += l.n
		}
	}
	// The most counts any bisection of this calendar can need. A window is
	// only cut when it holds more than the ceiling, the windows at one depth
	// do not overlap, and the counts are additive, so no depth has more than
	// total/(Ceiling+1) cuts. Halving d days down to one takes log2(d)
	// depths, and halving a day down to a second takes clockLevels more.
	// Every cut costs two counts, and the range itself costs one.
	depths := bits.Len(uint(len(days)-1)) + clockLevels
	limit := 1 + 2*(prefix[len(days)]/(Ceiling+1))*depths
	return &calendar{t: t, start: start, days: days, prefix: prefix, limit: limit}
}

func (c *calendar) end() time.Time { return c.start.AddDate(0, 0, len(c.days)-1) }

func (c *calendar) seconds() int64 { return int64(len(c.days)) * daySeconds }

// before reports how many results were created earlier than second x of the
// calendar.
func (c *calendar) before(x int64) int {
	switch {
	case x <= 0:
		return 0
	case x >= c.seconds():
		return c.prefix[len(c.days)]
	}
	d, s := int(x/daySeconds), int(x%daySeconds)
	n := c.prefix[d]
	for _, l := range c.days[d] {
		n += l.before(s)
	}
	return n
}

// held reports the results created from second first through second last.
func (c *calendar) held(first, last int64) int { return c.before(last+1) - c.before(first) }

// span reads a window the way search does: off its rendered text and nothing
// else, so a window that renders wrong is counted wrong. A bare date starts
// at 00:00:00 and ends at 23:59:59 of its day, a date with a time is that one
// second. It returns the first and last second searched, counted from the
// start of the calendar, or what makes the window unfit to send.
func (c *calendar) span(w Window) (first, last int64, err error) {
	from, to, ok := strings.Cut(w.String(), "..")
	if !ok {
		return 0, 0, fmt.Errorf("%q is not a range", w.String())
	}
	byClock := strings.Contains(from, "T")
	if byClock != strings.Contains(to, "T") {
		return 0, 0, fmt.Errorf("%s gives a time of day on one end only", w)
	}
	layout := time.DateOnly
	if byClock {
		layout = time.RFC3339
	}
	a, errA := time.Parse(layout, from)
	b, errB := time.Parse(layout, to)
	if errA != nil || errB != nil {
		return 0, 0, fmt.Errorf("%s does not parse as a search range", w)
	}
	// Unix seconds, not Sub: a time.Duration saturates near 292 years, and
	// one test plans a range of two thousand.
	first, last = a.Unix()-c.start.Unix(), b.Unix()-c.start.Unix()
	if !byClock {
		last += daySeconds - 1
	}
	switch {
	case last < first:
		return 0, 0, fmt.Errorf("%s ends before it starts", w)
	case first < 0 || last >= c.seconds():
		return 0, 0, fmt.Errorf("%s reaches outside the range %s", w, Window{From: c.start, To: c.end()})
	case byClock && first/daySeconds != last/daySeconds:
		return 0, 0, fmt.Errorf("%s is cut by the clock but runs past midnight", w)
	}
	return first, last, nil
}

// errRunaway is what a calendar answers once it has been asked more often
// than any plan of it can need. A planner that loops, or that peels a second
// at a time where it should halve, fails one test with it instead of taking
// the whole suite down.
var errRunaway = errors.New("counter asked more often than any plan of this range can need")

func (c *calendar) count(_ context.Context, w Window) (int, error) {
	c.asked = append(c.asked, w)
	if len(c.asked) > c.limit {
		return 0, errRunaway
	}
	first, last, err := c.span(w)
	if err != nil {
		c.t.Errorf("the counter was asked about a malformed window: %v", err)
		return 0, nil
	}
	return c.held(first, last), nil
}

// plan runs Plan over the whole calendar and fails the test on a hard error.
func (c *calendar) plan(maxCounts int) ([]Window, []error) {
	c.t.Helper()
	windows, soft, err := Plan(context.Background(), c.start, c.end(), c.count, maxCounts)
	if err != nil {
		c.t.Fatalf("Plan failed after %d counts: %v", len(c.asked), err)
	}
	return windows, soft
}

func report(t *testing.T, what string, faults []string) {
	t.Helper()
	if len(faults) > 0 {
		shown := faults[:min(len(faults), 8)]
		t.Errorf("%d fault(s) in the %s, showing %d:\n  %s", len(faults), what, len(shown), strings.Join(shown, "\n  "))
	}
}

// checkCoverage asserts the promise that holds in every mode of Plan, a spent
// budget included: the windows come in order, no second is searched by two of
// them, and no result lies outside all of them. A gap is data that never
// reaches the report, an overlap is data counted twice.
func checkCoverage(t *testing.T, cal *calendar, windows []Window) {
	t.Helper()
	var faults []string
	next := int64(0) // the first second no window has covered yet
	for i, w := range windows {
		first, last, err := cal.span(w)
		if err != nil {
			faults = append(faults, fmt.Sprintf("window %d: %v", i, err))
			continue
		}
		if first < next {
			faults = append(faults, fmt.Sprintf("window %d (%s) starts before the window ahead of it ends", i, w))
		} else if lost := cal.held(next, first-1); lost > 0 {
			faults = append(faults, fmt.Sprintf("%d results lie ahead of window %d (%s), inside no window", lost, i, w))
		}
		next = max(next, last+1)
	}
	if lost := cal.held(next, cal.seconds()-1); lost > 0 {
		faults = append(faults, fmt.Sprintf("%d results lie after the last window, inside no window", lost))
	}
	report(t, "coverage", faults)
}

// checkPlan asserts everything a plan with no budget promises: full coverage,
// nothing empty returned, nothing over the ceiling unless it is a single
// second that was flagged by name, and no window paid for twice.
func checkPlan(t *testing.T, cal *calendar, windows []Window, soft []error) {
	t.Helper()
	checkCoverage(t, cal, windows)

	var faults []string
	fault := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }
	walls := 0
	for _, w := range windows {
		first, last, err := cal.span(w)
		if err != nil {
			continue // already reported by checkCoverage
		}
		if days := int((last-first)/daySeconds) + 1; w.Days() != days {
			fault("window %s reports %d days, it searches %d", w, w.Days(), days)
		}
		switch n := cal.held(first, last); {
		case n == 0:
			fault("window %s holds nothing and should have been dropped", w)
		case n > Ceiling && last > first:
			fault("window %s holds %d results over %d seconds: over the ceiling and still splittable", w, n, last-first+1)
		case n > Ceiling:
			walls++
			named := slices.ContainsFunc(soft, func(e error) bool {
				return strings.Contains(e.Error(), w.String()) && strings.Contains(e.Error(), fmt.Sprint(n))
			})
			if !named {
				fault("the second %s holds %d results and no soft error names it with that count", w, n)
			}
		}
	}
	if len(soft) != walls {
		fault("%d single seconds hold more than the ceiling, but %d soft errors were reported", walls, len(soft))
	}
	for _, s := range soft {
		if !errors.Is(s, ErrTooNarrow) {
			fault("soft error %q is not ErrTooNarrow", s)
		}
	}
	seen := make(map[string]bool, len(cal.asked))
	for _, w := range cal.asked {
		if seen[w.String()] {
			fault("the counter was asked about %s more than once", w)
		}
		seen[w.String()] = true
	}
	report(t, "plan", faults)
}

// checkTiles asserts the stronger promise that holds when no window a plan
// counted came back empty: with nothing to drop, the windows cover the range
// to the second, day windows and clock windows alike, each starting on the
// second after the one before it ends.
func checkTiles(t *testing.T, cal *calendar, windows []Window) {
	t.Helper()
	next := int64(0)
	for i, w := range windows {
		first, last, err := cal.span(w)
		if err != nil {
			t.Errorf("window %d: %v", i, err)
			return
		}
		if first != next {
			t.Errorf("window %d (%s) starts %d second(s) away from where the window ahead of it ends", i, w, first-next)
			return
		}
		next = last + 1
	}
	if next != cal.seconds() {
		t.Errorf("the windows stop %d second(s) short of the end of the range", cal.seconds()-next)
	}
}

func TestPlan(t *testing.T) {
	const d1, d3, d4 = "2024-01-01", "2024-01-03", "2024-01-04"
	type wall struct {
		window string
		held   int
	}
	tests := []struct {
		name        string
		days        [][]load
		wantWindows []string
		wantWalls   []wall // the seconds reported as ErrTooNarrow
		wantCounts  int
	}{
		{
			name:        "a range under the ceiling is one window",
			days:        each(366, 2),
			wantWindows: []string{"2024-01-01..2024-12-31"},
			wantCounts:  1,
		},
		{
			name:        "a range holding exactly the ceiling is still one window",
			days:        each(10, 100),
			wantWindows: []string{"2024-01-01..2024-01-10"},
			wantCounts:  1,
		},
		{
			name:        "one result over the ceiling splits the range in two",
			days:        evenly(101, 100, 100, 100, 100, 100, 100, 100, 100, 100),
			wantWindows: []string{"2024-01-01..2024-01-05", "2024-01-06..2024-01-10"},
			wantCounts:  3,
		},
		{
			// 6400 results, 100 a day: three rounds of halving reach 800.
			name: "an evenly spread range splits into equal windows of whole days",
			days: each(64, 100),
			wantWindows: []string{
				"2024-01-01..2024-01-08", "2024-01-09..2024-01-16", "2024-01-17..2024-01-24", "2024-01-25..2024-02-01",
				"2024-02-02..2024-02-09", "2024-02-10..2024-02-17", "2024-02-18..2024-02-25", "2024-02-26..2024-03-04",
			},
			wantCounts: 15,
		},
		{
			name:        "an odd number of days splits with no day lost or doubled",
			days:        evenly(600, 600, 600),
			wantWindows: []string{"2024-01-01..2024-01-01", "2024-01-02..2024-01-02", "2024-01-03..2024-01-03"},
			wantCounts:  5,
		},
		{
			name:        "stretches with no results are dropped from the plan",
			days:        evenly(0, 0, 0, 0, 600, 600, 0, 0),
			wantWindows: []string{"2024-01-05..2024-01-05", "2024-01-06..2024-01-06"},
			wantCounts:  7,
		},
		{
			name:       "a range with no results at all yields no windows",
			days:       each(30, 0),
			wantCounts: 1,
		},
		{
			name:        "a day holding exactly the ceiling stays a whole day window",
			days:        evenly(1000, 1000),
			wantWindows: []string{"2024-01-01..2024-01-01", "2024-01-02..2024-01-02"},
			wantCounts:  3,
		},
		{
			// 2500 over 24 hours: 1250 a half day, 625 a quarter.
			name: "a single day over the ceiling is cut by the clock and nothing is flagged",
			days: evenly(2500),
			wantWindows: []string{
				onDay(d1, "00:00:00", "05:59:59"), onDay(d1, "06:00:00", "11:59:59"),
				onDay(d1, "12:00:00", "17:59:59"), onDay(d1, "18:00:00", "23:59:59"),
			},
			wantCounts: 7,
		},
		{
			name: "a day over the ceiling in a quiet range is cut by the clock and the days around it stay whole",
			days: evenly(10, 10, 10, 2500, 10, 10, 10, 10),
			wantWindows: []string{
				"2024-01-01..2024-01-02", "2024-01-03..2024-01-03",
				onDay(d4, "00:00:00", "05:59:59"), onDay(d4, "06:00:00", "11:59:59"),
				onDay(d4, "12:00:00", "17:59:59"), onDay(d4, "18:00:00", "23:59:59"),
				"2024-01-05..2024-01-08",
			},
			wantCounts: 13,
		},
		{
			name: "each day over the ceiling is cut on its own",
			days: evenly(1500, 3, 1001),
			wantWindows: []string{
				onDay(d1, "00:00:00", "11:59:59"), onDay(d1, "12:00:00", "23:59:59"),
				"2024-01-02..2024-01-02",
				onDay(d3, "00:00:00", "11:59:59"), onDay(d3, "12:00:00", "23:59:59"),
			},
			wantCounts: 9,
		},
		{
			// 1800 results between 09:00 and 10:00. The halves of the day that
			// hold none of them are counted once and dropped.
			name: "a burst inside one hour is narrowed down and the empty hours are dropped",
			days: [][]load{between(1800, clock(9, 0, 0), clock(9, 59, 59))},
			wantWindows: []string{
				onDay(d1, "09:00:00", "09:22:29"), onDay(d1, "09:22:30", "09:44:59"), onDay(d1, "09:45:00", "10:29:59"),
			},
			wantCounts: 13,
		},
		{
			// The remaining wall. A query cannot be narrower than a second, so
			// the window is kept for the 1000 that can still be paged and the
			// flag tells the caller the other 4000 are out of reach. Finding
			// the second costs a count for the day and two for each of the 17
			// halvings.
			name:        "one second over the ceiling is kept and flagged as too narrow",
			days:        [][]load{atSecond(5000, clock(12, 34, 56))},
			wantWindows: []string{onDay(d1, "12:34:56", "12:34:56")},
			wantWalls:   []wall{{onDay(d1, "12:34:56", "12:34:56"), 5000}},
			wantCounts:  35,
		},
		{
			name: "results beside a second over the ceiling are planned as usual",
			days: [][]load{{
				{n: 600, lo: 0, hi: clock(11, 59, 59)},
				{n: 1200, lo: clock(12, 0, 0), hi: clock(12, 0, 0)},
			}},
			wantWindows: []string{onDay(d1, "00:00:00", "11:59:59"), onDay(d1, "12:00:00", "12:00:00")},
			wantWalls:   []wall{{onDay(d1, "12:00:00", "12:00:00"), 1200}},
			wantCounts:  35,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cal := newCalendar(t, day(2024, 1, 1), tc.days)
			windows, soft := cal.plan(0)
			if got := windowStrings(windows); !slices.Equal(got, tc.wantWindows) {
				t.Errorf("windows = %v, want %v", got, tc.wantWindows)
			}
			if len(soft) != len(tc.wantWalls) {
				t.Fatalf("%d soft errors %v, want %d", len(soft), soft, len(tc.wantWalls))
			}
			for i, want := range tc.wantWalls {
				if !errors.Is(soft[i], ErrTooNarrow) {
					t.Errorf("soft error %d is %q, want ErrTooNarrow", i, soft[i])
				}
				// The caller turns this into a warning for the reader, and a
				// warning that names neither the window nor the size of the
				// gap cannot be acted on.
				if msg := soft[i].Error(); !strings.Contains(msg, want.window) || !strings.Contains(msg, fmt.Sprint(want.held)) {
					t.Errorf("soft error %d is %q, want it to name %s and its %d results", i, msg, want.window, want.held)
				}
			}
			// One count for the range, two for every cut: the planner never
			// pays for the same window twice.
			if got := len(cal.asked); got != tc.wantCounts {
				t.Errorf("the counter was asked %d times, want %d", got, tc.wantCounts)
			}
			checkPlan(t, cal, windows, soft)
		})
	}
}

// A heavy skew: one result a day for a year, except one week that holds 900 a
// day, so 6300 of the 6657 results sit in 7 of the 364 days.
func TestPlanFindsTheBusyWeekInAQuietYear(t *testing.T) {
	const days, busyFrom, busyDays = 364, 200, 7
	perDay := slices.Repeat([]int{1}, days)
	for d := busyFrom; d < busyFrom+busyDays; d++ {
		perDay[d] = 900
	}
	cal := newCalendar(t, day(2023, 1, 2), evenly(perDay...))

	windows, soft := cal.plan(0)
	checkPlan(t, cal, windows, soft)
	checkTiles(t, cal, windows)

	// Only a window with a busy day in it can be over the ceiling (the quiet
	// days hold 357 between them), and the windows around any one day form a
	// chain of at most 9 halvings from 364 days down to 1. So the skew may
	// cost 7 chains of 9 cuts, never a window per quiet day.
	const maxCuts = busyDays * 9
	if len(windows) > maxCuts+1 {
		t.Errorf("%d windows, want at most %d: the quiet stretch was cut up for nothing", len(windows), maxCuts+1)
	}
	if got := len(cal.asked); got > 2*maxCuts+1 {
		t.Errorf("%d counts, want at most %d", got, 2*maxCuts+1)
	}
}

// The case the day used to be a wall for. Measured against the live API, one
// day held 72,490 results and its two halves added up to exactly that, so a
// day that full is recovered whole: here in 128 windows of 566 or 567, at the
// cost of 255 counts.
func TestPlanRecoversADayFarOverTheCeiling(t *testing.T) {
	const total = 72490
	cal := newCalendar(t, day(2026, 6, 1), evenly(total))

	windows, soft := cal.plan(0)
	if len(soft) != 0 {
		t.Errorf("soft errors %v, want none: every result of the day is within reach", soft)
	}
	checkPlan(t, cal, windows, soft)
	checkTiles(t, cal, windows)

	reached := 0
	for _, w := range windows {
		first, last, err := cal.span(w)
		if err != nil {
			t.Fatalf("window %s: %v", w, err)
		}
		reached += min(cal.held(first, last), Ceiling)
	}
	if reached != total {
		t.Errorf("%d of the day's %d results can be paged, want all of them", reached, total)
	}
	if len(windows) != 128 || len(cal.asked) != 255 {
		t.Errorf("%d windows for %d counts, want 128 for 255", len(windows), len(cal.asked))
	}
}

// TestPlanCoversEveryResultOnce is the property the whole tool leans on: put
// together, the windows hold every result exactly once, whether a window is a
// span of days or a slice of one day's clock.
func TestPlanCoversEveryResultOnce(t *testing.T) {
	shapes := []struct {
		name string
		// dense means every day holds results spread across its 24 hours, so
		// no window a plan counts is empty, none may be dropped, and the
		// windows must tile the range to the second.
		dense bool
		fill  func(rng *rand.Rand, days [][]load)
	}{
		{
			name:  "every day evenly busy",
			dense: true,
			fill: func(rng *rand.Rand, days [][]load) {
				for i := range days {
					days[i] = spread(1 + rng.IntN(60))
				}
			},
		},
		{
			name:  "every day busy with a few days over the ceiling",
			dense: true,
			fill: func(rng *rand.Rand, days [][]load) {
				for i := range days {
					days[i] = spread(1 + rng.IntN(40))
					if rng.IntN(50) == 0 {
						days[i] = spread(Ceiling + 1 + rng.IntN(30000))
					}
				}
			},
		},
		{
			name:  "almost everything in one week",
			dense: true,
			fill: func(rng *rand.Rand, days [][]load) {
				for i := range days {
					days[i] = spread(1)
				}
				week := rng.IntN(len(days))
				for i := week; i < min(week+7, len(days)); i++ {
					days[i] = spread(400 + rng.IntN(900))
				}
			},
		},
		{
			name:  "every day over the ceiling",
			dense: true,
			fill: func(rng *rand.Rand, days [][]load) {
				for i := range days {
					days[i] = spread(Ceiling + 1 + rng.IntN(5000))
				}
			},
		},
		{
			name: "mostly empty days",
			fill: func(rng *rand.Rand, days [][]load) {
				for i := range days {
					if rng.IntN(10) == 0 {
						days[i] = spread(1 + rng.IntN(400))
					}
				}
			},
		},
		{
			name: "long silences between short bursts of days",
			fill: func(rng *rand.Rand, days [][]load) {
				for i := 0; i < len(days); {
					i += rng.IntN(120)
					for burst := 1 + rng.IntN(5); burst > 0 && i < len(days); burst-- {
						days[i] = spread(200 + rng.IntN(1500))
						i++
					}
				}
			},
		},
		{
			// A scripted account: thousands of results inside a minute, an
			// hour or an afternoon, and nothing for the rest of the day.
			name: "results packed into part of a day",
			fill: func(rng *rand.Rand, days [][]load) {
				for i := range days {
					if rng.IntN(4) != 0 {
						continue
					}
					width := []int{2, 60, 3600, 1 + rng.IntN(daySeconds)}[rng.IntN(4)]
					lo := rng.IntN(daySeconds - width + 1)
					days[i] = between(1+rng.IntN(6000), lo, lo+width-1)
				}
			},
		},
		{
			name: "single seconds over the ceiling",
			fill: func(rng *rand.Rand, days [][]load) {
				for i := range days {
					days[i] = spread(rng.IntN(300))
					if rng.IntN(6) == 0 {
						days[i] = append(days[i], atSecond(Ceiling+1+rng.IntN(3000), rng.IntN(daySeconds))...)
					}
				}
			},
		},
		{
			name: "nothing at all",
			fill: func(*rand.Rand, [][]load) {},
		},
	}
	for s, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			// Seeded per shape, so a failure replays the same inputs even when
			// this subtest is run on its own.
			rng := rand.New(rand.NewPCG(20261211, uint64(s)))
			for round := 0; round < 20; round++ {
				// The first rounds walk the shortest ranges on purpose: one,
				// two and three days are where a bisection goes off by one.
				n := round + 1
				if round >= 8 {
					n = 9 + rng.IntN(400)
				}
				// A random start moves leap days and year ends around.
				start := day(2012, 1, 1).AddDate(0, 0, rng.IntN(5000))
				days := make([][]load, n)
				shape.fill(rng, days)
				cal := newCalendar(t, start, days)

				windows, soft := cal.plan(0)
				checkPlan(t, cal, windows, soft)
				if shape.dense {
					checkTiles(t, cal, windows)
				}
				if t.Failed() {
					t.Fatalf("failing input: round %d, %d days from %s", round, n, start.Format(time.DateOnly))
				}
			}
		})
	}
}

// A zero time.Time as the start (a missing creation date passed on unchecked)
// hands Plan a range of two thousand years. Past 292 years a time.Duration
// saturates, so Window.Days stops telling the truth, and the plan must still
// come out whole instead of looping or losing the recent years.
func TestPlanSurvivesARangeWiderThanADurationCanMeasure(t *testing.T) {
	var from time.Time
	to := day(2024, 12, 31)
	days := make([][]load, (to.Unix()-from.Unix())/daySeconds+1)
	for i := len(days) - 3650; i < len(days); i++ {
		days[i] = spread(3)
	}
	cal := newCalendar(t, from, days)

	windows, soft := cal.plan(0)
	checkCoverage(t, cal, windows)
	if len(soft) != 0 {
		t.Errorf("soft errors %v, want none", soft)
	}
	// Twenty centuries of nothing must be discarded in a few wide strokes.
	if got := len(cal.asked); got > 200 {
		t.Errorf("%d counts to plan %d windows, want the empty centuries dismissed cheaply", got, len(windows))
	}
}

func TestPlanStopsAtTheFirstCounterError(t *testing.T) {
	errSearchDown := errors.New("search unavailable")
	start := day(2024, 1, 1)
	// Eight days of 600 take 15 counts to plan and end as one window a day.
	// The counts run depth first, the later half before the earlier: the
	// range, days 5 to 8, days 7 to 8, day 8, day 7, days 5 to 6, and so on.
	// So what a plan stopped part way has settled is the recent end.
	eightDays := each(8, 600)
	// lastDays is one window a day for the last n of the eight days.
	lastDays := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			d := start.AddDate(0, 0, 8-n+i)
			out[i] = Window{From: d, To: d}.String()
		}
		return out
	}

	tests := []struct {
		name        string
		days        [][]load
		failAt      string // the window whose count fails
		wantCounts  int
		wantWindows []string
		wantSoft    int
	}{
		{
			name:       "on the first count there is nothing to return",
			days:       eightDays,
			failAt:     "2024-01-01..2024-01-08",
			wantCounts: 1,
		},
		{
			// The pull request collector pages whatever it is handed back and
			// warns that coverage is partial. Returning nothing here would
			// throw away windows that were already paid for.
			name:        "midway, the windows planned so far are returned with the error",
			days:        eightDays,
			failAt:      "2024-01-05..2024-01-06",
			wantCounts:  6,
			wantWindows: lastDays(2),
		},
		{
			name:        "on the last count only the last window is missing",
			days:        eightDays,
			failAt:      "2024-01-01..2024-01-01",
			wantCounts:  15,
			wantWindows: lastDays(7),
		},
		{
			// Day two, the later one, is cut down to its first second (a
			// count for the day and 34 for the 17 halvings), which is
			// flagged before day one fails.
			name:        "a second already flagged as too narrow stays flagged",
			days:        [][]load{spread(600), atSecond(2500, 0)},
			failAt:      "2024-01-01..2024-01-01",
			wantCounts:  37,
			wantWindows: []string{onDay("2024-01-02", "00:00:00", "00:00:00")},
			wantSoft:    1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cal := newCalendar(t, start, tc.days)
			count := func(ctx context.Context, w Window) (int, error) {
				if w.String() == tc.failAt {
					cal.asked = append(cal.asked, w)
					return 0, errSearchDown
				}
				return cal.count(ctx, w)
			}
			windows, soft, err := Plan(context.Background(), cal.start, cal.end(), count, 0)
			if !errors.Is(err, errSearchDown) {
				t.Fatalf("err = %v, want the counter's own error", err)
			}
			// Every further count is quota spent on a plan already known to
			// be incomplete.
			if got := len(cal.asked); got != tc.wantCounts {
				t.Errorf("the counter was asked %d times, want %d: none after the failure", got, tc.wantCounts)
			}
			if got := windowStrings(windows); !slices.Equal(got, tc.wantWindows) {
				t.Errorf("windows = %v, want %v", got, tc.wantWindows)
			}
			if len(soft) != tc.wantSoft {
				t.Errorf("%d soft errors %v, want %d", len(soft), soft, tc.wantSoft)
			}
			for _, s := range soft {
				if !errors.Is(s, ErrTooNarrow) {
					t.Errorf("soft error %q is not ErrTooNarrow", s)
				}
			}
		})
	}
}

func TestPlanHonoursTheContext(t *testing.T) {
	start := day(2024, 1, 1)
	eightDays := each(8, 600)

	t.Run("a context cancelled beforehand never reaches the counter", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		cal := newCalendar(t, start, eightDays)
		windows, soft, err := Plan(ctx, cal.start, cal.end(), cal.count, 0)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
		if len(cal.asked) != 0 || len(windows) != 0 || len(soft) != 0 {
			t.Errorf("got %d counts, %d windows, %d soft errors, want none of each", len(cal.asked), len(windows), len(soft))
		}
	})

	t.Run("a deadline already passed never reaches the counter", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), day(2000, 1, 1))
		defer cancel()
		cal := newCalendar(t, start, eightDays)
		_, _, err := Plan(ctx, cal.start, cal.end(), cal.count, 0)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want context.DeadlineExceeded", err)
		}
		if len(cal.asked) != 0 {
			t.Errorf("the counter was asked %d times, want 0", len(cal.asked))
		}
	})

	t.Run("cancelling midway stops before the next count and keeps the windows planned so far", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cal := newCalendar(t, start, eightDays)
		// The sixth count (days 5 to 6, 1200 results) answers normally and
		// cancels on its way out, so Plan is left wanting two more counts.
		count := func(ctx context.Context, w Window) (int, error) {
			n, err := cal.count(ctx, w)
			if len(cal.asked) == 6 {
				cancel()
			}
			return n, err
		}
		windows, soft, err := Plan(ctx, cal.start, cal.end(), count, 0)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
		if got := len(cal.asked); got != 6 {
			t.Errorf("the counter was asked %d times, want 6: none after the cancel", got)
		}
		want := []string{"2024-01-07..2024-01-07", "2024-01-08..2024-01-08"}
		if got := windowStrings(windows); !slices.Equal(got, want) {
			t.Errorf("windows = %v, want %v", got, want)
		}
		// Planning was stopped, not starved: the budget error would send the
		// caller's warning down the wrong path.
		if len(soft) != 0 {
			t.Errorf("soft errors %v, want none", soft)
		}
	})
}

// TestPlanTerminatesWhenTheCountsNeverSettle feeds Plan counters that never
// let it finish early. The index behind a real counter is live (results
// appear between one count and the next), so a window and its halves need not
// add up, and the planner cannot rely on the numbers to stop: with no budget
// set it has to stop because a second cannot be cut. One day is 86400 leaves
// and 86399 cuts at the very worst.
func TestPlanTerminatesWhenTheCountsNeverSettle(t *testing.T) {
	const worstCase = 2*daySeconds - 1
	from := day(2023, 7, 1)

	tests := []struct {
		name   string
		answer func(call int, rng *rand.Rand) int
		// everySecond is set when the counter keeps every window over the
		// ceiling, which must end in one flagged window for each second.
		everySecond bool
	}{
		{
			name:        "every window, however narrow, reports one more than the ceiling",
			answer:      func(int, *rand.Rand) int { return Ceiling + 1 },
			everySecond: true,
		},
		{
			name:   "the count shrinks to nothing as the questions go on",
			answer: func(call int, _ *rand.Rand) int { return max(0, 50*Ceiling-call) },
		},
		{
			name:   "counts that have nothing to do with the window asked about",
			answer: func(_ int, rng *rand.Rand) int { return rng.IntN(4 * Ceiling) },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// The calendar is empty: it is here to read the windows' spans.
			geometry := newCalendar(t, from, each(1, 0))
			rng := rand.New(rand.NewPCG(29, 31))
			calls := 0
			count := func(_ context.Context, w Window) (int, error) {
				calls++
				if calls > worstCase {
					return 0, errRunaway
				}
				return tc.answer(calls, rng), nil
			}
			// A budget of 0 is no budget at all.
			windows, soft, err := Plan(context.Background(), from, from, count, 0)
			if err != nil {
				t.Fatalf("Plan failed after %d counts: %v", calls, err)
			}
			checkCoverage(t, geometry, windows)
			for _, s := range soft {
				if !errors.Is(s, ErrTooNarrow) {
					t.Fatalf("soft error %q is not ErrTooNarrow: with no budget set none can run out", s)
				}
			}
			if tc.everySecond {
				if calls != worstCase || len(windows) != daySeconds || len(soft) != daySeconds {
					t.Errorf("got %d counts, %d windows, %d soft errors, want %d, %d, %d: one flagged window per second",
						calls, len(windows), len(soft), worstCase, daySeconds, daySeconds)
				}
				checkTiles(t, geometry, windows)
			}
		})
	}
}

// TestPlanBudget pins what a caller gets when the budget runs out, on a range
// that needs 15 counts: eight days of 600, planned depth first.
func TestPlanBudget(t *testing.T) {
	start := day(2024, 1, 1)
	oneADay := []string{
		"2024-01-01..2024-01-01", "2024-01-02..2024-01-02", "2024-01-03..2024-01-03", "2024-01-04..2024-01-04",
		"2024-01-05..2024-01-05", "2024-01-06..2024-01-06", "2024-01-07..2024-01-07", "2024-01-08..2024-01-08",
	}
	tests := []struct {
		name        string
		maxCounts   int
		wantCounts  int
		wantWindows []string
		wantBudget  bool // one soft error wrapping ErrBudget
	}{
		{
			name:        "no budget plans to the end",
			maxCounts:   0,
			wantCounts:  15,
			wantWindows: oneADay,
		},
		{
			name:        "a budget of exactly what the plan needs changes nothing",
			maxCounts:   15,
			wantCounts:  15,
			wantWindows: oneADay,
		},
		{
			name:        "a budget larger than the plan needs is not spent",
			maxCounts:   500,
			wantCounts:  15,
			wantWindows: oneADay,
		},
		{
			// The range is counted, found to hold 4800, and there is nothing
			// left to size its halves with.
			name:        "a budget of one returns the whole range as a single window",
			maxCounts:   1,
			wantCounts:  1,
			wantWindows: []string{"2024-01-01..2024-01-08"},
			wantBudget:  true,
		},
		{
			// Days 5 to 8 are counted (2400) and kept whole, days 1 to 4 are
			// never counted and kept as they stand.
			name:        "a window known to be too full is kept whole and the rest is kept uncounted",
			maxCounts:   2,
			wantCounts:  2,
			wantWindows: []string{"2024-01-01..2024-01-04", "2024-01-05..2024-01-08"},
			wantBudget:  true,
		},
		{
			name:       "every further count settles a little more of the range",
			maxCounts:  3,
			wantCounts: 3,
			// The recent end is what gets settled first.
			wantWindows: []string{"2024-01-01..2024-01-04", "2024-01-05..2024-01-06", "2024-01-07..2024-01-08"},
			wantBudget:  true,
		},
		{
			// The first day was never counted. It comes back as the same
			// window an unbounded plan gives, but the caller has to be told
			// its size was never checked.
			name:        "one count short still reports the budget",
			maxCounts:   14,
			wantCounts:  14,
			wantWindows: oneADay,
			wantBudget:  true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cal := newCalendar(t, start, each(8, 600))
			windows, soft := cal.plan(tc.maxCounts)
			if got := len(cal.asked); got != tc.wantCounts {
				t.Errorf("the counter was asked %d times, want %d", got, tc.wantCounts)
			}
			if got := windowStrings(windows); !slices.Equal(got, tc.wantWindows) {
				t.Errorf("windows = %v, want %v", got, tc.wantWindows)
			}
			checkCoverage(t, cal, windows)
			want := 0
			if tc.wantBudget {
				want = 1
			}
			if len(soft) != want {
				t.Fatalf("%d soft errors %v, want %d", len(soft), soft, want)
			}
			if tc.wantBudget && !errors.Is(soft[0], ErrBudget) {
				t.Errorf("soft error is %q, want ErrBudget", soft[0])
			}
		})
	}
}

// TestPlanBudgetNeverLosesAResult tries every budget from one count up to
// more than the plan needs, on a range that takes every kind of step: quiet
// days, days cut by the clock, an empty stretch and a second over the
// ceiling. Wherever the budget runs out, mid range or mid day, the windows
// handed back must still hold every result exactly once: a caller that pages
// them reads an incomplete window, never a missing or a doubled one.
func TestPlanBudgetNeverLosesAResult(t *testing.T) {
	start := day(2025, 2, 24) // the range crosses the end of February
	days := slices.Concat(
		evenly(10, 40, 2500, 0, 0, 0, 600, 600, 5),
		[][]load{append(spread(100), atSecond(1500, clock(3, 25, 45))...)},
		evenly(300, 300, 7300, 1),
	)

	unbounded := newCalendar(t, start, days)
	fullWindows, fullSoft := unbounded.plan(0)
	checkPlan(t, unbounded, fullWindows, fullSoft)
	needed := len(unbounded.asked)
	if needed < 50 {
		t.Fatalf("the unbounded plan took %d counts, want a range that gives the budget room to run out in many places", needed)
	}

	for maxCounts := 1; maxCounts <= needed+2; maxCounts++ {
		cal := newCalendar(t, start, days)
		windows, soft := cal.plan(maxCounts)

		if got, want := len(cal.asked), min(maxCounts, needed); got != want {
			t.Errorf("budget %d: the counter was asked %d times, want %d", maxCounts, got, want)
		}
		checkCoverage(t, cal, windows)

		budget := 0
		for _, s := range soft {
			switch {
			case errors.Is(s, ErrBudget):
				budget++
			case !errors.Is(s, ErrTooNarrow):
				t.Errorf("budget %d: soft error %q is neither ErrBudget nor ErrTooNarrow", maxCounts, s)
			}
		}
		if maxCounts < needed {
			if budget != 1 {
				t.Errorf("budget %d of the %d needed: %d ErrBudget soft errors in %v, want exactly 1", maxCounts, needed, budget, soft)
			}
		} else {
			if budget != 0 {
				t.Errorf("budget %d covers the %d needed, yet ErrBudget was reported: %v", maxCounts, needed, soft)
			}
			if !slices.Equal(windowStrings(windows), windowStrings(fullWindows)) || len(soft) != len(fullSoft) {
				t.Errorf("budget %d covers the %d needed, yet the plan differs from the unbounded one", maxCounts, needed)
			}
		}
		if t.Failed() {
			t.Fatalf("failing budget: %d", maxCounts)
		}
	}
}

// The account the budget exists for: every window, however narrow, is over
// the ceiling, and a year of that would take 63 million counts. With a budget
// of 100 the plan stops there and still hands the whole year back.
func TestPlanBudgetStopsAPlanThatWouldNeverEnd(t *testing.T) {
	const maxCounts = 100
	geometry := newCalendar(t, day(2023, 1, 1), each(365, 0))
	calls := 0
	count := func(context.Context, Window) (int, error) {
		calls++
		if calls > maxCounts {
			return 0, errRunaway
		}
		return Ceiling + 1, nil
	}
	windows, soft, err := Plan(context.Background(), geometry.start, geometry.end(), count, maxCounts)
	if err != nil {
		t.Fatalf("Plan failed after %d counts: %v", calls, err)
	}
	if calls != maxCounts {
		t.Errorf("the counter was asked %d times, want the whole budget of %d and no more", calls, maxCounts)
	}
	// The plan goes depth first, so it reaches single seconds at the start of
	// the year, and flags them, before the budget is gone.
	budget := 0
	for _, s := range soft {
		switch {
		case errors.Is(s, ErrBudget):
			budget++
		case !errors.Is(s, ErrTooNarrow):
			t.Errorf("soft error %q is neither ErrBudget nor ErrTooNarrow", s)
		}
	}
	if budget != 1 {
		t.Errorf("%d ErrBudget soft errors, want exactly 1", budget)
	}
	// No count came back empty, so nothing may have been dropped.
	checkTiles(t, geometry, windows)
}

func TestPlanRangeBounds(t *testing.T) {
	tests := []struct {
		name        string
		from, to    string
		perWindow   int // what the counter answers for any window
		wantErr     bool
		wantWindows []string
		wantCounts  int
	}{
		{
			name:      "a start after the end is refused without spending a count",
			from:      "2024-05-06T00:00:00Z",
			to:        "2024-05-05T00:00:00Z",
			perWindow: 5,
			wantErr:   true,
		},
		{
			name:      "a start half an hour after the end, across midnight, is still refused",
			from:      "2024-05-06T00:15:00Z",
			to:        "2024-05-05T23:45:00Z",
			perWindow: 5,
			wantErr:   true,
		},
		{
			name:        "a start equal to the end is a one day window",
			from:        "2024-05-05T00:00:00Z",
			to:          "2024-05-05T00:00:00Z",
			perWindow:   5,
			wantWindows: []string{"2024-05-05..2024-05-05"},
			wantCounts:  1,
		},
		{
			name:       "a start equal to the end with nothing that day yields no window",
			from:       "2024-05-05T00:00:00Z",
			to:         "2024-05-05T00:00:00Z",
			perWindow:  0,
			wantCounts: 1,
		},
		{
			// Both instants name the same day, and whole days are what Plan
			// is asked to cover, so this is that day and not a reversed range.
			name:        "a start later in the day than the end, on one day, is that day",
			from:        "2024-05-05T23:00:00Z",
			to:          "2024-05-05T01:00:00Z",
			perWindow:   5,
			wantWindows: []string{"2024-05-05..2024-05-05"},
			wantCounts:  1,
		},
		{
			// An end at 08:00 has to include its whole day. Leaving the last
			// day out would lose that morning's results.
			name:        "times of day are dropped and both end days are planned whole",
			from:        "2024-01-10T15:30:00Z",
			to:          "2024-01-20T08:00:00Z",
			perWindow:   5,
			wantWindows: []string{"2024-01-10..2024-01-20"},
			wantCounts:  1,
		},
		{
			// 02:00 in Hanoi on March 1 is still February 29 in UTC, and
			// 20:00 in Los Angeles on March 10 is already March 11. The
			// windows are UTC days, so the dates as written locally would
			// leave five hours out at one end and four at the other.
			name:        "a range given in other zones is planned over the UTC days its instants fall on",
			from:        "2024-03-01T02:00:00+07:00",
			to:          "2024-03-10T20:00:00-08:00",
			perWindow:   5,
			wantWindows: []string{"2024-02-29..2024-03-11"},
			wantCounts:  1,
		},
		{
			// The same instant written in two zones on two calendar dates.
			name:        "one instant written in two zones is one day and not a reversed range",
			from:        "2024-05-06T03:00:00+07:00",
			to:          "2024-05-05T20:00:00Z",
			perWindow:   5,
			wantWindows: []string{"2024-05-05..2024-05-05"},
			wantCounts:  1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			counts := 0
			count := func(context.Context, Window) (int, error) {
				counts++
				return tc.perWindow, nil
			}
			windows, soft, err := Plan(context.Background(), instant(t, tc.from), instant(t, tc.to), count, 0)
			if tc.wantErr {
				if err == nil {
					t.Errorf("err = nil, want the range refused")
				}
				// A caller sorting soft errors with errors.Is must not take a
				// bad range for an unreachable second or a spent budget.
				if errors.Is(err, ErrTooNarrow) || errors.Is(err, ErrBudget) {
					t.Errorf("err = %v, which reads as one of the soft errors", err)
				}
			} else if err != nil {
				t.Fatalf("Plan failed: %v", err)
			}
			if got := windowStrings(windows); !slices.Equal(got, tc.wantWindows) {
				t.Errorf("windows = %v, want %v", got, tc.wantWindows)
			}
			if len(soft) != 0 {
				t.Errorf("soft errors %v, want none", soft)
			}
			if counts != tc.wantCounts {
				t.Errorf("the counter was asked %d times, want %d", counts, tc.wantCounts)
			}
		})
	}
}

func TestWindowRendering(t *testing.T) {
	east := time.FixedZone("", 7*3600)
	tests := []struct {
		name          string
		w             Window
		field         string
		wantQualifier string
		wantString    string
	}{
		{
			name:          "a range of whole days renders as dates",
			w:             Window{From: day(2024, 1, 1), To: day(2024, 6, 30)},
			field:         "created",
			wantQualifier: "created:2024-01-01..2024-06-30",
			wantString:    "2024-01-01..2024-06-30",
		},
		{
			// Plan hands out a single day as a window from the day to itself,
			// so that is the form one day has to render in. A time of day on
			// it would turn the whole day into its first second.
			name:          "a single whole day renders as its date twice, with no time of day",
			w:             Window{From: day(2024, 2, 29), To: day(2024, 2, 29)},
			field:         "merged",
			wantQualifier: "merged:2024-02-29..2024-02-29",
			wantString:    "2024-02-29..2024-02-29",
		},
		{
			name:          "single digit months and days are zero padded",
			w:             Window{From: day(2009, 3, 4), To: day(2009, 3, 5)},
			field:         "author-date",
			wantQualifier: "author-date:2009-03-04..2009-03-05",
			wantString:    "2009-03-04..2009-03-05",
		},
		{
			name: "a window cut inside a day renders both ends to the second, in UTC",
			w: Window{
				From:  time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC),
				To:    time.Date(2026, 12, 11, 11, 59, 59, 0, time.UTC),
				clock: true,
			},
			field:         "created",
			wantQualifier: "created:2026-12-11T00:00:00Z..2026-12-11T11:59:59Z",
			wantString:    "2026-12-11T00:00:00Z..2026-12-11T11:59:59Z",
		},
		{
			name: "a window of one second renders that second twice",
			w: Window{
				From:  time.Date(2026, 6, 1, 9, 5, 7, 0, time.UTC),
				To:    time.Date(2026, 6, 1, 9, 5, 7, 0, time.UTC),
				clock: true,
			},
			field:         "created",
			wantQualifier: "created:2026-06-01T09:05:07Z..2026-06-01T09:05:07Z",
			wantString:    "2026-06-01T09:05:07Z..2026-06-01T09:05:07Z",
		},
		{
			// The Z on the end is a literal, so the instant has to be moved to
			// UTC before it is written, or 07:00 in Hanoi would be sent as
			// 07:00 UTC.
			name: "a window cut inside a day is written in UTC whatever zone its instants carry",
			w: Window{
				From:  time.Date(2026, 6, 1, 7, 0, 0, 0, east),
				To:    time.Date(2026, 6, 1, 12, 59, 59, 0, east),
				clock: true,
			},
			field:         "created",
			wantQualifier: "created:2026-06-01T00:00:00Z..2026-06-01T05:59:59Z",
			wantString:    "2026-06-01T00:00:00Z..2026-06-01T05:59:59Z",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.w.Qualifier(tc.field); got != tc.wantQualifier {
				t.Errorf("Qualifier(%q) = %q, want %q", tc.field, got, tc.wantQualifier)
			}
			if got := tc.w.String(); got != tc.wantString {
				t.Errorf("String() = %q, want %q", got, tc.wantString)
			}
		})
	}
}

func TestWindowDays(t *testing.T) {
	tests := []struct {
		name string
		w    Window
		want int
	}{
		{
			// The ends are inclusive: a window from a day to itself searches
			// that day, so it is one day wide, not zero.
			name: "a day to itself is one day",
			w:    Window{From: day(2024, 5, 5), To: day(2024, 5, 5)},
			want: 1,
		},
		{
			name: "two consecutive days are two days",
			w:    Window{From: day(2024, 5, 5), To: day(2024, 5, 6)},
			want: 2,
		},
		{
			name: "February of a leap year is 29 days",
			w:    Window{From: day(2024, 2, 1), To: day(2024, 2, 29)},
			want: 29,
		},
		{
			name: "a leap year is 366 days",
			w:    Window{From: day(2024, 1, 1), To: day(2024, 12, 31)},
			want: 366,
		},
		{
			name: "a common year is 365 days",
			w:    Window{From: day(2023, 1, 1), To: day(2023, 12, 31)},
			want: 365,
		},
		{
			name: "a year ending on its last second, as Years builds it, is still 365 days",
			w:    Window{From: day(2023, 1, 1), To: time.Date(2023, 12, 31, 23, 59, 59, 0, time.UTC)},
			want: 365,
		},
		{
			name: "half a day cut by the clock is one day",
			w:    Window{From: day(2024, 5, 5), To: day(2024, 5, 5).Add(12*time.Hour - time.Second), clock: true},
			want: 1,
		},
		{
			name: "one second cut by the clock is one day",
			w:    Window{From: day(2024, 5, 5), To: day(2024, 5, 5), clock: true},
			want: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.w.Days(); got != tc.want {
				t.Errorf("Days() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestYears(t *testing.T) {
	type span struct{ from, to string }
	tests := []struct {
		name     string
		from, to string
		want     []span
	}{
		{
			name: "a range inside one year is one window with the range's own ends",
			from: "2024-03-15T10:00:00Z",
			to:   "2024-09-01T08:30:00Z",
			want: []span{{"2024-03-15T10:00:00Z", "2024-09-01T08:30:00Z"}},
		},
		{
			name: "a range across years breaks at each new year",
			from: "2022-03-15T10:00:00Z",
			to:   "2024-02-10T08:00:00Z",
			want: []span{
				{"2022-03-15T10:00:00Z", "2022-12-31T23:59:59Z"},
				{"2023-01-01T00:00:00Z", "2023-12-31T23:59:59Z"},
				{"2024-01-01T00:00:00Z", "2024-02-10T08:00:00Z"},
			},
		},
		{
			name: "a start equal to the end is one window with no width",
			from: "2024-03-15T10:00:00Z",
			to:   "2024-03-15T10:00:00Z",
			want: []span{{"2024-03-15T10:00:00Z", "2024-03-15T10:00:00Z"}},
		},
		{
			name: "a range ending on the first second of a year still covers that second",
			from: "2023-06-01T00:00:00Z",
			to:   "2024-01-01T00:00:00Z",
			want: []span{
				{"2023-06-01T00:00:00Z", "2023-12-31T23:59:59Z"},
				{"2024-01-01T00:00:00Z", "2024-01-01T00:00:00Z"},
			},
		},
		{
			name: "a range starting on the last second of a year still covers that second",
			from: "2023-12-31T23:59:59Z",
			to:   "2024-03-01T00:00:00Z",
			want: []span{
				{"2023-12-31T23:59:59Z", "2023-12-31T23:59:59Z"},
				{"2024-01-01T00:00:00Z", "2024-03-01T00:00:00Z"},
			},
		},
		{
			// 02:00 on New Year's Day in Hanoi is still the old year in UTC,
			// the zone the year windows are cut in. Those five hours belong
			// to a window of their own.
			name: "a start that is already next year locally but still last year in UTC keeps its last hours of the old year",
			from: "2024-01-01T02:00:00+07:00",
			to:   "2024-06-01T00:00:00Z",
			want: []span{
				{"2023-12-31T19:00:00Z", "2023-12-31T23:59:59Z"},
				{"2024-01-01T00:00:00Z", "2024-06-01T00:00:00Z"},
			},
		},
		{
			name: "an end that is still this year locally but already next year in UTC keeps its first hours of the new year",
			from: "2023-06-01T00:00:00Z",
			to:   "2023-12-31T20:00:00-08:00",
			want: []span{
				{"2023-06-01T00:00:00Z", "2023-12-31T23:59:59Z"},
				{"2024-01-01T00:00:00Z", "2024-01-01T04:00:00Z"},
			},
		},
		{
			name: "an end before the start in the same year yields nothing",
			from: "2024-09-01T00:00:00Z",
			to:   "2024-03-01T00:00:00Z",
		},
		{
			name: "an end in an earlier year than the start yields nothing",
			from: "2024-03-01T00:00:00Z",
			to:   "2021-09-01T00:00:00Z",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got []span
			for _, w := range Years(instant(t, tc.from), instant(t, tc.to)) {
				got = append(got, span{w.From.UTC().Format(time.RFC3339), w.To.UTC().Format(time.RFC3339)})
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("Years(%s, %s) = %v, want %v", tc.from, tc.to, got, tc.want)
			}
		})
	}
}

// The contributions API refuses a window wider than a year, and the collector
// sends it timestamps cut to the second. So the year windows must each stay
// inside one calendar year of UTC, and sit exactly one second apart: sharing
// an instant would count its contributions twice, a wider gap would lose
// some. The ranges are given in zones up to 14 hours either side of UTC,
// because the year a range starts in must not depend on where it was written.
func TestYearsTileTheRangeToTheSecond(t *testing.T) {
	rng := rand.New(rand.NewPCG(37, 41))
	const reach = 19 * 365 * 24 * 3600 // seconds, so ranges reach 19 years past base
	base := day(2008, 1, 1)
	for round := 0; round < 300; round++ {
		zone := func() *time.Location { return time.FixedZone("", (rng.IntN(29)-14)*3600) }
		a := base.Add(time.Duration(rng.Int64N(reach)) * time.Second)
		b := base.Add(time.Duration(rng.Int64N(reach)) * time.Second)
		if round%4 == 0 {
			// Land on the hours around a new year, where the local year and
			// the UTC year disagree.
			a = day(2009+rng.IntN(17), 1, 1).Add(time.Duration(rng.IntN(28*3600)-14*3600) * time.Second)
		}
		from, to := a, b
		if to.Before(from) {
			from, to = b, a
		}
		from, to = from.In(zone()), to.In(zone())

		windows := Years(from, to)
		input := fmt.Sprintf("Years(%s, %s)", from.Format(time.RFC3339), to.Format(time.RFC3339))
		if want := to.UTC().Year() - from.UTC().Year() + 1; len(windows) != want {
			t.Fatalf("%s returned %d windows, want %d, one per calendar year of UTC it touches", input, len(windows), want)
		}
		if !windows[0].From.Equal(from) || !windows[len(windows)-1].To.Equal(to) {
			t.Fatalf("%s covers %s to %s, want the range itself", input,
				windows[0].From.UTC().Format(time.RFC3339), windows[len(windows)-1].To.UTC().Format(time.RFC3339))
		}
		for i, w := range windows {
			if w.To.Before(w.From) || w.From.UTC().Year() != w.To.UTC().Year() {
				t.Fatalf("%s: window %d runs %s to %s, want it inside one calendar year", input, i,
					w.From.UTC().Format(time.RFC3339), w.To.UTC().Format(time.RFC3339))
			}
			if i > 0 {
				if gap := w.From.Sub(windows[i-1].To); gap != time.Second {
					t.Fatalf("%s: window %d starts %s after window %d ends, want exactly one second", input, i, gap, i-1)
				}
			}
		}
	}
}

// Halves feeds the same second resolution API as Years, so the same rule
// holds: the two halves keep the outer ends and sit exactly one second apart.
func TestHalves(t *testing.T) {
	year := Window{From: day(2023, 1, 1), To: time.Date(2023, 12, 31, 23, 59, 59, 0, time.UTC)}
	firstHalf, _ := year.Halves()
	tests := []struct {
		name string
		w    Window
	}{
		{name: "a calendar year, which is an odd number of seconds", w: year},
		{name: "a leap year", w: Window{From: day(2024, 1, 1), To: time.Date(2024, 12, 31, 23, 59, 59, 0, time.UTC)}},
		// Halving a year leaves a window that ends on a half second, and the
		// collector halves it again at the next depth.
		{name: "the first half of a year, halved again", w: firstHalf},
		{name: "an even number of seconds", w: Window{From: day(2024, 3, 1), To: day(2024, 3, 2)}},
		{name: "two seconds", w: Window{From: day(2024, 3, 1), To: day(2024, 3, 1).Add(2 * time.Second)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			left, right := tc.w.Halves()
			if !left.From.Equal(tc.w.From) || !right.To.Equal(tc.w.To) {
				t.Errorf("halves run %s to %s, want the window's own ends, %s to %s",
					left.From.Format(time.RFC3339Nano), right.To.Format(time.RFC3339Nano),
					tc.w.From.Format(time.RFC3339Nano), tc.w.To.Format(time.RFC3339Nano))
			}
			if gap := right.From.Sub(left.To); gap != time.Second {
				t.Errorf("the right half starts %s after the left one ends, want exactly one second", gap)
			}
			if left.To.Before(left.From) || right.To.Before(right.From) {
				t.Errorf("a half ends before it starts: left %s to %s, right %s to %s",
					left.From.Format(time.RFC3339Nano), left.To.Format(time.RFC3339Nano),
					right.From.Format(time.RFC3339Nano), right.To.Format(time.RFC3339Nano))
			}
			// Halves that are not halves would leave one side as saturated as
			// the window that was split.
			if diff := left.To.Sub(left.From) - right.To.Sub(right.From); diff < -time.Second || diff > time.Second {
				t.Errorf("the halves differ in width by %s, want at most a second", diff)
			}
		})
	}
}
