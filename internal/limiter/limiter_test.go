package limiter

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The limiter has one seam, the Sleep field, and a clock of its own that
// follows it: a Sleep that returns nil sooner than it was asked to is taken
// at its word, and the limiter's clock moves on by the difference. So a
// stand-in that merely returns does make a wait pass.
//
// Two Sleep stand-ins are used, and neither ever waits for real:
//
//   - refuseToWait records the wait Acquire asked for and fails the call. It
//     answers "what did the limiter decide", through the seam alone.
//   - elapseWaits records the wait and returns, which to the limiter is the
//     wait having been served. It answers "what happens once the wait is
//     over".
//
// advance moves the limiter's clock forward without a Sleep, for the time
// that passes between two calls. It needs the unexported clock, which is why
// this file is in package limiter and not limiter_test.

// errWouldWait is what refuseToWait fails an Acquire with.
var errWouldWait = errors.New("test: Acquire asked to wait")

const (
	// wideGap replaces a bucket's real pacing gap (40ms for core) wherever a
	// test asserts on the wait. The real clock keeps running between two
	// calls, and on a busy machine 40ms can pass between two lines of a test,
	// which would make the gap vanish. Ten minutes cannot.
	wideGap = 10 * time.Minute
	// slack is how much shorter than nominal a requested wait may be: the
	// time the test took to get from setting the state up to reading it, plus
	// up to a second lost when a reset is given in whole Unix seconds.
	slack = 5 * time.Second
	// overshoot is how far past a requested wait the virtual clock lands. A
	// real timer never fires early and always fires a little late. Landing
	// exactly on the boundary would leave "has the reset passed" to chance.
	overshoot = time.Millisecond
)

var allBuckets = []Bucket{Core, GraphQL, Search, CodeSearch, HTML}

// waitLog is the list of waits a Sleep stand-in was asked for. It is locked
// because the concurrency tests share one between goroutines.
type waitLog struct {
	mu   sync.Mutex
	list []time.Duration
}

func (w *waitLog) add(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.list = append(w.list, d)
}

func (w *waitLog) all() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]time.Duration(nil), w.list...)
}

// elapsed is how far elapseWaits has moved the limiter's world forward.
func (w *waitLog) elapsed() time.Duration {
	var sum time.Duration
	for _, d := range w.all() {
		sum += d + overshoot
	}
	return sum
}

// longest is the longest single wait asked for, zero when there was none.
func (w *waitLog) longest() time.Duration {
	var top time.Duration
	for _, d := range w.all() {
		if d > top {
			top = d
		}
	}
	return top
}

func refuseToWait(l *Limiter) *waitLog {
	w := &waitLog{}
	l.Sleep = func(_ context.Context, d time.Duration) error {
		w.add(d)
		return errWouldWait
	}
	return w
}

func elapseWaits(l *Limiter) *waitLog {
	w := &waitLog{}
	l.Sleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		w.add(d)
		// The limiter counts d as served by itself. A real timer also fires
		// a little late, and that part is added here.
		advance(l, overshoot)
		return nil
	}
	return w
}

// advance moves the limiter's clock d into the future.
func advance(l *Limiter, d time.Duration) {
	l.clock.Lock()
	l.ahead += d
	l.clock.Unlock()
}

func setGap(l *Limiter, name Bucket, gap time.Duration) {
	b := l.buckets[name]
	b.mu.Lock()
	defer b.mu.Unlock()
	b.minGap = gap
}

// unixIn is a reset time the way GitHub sends one: whole seconds since the
// epoch, d from now.
func unixIn(d time.Duration) int64 { return time.Now().Add(d).Unix() }

func view(t *testing.T, l *Limiter, name Bucket) Snapshot {
	t.Helper()
	for _, s := range l.Snapshot() {
		if s.Bucket == name {
			return s
		}
	}
	t.Fatalf("Snapshot has no %q bucket", name)
	return Snapshot{}
}

func mustAcquire(t *testing.T, l *Limiter, name Bucket) {
	t.Helper()
	if err := l.Acquire(context.Background(), name); err != nil {
		t.Fatalf("Acquire(%s) = %v, want nil", name, err)
	}
}

// onlyWait returns the one wait in the log and fails when there was not
// exactly one.
func onlyWait(t *testing.T, w *waitLog) time.Duration {
	t.Helper()
	got := w.all()
	if len(got) != 1 {
		t.Fatalf("asked to wait %d times (%v), want exactly once", len(got), got)
	}
	return got[0]
}

