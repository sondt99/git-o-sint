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
	return t.report
}

// Anonymous reports whether the scan is running without a GitHub credential.
func (t *Task) Anonymous() bool { return t.Client.Anonymous() }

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
	t.report.Repos = append(t.report.Repos, v...)
}

func (t *Task) SetRepos(v []model.Repo) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Repos = v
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
	t.report.Stats = append(t.report.Stats, v...)
}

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
		Relations{},
	}
}
