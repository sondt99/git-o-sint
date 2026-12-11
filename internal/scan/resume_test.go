package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/collect"
	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/store"
)

// These tests pin what resuming a scan is allowed to do: reuse the collectors
// that completed before a scan was cut short, run the rest, and say so in the
// report. A resumed report that looked like a fresh one, or that held the same
// records twice, would claim more than was measured.
//
// Nothing here touches the network. The collectors are probes that only write
// a counter, and the store is held in memory.

// The real store has to keep satisfying the interface the runner looks for.
// If a signature drifted, the type assertion would simply stop matching and
// scans would go on running with no checkpoints and no error to show for it.
var _ checkpointStore = (*store.Store)(nil)

// memStore stands in for the SQLite store: run history plus the three progress
// methods, with a switch to make each of them fail.
type memStore struct {
	progress map[string]string
	// log records the progress calls in order, so a test can tell a
	// checkpoint that was never written from one written and then cleared.
	log []string

	saveErr, loadErr, clearErr error
}

func newMemStore() *memStore { return &memStore{progress: map[string]string{}} }

func (s *memStore) StartRun(string) (int64, error) { return 1, nil }
func (s *memStore) FinishRun(int64, any) error     { return nil }

func (s *memStore) SaveProgress(target, collector, cursor string) error {
	s.log = append(s.log, "save")
	if s.saveErr != nil {
		return s.saveErr
	}
	s.progress[target+"/"+collector] = cursor
	return nil
}

func (s *memStore) LoadProgress(target, collector string) (string, error) {
	s.log = append(s.log, "load")
	if s.loadErr != nil {
		return "", s.loadErr
	}
	return s.progress[target+"/"+collector], nil
}

func (s *memStore) ClearProgress(target string) error {
	s.log = append(s.log, "clear")
	if s.clearErr != nil {
		return s.clearErr
	}
	for k := range s.progress {
		if strings.HasPrefix(k, target+"/") {
			delete(s.progress, k)
		}
	}
	return nil
}

// checkpoint returns the checkpoint held for target, or fails the test.
func (s *memStore) checkpoint(t *testing.T, target string) checkpoint {
	t.Helper()
	raw, ok := s.progress[target+"/"+checkpointSlot]
	if !ok {
		t.Fatalf("no checkpoint is saved for %q", target)
	}
	var cp checkpoint
	if err := json.Unmarshal([]byte(raw), &cp); err != nil {
		t.Fatalf("the saved checkpoint does not parse: %v", err)
	}
	return cp
}

// rewrite changes the checkpoint held for target, the way a damaged store or
// an older build would have left it.
func (s *memStore) rewrite(t *testing.T, target string, edit func(*checkpoint)) {
	t.Helper()
	cp := s.checkpoint(t, target)
	edit(&cp)
	blob, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	s.progress[target+"/"+checkpointSlot] = string(blob)
}

// historyStore keeps run history and nothing else, like a store written
// before checkpoints existed.
type historyStore struct{ started, finished int }

func (s *historyStore) StartRun(string) (int64, error) { s.started++; return 1, nil }
func (s *historyStore) FinishRun(int64, any) error     { s.finished++; return nil }

// probe is a collector that never touches the network. Every run leaves one
// stat behind, valued with how many times the probe has run so far, which is
// how a test tells reused data from data that was collected again.
type probe struct {
	name string
	// during, when set, runs after the stat is written and decides how the
	// collector ends. It is how a test fails a collector, cancels the scan
	// underneath it, or has it write more into the report.
	during func(ctx context.Context, t *collect.Task) error
	runs   int
}

func (p *probe) Name() string { return p.name }

func (p *probe) Collect(ctx context.Context, t *collect.Task) error {
	p.runs++
	t.AddStats(model.Stat{Label: "ran-" + p.name, Value: p.runs})
	if p.during != nil {
		return p.during(ctx, t)
	}
	return nil
}

// line is a pipeline of probes that a test can also address by name.
type line []*probe

func newLine(names ...string) line {
	l := make(line, 0, len(names))
	for _, n := range names {
		l = append(l, &probe{name: n})
	}
	return l
}

func (l line) pipeline() []collect.Collector {
	out := make([]collect.Collector, 0, len(l))
	for _, p := range l {
		out = append(out, p)
	}
	return out
}

func (l line) get(name string) *probe {
	for _, p := range l {
		if p.name == name {
			return p
		}
	}
	panic("no probe named " + name)
}

// runs reports how many times each probe has run, in pipeline order.
func (l line) runs() []int {
	out := make([]int, 0, len(l))
	for _, p := range l {
		out = append(out, p.runs)
	}
	return out
}

// newRunner builds a runner over the probes. The client holds a token only so
// that it does not go looking for one: nothing here ever calls it.
func newRunner(st RunStore, l line) *Runner {
	return &Runner{
		Client:   ghclient.New(ghclient.WithToken("not-a-real-token")),
		Store:    st,
		Pipeline: l.pipeline(),
	}
}

func resuming() Options {
	o := DefaultOptions()
	o.Resume = true
	return o
}

func run(t *testing.T, r *Runner, target string, opts Options) model.Report {
	t.Helper()
	report, err := r.Run(context.Background(), target, opts)
	if err != nil {
		t.Fatalf("scan failed: %v", err)
	}
	return report
}

// cutShort runs a scan that is cancelled while the named probe is running,
// the way a user stops a scan that sits waiting on a rate limit. It returns
// the partial report.
func cutShort(t *testing.T, r *Runner, l line, at, target string, opts Options) model.Report {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := l.get(at)
	p.during = func(ctx context.Context, _ *collect.Task) error {
		cancel()
		return ctx.Err()
	}
	report, err := r.Run(ctx, target, opts)
	p.during = nil
	if err != nil {
		t.Fatalf("a cancelled scan still returns its partial report, got error: %v", err)
	}
	return report
}

