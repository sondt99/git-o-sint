// Package scan orchestrates one complete reconnaissance run.
//
// It owns ordering and failure policy, nothing else. All knowledge of GitHub
// lives in the collectors, all presentation lives in the UIs.
package scan

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/collect"
	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
)

// runnerName is the collector name carried by warnings and progress that come
// from the runner itself and not from any one collector.
const runnerName = "runner"

// RunStore is the slice of the store a run needs. Keeping it an interface lets
// the runner work with no persistence at all, which is what a serverless
// deployment has: a read only filesystem and no database.
type RunStore interface {
	StartRun(target string) (int64, error)
	FinishRun(id int64, report any) error
}

// Event is a progress update emitted while a scan runs.
type Event struct {
	Collector string
	Message   string
	Done      int
	Total     int
	Err       error
}

// Options wraps collector options with run level concerns.
type Options struct {
	Collect collect.Options
	// Only, when non empty, restricts the run to these collector names.
	Only []string
	// Skip removes collectors by name.
	Skip []string
	// Persist writes the finished report into the store's run history.
	Persist bool
	// Resume continues the partial scan saved for this target instead of
	// starting over, when the store holds one that still fits: saved by a run
	// with the same options, for the same account, less than a day ago. The
	// collectors it covers are not run again, and the report says so. With
	// nothing usable saved, the scan runs in full.
	Resume bool
	// Fresh discards any partial scan saved for this target before starting.
	// It wins over Resume when both are set.
	Fresh bool
	// Step marks this run as one step of a scan that a caller is driving a
	// collector at a time. The collectors left out by Only are then not
	// skipped, only not yet run, and must not be reported as gaps.
	Step bool
	// Seed is a report to continue from, handed in by the caller instead of
	// loaded from the store. It is how a scan is run one collector at a time
	// by a client that holds the state between calls, which is what a
	// serverless deployment needs: no invocation remembers the last one.
	Seed *model.Report
}

// DefaultOptions returns a balanced run.
func DefaultOptions() Options {
	return Options{Collect: collect.DefaultOptions(), Persist: true}
}

// Runner executes the pipeline.
type Runner struct {
	Client *ghclient.Client
	Store  RunStore
	// OnEvent receives progress. It may be nil.
	OnEvent func(Event)
	// Pipeline overrides the collectors to run. Nil means collect.Pipeline().
	Pipeline []collect.Collector

	// now is the clock checkpoints are stamped and aged with. Nil means
	// time.Now. It is a field so a test can age a checkpoint by a day without
	// waiting for one.
	now func() time.Time
}

