// Package collect holds the probes. Each collector is independent, reads
// through ghclient, and writes typed records into a shared Task.
//
// Adding a data source must never require touching the TUI or the Web layer.
package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/outside"
)

// Options tunes how aggressive a scan is.
type Options struct {
	// The JSON names are part of the report format: the options a scan ran
	// with are written into its report (model.Plan), where two scans are
	// compared by them. Renaming one changes what stored reports say.
	// MaxRepos caps owned repositories pulled. 0 means no cap.
	MaxRepos int `json:"max_repos"`
	// FetchLanguages adds one core call per repo. It is the single largest
	// quota consumer, so it is opt in.
	FetchLanguages bool `json:"fetch_languages"`
	// CommitRepos caps how many repositories get per commit detail.
	CommitRepos int `json:"commit_repos"`
	// CommitsPerRepo caps commits fetched per repository.
	CommitsPerRepo int `json:"commits_per_repo"`
	// IncludeForks keeps third party forks in the repo inventory.
	IncludeForks bool `json:"include_forks"`
	// SinceYear bounds the contributions walk. 0 means account creation.
	SinceYear int `json:"since_year"`
	// OrgRepos pulls the full repository list of every organization found.
	OrgRepos bool `json:"org_repos"`
	// Pivot runs identity pivots, which spend the scarce search bucket.
	Pivot bool `json:"pivot"`
	// Deep enables the expensive collectors: per repo commits and PR slicing.
	Deep bool `json:"deep"`
	// Relations enables the interaction ranking collector.
	Relations bool `json:"relations"`
	// ContributorRepos caps how many repositories are queried for their
	// contributor list, which is the main co-coding signal.
	ContributorRepos int `json:"contributor_repos"`
	// StargazerRepos caps how many of the target's repositories are walked for
	// stargazers. Stars are the weakest signal and the most expensive to read,
	// so this stays small by default.
	StargazerRepos int `json:"stargazer_repos"`
	// StargazerPages caps pages of 100 stargazers per repository.
	StargazerPages int `json:"stargazer_pages"`
	// RelationTop caps how many ranked relations are kept in the report.
	RelationTop int `json:"relation_top"`
	// FollowPages caps pages of 100 read from each of the followers and
	// following lists. 0 means the default of 10.
	FollowPages int `json:"follow_pages"`
	// AdvisoryDetailCap caps how many credited advisories get their full
	// record fetched, at one core call each. 0 means no cap. The rest are
	// still listed by id, marked inferred, so the count is never lost.
	AdvisoryDetailCap int `json:"advisory_detail_cap"`
	// CommitSearchPages is how many pages of 100 the commit search sample
	// reads when the full per repository walk is not running (Deep off, or
	// no token). 0 turns the sample off.
	CommitSearchPages int `json:"commit_search_pages"`
	// PRSearchPages is the same for pull requests.
	PRSearchPages int `json:"pr_search_pages"`
	// StarPages caps pages of 100 read from the account's starred list,
	// newest first. 0 turns the starred collector off.
	StarPages int `json:"star_pages"`
	// ActivityPages caps pages of 100 read from the public events feed. The
	// feed itself stops at 3.
	ActivityPages int `json:"activity_pages"`
	// ReviewYears is how many of the most recent years are read for pull
	// request reviews the account gave, one GraphQL call each.
	ReviewYears int `json:"review_years"`
	// MentionPages caps pages of 100 issues and pull requests read from the
	// search for threads that mention the account. 0 turns the mentions
	// collector off.
	MentionPages int `json:"mention_pages"`
	// DiscussionPages caps how much is read of the discussions the account
	// opened and of those it commented in: that many pages of ten each from
	// the search page, or one request of up to fifty times that with a
	// token. 0 turns the discussions collector off.
	DiscussionPages int `json:"discussion_pages"`
	// CommentPages caps pages of 100 threads the account commented on.
	CommentPages int `json:"comment_pages"`
	// CoAuthorLookups caps how many co-author addresses are resolved to
	// accounts, one search call each.
	CoAuthorLookups int `json:"co_author_lookups"`
	// IssuePages caps pages of 100 read of the issues the account opened,
	// and again of those it commented in. 0 turns the issues collector off.
	IssuePages int `json:"issue_pages"`
	// RemovedLookups caps how many pushes from the public events feed are
	// checked for commits they removed, one core call each. 0 turns the
	// removed commits collector off.
	RemovedLookups int `json:"removed_lookups"`
	// External lets the scan ask services other than GitHub about the
	// account: package registries, Keybase, the Wayback Machine and the
	// like. Each of them then sees the name being looked up, which is why
	// it can be turned off.
	External bool `json:"external"`
	// PackageRepos caps how many of the account's repositories are looked
	// up by name on a registry that has no search by repository.
	PackageRepos int `json:"package_repos"`
	// ArchiveSnapshots caps how many archived copies of the profile page
	// are fetched and read, one a year at most.
	ArchiveSnapshots int `json:"archive_snapshots"`
	// AccessCommentPages caps pages of 100 of the account's own comments
	// read for the standing each one carries. GraphQL, so a scan with no
	// token reads none; the threads it opened are read either way.
	AccessCommentPages int `json:"access_comment_pages"`
	// UnlinkedRepos caps how many of the account's repositories are asked
	// for their anonymous contributors, one core call each. 0 turns the
	// collector off.
	UnlinkedRepos int `json:"unlinked_repos"`
	// FootprintRepos caps how many of the account's repositories are asked
	// for their Pages record and their deployments. 0 turns it off.
	FootprintRepos int `json:"footprint_repos"`
	// CirclePages caps pages of 100 read from each of the following and
	// followers lists for what those accounts say about themselves.
	// GraphQL only. 0 turns it off.
	CirclePages int `json:"circle_pages"`
	// CodeSearches caps code searches, which need a token and are allowed
	// ten a minute. 0 turns the collector off.
	CodeSearches int `json:"code_searches"`
	// StarLists reads the named lists the account sorts its stars into. It
	// is read by the stars collector, so it does nothing while StarPages is
	// zero and that collector is off.
	StarLists bool `json:"star_lists"`
	// ForkRepos caps how many of the account's own forks are compared with
	// the repositories they were forked from. GraphQL, so a scan with no
	// token compares none. 0 turns the collector off.
	ForkRepos int `json:"fork_repos"`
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
	clamp(&o.MentionPages, 1)
	clamp(&o.DiscussionPages, 1)
	clamp(&o.CommentPages, 1)
	clamp(&o.CoAuthorLookups, 2)
	clamp(&o.IssuePages, 1)
	// One core call each, out of sixty an hour.
	clamp(&o.RemovedLookups, 5)
	// One core call, out of sixty an hour that every visitor of a
	// deployment shares: measured, a scan already spends about 28 of them.
	clamp(&o.UnlinkedRepos, 1)
	// Each needs a token: the Pages record refuses an anonymous caller,
	// and GraphQL and code search have no anonymous allowance at all.
	o.FootprintRepos = 0
	o.AccessCommentPages = 0
	o.CirclePages = 0
	o.CodeSearches = 0
	// Comparing a fork with its parent is GraphQL, which an anonymous caller
	// is answered 403 for. Doing it over REST instead is one core request per
	// branch per fork, and sixty an hour is the whole allowance a deployment
	// shares between every visitor, of which a scan already spends about 28.
	// Checking one branch of one fork would cost that and answer almost
	// nothing, so the collector is off and says what it left unchecked.
	o.ForkRepos = 0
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
		MentionPages:    2,
		DiscussionPages: 2,
		ReviewYears:     3,
		CommentPages:    2,
		CoAuthorLookups: 8,

		IssuePages:       2,
		RemovedLookups:   30,
		External:         true,
		PackageRepos:     20,
		ArchiveSnapshots: 5,

		AccessCommentPages: 2,
		UnlinkedRepos:      15,
		FootprintRepos:     15,
		CirclePages:        2,
		CodeSearches:       6,
		StarLists:          true,
		ForkRepos:          25,
	}
}

