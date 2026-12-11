package scan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sondt99/git-o-sint/internal/collect"
	"github.com/sondt99/git-o-sint/internal/model"
)

// This file is the resume half of the runner. A deep scan of a busy account
// spends minutes waiting on the search allowance, and an interrupted scan used
// to lose all of it. Now the scan is saved after every collector that
// completes, and a later run can continue from there.
//
// One rule shapes everything below. The pipeline is ordered because later
// collectors read what earlier ones found, so the only thing safe to reuse is
// the unbroken run of collectors, from the start, that completed. Once one
// fails or is cut short, the collectors after it worked from a report with a
// hole in it. A resumed scan runs those again instead of keeping results a
// fresh scan would not have produced, and it never runs a collector on top of
// what its own earlier, failed attempt left behind.

const (
	// checkpointVersion is bumped whenever the saved document changes shape or
	// meaning. A checkpoint with any other number is left unused instead of
	// being half understood.
	checkpointVersion = 1

	// checkpointSlot is the collector name the document is filed under. The
	// store keys progress by target and collector, and a whole scan is saved
	// as one document, so the name is fixed.
	checkpointSlot = "checkpoint"

	// checkpointMaxAge is how long after it was last saved a scan may still be
	// continued. The reused part of a resumed report is as old as the scan it
	// came from, and past a day an account has usually moved on enough that
	// stitching old and new together misleads more than it saves.
	checkpointMaxAge = 24 * time.Hour
)

// The runner's own notes on what became of a saved scan each open with one of
// these. They are constants because they are matched as well as written: such
// a note describes the run that wrote it, so a restored report sheds the ones
// it carries and the run doing the restoring writes its own. See
// savedScanNotice.
const (
	resumedNotice    = "resumed a scan started at "
	notReusedNotice  = "a saved partial scan was not reused because "
	unsearchedNotice = "the store could not be read to look for a saved partial scan"
)

// checkpointStore is what a store has to offer for a scan to be resumable.
//
// It is deliberately not part of RunStore. Resuming is optional, and a runner
// whose store cannot do it, or that has no store at all, still has to scan.
// The runner finds out with a type assertion and stays quiet either way.
type checkpointStore interface {
	SaveProgress(target, collector, cursor string) error
	LoadProgress(target, collector string) (string, error)
	ClearProgress(target string) error
}

// checkpoint is the document saved after each completed collector.
type checkpoint struct {
	Version int `json:"version"`
	// Plan identifies what the scan was asked to do, see planHash.
	Plan    string    `json:"plan"`
	SavedAt time.Time `json:"saved_at"`
	// Done names the collectors whose results Report holds, in pipeline order.
	Done   []string     `json:"done"`
	Report model.Report `json:"report"`
}

// planHash identifies what a scan was asked to do. A saved scan is continued
// only by a run with the same hash, so the hash has to change whenever
// continuing could give a different report than starting over.
//
// Only and Skip are not hashed as typed. What they select is: the collectors
// that will run, in order. Two spellings of one selection then share a plan,
// and a build whose pipeline differs does not, which the raw flags would miss.
//
// The token is deliberately left out and only its presence goes in. The hash
// is written to disk, and a report must read the same whichever token ran the
// scan, so nothing about the credential beyond "there was one" belongs here.
//
// An empty result means the plan could not be worked out.
func planHash(opts collect.Options, anonymous bool, collectors []string) string {
	blob, err := json.Marshal(struct {
		Collect    collect.Options `json:"collect"`
		Anonymous  bool            `json:"anonymous"`
		Collectors []string        `json:"collectors"`
	}{opts, anonymous, collectors})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(blob)
	return hex.EncodeToString(sum[:])
}

// checkpointer saves and restores the progress of one run.
//
// A nil store means the run has nowhere to keep progress. Every method then
// does nothing, so Run never has to ask whether checkpoints are available.
type checkpointer struct {
	store checkpointStore
	// target is the account in lower case. GitHub logins are case insensitive
	// and the store's keys are not, so without folding, a scan of "Octocat"
	// could not be resumed as "octocat".
	target string
	plan   string
	// names is the pipeline this run executes, in order.
	names []string
	now   func() time.Time

	// done is the unbroken run of collectors, from the start of the pipeline,
	// that have completed. It is what the next checkpoint vouches for.
	done []string
	// stopped is set by the first collector that does not complete. Nothing is
	// saved after that, for the reason given at the top of this file.
	stopped bool
	// saved is how many collectors the checkpoint now in the store covers, as
	// far as this run knows: what it restored, or what it last wrote.
	saved int
}

func newCheckpointer(s RunStore, target, plan string, names []string, now func() time.Time) *checkpointer {
	c := &checkpointer{target: strings.ToLower(target), plan: plan, names: names, now: now}
	// Without a plan there is no telling whether a saved scan matches this
	// one, so the run keeps no checkpoints at all rather than guessing.
	if plan != "" {
		c.store, _ = s.(checkpointStore)
	}
	return c
}

// discard removes whatever is saved for the target.
func (c *checkpointer) discard() {
	if c.store == nil {
		return
	}
	// Best effort, like every write in this file. A checkpoint that could not
	// be removed costs nothing now: it is only ever read by a later run that
	// asks to resume, and that run checks it and says in its report what it
	// did with it.
	_ = c.store.ClearProgress(c.target)
}