// assertJustUnder checks a wait that was computed from the real clock. Such a
// wait can only come out shorter than its nominal value, never longer.
func assertJustUnder(t *testing.T, got, want time.Duration) {
	t.Helper()
	if got > want || got <= want-slack {
		t.Errorf("asked to wait %s, want %s (or up to %s less)", got, want, slack)
	}
}

func assertNoWait(t *testing.T, w *waitLog) {
	t.Helper()
	if got := w.all(); len(got) != 0 {
		t.Errorf("asked to wait %v, want no wait at all", got)
	}
}

func assertExhausted(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrExhausted) {
		t.Fatalf("Acquire = %v, want ErrExhausted", err)
	}
}

// ---- pacing --------------------------------------------------------------

func TestFirstCallInEveryBucketIsImmediate(t *testing.T) {
	l := New()
	w := refuseToWait(l)

	for _, name := range allBuckets {
		limit := view(t, l, name).Limit
		mustAcquire(t, l, name)
		if got := view(t, l, name).Remaining; got != limit-1 {
			t.Errorf("%s: %d remaining after one call, want %d", name, got, limit-1)
		}
	}
	assertNoWait(t, w)
}

func TestSecondCallWaitsOutTheGap(t *testing.T) {
	l := New()
	setGap(l, Core, wideGap)
	w := refuseToWait(l)
	mustAcquire(t, l, Core)
	afterFirst := view(t, l, Core).Remaining

	if err := l.Acquire(context.Background(), Core); !errors.Is(err, errWouldWait) {
		t.Fatalf("second call returned %v, want it to ask for a wait", err)
	}
	assertJustUnder(t, onlyWait(t, w), wideGap)
	// A call that never got through must not be charged to the budget.
	if got := view(t, l, Core).Remaining; got != afterFirst {
		t.Errorf("a refused call changed remaining from %d to %d", afterFirst, got)
	}
}

func TestCallGoesThroughOnceTheGapHasPassed(t *testing.T) {
	l := New()
	setGap(l, Core, wideGap)
	w := elapseWaits(l)
	limit := view(t, l, Core).Limit

	mustAcquire(t, l, Core)
	mustAcquire(t, l, Core)

	assertJustUnder(t, onlyWait(t, w), wideGap)
	if got := view(t, l, Core).Remaining; got != limit-2 {
		t.Errorf("%d remaining after two calls, want %d", got, limit-2)
	}
}

func TestNoWaitWhenTheGapHasAlreadyPassed(t *testing.T) {
	l := New()
	setGap(l, Core, wideGap)
	w := refuseToWait(l)

	mustAcquire(t, l, Core)
	advance(l, wideGap)
	mustAcquire(t, l, Core)

	assertNoWait(t, w)
}

func TestBucketsDoNotShareState(t *testing.T) {
	t.Run("pacing", func(t *testing.T) {
		l := New()
		setGap(l, Core, wideGap)
		w := refuseToWait(l)
		mustAcquire(t, l, Core)
		for _, name := range []Bucket{GraphQL, Search, CodeSearch, HTML} {
			mustAcquire(t, l, name)
		}
		assertNoWait(t, w)
	})

	t.Run("an empty bucket", func(t *testing.T) {
		l := New()
		w := refuseToWait(l)
		l.Observe(Search, 0, unixIn(time.Hour))
		assertExhausted(t, l.Acquire(context.Background(), Search))
		for _, name := range []Bucket{Core, GraphQL, CodeSearch, HTML} {
			mustAcquire(t, l, name)
		}
		assertNoWait(t, w)
	})

	t.Run("a penalty", func(t *testing.T) {
		l := New()
		w := refuseToWait(l)
		l.Penalise(Core, time.Hour)
		assertExhausted(t, l.Acquire(context.Background(), Core))
		for _, name := range []Bucket{GraphQL, Search, CodeSearch, HTML} {
			mustAcquire(t, l, name)
		}
		assertNoWait(t, w)
	})
}

// ---- budgets -------------------------------------------------------------

// These are the numbers the package comment says were measured against the
// live API. They are pinned so that changing one is a decision, not a typo.
func TestBudgetsMatchTheMeasuredLimits(t *testing.T) {
	want := map[Bucket]int{Core: 5000, GraphQL: 5000, Search: 30, CodeSearch: 10, HTML: 60}
	for _, s := range New().Snapshot() {
		if s.Limit != want[s.Bucket] || s.Remaining != want[s.Bucket] {
			t.Errorf("%s: limit %d, remaining %d, want both %d", s.Bucket, s.Limit, s.Remaining, want[s.Bucket])
		}
	}
}

