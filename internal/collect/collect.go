// Package collect holds the probes. Each collector is independent, reads
// through ghclient, and writes typed records into a shared Task.
//
// Adding a data source must never require touching the TUI or the Web layer.
package collect

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sondt99/git-o-sint/internal/ghclient"
	"github.com/sondt99/git-o-sint/internal/model"
)

// Options tunes how aggressive a scan is.
type Options struct {
	// MaxRepos caps owned repositories pulled. 0 means no cap.
	MaxRepos int
	// FetchLanguages adds one core call per repo. It is the single largest
	// quota consumer, so it is opt in.
	FetchLanguages bool
	// CommitRepos caps how many repositories get per commit detail.
	CommitRepos int
	// CommitsPerRepo caps commits fetched per repository.
	CommitsPerRepo int
	// IncludeForks keeps third party forks in the repo inventory.
	IncludeForks bool
	// SinceYear bounds the contributions walk. 0 means account creation.
	SinceYear int
	// OrgRepos pulls the full repository list of every organization found.
	OrgRepos bool
	// Pivot runs identity pivots, which spend the scarce search bucket.
	Pivot bool
	// Deep enables the expensive collectors: per repo commits and PR slicing.
	Deep bool
	// Relations enables the interaction ranking collector.
	Relations bool
	// ContributorRepos caps how many repositories are queried for their
	// contributor list, which is the main co-coding signal.
	ContributorRepos int
	// StargazerRepos caps how many of the target's repositories are walked for
	// stargazers. Stars are the weakest signal and the most expensive to read,
	// so this stays small by default.
	StargazerRepos int
	// StargazerPages caps pages of 100 stargazers per repository.
	StargazerPages int
	// RelationTop caps how many ranked relations are kept in the report.
	RelationTop int
	// FollowPages caps pages of 100 read from each of the followers and
	// following lists. 0 means the default of 10.
	FollowPages int
	// AdvisoryDetailCap caps how many credited advisories get their full
	// record fetched, at one core call each. 0 means no cap. The rest are
	// still listed by id, marked inferred, so the count is never lost.
	AdvisoryDetailCap int
	// CommitSearchPages is how many pages of 100 the commit search sample
	// reads when the full per repository walk is not running (Deep off, or
	// no token). 0 turns the sample off.
	CommitSearchPages int
	// PRSearchPages is the same for pull requests.
	PRSearchPages int
	// StarPages caps pages of 100 read from the account's starred list,
	// newest first. 0 turns the starred collector off.
	StarPages int
	// ActivityPages caps pages of 100 read from the public events feed. The
	// feed itself stops at 3.
	ActivityPages int
	// ReviewYears is how many of the most recent years are read for pull
	// request reviews the account gave, one GraphQL call each.
	ReviewYears int
	// CommentPages caps pages of 100 threads the account commented on.
	CommentPages int
	// CoAuthorLookups caps how many co-author addresses are resolved to
	// accounts, one search call each.
	CoAuthorLookups int
}

// Anonymous returns the options clamped to what GitHub allows a caller with
// no token. Measured on 2026-12-11: 60 core requests an hour, 10 search
// requests a minute in a bucket of their own, and no GraphQL at all.
//
// The plan follows from those three numbers. Core is the scarce one, so every
// collector that spends one core request per item is cut right down. Search
// has its own allowance that core spending does not touch, so commit and pull
// request history move there: a few search pages return commits across every
// public repository, including ones the account does not own, with the author
// address on each. That recovers most of what the GraphQL calendar would have
// given, which was thought lost without a token until it was measured.
func (o Options) Anonymous() Options {
	clamp := func(v *int, max int) {
		if *v <= 0 || *v > max {
			*v = max
		}
	}
	o.Deep = false
	o.Pivot = false
	o.FetchLanguages = false
	o.OrgRepos = false
	clamp(&o.MaxRepos, 100)
	clamp(&o.CommitRepos, 3)
	clamp(&o.ContributorRepos, 3)
	clamp(&o.StargazerRepos, 2)
	clamp(&o.StargazerPages, 1)
	clamp(&o.FollowPages, 2)
	clamp(&o.AdvisoryDetailCap, 10)
	clamp(&o.RelationTop, 60)
	clamp(&o.CommitSearchPages, 3)
	clamp(&o.PRSearchPages, 1)
	clamp(&o.StarPages, 1)
	clamp(&o.ActivityPages, 1)
	clamp(&o.CommentPages, 1)
	clamp(&o.CoAuthorLookups, 2)
	// Reviews are GraphQL only, which an anonymous caller does not have.
	o.ReviewYears = 0
	return o
}