// ran lists what the probes left in a report, as "name=n" where n is which of
// the probe's runs wrote it. A reused probe shows the run that first collected
// it, and a probe whose data was kept and then collected again shows up twice.
func ran(r model.Report) []string {
	var out []string
	for _, s := range r.Stats {
		if name, ok := strings.CutPrefix(s.Label, "ran-"); ok {
			out = append(out, fmt.Sprintf("%s=%d", name, s.Value))
		}
	}
	return out
}

// warnings returns the messages in a report that contain needle.
func warnings(r model.Report, needle string) []string {
	var out []string
	for _, w := range r.Warnings {
		if strings.Contains(w.Message, needle) {
			out = append(out, w.Message)
		}
	}
	return out
}

// warningsFrom returns the messages one collector left in a report.
func warningsFrom(r model.Report, collector string) []string {
	var out []string
	for _, w := range r.Warnings {
		if w.Collector == collector {
			out = append(out, w.Message)
		}
	}
	return out
}

// runnerLines collects what the runner itself says in the progress log from
// now on, leaving out the lines of the collectors.
func runnerLines(r *Runner) *[]string {
	lines := new([]string)
	r.OnEvent = func(e Event) {
		if e.Collector == runnerName {
			*lines = append(*lines, e.Message)
		}
	}
	return lines
}