// Task is the shared state one scan mutates. Every mutator is safe for
// concurrent use so collectors may fan out internally.
type Task struct {
	Client *ghclient.Client
	// Outside reaches the services that are not GitHub. It carries no
	// credential of any kind.
	Outside *outside.Client
	Target  string
	Opts    Options

	mu     sync.Mutex
	report model.Report
	// current is the collector now running, stamped onto the counters it adds.
	current string
	// answers holds what one outside service said about this account, so a
	// second collector needing the same answer does not ask again. Asking
	// twice costs little in requests and tells that service twice which
	// account is being looked up, which is the thing --no-external exists
	// to control.
	answers map[string]any
	// privateDropped counts private repositories refused at the door.
	privateDropped int
	privateWarned  bool

	// Progress is an optional hook the UIs use for live status.
	Progress func(collector, message string)
}

// NewTask prepares a scan against target.
func NewTask(c *ghclient.Client, target string, opts Options) *Task {
	return &Task{
		Client:  c,
		Outside: outside.New(),
		answers: map[string]any{},
		Target:  target,
		Opts:    opts,
		report: model.Report{
			Schema:    model.SchemaVersion,
			Target:    target,
			StartedAt: time.Now().UTC(),
			Tool:      "gosint",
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
		t.report.AddNotice(model.KindWithheld, "runner", fmt.Sprintf(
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
	// A saved report may have been written by an older version. It is
	// brought up to date here, at the one door every restored report comes
	// through, so the collectors only ever see the current shape.
	t.report.Upgrade()
	t.report.Target = target
	t.report.Tool = "gosint"
	// The id belongs to the run that stored the report, never to a run that
	// continues from it.
	t.report.RunID = 0
}

// SetPlan records how this scan was asked to run: the options as applied,
// whether it had a token, and which collectors were left out by request. A
// restored report keeps the list of collectors that already ran; nil for
// skipped keeps what a restored report said was skipped.
func (t *Task) SetPlan(anonymous bool, skipped []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	plan := t.report.Plan
	if plan == nil {
		plan = &model.Plan{Collectors: []string{}}
		t.report.Plan = plan
	}
	plan.Anonymous = anonymous
	if skipped != nil {
		plan.Skipped = skipped
	}
	// Options is a flat struct of numbers and switches, so this cannot fail.
	if blob, err := json.Marshal(t.Opts); err == nil {
		plan.Options = blob
	}
}

// markRanLocked writes a collector into the plan once, in the order
// collectors first ran.
func (t *Task) markRanLocked(collector string) {
	if t.report.Plan == nil {
		t.report.Plan = &model.Plan{}
	}
	if !slices.Contains(t.report.Plan.Collectors, collector) {
		t.report.Plan.Collectors = append(t.report.Plan.Collectors, collector)
	}
}

// Ran records a collector as part of this scan without running it: its
// results were carried over from a saved scan.
func (t *Task) Ran(collector string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.markRanLocked(collector)
}

// Say reports progress to whatever UI is attached.
func (t *Task) Say(collector, format string, args ...any) {
	if t.Progress != nil {
		t.Progress(collector, fmt.Sprintf(format, args...))
	}
}

// Warn records that a collector fell short: something was skipped, capped,
// failed or ran out, so its section may be missing data. An empty section
// must never be mistaken for an empty truth, so every degraded path lands
// here.
//
// Warn, Note and Withheld are three different statements and a collector has
// to pick the one it means. The choice decides whether a reader, and the
// comparison of two scans, may trust what the section holds.
func (t *Task) Warn(collector, format string, args ...any) {
	t.notice(model.KindGap, collector, format, args...)
}

// Note records an explanation of a result that is complete as it stands:
// the scan did what it meant to. "No credits found, and the parser was
// checked" is a note. If anything the section should hold may be missing, it
// is not a note, it is a Warn.
func (t *Task) Note(collector, format string, args ...any) {
	t.notice(model.KindNote, collector, format, args...)
}

// Withheld records that something was found and deliberately left out: a
// private repository, another person's address, a claim nobody verified.
func (t *Task) Withheld(collector, format string, args ...any) {
	t.notice(model.KindWithheld, collector, format, args...)
}

func (t *Task) notice(kind model.WarningKind, collector, format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.AddNotice(kind, collector, fmt.Sprintf(format, args...))
}

// readList reads a list endpoint for a collector and keeps what it got.
//
// Pages read before a failure are kept: throwing away nine hundred records
// because the tenth page failed loses more than the failure did. When that
// happens, or when GitHub itself stops serving the list part way, the gap is
// recorded here under the collector and the caller carries on with a short
// list. An error comes back only when nothing was read, or the scan was
// cancelled.
//
// more reports that maxPages stopped the read while GitHub was offering
// another page. The caller words that gap itself, since only it knows what
// the cap was for.
func readList[T any](ctx context.Context, t *Task, collector, what, path string, maxPages int) (items []T, more bool, err error) {
	items, more, err = ghclient.ListInto[T](ctx, t.Client, path, maxPages)
	switch {
	case err == nil, len(items) == 0, ctx.Err() != nil:
		return items, more, err
	case errors.Is(err, ghclient.ErrPaginationCapped):
		t.Warn(collector, "%s: GitHub stops serving this list after %d entries, so the rest was not read", what, len(items))
	default:
		t.Warn(collector, "%s stopped after %d entries (%v), so it is incomplete", what, len(items), err)
	}
	return items, false, nil
}

// graphQL runs a query for a collector. An answer that came only in part is
// kept, and the collector is on record as missing something: GitHub answers
// that way when, for one, an organization keeps its repositories behind
// single sign on. It used to be returned as a whole answer.
func graphQL(ctx context.Context, t *Task, collector, what, query string, vars map[string]any, out any) error {
	err := t.Client.GraphQL(ctx, query, vars, out)
	var partial *ghclient.PartialError
	if !errors.As(err, &partial) {
		return err
	}
	said := make([]string, 0, 2)
	for _, e := range partial.Errors {
		if len(said) == 2 {
			break
		}
		if !slices.Contains(said, e.Message) {
			said = append(said, e.Message)
		}
	}
	t.Warn(collector, "%s came back only in part, so some of it is missing. GitHub said: %s", what, strings.Join(said, "; "))
	return nil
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

func (t *Task) SetMentions(v []model.Mention) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Mentions = v
}

func (t *Task) SetDiscussions(v []model.Discussion) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Discussions = v
}

func (t *Task) SetIssues(v []model.Issue) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Issues = v
}

func (t *Task) SetExtras(v model.Extras) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Extras = &v
}

// AddPresence is additive because three collectors find accounts elsewhere.
// One account reached twice is kept once, on the stronger of its two bases:
// see mergePresence.
func (t *Task) AddPresence(v ...model.Presence) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Presence = mergePresence(t.report.Presence, v)
}