// resume restores the saved partial scan into task when there is one this run
// can trust. It returns how many collectors, counted from the start of the
// pipeline, the restored report already covers, and a line for the progress
// log, which is empty when there is nothing to say.
//
// A saved scan that exists but cannot be used is explained in the report: a
// caller who asked to resume and got a full scan has to be told why.
func (c *checkpointer) resume(task *collect.Task) (reused int, status string) {
	if c.store == nil {
		return 0, ""
	}
	raw, err := c.store.LoadProgress(c.target, checkpointSlot)
	if err != nil {
		task.Warn(runnerName, unsearchedNotice+" (%v), so everything in this report was collected by this run", err)
		return 0, "could not look for a saved scan, starting from the beginning"
	}
	if raw == "" {
		return 0, "no saved scan to resume, starting from the beginning"
	}
	saved, reason := c.decode([]byte(raw))
	if reason != "" {
		task.Warn(runnerName, notReusedNotice+"%s. Everything in this report was collected by this run", reason)
		return 0, "saved scan not reused: " + reason
	}

	// The saved report may carry notes from the run that wrote it: that it
	// was itself resumed, with a split of reused and new that no longer
	// holds, or that it passed over a saved scan and collected everything
	// itself. None of that is true of this run, which says its own piece
	// below, so the report states where its data comes from exactly once.
	saved.Report.Warnings = slices.DeleteFunc(saved.Report.Warnings, savedScanNotice)
	// Restore replaces the whole report, warnings included, so the notice has
	// to be added after it and never before.
	task.Restore(saved.Report)
	c.done = saved.Done
	c.saved = len(saved.Done)

	since := saved.Report.StartedAt.UTC().Format("2006-01-02 15:04 UTC")
	k, n := len(saved.Done), len(c.names)
	task.Warn(runnerName, resumedNotice+"%s: %d of %d collectors were reused from it (%s) and the other %d were left for this run (%s). "+
		"Data from the reused collectors is as of that earlier scan, not of now",
		since, k, n, strings.Join(c.names[:k], ", "), n-k, strings.Join(c.names[k:], ", "))
	return k, fmt.Sprintf("resuming the scan started at %s: %d of %d collectors reused", since, k, n)
}

// savedScanNotice reports whether a warning is one of the runner's own notes
// on what became of a saved scan.
func savedScanNotice(w model.Warning) bool {
	if w.Collector != runnerName {
		return false
	}
	return strings.HasPrefix(w.Message, resumedNotice) ||
		strings.HasPrefix(w.Message, notReusedNotice) ||
		strings.HasPrefix(w.Message, unsearchedNotice)
}

// decode parses a saved checkpoint and decides whether this run may continue
// from it. The reason is empty when it may. Otherwise it completes the
// sentence "a saved partial scan was not reused because ...", in words a
// reader who has never seen this file can act on.
func (c *checkpointer) decode(raw []byte) (checkpoint, string) {
	const unreadable = "it could not be read"

	// The version is read on its own first. A document from another version
	// may not even have the same shape, and the honest reason then is the
	// version, not whichever field happened to fail to parse.
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return checkpoint{}, unreadable
	}
	if head.Version != checkpointVersion {
		return checkpoint{}, "it was written by a different version of this tool"
	}
	var cp checkpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		return checkpoint{}, unreadable
	}

	n := len(cp.Done)
	switch {
	case cp.Plan != c.plan:
		return checkpoint{}, "the scan options changed since it was saved (the collectors selected, their settings, or whether a token was used)"
	case !strings.EqualFold(cp.Report.Target, c.target):
		return checkpoint{}, "it belongs to a different account"
	case c.now().Sub(cp.SavedAt) >= checkpointMaxAge:
		return checkpoint{}, fmt.Sprintf("it is more than %d hours old", int(checkpointMaxAge.Hours()))
	case n == 0 || n >= len(c.names) || !slices.Equal(cp.Done, c.names[:n]):
		// Every checkpoint this file writes covers a leading part of the
		// pipeline and leaves at least one collector to run. Anything else
		// was not written by it, and skipping collectors on its word could
		// leave a section empty with nothing in the report to say why.
		return checkpoint{}, "it is damaged"
	}
	return cp, ""
}

// completed records that a collector ran to the end and saves the scan so far.
func (c *checkpointer) completed(name string, task *collect.Task) {
	if c.store == nil || c.stopped {
		return
	}
	c.done = append(c.done, name)
	if len(c.done) == len(c.names) {
		// The pipeline is complete. Nothing is left to resume, and the
		// runner clears the slot next, so writing it would be wasted work.
		return
	}
	// Saving is best effort on purpose, for both steps below. A checkpoint is
	// a convenience for a later run: failing to write one must never cost the
	// user the scan that is running now, and it cannot make any report wrong.
	// The worst outcome is a later resume that starts from an older
	// checkpoint, or from the beginning.
	blob, err := json.Marshal(checkpoint{
		Version: checkpointVersion,
		Plan:    c.plan,
		SavedAt: c.now().UTC(),
		Done:    c.done,
		Report:  task.Report(),
	})
	if err != nil {
		return
	}
	if c.store.SaveProgress(c.target, checkpointSlot, string(blob)) == nil {
		c.saved = len(c.done)
	}
}

// stop marks the first collector that did not complete.
func (c *checkpointer) stop() { c.stopped = true }

// pending describes what a later run could continue from, for the progress
// log of a scan that was cut short. It is empty when this run knows of
// nothing saved.
func (c *checkpointer) pending() string {
	if c.saved == 0 {
		return ""
	}
	return fmt.Sprintf("progress saved: resuming this scan reuses the first %d of %d collectors and continues from %s",
		c.saved, len(c.names), c.names[c.saved])
}