func same[T comparable](t *testing.T, what string, got, want []T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

// How a report says that it was resumed, and that a saved scan was passed
// over. The wording is spelled out here, not borrowed from the code under
// test, because the words are the promise: a reader has to be able to tell a
// resumed report from a fresh one, and to learn why a saved scan went unused.
const (
	resumed   = "resumed a scan started at "
	notReused = "a saved partial scan was not reused because "
)

// assertStartedOver checks the three things that must hold whenever a saved
// scan was passed over: every collector ran in this scan, the report does not
// claim to be resumed, and it says in plain words why the saved scan was not
// used.
func assertStartedOver(t *testing.T, report model.Report, wantRan []string, reason string) {
	t.Helper()
	same(t, "collected", ran(report), wantRan)
	if got := warnings(report, resumed); len(got) != 0 {
		t.Errorf("the report claims to be resumed although the saved scan was passed over: %q", got)
	}
	got := warnings(report, notReused)
	if len(got) != 1 {
		t.Fatalf("want exactly one warning explaining why the saved scan was not reused, got %q", got)
	}
	if !strings.Contains(got[0], notReused+reason) {
		t.Errorf("the warning gives the wrong reason:\n got: %s\nwant: %s%s ...", got[0], notReused, reason)
	}
	if !strings.Contains(got[0], "Everything in this report was collected by this run") {
		t.Errorf("the warning should say outright that nothing in the report is reused: %s", got[0])
	}
}

func TestCompletedScanLeavesNothingToResume(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	report := run(t, newRunner(st, l), "target", DefaultOptions())

	same(t, "collected", ran(report), []string{"a=1", "b=1", "c=1", "d=1"})
	if len(st.progress) != 0 {
		t.Errorf("a scan that ran to the end left a checkpoint behind: %v", st.progress)
	}
	// An empty store proves nothing unless checkpoints were really written on
	// the way. The last collector gets none: by then nothing is left to resume.
	same(t, "store calls", st.log, []string{"save", "save", "save", "clear"})
}

// A scan that reaches its last collector is finished even when one of them
// failed. Keeping its checkpoint would make a later resume, perhaps a nightly
// job that always asks for one, hand back day old data for a scan nobody
// interrupted.
func TestScanThatReachesTheEndClearsEvenWhenACollectorFailed(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	l.get("b").during = func(context.Context, *collect.Task) error { return errors.New("upstream went away") }
	report := run(t, newRunner(st, l), "target", DefaultOptions())

	same(t, "collected", ran(report), []string{"a=1", "b=1", "c=1", "d=1"})
	if got := warningsFrom(report, "b"); len(got) != 1 || !strings.Contains(got[0], "collector failed") {
		t.Errorf("the failure policy changed: want one failure warning from b, got %q", got)
	}
	if len(st.progress) != 0 {
		t.Errorf("a scan that ran to the end left a checkpoint behind: %v", st.progress)
	}
	// Nothing is saved once b has failed. Why is the subject of
	// TestFailedCollectorAndThoseAfterItRunAgainOnResume.
	same(t, "store calls", st.log, []string{"save", "clear"})
}

func TestCancelledScanResumesFromWhatCompleted(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	r := newRunner(st, l)

	first := cutShort(t, r, l, "c", "target", DefaultOptions())
	same(t, "saved as done", st.checkpoint(t, "target").Done, []string{"a", "b"})
	if got := warnings(first, resumed); len(got) != 0 {
		t.Errorf("a first run is not a resumed one, but its report says: %q", got)
	}

	var events []Event
	r.OnEvent = func(e Event) { events = append(events, e) }
	report := run(t, r, "target", resuming())

	same(t, "runs per collector", l.runs(), []int{1, 1, 2, 1})
	// c shows up once, from its second run. What its cancelled first attempt
	// wrote was never saved, so it cannot come back and be counted twice.
	same(t, "collected", ran(report), []string{"a=1", "b=1", "c=2", "d=1"})

	notices := warnings(report, resumed)
	if len(notices) != 1 {
		t.Fatalf("a resumed report must say so exactly once, got %q", notices)
	}
	for _, part := range []string{
		first.StartedAt.Format("2006-01-02 15:04 UTC"),
		"2 of 4 collectors were reused from it (a, b)",
		"the other 2 were left for this run (c, d)",
		"as of that earlier scan, not of now",
	} {
		if !strings.Contains(notices[0], part) {
			t.Errorf("the resume notice is missing %q:\n%s", part, notices[0])
		}
	}
	// The start time is the reader's other clue that part of the report is
	// older than this run, so it has to stay that of the scan continued.
	if !report.StartedAt.Equal(first.StartedAt) {
		t.Errorf("the resumed report starts at %s, want the start of the scan it continues, %s", report.StartedAt, first.StartedAt)
	}

	var reused []string
	position := 0
	for _, e := range events {
		if e.Message == "reused from saved scan" {
			reused = append(reused, fmt.Sprintf("%s %d/%d", e.Collector, e.Done, e.Total))
		}
		if e.Total == 0 {
			continue // lines from the runner itself carry no position
		}
		if e.Total != 4 || e.Done < position {
			t.Errorf("progress went from %d to %d of %d on %q %q", position, e.Done, e.Total, e.Collector, e.Message)
		}
		position = e.Done
	}
	same(t, "reuse events", reused, []string{"a 1/4", "b 2/4"})
	if position != 4 {
		t.Errorf("progress ended at %d of 4", position)
	}

	if len(st.progress) != 0 {
		t.Errorf("the resumed scan ran to the end and still left a checkpoint: %v", st.progress)
	}
}

// Resuming twice must not stack notices. The older one describes a split that
// no longer holds, and two of them would contradict each other.
func TestScanResumedTwiceCarriesOneNotice(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	r := newRunner(st, l)

	cutShort(t, r, l, "c", "target", DefaultOptions())
	second := cutShort(t, r, l, "d", "target", resuming())
	same(t, "saved as done", st.checkpoint(t, "target").Done, []string{"a", "b", "c"})
	if got := warnings(second, "2 of 4 collectors were reused"); len(got) != 1 {
		t.Fatalf("the second run should report what it reused, got %q", warnings(second, resumed))
	}

	report := run(t, r, "target", resuming())
	same(t, "runs per collector", l.runs(), []int{1, 1, 2, 2})
	same(t, "collected", ran(report), []string{"a=1", "b=1", "c=2", "d=2"})
	notices := warnings(report, resumed)
	if len(notices) != 1 || !strings.Contains(notices[0], "3 of 4 collectors were reused from it (a, b, c)") {
		t.Errorf("want one notice, for the 3 collectors this run reused, got %q", notices)
	}
}

// A run that passes over a saved scan says so, and says that everything in its
// report is new. Both are statements about that run. If it is cut short and
// then resumed, they would travel into a report where neither is true.
func TestNotesAboutSavedScansDoNotOutliveTheRunThatWroteThem(t *testing.T) {
	t.Run("a saved scan that was passed over", func(t *testing.T) {
		st := newMemStore()
		l := newLine("a", "b", "c", "d")
		r := newRunner(st, l)
		cutShort(t, r, l, "c", "target", DefaultOptions())

		opts := resuming()
		opts.Collect.MaxRepos = 7
		second := cutShort(t, r, l, "c", "target", opts)
		if got := warnings(second, notReused); len(got) != 1 {
			t.Fatalf("the second run should explain that it passed over the saved scan, got %q", got)
		}

		report := run(t, r, "target", opts)
		assertOnlyResumeNotice(t, report)
	})

	t.Run("a store that could not be read", func(t *testing.T) {
		st := newMemStore()
		st.loadErr = errors.New("disk full")
		l := newLine("a", "b", "c", "d")
		r := newRunner(st, l)
		second := cutShort(t, r, l, "c", "target", resuming())
		if got := warnings(second, "disk full"); len(got) != 1 {
			t.Fatalf("the run should say it could not look for a saved scan, got %q", got)
		}

		st.loadErr = nil
		report := run(t, r, "target", resuming())
		assertOnlyResumeNotice(t, report)
	})
}

// assertOnlyResumeNotice checks that the one thing a resumed report says
// about saved scans is that it is resumed.
func assertOnlyResumeNotice(t *testing.T, report model.Report) {
	t.Helper()
	got := warningsFrom(report, runnerName)
	if len(got) != 1 || !strings.HasPrefix(got[0], resumed) {
		t.Errorf("want the resume notice and nothing else from the runner, got %q", got)
	}
}

// Several real collectors record a failed request as a gap and carry on, so a
// scan cancelled underneath them returns nil with only part of its data. Had
// the runner taken that nil at its word, a resumed scan would have skipped the
// collector and kept the truncated result for good.
func TestCollectorThatSwallowsCancellationIsNotCountedAsDone(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c")
	r := newRunner(st, l)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l.get("b").during = func(context.Context, *collect.Task) error {
		cancel()
		return nil
	}
	first, err := r.Run(ctx, "target", DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	l.get("b").during = nil

	same(t, "saved as done", st.checkpoint(t, "target").Done, []string{"a"})
	if got := warningsFrom(first, "b"); len(got) != 1 || !strings.Contains(got[0], "cancelled") {
		t.Errorf("the report should say b was cancelled, since its data may be cut short, got %q", got)
	}

	report := run(t, r, "target", resuming())
	same(t, "runs per collector", l.runs(), []int{1, 2, 1})
	same(t, "collected", ran(report), []string{"a=1", "b=2", "c=1"})
}

// The pipeline is ordered because later collectors read what earlier ones
// found. So once b has failed, c is not vouched for either: it ran against a
// report with b's part missing. A resume that kept c and reran only b would
// pair fresh data with conclusions drawn before that data existed.
func TestFailedCollectorAndThoseAfterItRunAgainOnResume(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	r := newRunner(st, l)

	l.get("b").during = func(context.Context, *collect.Task) error { return errors.New("upstream went away") }
	first := cutShort(t, r, l, "d", "target", DefaultOptions())
	l.get("b").during = nil

	same(t, "saved as done", st.checkpoint(t, "target").Done, []string{"a"})
	same(t, "collected by the first run", ran(first), []string{"a=1", "b=1", "c=1", "d=1"})

	report := run(t, r, "target", resuming())
	same(t, "runs per collector", l.runs(), []int{1, 2, 2, 2})
	// b wrote a stat before it failed. It must not survive into the resumed
	// report next to the one from the retry.
	same(t, "collected", ran(report), []string{"a=1", "b=2", "c=2", "d=2"})
	if got := warnings(report, "collector failed"); len(got) != 0 {
		t.Errorf("the retry succeeded, so the failure of the first attempt must not be reported: %q", got)
	}
	if got := warnings(report, "1 of 4 collectors were reused from it (a)"); len(got) != 1 {
		t.Errorf("want the notice to name the one collector reused, got %q", warnings(report, resumed))
	}
}

func TestResumeIgnoresScanSavedWithDifferentOptions(t *testing.T) {
	changes := map[string]struct {
		change  func(*Runner, *Options)
		wantRan []string
	}{
		"a collector setting": {
			change:  func(_ *Runner, o *Options) { o.Collect.MaxRepos = 7 },
			wantRan: []string{"a=2", "b=2", "c=2", "d=1"},
		},
		"the collectors selected": {
			change:  func(_ *Runner, o *Options) { o.Skip = []string{"d"} },
			wantRan: []string{"a=2", "b=2", "c=2"},
		},
		"scanning without a token": {
			change:  func(r *Runner, _ *Options) { r.Client = ghclient.New(ghclient.WithAnonymous(true)) },
			wantRan: []string{"a=2", "b=2", "c=2", "d=1"},
		},
	}
	for name, tc := range changes {
		t.Run(name, func(t *testing.T) {
			st := newMemStore()
			l := newLine("a", "b", "c", "d")
			r := newRunner(st, l)
			cutShort(t, r, l, "c", "target", DefaultOptions())

			opts := resuming()
			tc.change(r, &opts)
			report := run(t, r, "target", opts)
			assertStartedOver(t, report, tc.wantRan, "the scan options changed since it was saved")
		})
	}
}

// The plan is what Only and Skip select, not how they were typed. Two
// spellings of the same selection must not cost the user a saved scan.
func TestResumeAcceptsTheSameSelectionSpelledDifferently(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	r := newRunner(st, l)

	opts := DefaultOptions()
	opts.Only = []string{"c", "a", "b"}
	cutShort(t, r, l, "c", "target", opts)

	opts = resuming()
	opts.Skip = []string{" D "}
	report := run(t, r, "target", opts)
	same(t, "runs per collector", l.runs(), []int{1, 1, 2, 0})
	same(t, "collected", ran(report), []string{"a=1", "b=1", "c=2"})
}

// The store files a checkpoint under the target, so this can only happen with
// a damaged store. It is checked anyway: a report about one account built on
// another account's data is the worst thing this feature could produce.
func TestResumeIgnoresScanOfAnotherAccount(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	r := newRunner(st, l)
	cutShort(t, r, l, "c", "octocat", DefaultOptions())
	st.progress["target/"+checkpointSlot] = st.progress["octocat/"+checkpointSlot]

	report := run(t, r, "target", resuming())
	assertStartedOver(t, report, []string{"a=2", "b=2", "c=2", "d=1"}, "it belongs to a different account")
	if report.Target != "target" {
		t.Errorf("the report is about %q, want target", report.Target)
	}
}

func TestResumeIgnoresScanOlderThanADay(t *testing.T) {
	saved := time.Date(2026, 12, 11, 2, 4, 0, 0, time.UTC)

	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	r := newRunner(st, l)
	r.now = func() time.Time { return saved }
	cutShort(t, r, l, "c", "target", DefaultOptions())

	// One second short of a day is still young enough. Checked first, on a
	// copy of the store, so the stale case below starts from the same state.
	young := newRunner(&memStore{progress: map[string]string{"target/" + checkpointSlot: st.progress["target/"+checkpointSlot]}}, l)
	young.now = func() time.Time { return saved.Add(24*time.Hour - time.Second) }
	if got := warnings(run(t, young, "target", resuming()), resumed); len(got) != 1 {
		t.Fatalf("a scan saved just under a day ago should be resumed, got notices %q", got)
	}

	l = newLine("a", "b", "c", "d")
	r.Pipeline = l.pipeline()
	r.now = func() time.Time { return saved.Add(24 * time.Hour) }
	report := run(t, r, "target", resuming())
	assertStartedOver(t, report, []string{"a=1", "b=1", "c=1", "d=1"}, "it is more than 24 hours old")
}

func TestResumeIgnoresScanItCannotTrust(t *testing.T) {
	cases := map[string]struct {
		damage func(t *testing.T, st *memStore)
		reason string
	}{
		"not a document at all": {
			damage: func(_ *testing.T, st *memStore) { st.progress["target/"+checkpointSlot] = "{not json" },
			reason: "it could not be read",
		},
		"another version of the format": {
			damage: func(t *testing.T, st *memStore) {
				st.rewrite(t, "target", func(cp *checkpoint) { cp.Version = checkpointVersion + 1 })
			},
			reason: "it was written by a different version of this tool",
		},
		"collectors done out of order": {
			damage: func(t *testing.T, st *memStore) {
				st.rewrite(t, "target", func(cp *checkpoint) { cp.Done = []string{"a", "c"} })
			},
			reason: "it is damaged",
		},
		"no collector done": {
			damage: func(t *testing.T, st *memStore) {
				st.rewrite(t, "target", func(cp *checkpoint) { cp.Done = nil })
			},
			reason: "it is damaged",
		},
		"every collector done": {
			damage: func(t *testing.T, st *memStore) {
				st.rewrite(t, "target", func(cp *checkpoint) { cp.Done = []string{"a", "b", "c", "d"} })
			},
			reason: "it is damaged",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			st := newMemStore()
			l := newLine("a", "b", "c", "d")
			r := newRunner(st, l)
			cutShort(t, r, l, "c", "target", DefaultOptions())
			tc.damage(t, st)

			report := run(t, r, "target", resuming())
			assertStartedOver(t, report, []string{"a=2", "b=2", "c=2", "d=1"}, tc.reason)
		})
	}
}

func TestFreshDiscardsTheSavedScan(t *testing.T) {
	for name, resume := range map[string]bool{"on its own": false, "together with resume": true} {
		t.Run(name, func(t *testing.T) {
			st := newMemStore()
			l := newLine("a", "b", "c", "d")
			r := newRunner(st, l)
			cutShort(t, r, l, "c", "target", DefaultOptions())
			st.log = nil

			opts := DefaultOptions()
			opts.Fresh = true
			opts.Resume = resume
			report := run(t, r, "target", opts)

			same(t, "collected", ran(report), []string{"a=2", "b=2", "c=2", "d=1"})
			if len(report.Warnings) != 0 {
				t.Errorf("a fresh scan has nothing to explain, got warnings %v", report.Warnings)
			}
			// Cleared before anything else, and never read: fresh wins.
			same(t, "store calls", st.log, []string{"clear", "save", "save", "save", "clear"})
		})
	}
}

// Fresh has to hold even when the store refuses to delete. The saved scan is
// then still there, and only the runner declining to read it keeps the
// promise.
func TestFreshWinsEvenWhenTheSavedScanCannotBeDeleted(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	r := newRunner(st, l)
	cutShort(t, r, l, "c", "target", DefaultOptions())
	st.clearErr = errors.New("database is locked")

	opts := resuming()
	opts.Fresh = true
	report := run(t, r, "target", opts)
	same(t, "collected", ran(report), []string{"a=2", "b=2", "c=2", "d=1"})
	if got := warnings(report, resumed); len(got) != 0 {
		t.Errorf("fresh was asked for and the scan was resumed anyway: %q", got)
	}
}

func TestStoreWithoutCheckpointsStillScans(t *testing.T) {
	history := &historyStore{}
	stores := map[string]RunStore{"history only": history, "none": nil}
	for name, st := range stores {
		t.Run(name, func(t *testing.T) {
			l := newLine("a", "b", "c", "d")
			r := newRunner(st, l)
			lines := runnerLines(r)
			cutShort(t, r, l, "c", "target", resuming())

			report := run(t, r, "target", resuming())
			same(t, "collected", ran(report), []string{"a=2", "b=2", "c=2", "d=1"})
			if len(report.Warnings) != 0 || len(*lines) != 0 {
				t.Errorf("with nowhere to keep progress the scan should just run, got warnings %v and runner lines %q", report.Warnings, *lines)
			}
		})
	}
	if history.started != 2 || history.finished != 2 {
		t.Errorf("run history should be kept as before, got %d started and %d finished", history.started, history.finished)
	}
}

func TestFailingStoreNeverFailsTheScan(t *testing.T) {
	broken := errors.New("disk full")
	all := []string{"a=1", "b=1", "c=1", "d=1"}

	t.Run("save", func(t *testing.T) {
		st := newMemStore()
		st.saveErr = broken
		l := newLine("a", "b", "c", "d")
		r := newRunner(st, l)
		lines := runnerLines(r)

		report := run(t, r, "target", DefaultOptions())
		same(t, "collected", ran(report), all)
		if len(report.Warnings) != 0 {
			t.Errorf("a checkpoint that could not be written says nothing about the report, got %v", report.Warnings)
		}

		// A cancelled scan must not promise a resume that nothing backs.
		l = newLine("a", "b", "c", "d")
		r.Pipeline = l.pipeline()
		cutShort(t, r, l, "c", "target", DefaultOptions())
		if len(*lines) != 0 {
			t.Errorf("nothing was saved, yet the progress log says: %q", *lines)
		}
	})

	t.Run("clear", func(t *testing.T) {
		st := newMemStore()
		st.clearErr = broken
		report := run(t, newRunner(st, newLine("a", "b", "c", "d")), "target", DefaultOptions())
		same(t, "collected", ran(report), all)
	})

	t.Run("load", func(t *testing.T) {
		st := newMemStore()
		st.loadErr = broken
		r := newRunner(st, newLine("a", "b", "c", "d"))
		lines := runnerLines(r)
		report := run(t, r, "target", resuming())
		same(t, "collected", ran(report), all)
		// Asked to resume and unable to look: that much the report has to say.
		if got := warnings(report, "disk full"); len(got) != 1 || !strings.Contains(got[0], "everything in this report was collected by this run") {
			t.Errorf("want one warning that the saved scan could not be looked up, got %q", got)
		}
		same(t, "runner lines", *lines, []string{"could not look for a saved scan, starting from the beginning"})
	})
}

func TestProfileFailureSavesNothingAndKeepsAnEarlierScan(t *testing.T) {
	failures := map[string]error{
		"account not found": fmt.Errorf("%w: /users/target", ghclient.ErrNotFound),
		"any other failure": errors.New("upstream went away"),
	}
	for name, failure := range failures {
		t.Run(name, func(t *testing.T) {
			st := newMemStore()
			l := newLine("profile", "b", "c", "d")
			r := newRunner(st, l)
			cutShort(t, r, l, "c", "target", DefaultOptions())
			before := st.progress["target/"+checkpointSlot]
			st.log = nil

			l.get("profile").during = func(context.Context, *collect.Task) error { return failure }
			if _, err := r.Run(context.Background(), "target", DefaultOptions()); err == nil {
				t.Fatal("a failed profile collector must still abort the scan")
			}
			if len(st.log) != 0 {
				t.Errorf("a scan that died on the profile touched the saved progress: %v", st.log)
			}
			if st.progress["target/"+checkpointSlot] != before {
				t.Error("the scan saved before the failure should still be there to resume")
			}
		})
	}
}

// The merge of inferred organizations runs right after the contributions
// collector and writes into the report. A checkpoint taken before it would
// lose those organizations for good, because the merge is not repeated for a
// collector that is skipped.
func TestInferredOrganizationsAreRestoredNotInferredAgain(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "contribs", "c", "d")
	l.get("contribs").during = func(_ context.Context, task *collect.Task) error {
		task.AddRepoContribs(
			model.RepoContribution{Repo: "acme-corp/platform", Year: 2026, Commits: 9, OwnerType: "Organization"},
			model.RepoContribution{Repo: "a-friend/side-project", Year: 2026, Commits: 4, OwnerType: "User"},
		)
		return nil
	}
	r := newRunner(st, l)
	merges := 0
	r.OnEvent = func(e Event) {
		if e.Collector == "orgs" {
			merges++
		}
	}
	inferred := func(report model.Report) int {
		n := 0
		for _, o := range report.Orgs {
			if o.Login == "acme-corp" && o.Membership == "inferred" {
				n++
			}
		}
		return n
	}

	cutShort(t, r, l, "c", "target", DefaultOptions())
	if merges == 0 {
		t.Fatal("this test tells a merge by its progress lines, and the first run produced none")
	}
	if n := inferred(st.checkpoint(t, "target").Report); n != 1 {
		t.Fatalf("the checkpoint holds the inferred organization %d times, want 1: it was saved before the merge", n)
	}

	merges = 0
	report := run(t, r, "target", resuming())
	if merges != 0 {
		t.Errorf("the merge ran again for a collector that was skipped")
	}
	if n := inferred(report); n != 1 {
		t.Errorf("the resumed report holds the inferred organization %d times, want 1", n)
	}
}