func (t *Task) SnapshotPresence() []model.Presence {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]model.Presence(nil), t.report.Presence...)
}

func (t *Task) SetPackages(v []model.Package) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Packages = v
}

func (t *Task) SetRemoved(v []model.RemovedCommit) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Removed = v
}

func (t *Task) SetSnapshots(v []model.Snapshot) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Snapshots = v
}

func (t *Task) SetWebMentions(v []model.WebMention) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.WebMentions = v
}

// Asked returns what a collector recorded under key, and whether anything
// was recorded. The key names the question, not the collector: two
// collectors asking the same service the same thing share one answer.
func (t *Task) Asked(key string) (any, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.answers[key]
	return v, ok
}

// Answered records what a service said, for the next collector that needs
// it. A failure is recorded too: asking again would most likely fail again,
// and would disclose the name a second time.
func (t *Task) Answered(key string, v any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.answers == nil {
		t.answers = map[string]any{}
	}
	t.answers[key] = v
}

func (t *Task) SetAccess(v []model.Access) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Access = v
}

func (t *Task) SetUnlinked(v []model.UnlinkedAuthor) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Unlinked = v
}

func (t *Task) SetSigning(v []model.SigningKey) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Signing = v
}

func (t *Task) SetCalendar(v []model.CalendarDay) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Calendar = v
}