// Run executes every selected collector against target and returns the report.
//
// Failure policy: a collector that errors is recorded as a warning and the run
// continues. The one exception is the profile collector, because a target that
// does not exist makes every later collector meaningless.
//
// Progress is saved after each collector that completes, whenever the store
// can hold it, so a scan that is cut short can be continued by a later run
// with Options.Resume instead of being started again. The rules for what may
// be reused are in resume.go.
func (r *Runner) Run(ctx context.Context, target string, opts Options) (model.Report, error) {
	target = strings.TrimSpace(strings.TrimPrefix(target, "@"))
	if target == "" {
		return model.Report{}, errors.New("scan: empty target")
	}
	if r.Client == nil {
		return model.Report{}, errors.New("scan: nil client")
	}
	var runID int64
	if r.Store != nil && opts.Persist {
		if id, err := r.Store.StartRun(target); err == nil {
			runID = id
		}
	}

	// With no token the scan runs on a different plan, sized to the anonymous
	// allowance. It is applied here, in one place, so the CLI and a hosted
	// function cannot drift apart on what "no token" means.
	anonymous := r.Client.Anonymous()
	if anonymous {
		opts.Collect = opts.Collect.Anonymous()
	}

	task := collect.NewTask(r.Client, target, opts.Collect)
	task.Progress = func(c, m string) { r.emit(Event{Collector: c, Message: m}) }

	pipeline := filterPipeline(r.collectors(), opts.Only, opts.Skip)
	total := len(pipeline)

	// The plan is worked out here, after the anonymous clamp, so it describes
	// the scan that actually runs and not the one that was asked for.
	names := collectorNames(pipeline)
	cp := newCheckpointer(r.Store, target, planHash(opts.Collect, anonymous, names), names, r.clock())
	if opts.Fresh {
		cp.discard()
	}
	// Fresh is checked again here so that it wins even when the discard above
	// failed: a caller who asked for a fresh scan must never get a reused one.
	reused := 0
	if opts.Resume && !opts.Fresh {
		var status string
		reused, status = cp.resume(task)
		if status != "" {
			r.emit(Event{Collector: runnerName, Message: status})
		}
	}

	// A collector left out with --only or --skip leaves an empty section, and
	// an empty section reads as "nothing there". So each one left out is
	// written down.
	//
	// A stepped scan is exempt, and it has to say so itself. The first
	// version exempted any run that carried a seed report, but the first
	// step of a stepped scan has no seed yet: it was taken for a request to
	// skip everything else, and its report told the reader that eleven
	// collectors had not run when each of them ran moments later.
	// skipped stays nil for a stepped or seeded scan, which leaves whatever
	// the report it continues from already says about that.
	var skipped []string
	if !opts.Step && opts.Seed == nil {
		skipped = []string{}
		running := make(map[string]struct{}, len(pipeline))
		for _, c := range pipeline {
			running[c.Name()] = struct{}{}
		}
		for _, c := range r.collectors() {
			if _, ok := running[c.Name()]; !ok {
				skipped = append(skipped, c.Name())
				task.Warn(c.Name(), "not run in this scan, by request, so whatever it would have found is absent")
			}
		}
	}

	// A seeded scan continues from the report the caller passed in. Anything
	// the earlier steps recorded, warnings included, is already inside it.
	seeded := opts.Seed != nil
	if seeded {
		task.Restore(*opts.Seed)
	}

	// Written after any restore, so it describes this run on top of whatever
	// the restored report recorded. The warnings above say the same thing in
	// words; this is the form a program can read.
	task.SetPlan(anonymous, skipped)

	// An anonymous run is supported on purpose, but it is a different and much
	// smaller thing, and the report has to say so before anyone reads it as a
	// complete picture.
	if anonymous {
		// A restored report already carries this notice from the run that
		// saved it, because the plan ties a saved scan to whether a token was
		// used. Adding it again would say it twice. The same holds for a
		// seeded scan once its first step has run.
		if reused == 0 && !(seeded && hasRunnerNotice(*opts.Seed)) {
			task.Warn(runnerName, "scanned with no GitHub token, on a reduced plan. GitHub allows an anonymous caller "+
				"60 core requests an hour, 10 search requests a minute and no GraphQL. Commit and pull request "+
				"history here is a sample of the newest records found by search, and the yearly contribution "+
				"totals are missing because they exist only in GraphQL. Scan with a token for the full picture")
		}
		r.emit(Event{Collector: runnerName, Message: "no token: running in reduced anonymous mode"})
	}

	for i, c := range pipeline {
		if i < reused {
			// Announced one by one so a UI shows why these took no time,
			// instead of the progress count jumping ahead unexplained.
			r.emit(Event{Collector: c.Name(), Message: "reused from saved scan", Done: i + 1, Total: total})
			// Its results are in the report, so it is part of the plan, also
			// when the saved scan predates plans and did not list it.
			task.Ran(c.Name())
			continue
		}
		if err := ctx.Err(); err != nil {
			task.Warn(runnerName, "scan cancelled after %d of %d collectors", i, total)
			break
		}
		started := time.Now()
		r.emit(Event{Collector: c.Name(), Message: "started", Done: i, Total: total})

		task.Begin(c.Name())
		err := c.Collect(ctx, task)
		if err == nil {
			// Several collectors treat a failed request as a gap to warn about
			// and then carry on, so a scan cancelled underneath them still
			// returns nil. What they gathered is cut short all the same, and
			// reporting it as done would let a resumed scan reuse it as if it
			// were whole.
			err = ctx.Err()
		}
		elapsed := time.Since(started).Round(time.Millisecond)

		switch {
		case err == nil:
			r.emit(Event{Collector: c.Name(), Message: fmt.Sprintf("done in %s", elapsed), Done: i + 1, Total: total})
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			task.Warn(c.Name(), "cancelled after %s", elapsed)
			r.emit(Event{Collector: c.Name(), Message: "cancelled", Done: i + 1, Total: total, Err: err})
		case c.Name() == "profile" && errors.Is(err, ghclient.ErrNotFound):
			if runID > 0 {
				_ = r.Store.FinishRun(runID, task.Finish())
			}
			return task.Finish(), fmt.Errorf("scan: user %q not found on GitHub", target)
		case c.Name() == "profile":
			if runID > 0 {
				_ = r.Store.FinishRun(runID, task.Finish())
			}
			return task.Finish(), fmt.Errorf("scan: profile collector failed, nothing else can be trusted: %w", err)
		default:
			task.Warn(c.Name(), "collector failed: %v", err)
			r.emit(Event{Collector: c.Name(), Message: "failed: " + err.Error(), Done: i + 1, Total: total, Err: err})
		}

		// Organizations the target never publicly listed can only be inferred
		// once contributions are known, so this merge has to happen after the
		// contribs collector rather than inside the orgs collector.
		// The commit sample is the second source of that evidence: without a
		// token there are no GraphQL contributions at all, and the commits the
		// search returned are what reveals where the account works.
		if c.Name() == "contribs" || c.Name() == "commits" {
			collect.MergeInferredOrgs(task)
		}

		// Saved only now, after the merge above, so the organizations it
		// inferred are part of what a resumed scan gets back. The merge is not
		// repeated for a collector that is skipped.
		if err == nil {
			cp.completed(c.Name(), task)
		} else {
			cp.stop()
		}
	}

	if ctx.Err() == nil {
		// A scan that ran to the end leaves nothing to resume.
		cp.discard()
	} else if note := cp.pending(); note != "" {
		// A cancelled scan is the case checkpoints exist for. What was saved
		// stays, and the progress log says what resuming would reuse.
		r.emit(Event{Collector: runnerName, Message: note})
	}

	report := task.Finish()
	if runID > 0 {
		// The report is told which run it is, so whoever holds it later can
		// ask the store for the scan before it.
		report.RunID = runID
		if err := r.Store.FinishRun(runID, report); err != nil {
			report.AddNotice(model.KindNote, runnerName, "could not persist run: "+err.Error())
		}
	}
	return report, nil
}