// GitHub logins are case insensitive, so the same account typed differently
// is the same scan.
func TestResumeFindsTheScanWhateverTheCaseOfTheTarget(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	r := newRunner(st, l)
	cutShort(t, r, l, "c", "Octocat", DefaultOptions())

	report := run(t, r, "octocat", resuming())
	same(t, "collected", ran(report), []string{"a=1", "b=1", "c=2", "d=1"})
	if report.Target != "octocat" {
		t.Errorf("the report is about %q, want the target as this run was given it", report.Target)
	}
}

func TestResumedAnonymousScanSaysSoOnce(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	r := newRunner(st, l)
	r.Client = ghclient.New(ghclient.WithAnonymous(true))
	cutShort(t, r, l, "c", "target", DefaultOptions())

	report := run(t, r, "target", resuming())
	same(t, "collected", ran(report), []string{"a=1", "b=1", "c=2", "d=1"})
	if got := warnings(report, "no GitHub token"); len(got) != 1 {
		t.Errorf("want the reduced plan notice exactly once in a resumed report, got %d: %q", len(got), got)
	}
}

// The progress log is where someone watching a scan learns what became of the
// scan they hoped to continue, long before the report exists.
func TestProgressLogSaysWhatBecameOfTheSavedScan(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	r := newRunner(st, l)
	lines := runnerLines(r)
	const saved = "progress saved: resuming this scan reuses the first 2 of 4 collectors and continues from c"

	// Nothing saved yet. That makes it an ordinary full scan, which the log
	// says and the report has no reason to mention.
	first := cutShort(t, r, l, "c", "target", resuming())
	same(t, "with nothing to resume", *lines, []string{"no saved scan to resume, starting from the beginning", saved})
	if got := append(warnings(first, notReused), warnings(first, resumed)...); len(got) != 0 {
		t.Errorf("a full scan has nothing to explain about saved scans, got %q", got)
	}

	// Cut short again before anything new completed. The scan saved earlier
	// is still in the store, so the log must still offer it.
	*lines = nil
	cutShort(t, r, l, "c", "target", resuming())
	same(t, "resumed and cut short again", *lines, []string{
		"resuming the scan started at " + first.StartedAt.Format("2006-01-02 15:04 UTC") + ": 2 of 4 collectors reused",
		saved,
	})

	*lines = nil
	opts := resuming()
	opts.Collect.MaxRepos = 7
	run(t, r, "target", opts)
	same(t, "passed over", *lines, []string{
		"saved scan not reused: the scan options changed since it was saved (the collectors selected, their settings, or whether a token was used)",
	})
}