// The promise of the whole package in one property: a bucket never lets
// through one call more than its budget inside one window. Either the extra
// call is refused (an hourly bucket, which MaxWait will not sit out) or it is
// granted only after at least a window of waiting (a one minute bucket).
func TestOneCallBeyondTheBudgetNeedsAWholeWindowOrIsRefused(t *testing.T) {
	cases := []struct {
		name      string
		anonymous bool
		bucket    Bucket
		refused   bool
	}{
		{name: "core", bucket: Core, refused: true},
		{name: "graphql", bucket: GraphQL, refused: true},
		{name: "search", bucket: Search},
		{name: "code_search", bucket: CodeSearch},
		{name: "html", bucket: HTML},
		{name: "anonymous core", anonymous: true, bucket: Core, refused: true},
		{name: "anonymous search", anonymous: true, bucket: Search},
		// A budget of zero: the very first call is already one too many.
		{name: "anonymous graphql", anonymous: true, bucket: GraphQL, refused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := New()
			if tc.anonymous {
				l.SetAnonymous()
			}
			w := elapseWaits(l)
			limit, window, gap := l.buckets[tc.bucket].limit, l.buckets[tc.bucket].window, l.buckets[tc.bucket].minGap

			for i := 0; i < limit; i++ {
				if err := l.Acquire(context.Background(), tc.bucket); err != nil {
					t.Fatalf("call %d of a budget of %d: %v", i+1, limit, err)
				}
			}
			err := l.Acquire(context.Background(), tc.bucket)

			if tc.refused {
				assertExhausted(t, err)
				// Failing fast is the point: it may have paced itself, but it
				// must not have slept towards the refill before giving up.
				if got := w.longest(); got > gap {
					t.Errorf("slept %s on the way to refusing, want nothing beyond the %s pacing gap", got, gap)
				}
				return
			}
			if err != nil {
				t.Fatalf("call %d: %v, want it granted after a wait", limit+1, err)
			}
			// A second of tolerance for the real time the loop itself took,
			// which the virtual clock does not count.
			if got := w.elapsed(); got < window-time.Second {
				t.Errorf("%d calls went through in %s, want at least the %s window", limit+1, got, window)
			}
		})
	}
}

func TestObservedBudgetIsSpentCallByCall(t *testing.T) {
	l := New()
	elapseWaits(l)
	l.Observe(Core, 3, unixIn(time.Hour))

	for i := 0; i < 3; i++ {
		mustAcquire(t, l, Core)
	}
	assertExhausted(t, l.Acquire(context.Background(), Core))

	got := view(t, l, Core)
	if got.Remaining != 0 || got.Limit != 5000 {
		t.Errorf("after spending the observed budget: remaining %d, limit %d, want 0 and 5000", got.Remaining, got.Limit)
	}
}

// ---- learning from the server --------------------------------------------

func TestEmptyBucketWaitsForANearReset(t *testing.T) {
	const untilReset = 30 * time.Second

	t.Run("the wait asked for", func(t *testing.T) {
		l := New()
		w := refuseToWait(l)
		l.Observe(Search, 0, unixIn(untilReset))
		if err := l.Acquire(context.Background(), Search); !errors.Is(err, errWouldWait) {
			t.Fatalf("Acquire = %v, want it to ask for a wait", err)
		}
		assertJustUnder(t, onlyWait(t, w), untilReset)
	})

	t.Run("after the wait", func(t *testing.T) {
		l := New()
		w := elapseWaits(l)
		l.Observe(Search, 0, unixIn(untilReset))
		mustAcquire(t, l, Search)
		assertJustUnder(t, onlyWait(t, w), untilReset)
		// Past the reset the limiter predicts a full budget again.
		if got, want := view(t, l, Search).Remaining, 30-1; got != want {
			t.Errorf("%d remaining after the reset and one call, want %d", got, want)
		}
	})
}

func TestEmptyBucketBeyondMaxWaitFailsWithoutSleeping(t *testing.T) {
	l := New()
	w := refuseToWait(l)
	l.Observe(Core, 0, unixIn(time.Hour))

	err := l.Acquire(context.Background(), Core)

	assertExhausted(t, err)
	assertNoWait(t, w)
	// The message is what ends up in a report warning, so it has to say
	// which surface ran dry.
	if !strings.Contains(err.Error(), string(Core)) {
		t.Errorf("error %q does not name the bucket", err)
	}
}

