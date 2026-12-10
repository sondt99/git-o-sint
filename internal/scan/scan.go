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

	"github.com/sondt99/git-o-sint/internal/collect"
	"github.com/sondt99/git-o-sint/internal/ghclient"
	"github.com/sondt99/git-o-sint/internal/model"
)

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
}

// Run executes every selected collector against target and returns the report.
//
// Failure policy: a collector that errors is recorded as a warning and the run
// continues. The one exception is the profile collector, because a target that
// does not exist makes every later collector meaningless.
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
	if r.Client.Anonymous() {
		opts.Collect = opts.Collect.Anonymous()
	}

	task := collect.NewTask(r.Client, target, opts.Collect)
	task.Progress = func(c, m string) { r.emit(Event{Collector: c, Message: m}) }

	// An anonymous run is supported on purpose, but it is a different and much
	// smaller thing, and the report has to say so before anyone reads it as a
	// complete picture.
	if r.Client.Anonymous() {
		task.Warn("runner", "scanned with no GitHub token, on a reduced plan. GitHub allows an anonymous caller "+
			"60 core requests an hour, 10 search requests a minute and no GraphQL. Commit and pull request "+
			"history here is a sample of the newest records found by search, and the yearly contribution "+
			"totals are missing because they exist only in GraphQL. Scan with a token for the full picture")
		r.emit(Event{Collector: "runner", Message: "no token: running in reduced anonymous mode"})
	}

	pipeline := filterPipeline(collect.Pipeline(), opts.Only, opts.Skip)
	total := len(pipeline)

	for i, c := range pipeline {
		if err := ctx.Err(); err != nil {
			task.Warn("runner", "scan cancelled after %d of %d collectors", i, total)
			break
		}
		started := time.Now()
		r.emit(Event{Collector: c.Name(), Message: "started", Done: i, Total: total})

		err := c.Collect(ctx, task)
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
	}

	report := task.Finish()
	if runID > 0 {
		if err := r.Store.FinishRun(runID, report); err != nil {
			report.AddWarning("runner", "could not persist run: "+err.Error())
		}
	}
	return report, nil
}

func (r *Runner) emit(e Event) {
	if r.OnEvent != nil {
		r.OnEvent(e)
	}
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
	all := collect.Pipeline()
	out := make([]string, 0, len(all))
	for _, c := range all {
		out = append(out, c.Name())
	}
	return out
}