// A resume that is itself cancelled before it gets anywhere must leave the
// saved scan exactly as it found it, and still hand back what it restored.
func TestResumeCancelledAtOnceKeepsTheSavedScan(t *testing.T) {
	st := newMemStore()
	l := newLine("a", "b", "c", "d")
	r := newRunner(st, l)
	cutShort(t, r, l, "c", "target", DefaultOptions())
	before := st.progress["target/"+checkpointSlot]

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	report, err := r.Run(ctx, "target", resuming())
	if err != nil {
		t.Fatal(err)
	}
	same(t, "runs per collector", l.runs(), []int{1, 1, 1, 0})
	same(t, "collected", ran(report), []string{"a=1", "b=1"})
	// The two reused collectors are in the report, so they count.
	if got := warnings(report, "scan cancelled after 2 of 4 collectors"); len(got) != 1 {
		t.Errorf("want the report to say the scan stopped after the 2 reused collectors, got %q", warningsFrom(report, runnerName))
	}
	if st.progress["target/"+checkpointSlot] != before {
		t.Error("a resume that did nothing changed the saved scan")
	}
}

// planHash cannot fail today. If an option ever stops being encodable, the
// run has to go without checkpoints: an empty plan would match every other
// scan saved under an empty plan, whatever its options were.
func TestNoPlanMeansNoCheckpoints(t *testing.T) {
	st := newMemStore()
	cp := newCheckpointer(st, "target", "", []string{"a", "b"}, time.Now)
	task := collect.NewTask(nil, "target", collect.DefaultOptions())

	cp.completed("a", task)
	reused, status := cp.resume(task)
	cp.discard()
	if len(st.log) != 0 || reused != 0 || status != "" {
		t.Errorf("a run with no plan used the store (%v) or resumed (%d collectors, status %q)", st.log, reused, status)
	}
}