// The default has to sit between the two windows it was chosen for: above a
// minute, so a search bucket is waited out, and far below an hour, so an
// empty core bucket is not.
func TestMaxWaitIsTheDecidingLine(t *testing.T) {
	if New().MaxWait != DefaultMaxWait {
		t.Fatalf("New().MaxWait = %s, want DefaultMaxWait (%s)", New().MaxWait, DefaultMaxWait)
	}
	cases := []struct {
		name       string
		maxWait    time.Duration
		untilReset time.Duration
		exhausted  bool
	}{
		{name: "default rides out a one minute window", maxWait: DefaultMaxWait, untilReset: time.Minute},
		{name: "default gives up on an hour", maxWait: DefaultMaxWait, untilReset: time.Hour, exhausted: true},
		{name: "a shorter limit gives up sooner", maxWait: 10 * time.Second, untilReset: 30 * time.Second, exhausted: true},
		{name: "zero waits however long it takes", maxWait: 0, untilReset: time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := New()
			l.MaxWait = tc.maxWait
			w := refuseToWait(l)
			l.Observe(Core, 0, unixIn(tc.untilReset))

			err := l.Acquire(context.Background(), Core)

			if tc.exhausted {
				assertExhausted(t, err)
				assertNoWait(t, w)
				return
			}
			if !errors.Is(err, errWouldWait) {
				t.Fatalf("Acquire = %v, want it to ask for a wait", err)
			}
			assertJustUnder(t, onlyWait(t, w), tc.untilReset)
		})
	}
}

// A reset a fraction of a second away is rounded up to a full second, so a
// client whose clock runs slightly ahead of GitHub's does not come back
// before the server has actually refilled the bucket.
func TestWaitIsNeverShorterThanOneSecond(t *testing.T) {
	l := New()
	w := refuseToWait(l)
	l.Penalise(Core, 900*time.Millisecond)

	if err := l.Acquire(context.Background(), Core); !errors.Is(err, errWouldWait) {
		t.Fatalf("Acquire = %v, want it to ask for a wait", err)
	}
	if got := onlyWait(t, w); got != time.Second {
		t.Errorf("asked to wait %s, want exactly 1s", got)
	}
}

func TestResetThatHasPassedRestoresTheBudget(t *testing.T) {
	l := New()
	w := refuseToWait(l)
	l.Observe(Search, 0, unixIn(-10*time.Second))

	mustAcquire(t, l, Search)

	assertNoWait(t, w)
	if got, want := view(t, l, Search).Remaining, 30-1; got != want {
		t.Errorf("%d remaining, want %d", got, want)
	}
}

// GitHub does not send both headers on every response, and the client passes
// -1 and 0 for the halves it did not get. Those must leave the local view
// alone and not be read as "nothing left" or "resets at the epoch".
func TestObserveOnlyAppliesWhatTheServerSent(t *testing.T) {
	reset := unixIn(20 * time.Minute)
	l := New()
	l.Observe(Core, 4000, reset)

	l.Observe(Core, -1, 0)
	if got := view(t, l, Core); got.Remaining != 4000 || !got.ResetAt.Equal(time.Unix(reset, 0)) {
		t.Errorf("Observe(-1, 0) changed the view to %+v", got)
	}

	l.Observe(Core, 7, 0)
	if got := view(t, l, Core); got.Remaining != 7 || !got.ResetAt.Equal(time.Unix(reset, 0)) {
		t.Errorf("Observe(7, 0) gave %+v, want remaining 7 and the reset untouched", got)
	}

	later := unixIn(40 * time.Minute)
	l.Observe(Core, -1, later)
	if got := view(t, l, Core); got.Remaining != 7 || !got.ResetAt.Equal(time.Unix(later, 0)) {
		t.Errorf("Observe(-1, later) gave %+v, want remaining 7 and the new reset", got)
	}
}