func (t *Task) SnapshotCalendar() []model.CalendarDay {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]model.CalendarDay(nil), t.report.Calendar...)
}

func (t *Task) SetCircle(v model.Circle) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Circle = &v
}

func (t *Task) SetDeployments(v []model.Deployment) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Deployments = v
}

func (t *Task) SetStarLists(v []model.StarList) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.StarLists = v
}

func (t *Task) SetCodeMentions(v []model.CodeMention) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.CodeMentions = v
}

func (t *Task) SetForks(v []model.Fork) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.report.Forks = v
}

// SnapshotIssues returns the issues found so far.
func (t *Task) SnapshotIssues() []model.Issue {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]model.Issue(nil), t.report.Issues...)
}

// SnapshotKeys returns the keys the profile lists.
func (t *Task) SnapshotKeys() []model.Key {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]model.Key(nil), t.report.Keys...)
}

// SnapshotIdentities returns the candidate other accounts the identity
// pivot turned up, not the names the account commits under: an Identity row
// is another login reached from an address or a name, and its Name is that
// account's display name.
func (t *Task) SnapshotIdentities() []model.Identity {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]model.Identity(nil), t.report.Identities...)
}

// SnapshotSocial returns the social accounts the profile lists.
func (t *Task) SnapshotSocial() []model.SocialAccount {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]model.SocialAccount(nil), t.report.Social...)
}