// This is the path a real resume takes: one process is interrupted, and a new
// one, with a new runner, finds the checkpoint in SQLite.
func TestResumeThroughTheRealStore(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const token = "a-token-that-must-stay-out-of-the-store"
	l := newLine("a", "b", "c", "d")
	first := newRunner(st, l)
	first.Client = ghclient.New(ghclient.WithToken(token))
	cutShort(t, first, l, "c", "target", DefaultOptions())

	raw, err := st.LoadProgress("target", checkpointSlot)
	if err != nil || raw == "" {
		t.Fatalf("the cancelled scan left nothing in the store (err %v)", err)
	}
	if strings.Contains(raw, token) {
		t.Error("the checkpoint on disk contains the token")
	}

	// A different token on purpose: the plan records that there was a token,
	// never which one, so the scan is still the same scan.
	second := newRunner(st, l)
	second.Client = ghclient.New(ghclient.WithToken("another-token"))
	report := run(t, second, "target", resuming())
	same(t, "runs per collector", l.runs(), []int{1, 1, 2, 1})
	same(t, "collected", ran(report), []string{"a=1", "b=1", "c=2", "d=1"})
	if got := warnings(report, resumed); len(got) != 1 {
		t.Errorf("want one resume notice, got %q", got)
	}

	if raw, err := st.LoadProgress("target", checkpointSlot); err != nil || raw != "" {
		t.Errorf("the resumed scan ran to the end and left a checkpoint in the store (err %v)", err)
	}
}