// DefaultOptions is a balanced scan that finishes inside one hourly quota.
func DefaultOptions() Options {
	return Options{
		MaxRepos:       0,
		FetchLanguages: false,
		CommitRepos:    25,
		CommitsPerRepo: 300,
		IncludeForks:   false,
		OrgRepos:       true,
		Pivot:          true,
		Deep:           true,

		Relations:        true,
		ContributorRepos: 25,
		StargazerRepos:   10,
		StargazerPages:   3,
		RelationTop:      150,

		CommitSearchPages: 3,
		PRSearchPages:     2,

		StarPages:       5,
		ActivityPages:   3,
		ReviewYears:     3,
		CommentPages:    2,
		CoAuthorLookups: 8,
	}
}

// Task is the shared state one scan mutates. Every mutator is safe for
// concurrent use so collectors may fan out internally.
type Task struct {
	Client *ghclient.Client
	Target string
	Opts   Options

	mu     sync.Mutex
	report model.Report
	// current is the collector now running, stamped onto the counters it adds.
	current string
	// privateDropped counts private repositories refused at the door.
	privateDropped int
	privateWarned  bool

	// Progress is an optional hook the UIs use for live status.
	Progress func(collector, message string)
}

// NewTask prepares a scan against target.
func NewTask(c *ghclient.Client, target string, opts Options) *Task {
	return &Task{
		Client: c,
		Target: target,
		Opts:   opts,
		report: model.Report{
			Target:    target,
			StartedAt: time.Now().UTC(),
			Tool:      "git-o-sint",
		},
	}
}

// Report returns a copy of the accumulated report.
func (t *Task) Report() model.Report {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.report
	return r
}

// Finish stamps the completion time and returns the final report.
func (t *Task) Finish() model.Report {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.FinishedAt = time.Now().UTC()
	if t.privateDropped > 0 && !t.privateWarned {
		t.privateWarned = true
		t.report.AddWarning("runner", fmt.Sprintf(
			"%d private repository/repositories were kept out of this report. The token running the scan could see them, an outside observer cannot, and a report on public exposure must read the same whoever runs it",
			t.privateDropped))
	}
	return t.report
}

// publicOnlyLocked is the one door every repository passes through.
//
// Several GitHub surfaces answer relative to the caller, not the target. With
// a token that holds the repo scope, an organization's repository list, the
// commit search and the pull request search all return private repositories
// that token happens to be able to see. Each collector asks for public data
// only, but those are separate promises kept in separate files, and a new
// collector could forget. This is the backstop: whatever a collector hands
// over, a private repository never reaches the report. The caller holds mu.
func (t *Task) publicOnlyLocked(in []model.Repo) []model.Repo {
	out := make([]model.Repo, 0, len(in))
	for _, r := range in {
		if r.Private {
			t.privateDropped++
			continue
		}
		out = append(out, r)
	}
	return out
}

// Anonymous reports whether the scan is running without a GitHub credential.
func (t *Task) Anonymous() bool { return t.Client.Anonymous() }

// Restore loads a previously saved, partial report into the task so a resumed
// scan continues from it instead of starting empty. The target is kept from
// the task: a saved report for a different account must never be adopted.
func (t *Task) Restore(saved model.Report) {
	t.mu.Lock()
	defer t.mu.Unlock()
	target := t.report.Target
	t.report = saved
	t.report.Target = target
	t.report.Tool = "git-o-sint"
}

// Say reports progress to whatever UI is attached.
func (t *Task) Say(collector, format string, args ...any) {
	if t.Progress != nil {
		t.Progress(collector, fmt.Sprintf(format, args...))
	}
}

// Warn records a non fatal collector problem. An empty section must never be
// mistaken for an empty truth, so every degraded path lands here.
func (t *Task) Warn(collector, format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.AddWarning(collector, fmt.Sprintf(format, args...))
}

// Prov builds a provenance stamp for a record.
func Prov(source string, conf model.Confidence, note string) model.Provenance {
	return model.Provenance{Source: source, FetchedAt: time.Now().UTC(), Confidence: conf, Note: note}
}