func TestSnapshotReflectsWhatWasObserved(t *testing.T) {
	reset := unixIn(25 * time.Minute)
	l := New()
	l.Observe(GraphQL, 1234, reset)

	snap := l.Snapshot()

	if len(snap) != len(allBuckets) {
		t.Fatalf("Snapshot has %d buckets, want %d", len(snap), len(allBuckets))
	}
	for i, s := range snap {
		// The status bars print the buckets in the order they come back.
		if s.Bucket != allBuckets[i] {
			t.Errorf("Snapshot[%d] is %s, want %s", i, s.Bucket, allBuckets[i])
		}
		if s.Bucket == GraphQL {
			if s.Remaining != 1234 || s.Limit != 5000 || !s.ResetAt.Equal(time.Unix(reset, 0)) {
				t.Errorf("graphql: %+v, want remaining 1234, limit 5000, reset %s", s, time.Unix(reset, 0))
			}
			continue
		}
		if s.Remaining != s.Limit || !s.ResetAt.IsZero() {
			t.Errorf("%s was never observed but reads %+v", s.Bucket, s)
		}
	}
}

// web/ui reads the quota endpoint by these key names, so they are a wire
// format and not an implementation detail.
func TestSnapshotJSONKeys(t *testing.T) {
	raw, err := json.Marshal(Snapshot{Bucket: Search, Limit: 30, Remaining: 12, ResetAt: time.Unix(1700000000, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"bucket":"search","limit":30,"remaining":12,"reset_at":"2023-11-14T22:13:20Z"}`
	if string(raw) != want {
		t.Errorf("Snapshot marshals to\n  %s\nwant\n  %s", raw, want)
	}
}

// ---- penalties -----------------------------------------------------------

func TestPenaltyClosesAnUnusedBucketForItsDuration(t *testing.T) {
	const penalty = 30 * time.Second

	t.Run("the wait asked for", func(t *testing.T) {
		l := New()
		w := refuseToWait(l)
		before := view(t, l, Core).Remaining
		l.Penalise(Core, penalty)
		// A pause is not a spent allowance. It used to be recorded by
		// emptying the allowance, which is what made it last until the
		// window reset and vanish at the next response.
		if got := view(t, l, Core).Remaining; got != before {
			t.Errorf("%d remaining right after a penalty, want the allowance left at %d", got, before)
		}
		if err := l.Acquire(context.Background(), Core); !errors.Is(err, errWouldWait) {
			t.Fatalf("Acquire = %v, want it to ask for a wait", err)
		}
		assertJustUnder(t, onlyWait(t, w), penalty)
	})

	t.Run("after the wait", func(t *testing.T) {
		l := New()
		w := elapseWaits(l)
		l.Penalise(Core, penalty)
		mustAcquire(t, l, Core)
		assertJustUnder(t, onlyWait(t, w), penalty)
	})
}

// A Retry-After longer than what is left of the window is the one case where
// a penalty on a bucket in use does last exactly as long as asked.
func TestPenaltyLongerThanTheWindowExtendsTheClosure(t *testing.T) {
	const penalty = 75 * time.Second
	l := New()
	w := refuseToWait(l)
	mustAcquire(t, l, Search)
	// The pacing gap is not what is being measured here.
	advance(l, l.buckets[Search].minGap)

	l.Penalise(Search, penalty)

	if err := l.Acquire(context.Background(), Search); !errors.Is(err, errWouldWait) {
		t.Fatalf("Acquire = %v, want it to ask for a wait", err)
	}
	assertJustUnder(t, onlyWait(t, w), penalty)
}

func TestPenaltyBeyondMaxWaitFailsWithoutSleeping(t *testing.T) {
	l := New()
	w := refuseToWait(l)
	l.Penalise(Core, 10*time.Minute)

	assertExhausted(t, l.Acquire(context.Background(), Core))
	assertNoWait(t, w)
}

// A short penalty must not reopen a bucket the server already said is empty
// for longer.
func TestPenaltyDoesNotShortenALongerClosure(t *testing.T) {
	const untilReset = time.Minute
	l := New()
	w := refuseToWait(l)
	l.Observe(Search, 0, unixIn(untilReset))

	l.Penalise(Search, 2*time.Second)

	if err := l.Acquire(context.Background(), Search); !errors.Is(err, errWouldWait) {
		t.Fatalf("Acquire = %v, want it to ask for a wait", err)
	}
	assertJustUnder(t, onlyWait(t, w), untilReset)
}

func TestPenaltyLastsOnlyAsLongAsAsked(t *testing.T) {
	const penalty = 30 * time.Second

	t.Run("window reported by the server", func(t *testing.T) {
		l := New()
		w := refuseToWait(l)
		// What every API response carries: plenty left, reset in an hour.
		l.Observe(Core, 4990, unixIn(time.Hour))

		l.Penalise(Core, penalty)

		if err := l.Acquire(context.Background(), Core); !errors.Is(err, errWouldWait) {
			t.Fatalf("Acquire after a %s penalty = %v, want a wait of about %s", penalty, err, penalty)
		}
		assertJustUnder(t, onlyWait(t, w), penalty)
	})

	t.Run("window opened by the limiter itself", func(t *testing.T) {
		l := New()
		w := refuseToWait(l)
		mustAcquire(t, l, Search)
		advance(l, l.buckets[Search].minGap)

		l.Penalise(Search, penalty)

		if err := l.Acquire(context.Background(), Search); !errors.Is(err, errWouldWait) {
			t.Fatalf("Acquire after a %s penalty = %v, want a wait of about %s", penalty, err, penalty)
		}
		assertJustUnder(t, onlyWait(t, w), penalty)
	})
}

func TestPenaltySurvivesALaterObservation(t *testing.T) {
	const penalty = 30 * time.Second
	l := New()
	w := refuseToWait(l)
	l.Penalise(Core, penalty)

	// A request that was on the wire when the penalty came back. Its headers
	// describe the hourly allowance and know nothing of the penalty.
	l.Observe(Core, 4900, unixIn(time.Hour))

	if err := l.Acquire(context.Background(), Core); !errors.Is(err, errWouldWait) {
		t.Fatalf("Acquire inside a %s penalty = %v, want a wait of about %s", penalty, err, penalty)
	}
	assertJustUnder(t, onlyWait(t, w), penalty)
}

// ---- anonymous mode ------------------------------------------------------

func TestSetAnonymousLowersTheBudgets(t *testing.T) {
	l := New()
	l.SetAnonymous()

	want := map[Bucket]int{
		Core:    60,
		Search:  10,
		GraphQL: 0,
		// Not part of what SetAnonymous documents, so they keep their values.
		CodeSearch: 10,
		HTML:       60,
	}
	for _, s := range l.Snapshot() {
		if s.Limit != want[s.Bucket] || s.Remaining != want[s.Bucket] {
			t.Errorf("%s: limit %d, remaining %d, want both %d", s.Bucket, s.Limit, s.Remaining, want[s.Bucket])
		}
	}
	// The window starts when anonymous mode does. A zero reset here would let
	// the first Acquire treat the window as over and refill straight away.
	if got := time.Until(view(t, l, Core).ResetAt); got > time.Hour || got <= time.Hour-slack {
		t.Errorf("anonymous core resets in %s, want an hour", got)
	}
}

func TestAnonymousGraphQLIsRefusedWithoutSleeping(t *testing.T) {
	l := New()
	l.SetAnonymous()
	w := refuseToWait(l)

	assertExhausted(t, l.Acquire(context.Background(), GraphQL))
	assertNoWait(t, w)
}

// The comment on SetAnonymous: without it a run "would burn its 60 in
// seconds". So the 60 have to be spread out, and the 61st has to be refused
// instead of waited for.
func TestAnonymousCoreBudgetIsSpreadOutNotBurned(t *testing.T) {
	l := New()
	l.SetAnonymous()
	w := elapseWaits(l)

	for i := 0; i < 60; i++ {
		if err := l.Acquire(context.Background(), Core); err != nil {
			t.Fatalf("call %d of 60: %v", i+1, err)
		}
	}
	// 59 gaps of 900ms are 53s. The bound is looser so a slow machine, where
	// real time eats into a gap, does not fail the test.
	if got := w.elapsed(); got < 45*time.Second {
		t.Errorf("60 anonymous calls went through in %s, want them spread over most of a minute", got)
	}
	assertExhausted(t, l.Acquire(context.Background(), Core))
}

// ---- cancellation --------------------------------------------------------

// These run on the real Sleep, the one a scan uses. Its timer is set for
// minutes and never fires: the context is already done, so it returns at
// once.
func TestDoneContextEndsAWait(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, release := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer release()

	waits := []struct {
		name  string
		setup func(t *testing.T, l *Limiter)
	}{
		{"pacing gap", func(t *testing.T, l *Limiter) {
			setGap(l, Core, wideGap)
			mustAcquire(t, l, Core)
		}},
		{"refill", func(_ *testing.T, l *Limiter) {
			l.Observe(Core, 0, unixIn(time.Minute))
		}},
	}
	contexts := []struct {
		name string
		ctx  context.Context
		want error
	}{
		{"cancelled", cancelled, context.Canceled},
		{"past its deadline", expired, context.DeadlineExceeded},
	}
	for _, wt := range waits {
		for _, c := range contexts {
			t.Run(wt.name+", "+c.name, func(t *testing.T) {
				l := New()
				wt.setup(t, l)
				before := view(t, l, Core).Remaining

				err := l.Acquire(c.ctx, Core)

				if !errors.Is(err, c.want) {
					t.Fatalf("Acquire = %v, want %v", err, c.want)
				}
				if got := view(t, l, Core).Remaining; got != before {
					t.Errorf("an abandoned call changed remaining from %d to %d", before, got)
				}
			})
		}
	}
}

func TestCancellationArrivingMidWaitReturnsPromptly(t *testing.T) {
	l := New()
	l.Penalise(Core, time.Minute)
	realSleep := l.Sleep
	entered := make(chan struct{})
	l.Sleep = func(ctx context.Context, d time.Duration) error {
		close(entered)
		return realSleep(ctx, d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- l.Acquire(ctx, Core) }()

	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("Acquire returned %v without waiting", err)
	}
	cancel()

	// The timeout is a watchdog for a hang, not a wait: the passing path
	// leaves through the first case as soon as Acquire returns.
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Acquire = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Acquire was still waiting 10s after its context was cancelled")
	}
}

// ---- misuse --------------------------------------------------------------

func TestUnknownBucket(t *testing.T) {
	l := New()
	w := refuseToWait(l)
	before := l.Snapshot()

	err := l.Acquire(context.Background(), Bucket("gists"))
	if err == nil || errors.Is(err, ErrExhausted) || !strings.Contains(err.Error(), "gists") {
		t.Errorf("Acquire on an unknown bucket = %v, want an error that names it and is not ErrExhausted", err)
	}
	// Feedback about a bucket that does not exist has nowhere to go. It must
	// be dropped, not panic and not land on a real bucket.
	l.Observe(Bucket("gists"), 0, unixIn(time.Hour))
	l.Penalise(Bucket("gists"), time.Hour)

	assertNoWait(t, w)
	for i, s := range l.Snapshot() {
		if s != before[i] {
			t.Errorf("%s changed from %+v to %+v", s.Bucket, before[i], s)
		}
	}
}

// ---- concurrency ---------------------------------------------------------

func TestConcurrentCallsNeverExceedTheBudget(t *testing.T) {
	const callers, budget = 64, 20
	l := New()
	elapseWaits(l)
	// A day away, not an hour: every pacing wait of every goroutine moves the
	// virtual clock, and the reset has to stay out of reach of all of them.
	l.Observe(Core, budget, unixIn(24*time.Hour))

	var granted, refused atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			err := l.Acquire(context.Background(), Core)
			switch {
			case err == nil:
				granted.Add(1)
			case errors.Is(err, ErrExhausted):
				refused.Add(1)
			default:
				t.Errorf("Acquire = %v, want nil or ErrExhausted", err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if granted.Load() != budget || refused.Load() != callers-budget {
		t.Errorf("%d granted and %d refused, want %d and %d", granted.Load(), refused.Load(), budget, callers-budget)
	}
	if got := view(t, l, Core).Remaining; got != 0 {
		t.Errorf("%d remaining, want 0", got)
	}
}

// A scan calls every method from several goroutines: collectors fan out over
// workers while the status bar polls Snapshot. This test asserts little on
// its own, it is here for the race detector.
func TestEveryMethodIsSafeToCallConcurrently(t *testing.T) {
	l := New()
	refuseToWait(l)

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for n := 0; n < 200; n++ {
				name := allBuckets[(g+n)%len(allBuckets)]
				switch n % 5 {
				case 0:
					l.Observe(name, n, unixIn(time.Minute))
				case 1:
					l.Penalise(name, time.Second)
				case 2:
					l.Snapshot()
				case 3:
					l.SetAnonymous()
				default:
					_ = l.Acquire(context.Background(), name)
				}
			}
		}(g)
	}
	wg.Wait()

	for _, s := range l.Snapshot() {
		if s.Remaining < 0 {
			t.Errorf("%s ended with %d remaining", s.Bucket, s.Remaining)
		}
	}
}

// ---- the seam itself -----------------------------------------------------

func TestSleepThatReturnsAtOnceIsAskedOnlyOnce(t *testing.T) {
	l := New()
	setGap(l, Core, wideGap)
	asked := 0
	l.Sleep = func(context.Context, time.Duration) error {
		asked++
		if asked > 1 {
			// Without this the loop would spin for the whole ten minutes.
			return errWouldWait
		}
		return nil
	}
	mustAcquire(t, l, Core)

	if err := l.Acquire(context.Background(), Core); err != nil || asked != 1 {
		t.Fatalf("Acquire = %v after asking Sleep %d times, want nil after one", err, asked)
	}
}

// ---- adopting an earlier view ----------------------------------------------

// A hosted scan is many processes, and each starts believing every bucket is
// full. Adopt is how the next one learns what the last one knew.
func TestAdoptTakesOverALowerAllowance(t *testing.T) {
	l := New()
	l.SetAnonymous()
	w := refuseToWait(l)
	// The previous step used eight of the ten searches a minute.
	l.Adopt([]Snapshot{{Bucket: Search, Limit: 10, Remaining: 2, ResetAt: time.Now().Add(40 * time.Second)}})

	if got := view(t, l, Search).Remaining; got != 2 {
		t.Fatalf("search remaining = %d, want the 2 that were handed over", got)
	}
	// The bucket was just used by the step before, so the first call here
	// is paced like any other and does not go out at once.
	if err := l.Acquire(context.Background(), Search); !errors.Is(err, errWouldWait) {
		t.Fatalf("Acquire = %v, want the first call paced", err)
	}
	if got, gap := onlyWait(t, w), l.buckets[Search].minGap; got > gap || got < gap-slack {
		t.Errorf("asked to wait %s, want about the %s pacing gap", got, gap)
	}
}

func TestAdoptedEmptyBucketWaitsForItsReset(t *testing.T) {
	l := New()
	l.SetAnonymous()
	w := refuseToWait(l)
	l.Adopt([]Snapshot{{Bucket: Search, Limit: 10, Remaining: 0, ResetAt: time.Now().Add(30 * time.Second)}})

	if err := l.Acquire(context.Background(), Search); !errors.Is(err, errWouldWait) {
		t.Fatalf("Acquire = %v, want it to wait for the reset", err)
	}
	assertJustUnder(t, onlyWait(t, w), 30*time.Second)
}

// The view comes back from a client. It may only ever make the limiter more
// careful, and only to a state that could be true.
func TestAdoptNeverGrantsAnything(t *testing.T) {
	soon := func() time.Time { return time.Now().Add(30 * time.Second) }
	cases := map[string]Snapshot{
		"more than is there":           {Bucket: Search, Remaining: 10_000, ResetAt: soon()},
		"more than the limit, exactly": {Bucket: Search, Remaining: 11, ResetAt: soon()},
		"a negative allowance":         {Bucket: Search, Remaining: -5, ResetAt: soon()},
		"a reset in the past":          {Bucket: Search, Remaining: 0, ResetAt: time.Now().Add(-time.Minute)},
		"a reset with no time":         {Bucket: Search, Remaining: 0},
		"a reset beyond the window":    {Bucket: Search, Remaining: 0, ResetAt: time.Now().Add(24 * time.Hour)},
		"a bucket that does not exist": {Bucket: "made-up", Remaining: 0, ResetAt: soon()},
	}
	for name, snap := range cases {
		t.Run(name, func(t *testing.T) {
			l := New()
			l.SetAnonymous()
			refuseToWait(l)
			before := view(t, l, Search)
			l.Adopt([]Snapshot{snap})
			if after := view(t, l, Search); after.Remaining != before.Remaining || !after.ResetAt.Equal(before.ResetAt) {
				t.Errorf("the view changed from %+v to %+v", before, after)
			}
			// And the bucket still works: nothing was closed for an hour.
			mustAcquire(t, l, Search)
		})
	}
	// An allowance this process has already spent further is not raised.
	l := New()
	l.SetAnonymous()
	elapseWaits(l)
	for i := 0; i < 9; i++ {
		mustAcquire(t, l, Search)
	}
	l.Adopt([]Snapshot{{Bucket: Search, Remaining: 5, ResetAt: soon()}})
	if got := view(t, l, Search).Remaining; got != 1 {
		t.Errorf("remaining = %d after adopting a larger figure, want it left at 1", got)
	}
	l.Adopt(nil) // nothing to adopt is not an error
}