// A checkpoint is the report encoded and decoded again, so anything the
// encoding drops is silently missing from every resumed scan. Nothing drops
// today. This fails the day someone adds a field to the model that would.
func TestCheckpointLosesNothingFromTheReport(t *testing.T) {
	var full model.Report
	fill(t, reflect.ValueOf(&full).Elem(), "Report")

	blob, err := json.Marshal(checkpoint{Version: checkpointVersion, Report: full})
	if err != nil {
		t.Fatal(err)
	}
	var back checkpoint
	if err := json.Unmarshal(blob, &back); err != nil {
		t.Fatal(err)
	}

	before, after := reflect.ValueOf(full), reflect.ValueOf(back.Report)
	for i := 0; i < before.NumField(); i++ {
		if !reflect.DeepEqual(before.Field(i).Interface(), after.Field(i).Interface()) {
			t.Errorf("Report.%s does not come back from a checkpoint as it went in:\n  saved:    %+v\n  restored: %+v",
				before.Type().Field(i).Name, before.Field(i).Interface(), after.Field(i).Interface())
		}
	}
}

// fill sets everything reachable from v to something other than its zero
// value, so that a field which does not survive encoding shows as a difference
// instead of comparing equal because it was empty on both sides.
func fill(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	// Raw JSON has to be valid JSON to be encoded at all, so it gets a
	// document rather than the bytes the slice case would put there.
	if v.Type() == reflect.TypeOf(json.RawMessage{}) {
		v.Set(reflect.ValueOf(json.RawMessage(`{"filled":true}`)))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(7)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1.5)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, v.Elem(), path)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(t, v.Index(0), path+"[]")
	case reflect.Map:
		key := reflect.New(v.Type().Key()).Elem()
		fill(t, key, path+"[key]")
		elem := reflect.New(v.Type().Elem()).Elem()
		fill(t, elem, path+"[]")
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, elem)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Date(2026, 12, 11, 2, 4, 5, 6, time.UTC)))
			return
		}
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if !f.IsExported() {
				t.Fatalf("%s.%s is unexported, so it is never encoded and a resumed scan would lose it", path, f.Name)
			}
			fill(t, v.Field(i), path+"."+f.Name)
		}
	default:
		t.Fatalf("%s is a %s, which this test cannot fill: teach it to, so the field is checked and not skipped", path, v.Kind())
	}
}

func TestPlanChangesWithWhatTheScanDoes(t *testing.T) {
	base := collect.DefaultOptions()
	names := []string{"a", "b"}
	plan := planHash(base, false, names)
	if len(plan) != 64 {
		t.Fatalf("want a hex sha256, got %q", plan)
	}
	if again := planHash(base, false, []string{"a", "b"}); again != plan {
		t.Errorf("the same scan hashed differently twice: %s and %s", plan, again)
	}

	shallow := base
	shallow.Deep = !base.Deep
	for what, other := range map[string]string{
		"a collector setting": planHash(shallow, false, names),
		"token presence":      planHash(base, true, names),
		"fewer collectors":    planHash(base, false, []string{"a"}),
		"collector order":     planHash(base, false, []string{"b", "a"}),
	} {
		if other == plan {
			t.Errorf("changing %s left the plan unchanged, so a scan saved under the old one would be reused", what)
		}
	}
}

func TestRunnerPipelineOverride(t *testing.T) {
	if got, want := collectorNames((&Runner{}).collectors()), Names(); !slices.Equal(got, want) {
		t.Errorf("with no override the runner should run the standard pipeline %v, got %v", want, got)
	}
	l := newLine("a", "b")
	same(t, "overridden pipeline", collectorNames(newRunner(nil, l).collectors()), []string{"a", "b"})
	if got := Names(); slices.Contains(got, "a") {
		t.Errorf("Names is for help text and must keep listing the standard pipeline, got %v", got)
	}
}