// hasRunnerNotice reports whether a report already carries a notice from the
// runner itself, which is how a later step knows the first one spoke.
func hasRunnerNotice(rep model.Report) bool {
	for _, w := range rep.Warnings {
		if w.Collector == runnerName {
			return true
		}
	}
	return false
}

func (r *Runner) emit(e Event) {
	if r.OnEvent != nil {
		r.OnEvent(e)
	}
}

// collectors is the pipeline before Only and Skip are applied.
func (r *Runner) collectors() []collect.Collector {
	if r.Pipeline != nil {
		return r.Pipeline
	}
	return collect.Pipeline()
}

func (r *Runner) clock() func() time.Time {
	if r.now != nil {
		return r.now
	}
	return time.Now
}

func filterPipeline(all []collect.Collector, only, skip []string) []collect.Collector {
	inSet := func(xs []string, v string) bool {
		for _, x := range xs {
			if strings.EqualFold(strings.TrimSpace(x), v) {
				return true
			}
		}
		return false
	}
	out := make([]collect.Collector, 0, len(all))
	for _, c := range all {
		if len(only) > 0 && !inSet(only, c.Name()) {
			continue
		}
		if inSet(skip, c.Name()) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// Names lists every collector in pipeline order, for help text and the UIs.
func Names() []string {
	return collectorNames(collect.Pipeline())
}

func collectorNames(pipeline []collect.Collector) []string {
	out := make([]string, 0, len(pipeline))
	for _, c := range pipeline {
		out = append(out, c.Name())
	}
	return out
}