// SnapshotEmails returns the addresses found so far.
func (t *Task) SnapshotEmails() []model.Email {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]model.Email(nil), t.report.Emails...)
}

// outsideOff reports whether services other than GitHub may not be asked in
// this scan, and when they may not, records that the collector left its
// work undone on purpose.
func (t *Task) outsideOff(collector, what string) bool {
	if t.Opts.External {
		return false
	}
	t.Withheld(collector, "%s was not looked up: this scan was told not to ask services other than GitHub", what)
	return true
}

func (t *Task) SnapshotDiscussions() []model.Discussion {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]model.Discussion(nil), t.report.Discussions...)
}

func (t *Task) SnapshotMentions() []model.Mention {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]model.Mention(nil), t.report.Mentions...)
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
// collector never has to name itself on every counter. It also writes the
// collector into the report's plan, which is how a report comes to say which
// collectors it was built from.
func (t *Task) Begin(collector string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.current = collector
	t.markRanLocked(collector)
}

// intPtr turns a value the source did report into a pointer, the form the
// model uses for numbers that can also be unknown.
func intPtr(v int) *int { return &v }

// boolPtr does the same for a yes or no that can also be unknown.
func boolPtr(v bool) *bool { return &v }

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
		// After Emails: an anonymous commit author is taken for the account
		// when it carries an address already tied to it, or a name the
		// account commits under.
		Unlinked{},
		Stars{},
		Activity{},
		Mentions{},
		Discussions{},
		Issues{},
		// After Orgs, PullRequests and Issues: it reads the standings those
		// collected, and the public organization list decides which of them
		// may be recorded as a membership.
		Access{},
		// After Activity, so the events feed is served from the cache, and
		// after Repos, whose inventory says which repositories are public.
		Removed{},
		// Before Declared, so that a custom domain GitHub itself serves wins
		// the merge over the same host read out of a profile or a README:
		// one is a record GitHub keeps, the other is what somebody typed.
		Footprint{},
		// After Profile and Repos: it restates what they found.
		Declared{},
		// After Profile, for the account id, and after Emails, for the
		// addresses Gravatar is asked about.
		Elsewhere{},
		// After Repos: a package is tied to the account by the repository
		// it says it was built from.
		Packages{},
		// After Profile, which says when the account was created, so an
		// archived page older than that is not read as its own.
		Web{},
		// GraphQL only, and it names nobody: it counts what the accounts
		// around this one wrote about themselves.
		Circle{},
		// After Emails and Repos: it searches for the account's own
		// addresses, and drops a hit in a repository of the account's own.
		Code{},
		// After Repos, whose inventory holds the account's own forks, and
		// after Commits, so a fork it walked is already in hand.
		Forks{},
		Relations{},
	}
}