// TestStepDoesNotReportTheRestAsSkipped pins a regression that reached
// production. A scan run one collector at a time uses Only for each step, and
// the first step has no seed report yet. It was treated as a request to skip
// every other collector, so its report said eleven collectors had not run,
// and that statement stayed in the report while each of them ran.
func TestStepDoesNotReportTheRestAsSkipped(t *testing.T) {
	notRun := func(rep model.Report) int {
		n := 0
		for _, w := range rep.Warnings {
			if strings.Contains(w.Message, "not run in this scan") {
				n++
			}
		}
		return n
	}
	rep, err := newRunner(nil, newLine("a", "b", "c")).Run(context.Background(), "target", Options{Only: []string{"a"}, Step: true})
	if err != nil {
		t.Fatal(err)
	}
	if n := notRun(rep); n != 0 {
		t.Errorf("a step reported %d collector(s) as not run; they are only not yet run", n)
	}

	// The same Only without Step is a person asking to leave collectors out,
	// and that still has to be written down.
	rep, err = newRunner(nil, newLine("a", "b", "c")).Run(context.Background(), "target", Options{Only: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	if n := notRun(rep); n != 2 {
		t.Errorf("--only a should record the 2 collectors left out, recorded %d", n)
	}
}

// TestReportRecordsItsPlan covers the plan a report carries: which collectors
// it was built from, which were left out by request, and the options. Before
// this a collector left out was only an empty section and a sentence in the
// warnings, which a person can read and a program cannot.
func TestReportRecordsItsPlan(t *testing.T) {
	collectors := func(rep model.Report) []string {
		if rep.Plan == nil {
			t.Fatal("the report has no plan")
		}
		return rep.Plan.Collectors
	}

	t.Run("a full scan lists every collector in order", func(t *testing.T) {
		rep := run(t, newRunner(nil, newLine("a", "b", "c")), "target", Options{Collect: collect.DefaultOptions()})
		same(t, "collectors", collectors(rep), []string{"a", "b", "c"})
		if len(rep.Plan.Skipped) != 0 {
			t.Errorf("nothing was left out, but the plan lists %v", rep.Plan.Skipped)
		}
		if rep.Schema != model.SchemaVersion {
			t.Errorf("schema is %d, want %d", rep.Schema, model.SchemaVersion)
		}
		var options map[string]any
		if err := json.Unmarshal(rep.Plan.Options, &options); err != nil {
			t.Fatalf("the recorded options are not JSON: %v", err)
		}
		if options["commit_repos"] != float64(collect.DefaultOptions().CommitRepos) {
			t.Errorf("the recorded options do not hold the options the scan ran with: %v", options)
		}
		if rep.Plan.Anonymous {
			t.Error("a scan with a token is recorded as anonymous")
		}
	})

	t.Run("collectors left out by request are named", func(t *testing.T) {
		rep := run(t, newRunner(nil, newLine("a", "b", "c")), "target", Options{Only: []string{"b"}})
		same(t, "collectors", collectors(rep), []string{"b"})
		same(t, "skipped", rep.Plan.Skipped, []string{"a", "c"})
	})

	t.Run("a stepped scan adds each step and skips nothing", func(t *testing.T) {
		l := newLine("a", "b", "c")
		first := run(t, newRunner(nil, l), "target", Options{Only: []string{"a"}, Step: true})
		second := run(t, newRunner(nil, l), "target", Options{Only: []string{"b"}, Step: true, Seed: &first})
		third := run(t, newRunner(nil, l), "target", Options{Only: []string{"c"}, Step: true, Seed: &second})
		same(t, "collectors", collectors(third), []string{"a", "b", "c"})
		if len(third.Plan.Skipped) != 0 {
			t.Errorf("a stepped scan ran everything, but the plan lists %v as skipped", third.Plan.Skipped)
		}
	})

	t.Run("a resumed scan lists the collectors it reused", func(t *testing.T) {
		st := newMemStore()
		l := newLine("a", "b", "c", "d")
		r := newRunner(st, l)
		cutShort(t, r, l, "c", "target", DefaultOptions())
		rep := run(t, r, "target", resuming())
		same(t, "collectors", collectors(rep), []string{"a", "b", "c", "d"})
	})

	t.Run("a failed collector still ran", func(t *testing.T) {
		l := newLine("a", "b")
		l.get("b").during = func(context.Context, *collect.Task) error { return errors.New("upstream went away") }
		rep := run(t, newRunner(nil, l), "target", Options{})
		same(t, "collectors", collectors(rep), []string{"a", "b"})
	})
}

// TestRunnerStatesTheKindOfWhatItSays checks the runner's own warnings carry
// the right kind: a collector left out is a gap, and a resume is a note.
func TestRunnerStatesTheKindOfWhatItSays(t *testing.T) {
	kindOf := func(rep model.Report, needle string) model.WarningKind {
		for _, w := range rep.Warnings {
			if strings.Contains(w.Message, needle) {
				return w.Kind
			}
		}
		t.Fatalf("no warning contains %q in %+v", needle, rep.Warnings)
		return ""
	}

	rep := run(t, newRunner(nil, newLine("a", "b")), "target", Options{Only: []string{"a"}})
	if got := kindOf(rep, "not run in this scan"); got != model.KindGap {
		t.Errorf("a collector left out is recorded as %q, want a gap", got)
	}

	st := newMemStore()
	l := newLine("a", "b", "c")
	r := newRunner(st, l)
	cutShort(t, r, l, "b", "target", DefaultOptions())
	rep = run(t, r, "target", resuming())
	if got := kindOf(rep, resumed); got != model.KindNote {
		t.Errorf("the resume notice is recorded as %q, want a note", got)
	}
	if rep.Gaps() != 0 {
		t.Errorf("a resumed scan that ran to the end counts %d gap(s): %+v", rep.Gaps(), rep.Warnings)
	}
}