// The setters below are the only legal way to write into a report.

func (t *Task) SetProfile(p model.Profile) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Profile = &p
}

func (t *Task) AddOrgs(v ...model.Org) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Orgs = append(t.report.Orgs, v...)
}

func (t *Task) AddRepos(v ...model.Repo) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Repos = append(t.report.Repos, t.publicOnlyLocked(v)...)
}

func (t *Task) SetRepos(v []model.Repo) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Repos = t.publicOnlyLocked(v)
}

func (t *Task) AddContribYears(v ...model.ContribYear) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Contribs = append(t.report.Contribs, v...)
}

func (t *Task) AddRepoContribs(v ...model.RepoContribution) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.RepoContribs = append(t.report.RepoContribs, v...)
}

func (t *Task) AddCommits(v ...model.Commit) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Commits = append(t.report.Commits, v...)
}

func (t *Task) SetCommits(v []model.Commit) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Commits = v
}

func (t *Task) AddPRs(v ...model.PullRequest) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.PRs = append(t.report.PRs, v...)
}

func (t *Task) AddReleases(v ...model.Release) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Releases = append(t.report.Releases, v...)
}

func (t *Task) AddAdvisories(v ...model.Advisory) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Advisories = append(t.report.Advisories, v...)
}

func (t *Task) SetEmails(v []model.Email) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Emails = v
}

func (t *Task) AddKeys(v ...model.Key) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Keys = append(t.report.Keys, v...)
}

func (t *Task) AddSocial(v ...model.SocialAccount) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Social = append(t.report.Social, v...)
}

func (t *Task) AddIdentities(v ...model.Identity) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Identities = append(t.report.Identities, v...)
}

func (t *Task) SetStarred(v []model.Star) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Starred = v
}

func (t *Task) SnapshotStarred() []model.Star {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]model.Star, len(t.report.Starred))
	copy(out, t.report.Starred)
	return out
}

func (t *Task) SetActivity(v []model.Activity) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Activity = v
}

func (t *Task) SetRelations(v []model.Relation) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Relations = v
}

func (t *Task) SnapshotPRs() []model.PullRequest {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]model.PullRequest, len(t.report.PRs))
	copy(out, t.report.PRs)
	return out
}

func (t *Task) AddGists(v ...model.Gist) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Gists = append(t.report.Gists, v...)
}

func (t *Task) AddStats(v ...model.Stat) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range v {
		if v[i].Collector == "" {
			v[i].Collector = t.current
		}
	}
	t.report.Stats = append(t.report.Stats, v...)
}

// Begin records which collector is about to run. The runner calls it, so a
// collector never has to name itself on every counter.
func (t *Task) Begin(collector string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.current = collector
}

// intPtr turns a value the source did report into a pointer, the form the
// model uses for numbers that can also be unknown.
func intPtr(v int) *int { return &v }

// Snapshot helpers let a later collector read what an earlier one found.

func (t *Task) SnapshotRepos() []model.Repo {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]model.Repo, len(t.report.Repos))
	copy(out, t.report.Repos)
	return out
}

func (t *Task) SnapshotOrgs() []model.Org {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]model.Org, len(t.report.Orgs))
	copy(out, t.report.Orgs)
	return out
}

func (t *Task) SnapshotRepoContribs() []model.RepoContribution {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]model.RepoContribution, len(t.report.RepoContribs))
	copy(out, t.report.RepoContribs)
	return out
}

func (t *Task) SnapshotCommits() []model.Commit {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]model.Commit, len(t.report.Commits))
	copy(out, t.report.Commits)
	return out
}

func (t *Task) SnapshotProfile() *model.Profile {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.report.Profile == nil {
		return nil
	}
	p := *t.report.Profile
	return &p
}

// Collector is one independent probe.
type Collector interface {
	// Name is the stable identifier used in warnings and progress output.
	Name() string
	// Collect runs the probe. Returning an error aborts only this collector.
	Collect(ctx context.Context, t *Task) error
}

// Pipeline is the ordered collector list. Order matters because later
// collectors read what earlier ones discovered.
func Pipeline() []Collector {
	return []Collector{
		Profile{},
		Orgs{},
		Repos{},
		Contribs{},
		Releases{},
		Commits{},
		PullRequests{},
		Advisories{},
		Emails{},
		Stars{},
		Activity{},
		Relations{},
	}
}
