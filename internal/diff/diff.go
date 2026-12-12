// Package diff compares two stored scans of the same account.
//
// Finding what differs between two reports is the easy half. The half that
// matters is refusing to report a difference between two SCANS as a difference
// in the WORLD. A section that held records last time and holds none now looks
// the same in JSON whether the account removed them or the second scan never
// asked: a different flag, no token, a rate limit. Those mean opposite things.
// So every comparison here first works out whether both scans collected the
// section, and where one did not, it says so and claims nothing.
package diff

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// MaxRelationMoves caps the score changes one result lists. A ranking of a
// hundred accounts shifts a little on every scan, and listing all of it would
// bury the few moves worth reading.
const MaxRelationMoves = 20

// The verdicts a section can receive.
const (
	StatusChanged     = "changed"
	StatusIdentical   = "identical"
	StatusNotCompared = "not_compared"
)

const (
	// maxQuotes caps the warnings quoted from one scan under one caveat. The
	// caveats have to stay short enough to be read, and the full list is in
	// the scan itself.
	maxQuotes = 3
	// maxListed caps the list of warnings the two scans disagree on, which
	// is the one list where each line is a different reason for doubt.
	maxListed = 6
	// scoreNoise is the smallest score change treated as real. Scores are
	// sums of whole weights today, so this only guards against a fractional
	// weight one day being summed in a different order by two scans.
	scoreNoise = 1e-9
)

// Result is everything that differs between an older scan (From) and a newer
// scan (To) of one account. It is plain data: the JSON output is this struct
// and nothing else.
type Result struct {
	Target string `json:"target"`
	From   Run    `json:"from"`
	To     Run    `json:"to"`

	// Caveats are the limits of this comparison. They sit ahead of the
	// findings because a finding read without them can be read wrongly.
	Caveats []Caveat `json:"caveats"`
	// Sections gives a verdict on every part that was looked at. Without it,
	// a part with nothing listed under it would be ambiguous: identical, or
	// never compared.
	Sections []Section `json:"sections"`

	Repos      RepoChanges     `json:"repositories"`
	Orgs       OrgChanges      `json:"organizations"`
	Advisories AdvisoryChanges `json:"advisories"`
	Emails     EmailChanges    `json:"emails"`
	Identities IdentityChanges `json:"identities"`
	Keys       KeyChanges      `json:"keys"`
	Relations  RelationChanges `json:"relations"`
	Contribs   ContribChanges  `json:"contributions"`

	Presence    PresenceChanges `json:"elsewhere"`
	Removed     RemovedChanges  `json:"removed_commits"`
	Snapshots   SnapshotChanges `json:"snapshots"`
	Packages    PackageChanges  `json:"packages"`
	Issues      IssueChanges    `json:"issues"`
	Mentions    ThreadChanges   `json:"mentions"`
	Discussions ThreadChanges   `json:"discussions"`
	Extras      ExtrasChanges   `json:"extras"`

	Access  AccessChanges  `json:"access"`
	Signing SigningChanges `json:"signing_keys"`

	Counters []CounterChange `json:"counters,omitempty"`
}

// Run identifies one of the two scans.
type Run struct {
	// ID is the store's run id. A report does not know its own id, so Compare
	// leaves this zero and whoever loaded the run from the store fills it in.
	ID int64 `json:"run_id,omitempty"`
	// StartedAt is the report's own start time as Compare returns it. A
	// caller holding the store's record may prefer that one: a resumed scan
	// keeps the start time of the scan it continued, so two runs can carry
	// the same time in their reports.
	StartedAt time.Time `json:"started_at"`
	Warnings  int       `json:"warnings"`
	// ReducedWarnings counts the warnings that mark the whole scan as a
	// smaller one than a full scan.
	ReducedWarnings int `json:"reduced_scan_warnings"`
}

// Caveat is one reason to read the findings with care.
type Caveat struct {
	// About holds the ids of the sections the caveat concerns. It is empty
	// when the caveat is about a scan as a whole.
	About []string `json:"about,omitempty"`
	// Text is written by this package from fixed wording, collector names and
	// numbers. It never carries text from a report, so it is safe to print.
	Text string `json:"text"`
	// Evidence quotes the scans: mostly their warnings. Unlike Text it holds
	// strings the scanned account can influence, such as repository names and
	// error bodies, so a renderer has to escape it.
	Evidence []string `json:"evidence,omitempty"`
}

// Section is the verdict on one part of the comparison.
type Section struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Status string `json:"status"`
	// Note qualifies a verdict that covers only part of the section, such as
	// "9 of 11 years compared".
	Note string `json:"note,omitempty"`
}

// RepoChanges lists repositories that came into or went out of view.
type RepoChanges struct {
	Added   []RepoRef `json:"added,omitempty"`
	Removed []RepoRef `json:"removed,omitempty"`
	// Renamed holds repositories both scans saw under different names. They
	// are told from "one removed and one added" by GitHub's id for the
	// repository, which a rename or a transfer leaves alone, so this is a
	// claim the scans can support, unlike what became of a removed one.
	Renamed []RepoRename `json:"renamed,omitempty"`
}

// RepoRename is one repository under its older name and its newer one.
type RepoRename struct {
	From RepoRef `json:"from"`
	To   RepoRef `json:"to"`
}

// RepoRef names a repository and says why the report held it.
type RepoRef struct {
	FullName string `json:"full_name"`
	Relation string `json:"relation,omitempty"`
	Fork     bool   `json:"fork,omitempty"`
	// CreatedAt separates a repository that is new from an old one that only
	// became visible. It is zero when the scan knew the name and nothing else.
	CreatedAt time.Time `json:"created_at,omitzero"`
}

// OrgChanges lists what changed in the organizations tied to the account.
type OrgChanges struct {
	// NewlyInferred is kept apart from Added. An organization the account
	// starts committing into without listing it is how one notices that
	// somebody began working somewhere, and it must not be lost in a list of
	// public memberships.
	NewlyInferred     []OrgRef           `json:"newly_inferred,omitempty"`
	Added             []OrgRef           `json:"added,omitempty"`
	Removed           []OrgRef           `json:"removed,omitempty"`
	MembershipChanged []MembershipChange `json:"membership_changed,omitempty"`
}

// OrgRef names an organization and how the account is tied to it.
type OrgRef struct {
	Login      string `json:"login"`
	Name       string `json:"name,omitempty"`
	Membership string `json:"membership"`
	RepoCount  int    `json:"repo_count,omitempty"`
}

// MembershipChange is an organization both scans saw, tied to the account in
// a different way each time.
type MembershipChange struct {
	Login string `json:"login"`
	Name  string `json:"name,omitempty"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// AdvisoryChanges lists advisory credits that appeared or disappeared.
type AdvisoryChanges struct {
	Added   []AdvisoryRef `json:"added,omitempty"`
	Removed []AdvisoryRef `json:"removed,omitempty"`
}

// AdvisoryRef names one credited advisory.
type AdvisoryRef struct {
	GHSAID      string    `json:"ghsa_id"`
	CVEID       string    `json:"cve_id,omitempty"`
	Severity    string    `json:"severity,omitempty"`
	Summary     string    `json:"summary,omitempty"`
	Repository  string    `json:"repository,omitempty"`
	TargetRole  string    `json:"target_role,omitempty"`
	PublishedAt time.Time `json:"published_at,omitzero"`
	Inferred    bool      `json:"inferred,omitempty"`
}

// EmailChanges lists addresses that appeared or disappeared.
type EmailChanges struct {
	Added   []EmailRef `json:"added,omitempty"`
	Removed []EmailRef `json:"removed,omitempty"`
}

// EmailRef is one address and the kinds of place it was seen in.
type EmailRef struct {
	Address  string   `json:"address"`
	Sources  []string `json:"sources,omitempty"`
	NoReply  bool     `json:"github_noreply,omitempty"`
	Inferred bool     `json:"inferred,omitempty"`
}

// IdentityChanges lists candidate other accounts that appeared or disappeared.
type IdentityChanges struct {
	Added   []IdentityRef `json:"added,omitempty"`
	Removed []IdentityRef `json:"removed,omitempty"`
}

// IdentityRef is one candidate other account and the pivot that reached it.
type IdentityRef struct {
	Login    string `json:"login,omitempty"`
	Pivot    string `json:"pivot"`
	Via      string `json:"via,omitempty"`
	UserID   int64  `json:"github_user_id,omitempty"`
	Inferred bool   `json:"inferred,omitempty"`
}

// KeyChanges lists published keys that appeared or disappeared.
type KeyChanges struct {
	Added   []KeyRef `json:"added,omitempty"`
	Removed []KeyRef `json:"removed,omitempty"`
}

// KeyRef identifies a published key without carrying the key itself.
type KeyRef struct {
	Kind string `json:"kind"`
	// Fingerprint is the key id GitHub reports for a GPG key. GitHub lists SSH
	// keys with no fingerprint at all, so for those it is computed here, in
	// the SHA256 form ssh-keygen prints, to give the reader something to
	// match a key against.
	Fingerprint string    `json:"fingerprint,omitempty"`
	Algorithm   string    `json:"algorithm,omitempty"`
	BitLength   int       `json:"bit_length,omitempty"`
	CreatedAt   time.Time `json:"created_at,omitzero"`
}

// RelationChanges lists what moved in the relationship ranking.
type RelationChanges struct {
	Entered []RelationRef `json:"entered,omitempty"`
	Dropped []RelationRef `json:"dropped,omitempty"`
	// Moves holds at most MaxRelationMoves accounts that both scans ranked,
	// largest score change first.
	Moves []RelationMove `json:"moves,omitempty"`
	// MoreMoves counts the accounts that also moved and did not make that cut.
	MoreMoves int `json:"more_moves,omitempty"`
}

// RelationRef is one ranked account as a single scan saw it.
type RelationRef struct {
	Login    string  `json:"login"`
	Name     string  `json:"name,omitempty"`
	Score    float64 `json:"score"`
	Band     string  `json:"strength"`
	Inferred bool    `json:"inferred,omitempty"`
}

// RelationMove is one account both scans ranked, with a different score or a
// different strength band.
type RelationMove struct {
	Login     string  `json:"login"`
	Name      string  `json:"name,omitempty"`
	FromScore float64 `json:"from_score"`
	ToScore   float64 `json:"to_score"`
	Change    float64 `json:"change"`
	FromBand  string  `json:"from_strength"`
	ToBand    string  `json:"to_strength"`
}

// ContribChanges lists what moved in the yearly contribution totals.
type ContribChanges struct {
	// Years holds the years both scans read and counted differently.
	Years []YearChange `json:"years,omitempty"`
	// NewYears holds the years that began after the older scan's last one.
	NewYears []YearTotals `json:"new_years,omitempty"`
}

// YearChange is one calendar year counted differently by the two scans.
type YearChange struct {
	Year    int   `json:"year"`
	Commits Delta `json:"commits"`
	PRs     Delta `json:"pull_requests"`
	Reviews Delta `json:"reviews"`
	// Private is the count of private contributions. The number is public
	// even though nothing it covers ever is.
	Private Delta `json:"private_contributions"`
}

// YearTotals is one calendar year as a single scan counted it.
type YearTotals struct {
	Year    int `json:"year"`
	Commits int `json:"commits"`
	PRs     int `json:"pull_requests"`
	Reviews int `json:"reviews"`
	Private int `json:"private_contributions"`
}

// Delta is one number in both scans.
type Delta struct {
	From   int `json:"from"`
	To     int `json:"to"`
	Change int `json:"change"`
}

// PresenceChanges lists the accounts elsewhere that appeared, disappeared, or
// are tied to this account for a different reason than before.
type PresenceChanges struct {
	Added   []PresenceRef `json:"added,omitempty"`
	Removed []PresenceRef `json:"removed,omitempty"`
	// BasisChanged holds the rows both scans saw on a different basis. It is
	// the strongest finding this section can produce: a row that was a shared
	// name and is now a proof means the two accounts answer for each other,
	// which is a different statement about the world than either scan alone.
	BasisChanged []PresenceBasisChange `json:"basis_changed,omitempty"`
}

// PresenceRef is one account outside GitHub and the reason it is in the report.
type PresenceRef struct {
	Platform string `json:"platform"`
	Handle   string `json:"handle,omitempty"`
	URL      string `json:"url,omitempty"`
	Name     string `json:"name,omitempty"`
	Basis    string `json:"basis,omitempty"`
	Via      string `json:"via,omitempty"`
	Inferred bool   `json:"inferred,omitempty"`
}

// PresenceBasisChange is one account elsewhere that both scans found, tied to
// this one differently each time.
type PresenceBasisChange struct {
	Platform string `json:"platform"`
	Handle   string `json:"handle,omitempty"`
	URL      string `json:"url,omitempty"`
	From     string `json:"from"`
	To       string `json:"to"`
	// Stronger says which way it moved. The two directions mean opposite
	// things and must never be listed together as "changed".
	Stronger bool `json:"stronger"`
}

// RemovedChanges lists commits that a push took out of a branch.
type RemovedChanges struct {
	// Added is the finding. A commit listed here by the newer scan and not by
	// the older one means a branch was rewritten between the two.
	Added []RemovedCommitRef `json:"added,omitempty"`
	// Gone counts the rows only the older scan holds. They are counted and not
	// listed, because a row leaving is almost always the events window moving
	// on and not a commit coming back.
	Gone int `json:"no_longer_listed,omitempty"`
}

// RemovedCommitRef is one commit a push removed, without the commit's text.
type RemovedCommitRef struct {
	Repo        string    `json:"repo"`
	Ref         string    `json:"ref,omitempty"`
	SHA         string    `json:"sha"`
	AuthorLogin string    `json:"author_login,omitempty"`
	AuthoredAt  time.Time `json:"authored_at,omitzero"`
	RemovedAt   time.Time `json:"removed_at,omitzero"`
}

// SnapshotChanges is what the archived copies of the profile page say.
type SnapshotChanges struct {
	// NameChange is the finding: the newest capture each scan read shows a
	// different display name, which is a rename.
	NameChange *SnapshotNameChange `json:"name_change,omitempty"`
	// Added and Gone count the captures only one scan holds. A new capture is
	// the archive having crawled the page again, which is not a finding.
	Added int `json:"new_captures,omitempty"`
	Gone  int `json:"no_longer_listed,omitempty"`
}

// SnapshotNameChange is the display name the newest usable capture showed in
// each scan.
type SnapshotNameChange struct {
	From   string    `json:"from"`
	FromAt time.Time `json:"from_at,omitzero"`
	To     string    `json:"to"`
	ToAt   time.Time `json:"to_at,omitzero"`
}

// PackageChanges lists published packages that appeared, disappeared or moved
// to another version.
type PackageChanges struct {
	Added          []PackageRef           `json:"added,omitempty"`
	Removed        []PackageRef           `json:"removed,omitempty"`
	VersionChanged []PackageVersionChange `json:"version_changed,omitempty"`
}

// PackageRef names one package on one registry.
type PackageRef struct {
	Registry string `json:"registry"`
	Name     string `json:"name"`
	Version  string `json:"version,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Inferred bool   `json:"inferred,omitempty"`
}

// PackageVersionChange is one package both scans found, at two versions.
type PackageVersionChange struct {
	Registry string `json:"registry"`
	Name     string `json:"name"`
	From     string `json:"from"`
	To       string `json:"to"`
}

// IssueChanges lists issues that appeared, disappeared or were opened and
// then closed.
type IssueChanges struct {
	Added        []IssueRef         `json:"added,omitempty"`
	Removed      []IssueRef         `json:"removed,omitempty"`
	StateChanged []IssueStateChange `json:"state_changed,omitempty"`
}

// IssueRef names one issue thread and the account's part in it.
type IssueRef struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title,omitempty"`
	Role   string `json:"role,omitempty"`
	State  string `json:"state,omitempty"`
}

// IssueStateChange is one issue both scans found, open in one and closed in
// the other.
type IssueStateChange struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title,omitempty"`
	From   string `json:"from"`
	To     string `json:"to"`
}

// ThreadChanges lists the threads that are new to the newer scan. Threads are
// found by search, which is capped and ordered, so one the newer scan does not
// list is not one that went away: those are counted and not listed.
type ThreadChanges struct {
	Added []ThreadRef `json:"added,omitempty"`
	Gone  int         `json:"no_longer_listed,omitempty"`
}

// ThreadRef names one issue, pull request or discussion.
type ThreadRef struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title,omitempty"`
	// Kind is what the record called itself: the kind of thread for a
	// mention, the account's role for a discussion.
	Kind   string `json:"kind,omitempty"`
	Author string `json:"author,omitempty"`
}

// ExtrasChanges is what the account says about itself, field by field. None
// of it is a finding: the status line and the pinned list are edited often,
// and are here because a reader comparing two scans wants to see them.
type ExtrasChanges struct {
	// Text holds the single line fields: pronouns, status.
	Text []TextChange `json:"text,omitempty"`
	// Lists holds the fields that hold several values: flags, pinned items,
	// sponsored accounts.
	Lists []ListChange `json:"lists,omitempty"`
	// Counts holds the numbers: sponsors, accounts sponsored, repositories
	// watched.
	Counts []CountChange `json:"counts,omitempty"`
}

// TextChange is one field with different text in each scan. An empty side
// means the field was empty, which for these fields means the account says
// nothing there.
type TextChange struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// ListChange is one list field, with what came and what went.
type ListChange struct {
	Field   string   `json:"field"`
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
}

// CountChange is one numeric field in both scans.
type CountChange struct {
	Field  string `json:"field"`
	From   int    `json:"from"`
	To     int    `json:"to"`
	Change int    `json:"change"`
}

// AccessChanges lists what changed in the repositories where GitHub marks the
// account as standing above a contributor.
//
// A scan reads that mark off the threads and comments it holds, so a row can
// come or go for two reasons that mean different things: the standing
// changed, or the two scans read different threads. The lists are split along
// that line wherever the scans hold what it takes to tell.
type AccessChanges struct {
	// NewUnlisted is kept apart from Added, and is the strongest finding
	// this package can produce: a repository of an organization the account
	// is newly marked as a collaborator in, while the organization does not
	// list it among its members. That is how one notices that somebody has
	// been let into a place that does not show them, and it must not be lost
	// in a list of the account's own repositories.
	NewUnlisted []AccessRef `json:"new_without_public_membership,omitempty"`
	// Added holds every other row only the newer scan has.
	Added []AccessRef `json:"added,omitempty"`
	// StandingChanged holds the rows both scans have, with the account
	// standing differently in each.
	StandingChanged []AccessStandingChange `json:"standing_changed,omitempty"`
	// Unmarked holds the rows only the older scan has for which the newer
	// scan did read the account's standing in the repository, off a thread
	// the account opened there, and found it no higher than a contributor.
	// That is the mark itself having changed.
	Unmarked []AccessRef `json:"no_longer_marked,omitempty"`
	// Gone holds the other rows only the older scan has. The newer scan held
	// nothing in the repository to read the standing from, so a row here is
	// most likely the sample moving. It is never offered as access that
	// ended.
	Gone []AccessRef `json:"gone,omitempty"`
}

// AccessRef is one repository and the standing a scan found the account in.
type AccessRef struct {
	Repo     string `json:"repo"`
	Owner    string `json:"owner,omitempty"`
	Standing string `json:"standing"`
	// OrgPublic keeps three answers apart. True and false are what the
	// owner's public member list said. Nil is a list nobody checked, or an
	// owner that is not an organization.
	OrgPublic *bool     `json:"org_public,omitempty"`
	Threads   int       `json:"threads,omitempty"`
	FirstSeen time.Time `json:"first_seen,omitzero"`
	LastSeen  time.Time `json:"last_seen,omitzero"`
	// WasLower is set on a new row when the older scan read a thread the
	// account opened in the repository and GitHub marked it no higher than a
	// contributor then. The standing is then known to have risen between the
	// two scans. Unset, the older scan held no such thread, and the row may
	// be new only because the newer scan read further.
	WasLower bool `json:"marked_lower_before,omitempty"`
}

// AccessStandingChange is one repository both scans list, with the account
// standing differently in it each time: another mark, or the collaborator
// mark both times and a different answer from the owner's public member list.
type AccessStandingChange struct {
	Repo  string `json:"repo"`
	Owner string `json:"owner,omitempty"`
	From  string `json:"from"`
	To    string `json:"to"`
	// FromOrgPublic and ToOrgPublic are what the owner's public member list
	// said in each scan, nil where it was not checked.
	FromOrgPublic *bool `json:"from_org_public,omitempty"`
	ToOrgPublic   *bool `json:"to_org_public,omitempty"`
}

// SigningChanges lists what changed in the keys the account's commits were
// signed with. The keys are read out of the signatures on the commits a scan
// read, so this list follows that sample as well as the account.
type SigningChanges struct {
	// Unlisted is the finding: a key both scans read, which the profile
	// listed in the older scan and does not list in the newer one. The
	// account stopped showing a key it signs with.
	Unlisted []SigningKeyRef `json:"listing_dropped,omitempty"`
	// Listed is the same change the other way round. It means the opposite,
	// a key the account already signed with has been put on its profile, so
	// the two are never one list.
	Listed []SigningKeyRef `json:"listing_gained,omitempty"`
	// Added holds the keys of the account's that only the newer scan read.
	Added []SigningKeyRef `json:"added,omitempty"`
	// Web holds GitHub's own key when only the newer scan read it. It is
	// kept out of Added because it is no key of the account's: GitHub signs
	// with it what is committed on its website.
	Web []SigningKeyRef `json:"github_own_key,omitempty"`
	// Gone counts the keys only the older scan read. They are counted and
	// not listed: a key leaves the list when the commits signed with it fall
	// outside what the newer scan read, which is not a key given up.
	Gone int `json:"no_longer_seen,omitempty"`
}

// SigningKeyRef is one key read out of commit signatures.
type SigningKeyRef struct {
	Kind      string    `json:"kind"`
	Key       string    `json:"key"`
	Commits   int       `json:"commits,omitempty"`
	FirstUsed time.Time `json:"first_used,omitzero"`
	LastUsed  time.Time `json:"last_used,omitzero"`
	// Listed says whether the account's profile lists the key. Nil means
	// that could not be checked, which is neither answer.
	Listed *bool `json:"listed,omitempty"`
}

// CounterChange is one summary counter with a different value in each scan.
type CounterChange struct {
	Collector string `json:"collector,omitempty"`
	Label     string `json:"label"`
	From      int    `json:"from"`
	To        int    `json:"to"`
	Change    int    `json:"change"`
	// FromText and ToText carry the part of a counter that is not a number,
	// such as the name of the top language.
	FromText string `json:"from_text,omitempty"`
	ToText   string `json:"to_text,omitempty"`
}

// Changed reports whether anything that was compared came out different.
func (r Result) Changed() bool {
	for _, s := range r.Sections {
		if s.Status == StatusChanged {
			return true
		}
	}
	return false
}

// Identical names the sections that were compared and came out the same, so
// that a section with nothing listed under it can be told apart from one that
// was never compared.
func (r Result) Identical() []string {
	out := []string{}
	for _, s := range r.Sections {
		if s.Status != StatusIdentical {
			continue
		}
		label := s.Label
		if s.Note != "" {
			label += " (" + s.Note + ")"
		}
		out = append(out, label)
	}
	return out
}

// unit is one independently collected part of a report: the smallest thing a
// scan can have collected or not collected.
type unit struct {
	id string
	// label is a plural noun phrase, so every sentence built around it can
	// use the same verb.
	label string
	// collector is the collector whose warnings speak for this unit.
	collector string
	// claim is what goes unsaid when the unit cannot be compared. Empty means
	// the wording for a list of records.
	claim string
}

func (u unit) disclaimer() string {
	if u.claim != "" {
		return u.claim
	}
	return "no additions or removals are claimed for them"
}

// The units of a report.
//
// Repositories and organizations are each split, because more than one
// collector writes into them. The repository section holds the account's own
// repositories (repos collector), the repositories of its public
// organizations (orgs collector) and repositories known only because a commit
// search named them (commits collector). A scan run without the organization
// inventories still has owned repositories, so judging the section as a whole
// would call it collected and then report every organization repository as
// gone. Sections filled by one collector are one unit.
var (
	unitOwnedRepos   = unit{id: "repositories.owned", label: "owned repositories", collector: "repos"}
	unitOrgRepos     = unit{id: "repositories.org", label: "organization repositories", collector: "orgs"}
	unitSeenRepos    = unit{id: "repositories.contributed", label: "repositories known only from commits", collector: "commits"}
	unitListedOrgs   = unit{id: "organizations.listed", label: "publicly listed organizations", collector: "orgs"}
	unitInferredOrgs = unit{id: "organizations.inferred", label: "inferred organizations", collector: "contribs"}
	unitAdvisories   = unit{id: "advisories", label: "advisories", collector: "advisories"}
	unitEmails       = unit{id: "emails", label: "email addresses", collector: "emails"}
	unitIdentities   = unit{id: "identities", label: "other accounts", collector: "emails"}
	unitKeys         = unit{id: "keys", label: "published keys", collector: "profile"}
	unitRelations    = unit{id: "relations", label: "relationships", collector: "relations",
		claim: "no entries, exits or score changes are claimed for them"}
	unitContribs = unit{id: "contributions", label: "contributions by year", collector: "contribs",
		claim: "no changes are claimed for them"}
	unitCounters = unit{id: "counters", label: "counters"}
	// Commits and pull requests are never itemised here, but other sections
	// are read from them, so whether a scan collected them still matters.
	unitCommits = unit{id: "commits", label: "commits", collector: "commits"}
	unitPRs     = unit{id: "pull_requests", label: "pull requests", collector: "prs"}

	// The sections below arrived after the ones above, and all of them are
	// filled by a collector that is skipped on a reduced plan or switched off
	// by an option, so each one carries the list of collectors that write into
	// it and is left out entirely when neither scan holds any of it.
	unitPresence = unit{id: "elsewhere", label: "accounts elsewhere", collector: "elsewhere",
		claim: "no additions, removals or changes of basis are claimed for them"}
	unitRemoved = unit{id: "removed_commits", label: "commits a push removed", collector: "removed",
		claim: "no rewritten branch is claimed from them"}
	unitSnapshots = unit{id: "snapshots", label: "archived copies of the profile page", collector: "web",
		claim: "no rename is claimed from them"}
	unitPackages    = unit{id: "packages", label: "published packages", collector: "packages"}
	unitIssues      = unit{id: "issues", label: "issue threads", collector: "issues"}
	unitMentions    = unit{id: "mentions", label: "threads naming the account", collector: "mentions"}
	unitDiscussions = unit{id: "discussions", label: "discussions taken part in", collector: "discussions"}
	unitExtras      = unit{id: "extras", label: "the account's own profile extras", collector: "declared",
		claim: "no changes are claimed for them"}

	// The two below are read off records that are about something else: the
	// standing GitHub prints on a thread, and the key inside a commit's
	// signature. What a scan holds of them follows which threads and commits
	// it read, and the comparison of each is built around that.
	unitAccess = unit{id: "access", label: "repository access marks", collector: "access",
		claim: "no arrival, departure or change of standing is claimed for them"}
	// Signing keys are summarised by the commits collector, and the unit
	// names no collector on purpose. Whether a scan read signatures at all is
	// read off its commits, which is firmer evidence than any warning, and a
	// warning from the commits collector is about which repositories were
	// walked: see signaturesUnread.
	unitSigning = unit{id: "signing_keys", label: "signing keys",
		claim: "no new key and no change in what the profile lists is claimed for them"}
)

// presenceFillers are the collectors that write into the elsewhere section.
// Three of them do, so one being switched off empties part of the section
// while the others keep it populated, and the unit's own collector cannot
// speak for the whole of it on its own.
var presenceFillers = []string{"elsewhere", "declared", "packages"}

// Starred repositories and recent activity are deliberately not compared, and
// should not be added here.
//
// Both turn over on their own. An account that reads a lot stars something
// most weeks, and the public events feed holds about 300 events and reaches
// back about 90 days, so nearly everything in it is new in one scan and gone
// in the next. A comparison carrying either would be hundreds of lines of
// movement that means nothing, with the lines that do mean something, a new
// proof elsewhere or a rewritten branch, somewhere inside it. Both sections
// are in each scan in full: `gosint show <run>`.
//
// The daily contribution calendar (calendar) and the tallies of what the
// accounts around this one say about themselves (circle) are left out for the
// same reason. The calendar gains a day every day, so two scans a week apart
// differ in seven rows that say only that a week went by. A tally moves
// whenever any followed account or follower edits its own profile, which is a
// change in somebody else, and both lists are read in part for an account with
// many of either.
//
// Pages elsewhere that link to the account (web_mentions) are not compared
// either, and neither are the commit authors GitHub ties to no account
// (unlinked_authors), deployments, star lists or the files in other people's
// repositories that name the account (code_mentions). Nothing was asked of
// them yet, and the footer of the Markdown says so rather than leaving a
// reader to assume they were looked at. Each of them is a capped read as
// well: a repository's unlinked authors and its deployments are asked of a
// capped number of repositories, and code search returns a capped sample, so
// a comparison of any of them has to be built around that the way the access
// section is, and not added as a plain list of arrivals and departures.

// watched lists, in pipeline order, the collectors whose warnings bear on
// something this package compares.
var watched = []string{"profile", "orgs", "repos", "contribs", "commits", "prs", "advisories", "emails",
	"mentions", "discussions", "issues", "access", "removed", "declared", "elsewhere", "packages", "web", "relations"}

// reducers are the warning sources that speak for a whole scan and not for
// one collector.
var reducers = map[string]bool{"runner": true, "hosted": true}

// scan is one report prepared for comparison.
type scan struct {
	r *model.Report
	// word is how prose refers to this scan: "older" or "newer".
	word string
	// gaps holds, per collector, the warnings that say it fell short.
	gaps map[string][]string
	// reduced holds the warnings that say the scan as a whole was a smaller
	// one: no token, cancelled part way, bounded by a hosted time limit.
	reduced []string
}

func newScan(r *model.Report, word string) *scan {
	s := &scan{r: r, word: word, gaps: make(map[string][]string)}
	for _, w := range r.Warnings {
		switch {
		case !w.IsGap():
			// A note or a withholding is filed by a scan that went as
			// planned: the advisories collector having verified there are no
			// credits, an empty public organization list being a floor,
			// private repositories kept out. Read as gaps, those would mark
			// nearly every account as "not collected" in nearly every
			// comparison, and hide the one change that matters there: the
			// first credit, or the last organization left. Each warning says
			// which it is, and one too old to say is judged by its wording in
			// the model, where that list is kept frozen.
		case reducers[w.Collector]:
			s.reduced = append(s.reduced, w.Message)
		default:
			s.gaps[w.Collector] = append(s.gaps[w.Collector], w.Message)
		}
	}
	return s
}

// reason is why an empty section of a scan cannot be read as "the account has
// none". The zero value means the scan offers no such reason, and the
// emptiness then stands as a measurement.
type reason struct {
	text string
	// collector is set when the collector behind the section said it fell
	// short, which is the one case with warnings to quote.
	collector bool
	// whole is set when the reason is about the scan and not this section.
	whole bool
}

func (r reason) none() bool { return r.text == "" }

// why finds the reason for one collector's section. structural is a reason
// the caller read off the data itself. A unit that names no collector has no
// warnings of its own to consult, so only the other reasons apply to it.
func (s *scan) why(collector, structural string) reason {
	switch {
	case collector != "" && len(s.gaps[collector]) > 0:
		return reason{text: "the " + collector + " collector reported a gap", collector: true}
	case s.r.Profile == nil:
		// The runner stores a scan that died in the profile collector as a
		// finished run with no warning in it. Its empty sections are the
		// emptiest evidence there is.
		return reason{text: "it never read the account's profile", whole: true}
	case structural != "":
		return reason{text: structural}
	case len(s.reduced) > 0:
		return reason{text: "it was a reduced scan", whole: true}
	}
	return reason{}
}

// coverage says which of the two scans collected a unit.
type coverage struct{ from, to bool }

func (v coverage) both() bool { return v.from && v.to }

type comparer struct {
	from, to *scan
	res      Result
	// gapped names every collector that said it fell short on a unit one
	// scan did not collect. Its counters are left out later.
	gapped map[string]bool
	// quoted remembers the warnings already shown as evidence, so drift does
	// not show them a second time.
	quoted map[string]bool
	// unlike is set when the two scans are not the same kind of scan.
	unlike bool

	// Caveats are gathered in three piles and joined at the end, so that the
	// ones about a whole scan lead, whatever order the sections were visited
	// in.
	whole, specific []Caveat
	sweeps          []*sweep
}

// sweep gathers the units that one reason about a whole scan left
// uncollected. A scan run with no token leaves a handful of sections empty
// for one and the same reason, and saying so once per section would bury the
// caveats that are about a single section.
type sweep struct {
	whyFrom, whyTo string
	units          []unit
}

// Compare reports what differs between an older and a newer scan of one
// account.
//
// It is pure: it reads the two reports, changes neither, touches nothing else
// and returns its findings in a fixed order, so the same two reports always
// give the same result.
//
// A scan with no profile record is treated as one that never got going, and
// nothing is claimed from what it left empty.
func Compare(from, to *model.Report) Result {
	if from == nil {
		from = &model.Report{}
	}
	if to == nil {
		to = &model.Report{}
	}
	c := &comparer{
		from: newScan(from, "older"), to: newScan(to, "newer"),
		gapped: make(map[string]bool), quoted: make(map[string]bool),
	}
	c.res = Result{
		Target:   to.Target,
		From:     runOf(c.from),
		To:       runOf(c.to),
		Caveats:  []Caveat{},
		Sections: []Section{},
	}
	if c.res.Target == "" {
		c.res.Target = from.Target
	}

	c.scanCaveats()
	c.plans()
	c.repos()
	c.orgs()
	c.access()
	c.res.Advisories.Added, c.res.Advisories.Removed = presence(c, unitAdvisories, from.Advisories, to.Advisories, advisoryKey, advisoryRef)
	c.res.Emails.Added, c.res.Emails.Removed = presence(c, unitEmails, from.Emails, to.Emails, emailKey, emailRef)
	c.res.Identities.Added, c.res.Identities.Removed = presence(c, unitIdentities, from.Identities, to.Identities, identityKey, identityRef)
	c.res.Keys.Added, c.res.Keys.Removed = presence(c, unitKeys, from.Keys, to.Keys, keyKey, keyRef)
	c.signing()
	c.relations()
	c.contributions()
	c.elsewhere()
	c.removedCommits()
	c.snapshots()
	c.packages()
	c.issues()
	c.threads()
	c.extras()
	// The order of the last three matters. feeders can add to gapped, which
	// counters reads, and every section before drift may have quoted a
	// warning that drift must then not repeat.
	c.feeders()
	c.counters()
	c.drift()

	c.res.Caveats = append(c.res.Caveats, c.whole...)
	for _, sw := range c.sweeps {
		labels, about := make([]string, 0, len(sw.units)), make([]string, 0, len(sw.units))
		for _, u := range sw.units {
			labels, about = append(labels, u.label), append(about, u.id)
		}
		c.res.Caveats = append(c.res.Caveats, Caveat{About: about, Text: notCollected(joinAnd(labels), sw.whyFrom, sw.whyTo, "nothing is claimed about them")})
	}
	c.res.Caveats = append(c.res.Caveats, c.specific...)
	return c.res
}

// plans compares the options the two scans ran with, when both recorded
// them. A scan asked to read three repositories and one asked to read
// twenty five will differ in ways that have nothing to do with the account.
// Where a smaller option actually cut something short the collector says so
// and the section is handled on its own; this is the general warning for the
// differences no collector thought to mention.
func (c *comparer) plans() {
	from, to := c.from.r.Plan, c.to.r.Plan
	if from == nil || to == nil {
		// A scan from before plans were recorded. There is nothing to
		// compare, and the reader is not told the options matched.
		return
	}
	var before, after map[string]any
	if json.Unmarshal(from.Options, &before) != nil || json.Unmarshal(to.Options, &after) != nil {
		return
	}
	names := make([]string, 0, len(before)+len(after))
	for name := range before {
		names = append(names, name)
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var changed []string
	for _, name := range names {
		a, b := optionText(before[name]), optionText(after[name])
		if a == b {
			continue
		}
		// The name is a key out of a stored report and ends up in text that
		// renderers print unescaped, so one that does not look like an
		// option name is counted without being repeated.
		if !optionName.MatchString(name) {
			name = "an unrecognised option"
		}
		changed = append(changed, fmt.Sprintf("%s was %s and is %s", name, a, b))
	}
	if len(changed) == 0 {
		return
	}
	c.whole = append(c.whole, Caveat{
		Text: "The two scans ran with different options, so a difference below may come from how the scans were run and not from the account. " +
			"Changed between the older scan and the newer one: " + strings.Join(capped(changed, maxListed), "; ") + ".",
	})
}

// optionName is the shape of an option's name in a report.
var optionName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}$`)

// optionText prints one option value. Only the plain values an option can
// hold are printed as they are. The options come out of a stored report, and
// anything else is reported as present without being repeated, so that a
// tampered report cannot put its own text into the comparison.
func optionText(v any) string {
	switch x := v.(type) {
	case nil:
		return "unset"
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return "set"
	}
}

func runOf(s *scan) Run {
	return Run{StartedAt: s.r.StartedAt, Warnings: len(s.r.Warnings), ReducedWarnings: len(s.reduced)}
}

// caveat records a caveat about one section.
func (c *comparer) caveat(section, text string, evidence []string) {
	c.specific = append(c.specific, Caveat{About: []string{section}, Text: text, Evidence: evidence})
}

// quote returns warnings of one scan as evidence, labelled with where they
// came from, and remembers having shown them.
func (c *comparer) quote(s *scan, source string, msgs []string) []string {
	out := make([]string, 0, len(msgs))
	for i, m := range msgs {
		if i == maxQuotes {
			break
		}
		c.quoted[s.word+"\x00"+source+"\x00"+m] = true
		out = append(out, s.word+" scan, "+source+": "+m)
	}
	if more := len(msgs) - len(out); more > 0 {
		out = append(out, fmt.Sprintf("and %d more from the %s scan", more, s.word))
	}
	return out
}

// cover decides which scans collected a unit, given how many of its records
// each holds. A scan did not collect a unit when it holds none of its records
// and gives a reason for that. Where a scan did not, the caveat is recorded
// here, once, and the caller makes no claim that leans on that scan.
func (c *comparer) cover(u unit, nFrom, nTo int, structFrom, structTo string) coverage {
	var whyFrom, whyTo reason
	if nFrom == 0 {
		whyFrom = c.from.why(u.collector, structFrom)
	}
	if nTo == 0 {
		whyTo = c.to.why(u.collector, structTo)
	}
	cov := coverage{from: whyFrom.none(), to: whyTo.none()}
	if cov.both() {
		return cov
	}
	if (whyFrom.none() || whyFrom.whole) && (whyTo.none() || whyTo.whole) {
		c.sweep(u, whyFrom.text, whyTo.text)
		return cov
	}

	var evidence []string
	if whyFrom.collector {
		c.gapped[u.collector] = true
		evidence = append(evidence, c.quote(c.from, u.collector, c.from.gaps[u.collector])...)
	}
	if whyTo.collector {
		c.gapped[u.collector] = true
		evidence = append(evidence, c.quote(c.to, u.collector, c.to.gaps[u.collector])...)
	}
	c.caveat(u.id, notCollected(u.label, whyFrom.text, whyTo.text, u.disclaimer()), evidence)
	return cov
}

func (c *comparer) sweep(u unit, whyFrom, whyTo string) {
	for _, sw := range c.sweeps {
		if sw.whyFrom == whyFrom && sw.whyTo == whyTo {
			sw.units = append(sw.units, u)
			return
		}
	}
	c.sweeps = append(c.sweeps, &sweep{whyFrom: whyFrom, whyTo: whyTo, units: []unit{u}})
}

// notCollected words the one sentence every uncollected section gets. An
// empty reason means that scan did collect the subject.
func notCollected(subject, whyFrom, whyTo, disclaimer string) string {
	subject = capitalise(subject)
	switch {
	case whyFrom != "" && whyTo != "":
		return fmt.Sprintf("%s were not collected in either scan (older: %s; newer: %s), so they were not compared.", subject, whyFrom, whyTo)
	case whyTo != "":
		return fmt.Sprintf("%s were not collected in the newer scan (%s), so %s.", subject, whyTo, disclaimer)
	}
	return fmt.Sprintf("%s were not collected in the older scan (%s), so %s.", subject, whyFrom, disclaimer)
}

func (c *comparer) verdict(u unit, compared, changed bool, note string) {
	s := Section{ID: u.id, Label: u.label, Status: StatusIdentical, Note: note}
	switch {
	case !compared:
		s.Status, s.Note = StatusNotCompared, ""
	case changed:
		s.Status = StatusChanged
	}
	c.res.Sections = append(c.res.Sections, s)
}

// scanCaveats records what is true of a scan as a whole, before any section
// is looked at.
func (c *comparer) scanCaveats() {
	// GitHub hands a deleted or renamed account's name to whoever asks next.
	// Two scans of one name can therefore be scans of two accounts, and the
	// id is the only thing in a report that shows it.
	fp, tp := c.from.r.Profile, c.to.r.Profile
	if fp != nil && tp != nil && fp.ID != 0 && tp.ID != 0 && fp.ID != tp.ID {
		c.whole = append(c.whole, Caveat{Text: fmt.Sprintf("The account id behind this username changed between the scans (older: %d, newer: %d). "+
			"GitHub never changes the id of an account, so the two scans describe two different accounts that held the same name, "+
			"and every change below is a difference between those two accounts.", fp.ID, tp.ID)})
	}
	for _, s := range []*scan{c.from, c.to} {
		if s.r.Profile == nil {
			c.whole = append(c.whole, Caveat{Text: fmt.Sprintf("The %s scan holds no profile record. It stopped before it read the account, "+
				"which happens when the name no longer resolves or when the first step of the scan failed, "+
				"so every section it left empty is treated as not collected.", s.word)})
		}
	}
	c.reducedCaveat()
}

func (c *comparer) reducedCaveat() {
	nFrom, nTo := len(c.from.reduced), len(c.to.reduced)
	if nFrom+nTo == 0 {
		return
	}
	onlyFrom, onlyTo := unmatched(c.from.reduced, c.to.reduced)
	var text string
	switch {
	case nFrom == 0 || nTo == 0:
		small, full, n := c.from, c.to, nFrom
		if nFrom == 0 {
			small, full, n = c.to, c.from, nTo
		}
		c.unlike = true
		text = fmt.Sprintf("The %s scan was a reduced one (%s from its runner or its hosted wrapper) and the %s scan was not. "+
			"A reduced scan reads less of everything, so a record listed below as new or as gone may only be one the reduced scan never looked at.",
			small.word, plural(n, "warning", "warnings"), full.word)
	case nFrom != nTo || len(onlyFrom)+len(onlyTo) > 0:
		c.unlike = true
		text = fmt.Sprintf("Both scans were reduced, but not in the same way (runner or hosted warnings: %d in the older scan, %d in the newer). "+
			"They did not read the same things, so a record listed below as new or as gone may only reflect that.", nFrom, nTo)
	default:
		text = "Both scans were reduced ones, which read a sample of the account and not all of it. " +
			"A record can come or go between two samples without anything about the account having changed."
	}
	evidence := append(c.quote(c.from, "runner or hosted", c.from.reduced), c.quote(c.to, "runner or hosted", c.to.reduced)...)
	c.whole = append(c.whole, Caveat{Text: text, Evidence: evidence})
}

func (c *comparer) repos() {
	from, to := keyed(c.from.r.Repos, repoKey), keyed(c.to.r.Repos, repoKey)
	gone, fresh, _ := split(from, to)

	// A repository that left under one name and arrived under another, with
	// the same id, is one repository that was renamed or transferred. It is
	// taken out of both lists before anything else is decided about them.
	// Two reports are needed that both recorded ids: an older report has
	// none, and then nothing is guessed from a matching name or date.
	arrived := make(map[int64]string, len(fresh))
	for _, k := range fresh {
		if id := to[k].ID; id != 0 {
			arrived[id] = k
		}
	}
	renamed := make(map[string]bool)
	for _, k := range gone {
		k2, ok := arrived[from[k].ID]
		if from[k].ID == 0 || !ok {
			continue
		}
		c.res.Repos.Renamed = append(c.res.Repos.Renamed, RepoRename{From: repoRef(from[k]), To: repoRef(to[k2])})
		renamed[k], renamed[k2] = true, true
	}
	gone = slices.DeleteFunc(gone, func(k string) bool { return renamed[k] })
	fresh = slices.DeleteFunc(fresh, func(k string) bool { return renamed[k] })

	units := []unit{unitOwnedRepos, unitOrgRepos, unitSeenRepos}
	nFrom, nTo := countBy(from, repoUnit), countBy(to, repoUnit)
	cov := make(map[string]coverage, len(units))
	for i, u := range units {
		// Owned repositories are always accounted for. The other two kinds
		// only exist for some accounts and some scans, and a line about a
		// kind that neither scan holds would be noise in every comparison.
		if i > 0 && nFrom[u.id]+nTo[u.id] == 0 {
			continue
		}
		heldFrom, heldTo := nFrom[u.id], nTo[u.id]
		if u.id == unitSeenRepos.id {
			// A scan lists a repository under this kind only when it has no
			// contribution rows to say the same thing with. One that has the
			// rows did not skip these repositories, it holds them in another
			// form, and the rows are consulted below.
			heldFrom += len(c.from.r.RepoContribs)
			heldTo += len(c.to.r.RepoContribs)
		}
		cov[u.id] = c.cover(u, heldFrom, heldTo, "", "")
	}

	// A repository can be missing from a scan's inventory and still be named
	// in its contribution rows, which GitHub only produces for repositories
	// that exist and are public. A scan that names a repository there saw
	// it, so it is neither new to that scan nor gone from it. This is what
	// keeps a capped inventory, or one scan listing by commit search what the
	// other listed by contributions, from reading as repositories appearing
	// and vanishing.
	namedFrom, namedTo := contributedTo(c.from.r), contributedTo(c.to.r)
	changed := make(map[string]bool)
	for _, r := range c.res.Repos.Renamed {
		changed[repoUnit(to[strings.ToLower(r.To.FullName)]).id] = true
	}
	for _, k := range gone {
		u := repoUnit(from[k])
		if namedTo[k] || !cov[u.id].to {
			continue
		}
		c.res.Repos.Removed = append(c.res.Repos.Removed, repoRef(from[k]))
		changed[u.id] = true
	}
	for _, k := range fresh {
		u := repoUnit(to[k])
		if namedFrom[k] || !cov[u.id].from {
			continue
		}
		c.res.Repos.Added = append(c.res.Repos.Added, repoRef(to[k]))
		changed[u.id] = true
	}
	for _, u := range units {
		if v, ok := cov[u.id]; ok {
			c.verdict(u, v.both(), changed[u.id], "")
		}
	}
}

func (c *comparer) orgs() {
	from, to := keyed(c.from.r.Orgs, orgKey), keyed(c.to.r.Orgs, orgKey)
	gone, fresh, kept := split(from, to)
	nFrom, nTo := countBy(from, orgUnit), countBy(to, orgUnit)

	listed := c.cover(unitListedOrgs, nFrom[unitListedOrgs.id], nTo[unitListedOrgs.id], "", "")
	// Most accounts have no inferred organization in either scan, and then
	// there is nothing to say about them.
	hasInferred := nFrom[unitInferredOrgs.id]+nTo[unitInferredOrgs.id] > 0
	var inferred coverage
	if hasInferred {
		inferred = c.cover(unitInferredOrgs, nFrom[unitInferredOrgs.id], nTo[unitInferredOrgs.id], noTrail(c.from.r), noTrail(c.to.r))
	}
	coverOf := func(o model.Org) coverage {
		if isInferred(o) {
			return inferred
		}
		return listed
	}

	var listedChanged, inferredChanged bool
	mark := func(o model.Org) {
		if isInferred(o) {
			inferredChanged = true
		} else {
			listedChanged = true
		}
	}
	out := &c.res.Orgs
	for _, k := range gone {
		if o := from[k]; coverOf(o).to {
			out.Removed = append(out.Removed, orgRef(o))
			mark(o)
		}
	}
	for _, k := range fresh {
		o := to[k]
		if !coverOf(o).from {
			continue
		}
		if isInferred(o) {
			out.NewlyInferred = append(out.NewlyInferred, orgRef(o))
		} else {
			out.Added = append(out.Added, orgRef(o))
		}
		mark(o)
	}
	for _, k := range kept {
		a, b := from[k], to[k]
		// "inferred" only means "not publicly listed" in a scan that read the
		// public list. When the listing failed, every organization falls back
		// to inferred, and that is not a membership going private.
		if strings.EqualFold(a.Membership, b.Membership) || !listed.both() {
			continue
		}
		out.MembershipChanged = append(out.MembershipChanged, MembershipChange{Login: b.Login, Name: b.Name, From: a.Membership, To: b.Membership})
		listedChanged = true
	}
	c.verdict(unitListedOrgs, listed.both(), listedChanged, "")
	if hasInferred {
		c.verdict(unitInferredOrgs, inferred.both(), inferredChanged, "")
	}
}

// presence compares a section whose records are simply there or not.
func presence[T, R any](c *comparer, u unit, from, to []T, key func(T) string, ref func(T) R) (added, removed []R) {
	cov := c.cover(u, len(from), len(to), "", "")
	if cov.both() {
		a, b := keyed(from, key), keyed(to, key)
		gone, fresh, _ := split(a, b)
		for _, k := range gone {
			removed = append(removed, ref(a[k]))
		}
		for _, k := range fresh {
			added = append(added, ref(b[k]))
		}
	}
	c.verdict(u, cov.both(), len(added)+len(removed) > 0, "")
	return added, removed
}

func (c *comparer) relations() {
	u := unitRelations
	cov := c.cover(u, len(c.from.r.Relations), len(c.to.r.Relations), "", "")
	if !cov.both() {
		c.verdict(u, false, false, "")
		return
	}
	from, to := keyed(c.from.r.Relations, relationKey), keyed(c.to.r.Relations, relationKey)
	gone, fresh, kept := split(from, to)

	out := &c.res.Relations
	for _, k := range fresh {
		out.Entered = append(out.Entered, relationRef(to[k]))
	}
	for _, k := range gone {
		out.Dropped = append(out.Dropped, relationRef(from[k]))
	}
	// Strongest first. The sorts are stable and the lists arrive in login
	// order, so equal scores stay in a fixed order.
	strongest := func(refs []RelationRef) {
		sort.SliceStable(refs, func(i, j int) bool { return refs[i].Score > refs[j].Score })
	}
	strongest(out.Entered)
	strongest(out.Dropped)

	var moves []RelationMove
	for _, k := range kept {
		a, b := from[k], to[k]
		m := RelationMove{
			Login: b.Login, Name: b.Name,
			FromScore: a.Score, ToScore: b.Score, Change: b.Score - a.Score,
			FromBand: band(a), ToBand: band(b),
		}
		if math.Abs(m.Change) < scoreNoise && m.FromBand == m.ToBand {
			continue
		}
		moves = append(moves, m)
	}
	sort.SliceStable(moves, func(i, j int) bool { return math.Abs(moves[i].Change) > math.Abs(moves[j].Change) })
	if len(moves) > MaxRelationMoves {
		out.MoreMoves = len(moves) - MaxRelationMoves
		moves = moves[:MaxRelationMoves]
	}
	out.Moves = moves
	c.verdict(u, true, len(out.Entered)+len(out.Dropped)+len(out.Moves) > 0, "")
}

func (c *comparer) contributions() {
	u := unitContribs
	cov := c.cover(u, len(c.from.r.Contribs), len(c.to.r.Contribs), "", "")
	if !cov.both() {
		c.verdict(u, false, false, "")
		return
	}
	from, to := byYear(c.from.r.Contribs), byYear(c.to.r.Contribs)
	latest := math.MinInt
	years := make([]int, 0, len(from)+len(to))
	for y := range from {
		years = append(years, y)
		if y > latest {
			latest = y
		}
	}
	for y := range to {
		if _, ok := from[y]; !ok {
			years = append(years, y)
		}
	}
	sort.Sort(sort.Reverse(sort.IntSlice(years)))

	out := &c.res.Contribs
	var onlyFrom, onlyTo []int
	for _, y := range years {
		a, inFrom := from[y]
		b, inTo := to[y]
		switch {
		case inFrom && inTo:
			ch := YearChange{
				Year:    y,
				Commits: delta(a.Commits, b.Commits),
				PRs:     delta(a.PRs, b.PRs),
				Reviews: delta(a.Reviews, b.Reviews),
				Private: delta(a.PrivateContributions, b.PrivateContributions),
			}
			if ch.Commits.Change != 0 || ch.PRs.Change != 0 || ch.Reviews.Change != 0 || ch.Private.Change != 0 {
				out.Years = append(out.Years, ch)
			}
		case inTo && len(from) > 0 && y > latest:
			// A year past the older scan's last one is the calendar moving
			// on, which is the only way a year can honestly be new.
			out.NewYears = append(out.NewYears, YearTotals{Year: y, Commits: b.Commits, PRs: b.PRs, Reviews: b.Reviews, Private: b.PrivateContributions})
		case inTo:
			onlyTo = append(onlyTo, y)
		default:
			onlyFrom = append(onlyFrom, y)
		}
	}

	// Any other year held by one scan alone was not walked by the other: a
	// different --since, or a window that failed. A calendar year does not
	// come and go, so that is never a change in the account.
	lone := len(onlyFrom) + len(onlyTo)
	note := ""
	if lone > 0 {
		var parts []string
		if len(onlyFrom) > 0 {
			parts = append(parts, listYears(onlyFrom)+" (older scan only)")
		}
		if len(onlyTo) > 0 {
			parts = append(parts, listYears(onlyTo)+" (newer scan only)")
		}
		c.caveat(u.id, "Contribution years that only one scan read were not compared: "+strings.Join(parts, "; ")+
			". A year a scan did not walk says nothing about the account.", nil)
		note = fmt.Sprintf("%d of %d years compared", len(years)-lone, len(years))
	}
	c.verdict(u, lone == 0 || len(years) > lone, len(out.Years)+len(out.NewYears) > 0, note)
}

// notRun gives the reason a scan could not hold one of the younger sections,
// read off the plan it recorded.
//
// Reports began recording their plan in schema 2, and every collector that
// fills one of these sections was written after that. So a report with no
// plan is older than the section, and what it does not hold there measures
// nothing. A report that does record a plan names the collectors that ran,
// which settles it outright: a section none of whose collectors are in that
// list was not collected, whether they were skipped by request or the version
// that ran did not have them yet.
func notRun(r *model.Report, collectors ...string) string {
	if r.Plan == nil {
		return "it records no plan, so it was stored before this section existed"
	}
	skipped := 0
	for _, name := range collectors {
		switch {
		case slices.Contains(r.Plan.Collectors, name):
			return ""
		case slices.Contains(r.Plan.Skipped, name):
			skipped++
		}
	}
	if len(collectors) == 1 {
		if skipped == 1 {
			return "the " + collectors[0] + " collector was skipped"
		}
		return "the " + collectors[0] + " collector did not run"
	}
	if skipped == len(collectors) {
		return "the " + joinAnd(collectors) + " collectors were skipped"
	}
	return "the " + joinAnd(collectors) + " collectors did not run"
}

// elsewhere compares the accounts and pages outside GitHub.
//
// This is where the strongest finding about an account elsewhere lives. An
// account that was tied to this one by a shared name and is now tied to it by
// a proof is not one more row: it is a lead that has become a fact. The
// reverse, a proof that has stopped verifying, is worth as much and means the
// opposite, so the two are never put in one list.
func (c *comparer) elsewhere() {
	from, to := c.from.r.Presence, c.to.r.Presence
	if len(from)+len(to) == 0 {
		// Most accounts are found nowhere else by either scan, and a line
		// about a section neither scan holds would be in every comparison.
		return
	}
	cov := c.cover(unitPresence, len(from), len(to),
		notRun(c.from.r, presenceFillers...), notRun(c.to.r, presenceFillers...))
	if !cov.both() {
		c.verdict(unitPresence, false, false, "")
		return
	}
	a, b := keyed(from, presenceKey), keyed(to, presenceKey)
	gone, fresh, kept := split(a, b)
	out := &c.res.Presence
	for _, k := range fresh {
		out.Added = append(out.Added, presenceRef(b[k]))
	}
	for _, k := range gone {
		out.Removed = append(out.Removed, presenceRef(a[k]))
	}
	for _, k := range kept {
		was, is := a[k], b[k]
		if strings.EqualFold(was.Basis, is.Basis) {
			continue
		}
		out.BasisChanged = append(out.BasisChanged, PresenceBasisChange{
			Platform: is.Platform, Handle: is.Handle, URL: is.URL,
			From: was.Basis, To: is.Basis,
			Stronger: basisOrder(is.Basis) < basisOrder(was.Basis),
		})
	}
	c.verdict(unitPresence, true, len(out.Added)+len(out.Removed)+len(out.BasisChanged) > 0, "")
}

// removedCommits compares the commits a push took out of a branch.
func (c *comparer) removedCommits() {
	from, to := c.from.r.Removed, c.to.r.Removed
	if len(from)+len(to) == 0 {
		return
	}
	cov := c.cover(unitRemoved, len(from), len(to), notRun(c.from.r, "removed"), notRun(c.to.r, "removed"))
	if !cov.both() {
		c.verdict(unitRemoved, false, false, "")
		return
	}
	a, b := keyed(from, removedKey), keyed(to, removedKey)
	gone, fresh, _ := split(a, b)
	out := &c.res.Removed
	for _, k := range fresh {
		out.Added = append(out.Added, removedRef(b[k]))
	}
	// A row the newer scan does not list is not a commit that came back. These
	// are read from the public events feed, which holds about 300 events and
	// reaches back about 90 days, so a push leaves the feed by ageing out of
	// it. The count is kept so that the two lists add up for a reader, and
	// that is all it is offered as.
	out.Gone = len(gone)
	c.verdict(unitRemoved, true, len(out.Added)+out.Gone > 0, "")
}

// snapshots compares the archived copies of the profile page.
//
// A fresh copy of a page is not news: the archive crawls on its own. What the
// copies are read for is the display name each one carried, so this reports
// the newest name each scan saw and counts the rest.
func (c *comparer) snapshots() {
	from, to := c.from.r.Snapshots, c.to.r.Snapshots
	if len(from)+len(to) == 0 {
		return
	}
	cov := c.cover(unitSnapshots, len(from), len(to), notRun(c.from.r, "web"), notRun(c.to.r, "web"))
	if !cov.both() {
		c.verdict(unitSnapshots, false, false, "")
		return
	}
	a, b := keyed(from, snapshotKey), keyed(to, snapshotKey)
	gone, fresh, _ := split(a, b)
	out := &c.res.Snapshots
	out.Added, out.Gone = len(fresh), len(gone)

	was, is := newestName(from), newestName(to)
	if was.Name != "" && is.Name != "" && was.Name != is.Name {
		out.NameChange = &SnapshotNameChange{From: was.Name, FromAt: was.At, To: is.Name, ToAt: is.At}
	}
	c.verdict(unitSnapshots, true, out.NameChange != nil || out.Added+out.Gone > 0, "")
}

// newestName is the latest capture that read a display name off the page and
// that belongs to this account.
//
// A capture older than the account is somebody else's: GitHub hands a name on
// when its holder gives it up, and the web collector marks such a capture
// inferred for that reason. Reading a name off one of those and calling the
// difference a rename would be a claim about two people.
func newestName(shots []model.Snapshot) model.Snapshot {
	var best model.Snapshot
	for _, s := range shots {
		if s.Name == "" || s.Prov.Confidence != model.Verified {
			continue
		}
		if best.Name == "" || s.At.After(best.At) {
			best = s
		}
	}
	return best
}

// packages compares what the account publishes to package registries.
func (c *comparer) packages() {
	from, to := c.from.r.Packages, c.to.r.Packages
	if len(from)+len(to) == 0 {
		return
	}
	cov := c.cover(unitPackages, len(from), len(to), notRun(c.from.r, "packages"), notRun(c.to.r, "packages"))
	if !cov.both() {
		c.verdict(unitPackages, false, false, "")
		return
	}
	a, b := keyed(from, packageKey), keyed(to, packageKey)
	gone, fresh, kept := split(a, b)
	out := &c.res.Packages
	for _, k := range fresh {
		out.Added = append(out.Added, packageRef(b[k]))
	}
	for _, k := range gone {
		out.Removed = append(out.Removed, packageRef(a[k]))
	}
	for _, k := range kept {
		was, is := a[k], b[k]
		// A version one of the two scans never read is not a version that
		// stayed where it was.
		if was.Version == "" || is.Version == "" || was.Version == is.Version {
			continue
		}
		out.VersionChanged = append(out.VersionChanged, PackageVersionChange{
			Registry: is.Registry, Name: is.Name, From: was.Version, To: is.Version,
		})
	}
	c.verdict(unitPackages, true, len(out.Added)+len(out.Removed)+len(out.VersionChanged) > 0, "")
}

// issues compares the issue threads the account opened or commented in.
func (c *comparer) issues() {
	from, to := c.from.r.Issues, c.to.r.Issues
	if len(from)+len(to) == 0 {
		return
	}
	cov := c.cover(unitIssues, len(from), len(to), notRun(c.from.r, "issues"), notRun(c.to.r, "issues"))
	if !cov.both() {
		c.verdict(unitIssues, false, false, "")
		return
	}
	a, b := keyed(from, issueKey), keyed(to, issueKey)
	gone, fresh, kept := split(a, b)
	out := &c.res.Issues
	for _, k := range fresh {
		out.Added = append(out.Added, issueRef(b[k]))
	}
	for _, k := range gone {
		out.Removed = append(out.Removed, issueRef(a[k]))
	}
	for _, k := range kept {
		was, is := a[k], b[k]
		// A state one scan did not record is not a state that held still.
		if was.State == "" || is.State == "" || strings.EqualFold(was.State, is.State) {
			continue
		}
		out.StateChanged = append(out.StateChanged, IssueStateChange{
			Repo: is.Repo, Number: is.Number, Title: is.Title, From: was.State, To: is.State,
		})
	}
	c.verdict(unitIssues, true, len(out.Added)+len(out.Removed)+len(out.StateChanged) > 0, "")
}

// threads compares the two sections read out of search results: the threads
// somebody else named the account in, and the discussions it took part in.
// Only what is new is listed. Both searches are capped and ordered, so a
// thread the newer scan does not hold is as likely to be one it never reached
// as one that went away.
func (c *comparer) threads() {
	c.res.Mentions = threadChanges(c, unitMentions, c.from.r.Mentions, c.to.r.Mentions, mentionKey, mentionRef)
	c.res.Discussions = threadChanges(c, unitDiscussions, c.from.r.Discussions, c.to.r.Discussions, discussionKey, discussionRef)
}

func threadChanges[T any](c *comparer, u unit, from, to []T, key func(T) string, ref func(T) ThreadRef) ThreadChanges {
	var out ThreadChanges
	if len(from)+len(to) == 0 {
		return out
	}
	cov := c.cover(u, len(from), len(to), notRun(c.from.r, u.collector), notRun(c.to.r, u.collector))
	if !cov.both() {
		c.verdict(u, false, false, "")
		return out
	}
	a, b := keyed(from, key), keyed(to, key)
	gone, fresh, _ := split(a, b)
	for _, k := range fresh {
		out.Added = append(out.Added, ref(b[k]))
	}
	out.Gone = len(gone)
	c.verdict(u, true, len(out.Added)+out.Gone > 0, "")
	return out
}

// extras compares what the account says about itself. None of it is a
// finding: a status line is often a sentence about the week, and the pinned
// list is rearranged for fun. It is compared because a reader holding two
// scans of one account wants to see it, and because a pronoun or a programme
// badge arriving is part of the picture.
func (c *comparer) extras() {
	from, to := c.from.r.Extras, c.to.r.Extras
	if from == nil && to == nil {
		return
	}
	nFrom, nTo := 0, 0
	if from != nil {
		nFrom = 1
	}
	if to != nil {
		nTo = 1
	}
	cov := c.cover(unitExtras, nFrom, nTo, extrasMissing(c.from.r), extrasMissing(c.to.r))
	if !cov.both() {
		c.verdict(unitExtras, false, false, "")
		return
	}
	was, is := extrasOf(from), extrasOf(to)
	out := &c.res.Extras
	for _, f := range []struct{ field, from, to string }{
		{"pronouns", was.Pronouns, is.Pronouns},
		{"status", was.Status, is.Status},
	} {
		if f.from != f.to {
			out.Text = append(out.Text, TextChange{Field: f.field, From: f.from, To: f.to})
		}
	}
	// The lists are compared as sets. The pinned list is in the order the
	// account arranged it, and rearranging six repositories is not something
	// a reader needs told.
	for _, f := range []struct {
		field    string
		from, to []string
	}{
		{"programmes GitHub lists", was.Flags, is.Flags},
		{"pinned", was.Pinned, is.Pinned},
		{"sponsoring", was.Sponsoring, is.Sponsoring},
	} {
		added, removed := listDiff(f.from, f.to)
		if len(added)+len(removed) > 0 {
			out.Lists = append(out.Lists, ListChange{Field: f.field, Added: added, Removed: removed})
		}
	}
	// Sponsors is the one number here that can say it was not read. The
	// others are plain ints, so a scan that did not reach them stores a zero
	// that cannot be told from a measured zero: they are shown as numbers
	// moving and never described as something gained or lost.
	if was.Sponsors != nil && is.Sponsors != nil && *was.Sponsors != *is.Sponsors {
		out.Counts = append(out.Counts, CountChange{Field: "sponsors", From: *was.Sponsors, To: *is.Sponsors, Change: *is.Sponsors - *was.Sponsors})
	}
	for _, f := range []struct {
		field    string
		from, to int
	}{
		{"accounts sponsored", was.SponsoringTotal, is.SponsoringTotal},
		{"repositories watched", was.Watching, is.Watching},
	} {
		if f.from != f.to {
			out.Counts = append(out.Counts, CountChange{Field: f.field, From: f.from, To: f.to, Change: f.to - f.from})
		}
	}
	c.verdict(unitExtras, true, len(out.Text)+len(out.Lists)+len(out.Counts) > 0, "")
}

// extrasMissing is the reason a scan holds no extras record. Everything in
// the section is read through the GraphQL API, which a scan with no token
// cannot call at all, so a scan that ran anonymously has none of it, and that
// is not the account having cleared its profile.
func extrasMissing(r *model.Report) string {
	if why := notRun(r, "declared"); why != "" {
		return why
	}
	if r.Plan != nil && r.Plan.Anonymous {
		return "it ran with no token, and everything in this section needs the GraphQL API"
	}
	return ""
}

func extrasOf(e *model.Extras) model.Extras {
	if e == nil {
		return model.Extras{}
	}
	return *e
}

// listDiff compares two lists as sets, in the order the newer scan holds
// them for what arrived and the older one for what went.
func listDiff(from, to []string) (added, removed []string) {
	in := func(items []string) map[string]bool {
		out := make(map[string]bool, len(items))
		for _, s := range items {
			out[strings.ToLower(strings.TrimSpace(s))] = true
		}
		return out
	}
	before, after := in(from), in(to)
	for _, s := range to {
		if !before[strings.ToLower(strings.TrimSpace(s))] {
			added = append(added, s)
		}
	}
	for _, s := range from {
		if !after[strings.ToLower(strings.TrimSpace(s))] {
			removed = append(removed, s)
		}
	}
	return added, removed
}

// access compares the repositories where GitHub marks the account as standing
// above a contributor.
//
// The comparison rests on two things about that mark. A scan reads it off the
// threads and comments it holds, which are capped lists, so a row can be
// missing from a scan that only did not reach the thread. And, measured
// before this was written, the mark is the author's standing at the moment it
// is read and not at the moment the thread was written: threads of the same
// month in one repository read MEMBER for an account that is a member today
// and CONTRIBUTOR for maintainers who have left since. So a thread the
// account opened, read by a scan, says where the account stood in that
// repository when that scan ran.
//
// That settles whether a row that came or went is the standing changing or
// the sample moving. The scan that lacks the row is asked whether it read a
// thread the account opened in the same repository. A mark above a
// contributor there means it saw the standing, and the row is no news. A
// lower mark means the standing really differs. No thread at all means
// nothing can be said beyond the row itself, and nothing is.
func (c *comparer) access() {
	from, to := c.from.r.Access, c.to.r.Access
	if len(from)+len(to) == 0 {
		// Neither scan found the account standing above a contributor
		// anywhere, or neither looked. A line about a section neither holds
		// would be in every comparison of scans from before the collector.
		return
	}
	cov := c.cover(unitAccess, len(from), len(to), notRun(c.from.r, "access"), notRun(c.to.r, "access"))
	if !cov.both() {
		c.verdict(unitAccess, false, false, "")
		return
	}
	a, b := keyed(from, accessKey), keyed(to, accessKey)
	gone, fresh, kept := split(a, b)
	before, after := threadMarks(c.from.r), threadMarks(c.to.r)
	out := &c.res.Access
	for _, k := range fresh {
		ref := accessRef(b[k])
		switch before[k] {
		case markAbove:
			// The older scan read the mark itself and listed no row for it,
			// so the standing is not new, whatever kept the row out.
			continue
		case markBelow:
			ref.WasLower = true
		}
		if unlisted(b[k]) {
			out.NewUnlisted = append(out.NewUnlisted, ref)
		} else {
			out.Added = append(out.Added, ref)
		}
	}
	for _, k := range gone {
		switch after[k] {
		case markAbove:
			// The newer scan still reads the mark on a thread of its own, so
			// the standing is still there and only the row is missing.
		case markBelow:
			out.Unmarked = append(out.Unmarked, accessRef(a[k]))
		default:
			out.Gone = append(out.Gone, accessRef(a[k]))
		}
	}
	for _, k := range kept {
		was, is := a[k], b[k]
		// A standing one scan did not record is not a standing that moved.
		if strings.TrimSpace(was.Standing) == "" || strings.TrimSpace(is.Standing) == "" {
			continue
		}
		moved := !strings.EqualFold(was.Standing, is.Standing)
		// The collaborator mark both times, with the owner's public member
		// list answering differently, is a change as well. That answer is
		// what makes a row access with no public membership, which the
		// report of the newer scan leads with, so a comparison that called
		// the two rows identical would contradict the reports it compares. A
		// list either scan did not check is not a list that changed its
		// answer.
		relisted := !moved && isCollaborator(is.Standing) &&
			was.OrgPublic != nil && is.OrgPublic != nil && *was.OrgPublic != *is.OrgPublic
		if !moved && !relisted {
			continue
		}
		out.StandingChanged = append(out.StandingChanged, AccessStandingChange{
			Repo: is.Repo, Owner: is.Owner, From: was.Standing, To: is.Standing,
			FromOrgPublic: copyBool(was.OrgPublic), ToOrgPublic: copyBool(is.OrgPublic),
		})
	}
	c.verdict(unitAccess, true,
		len(out.NewUnlisted)+len(out.Added)+len(out.StandingChanged)+len(out.Unmarked)+len(out.Gone) > 0, "")
}

// What a scan's own threads say about the account's standing in one
// repository. The zero value is a scan that read nothing there.
const (
	markUnread = iota
	markBelow
	markAbove
)

// threadMarks reads, per repository, the standing GitHub printed on the
// threads the account itself opened: its pull requests, and the issues it
// opened. An issue it only commented in carries the standing of whoever
// opened it, which says nothing about the account.
//
// One mark above a contributor settles a repository: the scan saw the account
// standing there. Failing that, a mark at or below a contributor says the
// scan looked and found it standing no higher.
func threadMarks(r *model.Report) map[string]int {
	out := make(map[string]int)
	note := func(repo, association string) {
		k := strings.ToLower(strings.TrimSpace(repo))
		if level := markLevel(association); k != "" && level > out[k] {
			out[k] = level
		}
	}
	for _, p := range r.PRs {
		note(p.Repo, p.Association)
	}
	for _, i := range r.Issues {
		if strings.EqualFold(i.Role, "opened") {
			note(i.Repo, i.Association)
		}
	}
	return out
}

// markLevel sorts GitHub's words for an author's standing into the two sides
// of the line an access row is drawn at. A thread that carries no word, or
// one this version does not know, settles nothing: only a word GitHub is
// known to use may be the grounds for saying a standing changed.
func markLevel(association string) int {
	switch strings.ToUpper(strings.TrimSpace(association)) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return markAbove
	case "CONTRIBUTOR", "FIRST_TIME_CONTRIBUTOR", "FIRST_TIMER", "NONE":
		return markBelow
	}
	return markUnread
}

// signing compares the keys read out of the signatures on the account's
// commits.
//
// Little is claimed here, on purpose. The keys follow the commits a scan
// read, so a key arriving or leaving is the sample as often as it is the
// account. The one change that does not depend on the sample is what the
// profile says about a key both scans read: listed then and not listed now is
// the account no longer showing a key its commits are signed with.
func (c *comparer) signing() {
	from, to := c.from.r.Signing, c.to.r.Signing
	if len(from)+len(to) == 0 {
		// Most accounts sign nothing, and a scan from before signatures were
		// read holds no key either way.
		return
	}
	cov := c.cover(unitSigning, len(from), len(to), signaturesUnread(c.from.r), signaturesUnread(c.to.r))
	if !cov.both() {
		c.verdict(unitSigning, false, false, "")
		return
	}
	a, b := keyed(from, signingKey), keyed(to, signingKey)
	gone, fresh, kept := split(a, b)
	out := &c.res.Signing
	for _, k := range fresh {
		if isWebKey(b[k]) {
			out.Web = append(out.Web, signingRef(b[k]))
		} else {
			out.Added = append(out.Added, signingRef(b[k]))
		}
	}
	// Counted, and offered as nothing more: see SigningChanges.Gone.
	out.Gone = len(gone)
	for _, k := range kept {
		was, is := a[k], b[k]
		// GitHub's own key is on nobody's profile, so there is no listing of
		// it to change. And a listing either scan could not check is not a
		// listing that changed: nil is neither answer.
		if isWebKey(is) || was.Listed == nil || is.Listed == nil || *was.Listed == *is.Listed {
			continue
		}
		if *is.Listed {
			out.Listed = append(out.Listed, signingRef(is))
		} else {
			out.Unlisted = append(out.Unlisted, signingRef(is))
		}
	}
	c.verdict(unitSigning, true, len(out.Unlisted)+len(out.Listed)+len(out.Added)+len(out.Web)+out.Gone > 0, "")
}

// signaturesUnread gives the reason a scan could not hold a signing key, read
// off the scan itself.
//
// The plan cannot settle this the way it does for the other young sections.
// Keys are summarised by the commits collector, which is far older than the
// reading of signatures: a report stored before that ran the collector, names
// it in its plan, and holds no key because nobody looked. Read as a
// measurement, that emptiness would make every key in a newer scan a new one.
//
// The commits say whether anybody looked. A scan that read signatures leaves
// a trace on them: the kind and the key on a signed commit, and GitHub's
// verdict on every commit it examined, "unsigned" among them. A scan whose
// commits carry none of the three never read a signature: it was stored
// before they were read, or its commits come from search, which returns
// neither (only the walk of a repository's own commits does). A scan with no
// commits had nothing to read one out of.
//
// The warnings of the commits collector are deliberately not asked. They say
// which repositories were walked. That bends a list of keys whether it is
// empty or not, and drift is where the reader is shown it.
func signaturesUnread(r *model.Report) string {
	if why := notRun(r, "commits"); why != "" {
		return why
	}
	if len(r.Commits) == 0 {
		return "it holds no commits to read signatures out of"
	}
	for _, c := range r.Commits {
		if c.SigKind != "" || c.SigKey != "" || c.SigReason != "" {
			return ""
		}
	}
	return "none of its commits records a signature or GitHub's verdict on one: it predates their reading, or its commits come from search, which returns neither"
}

// feeders looks at the sections this package never itemises but that other
// sections are read from. One scan holding them and the other not is no
// finding in itself, yet it bends the findings that depend on them.
func (c *comparer) feeders() {
	for _, f := range []struct {
		u          unit
		nFrom, nTo int
		reach      string
	}{
		{unitCommits, len(c.from.r.Commits), len(c.to.r.Commits),
			"Email addresses, relationships and inferred organizations are partly read from commits"},
		{unitPRs, len(c.from.r.PRs), len(c.to.r.PRs),
			"Relationship scores count pull requests"},
	} {
		var whyFrom, whyTo reason
		if f.nFrom == 0 {
			whyFrom = c.from.why(f.u.collector, "")
		}
		if f.nTo == 0 {
			whyTo = c.to.why(f.u.collector, "")
		}
		// Two scans that both lack them stand on the same footing, and so do
		// two that both hold them.
		if whyFrom.none() == whyTo.none() {
			continue
		}
		short, why := c.from, whyFrom
		if !whyTo.none() {
			short, why = c.to, whyTo
		}
		// A scan that fell short as a whole has its own caveat, which already
		// says it read less of everything.
		if !why.collector {
			continue
		}
		c.gapped[f.u.collector] = true
		c.caveat(f.u.id, fmt.Sprintf("%s were not collected in the %s scan (%s). %s, so a change listed for those may only reflect that.",
			capitalise(f.u.label), short.word, why.text, f.reach), c.quote(short, f.u.collector, short.gaps[f.u.collector]))
	}
}

func (c *comparer) counters() {
	from, to := keyed(c.from.r.Stats, counterKey), keyed(c.to.r.Stats, counterKey)
	gone, fresh, kept := split(from, to)

	var left []string
	for _, k := range gone {
		left = append(left, "only the older scan has it: "+counterName(from[k]))
	}
	for _, k := range fresh {
		left = append(left, "only the newer scan has it: "+counterName(to[k]))
	}
	lone := len(left)
	compared := 0
	for _, k := range kept {
		a, b := from[k], to[k]
		// A collector that did not read what it counts can still print a
		// number. The emails collector reports "Alternate identities: 0"
		// when the pivot was switched off, and 3 falling to 0 would then be
		// a setting presented as a finding.
		if c.gapped[b.Collector] {
			left = append(left, "its collector fell short in one scan: "+counterName(b))
			continue
		}
		compared++
		if a.Value == b.Value && a.Text == b.Text {
			continue
		}
		c.res.Counters = append(c.res.Counters, CounterChange{
			Collector: b.Collector, Label: b.Label,
			From: a.Value, To: b.Value, Change: b.Value - a.Value,
			FromText: a.Text, ToText: b.Text,
		})
	}
	total := compared + len(left)
	if total == 0 {
		return
	}
	note := ""
	if len(left) > 0 {
		c.caveat(unitCounters.id, fmt.Sprintf("Counters left out of the comparison: %d of %d (%d found in only one scan, %d counted by a collector that fell short in one scan). "+
			"A number one scan never produced, or produced without reading what it counts, is not a change.",
			len(left), total, lone, len(left)-lone), capped(left, maxQuotes))
		note = fmt.Sprintf("%d of %d compared", compared, total)
	}
	c.verdict(unitCounters, compared > 0, len(c.res.Counters) > 0, note)
}

// drift is the last line of defence, for the gaps that leave a section
// populated. A scan capped at fifty repositories, or one that lost a year of
// contributions to a failed request, still holds records, so nothing above
// catches it, and what it is missing would read as removed. The scans say
// where they fell short in their warnings, so when the two do not tell the
// same story the reader is shown the difference.
func (c *comparer) drift() {
	// Two scans of different kinds disagree in nearly every warning, and the
	// reader has already been told that in stronger words.
	if c.unlike {
		return
	}
	var collectors, evidence []string
	for _, name := range watched {
		onlyFrom, onlyTo := unmatched(c.from.gaps[name], c.to.gaps[name])
		before := len(evidence)
		for _, side := range []struct {
			s    *scan
			msgs []string
		}{{c.from, onlyFrom}, {c.to, onlyTo}} {
			for _, m := range side.msgs {
				if !c.quoted[side.s.word+"\x00"+name+"\x00"+m] {
					evidence = append(evidence, side.s.word+" scan only, "+name+": "+m)
				}
			}
		}
		if len(evidence) > before {
			collectors = append(collectors, name)
		}
	}
	if len(collectors) == 0 {
		return
	}
	c.specific = append(c.specific, Caveat{
		Text: "The two scans did not report the same gaps. Collectors that warned in one scan and not in the other: " +
			strings.Join(collectors, ", ") + ". A record can appear or vanish only because one scan read less than the other, " +
			"so weigh the changes below against the warnings quoted here.",
		Evidence: capped(evidence, maxListed),
	})
}

// unmatched returns the warnings of each list that the other list has no
// counterpart for. Two warnings are counterparts when they differ only in
// their numbers: "31 others were not walked" and "34 others were not walked"
// are one gap reported twice, not two gaps.
func unmatched(a, b []string) (onlyA, onlyB []string) {
	shapes := func(msgs []string) map[string]bool {
		out := make(map[string]bool, len(msgs))
		for _, m := range msgs {
			out[shape(m)] = true
		}
		return out
	}
	inA, inB := shapes(a), shapes(b)
	for _, m := range a {
		if !inB[shape(m)] {
			onlyA = append(onlyA, m)
		}
	}
	for _, m := range b {
		if !inA[shape(m)] {
			onlyB = append(onlyB, m)
		}
	}
	return onlyA, onlyB
}

// shape is a warning with every run of digits collapsed to one placeholder.
func shape(msg string) string {
	var b strings.Builder
	inNumber := false
	for _, r := range msg {
		if r >= '0' && r <= '9' {
			if !inNumber {
				b.WriteByte('N')
			}
			inNumber = true
			continue
		}
		inNumber = false
		b.WriteRune(r)
	}
	return b.String()
}

// keyed indexes records by identity. The first record wins a duplicate key,
// and a record with no identity is dropped, since nothing in the other scan
// could be matched to it.
func keyed[T any](recs []T, key func(T) string) map[string]T {
	out := make(map[string]T, len(recs))
	for _, r := range recs {
		k := key(r)
		if k == "" {
			continue
		}
		if _, dup := out[k]; !dup {
			out[k] = r
		}
	}
	return out
}

// split sorts the keys of two indexed sections into those only the older scan
// holds, those only the newer scan holds, and those both hold. Each list is
// in key order, which is what makes the output of Compare repeatable.
func split[T any](from, to map[string]T) (gone, fresh, kept []string) {
	for k := range from {
		if _, ok := to[k]; ok {
			kept = append(kept, k)
		} else {
			gone = append(gone, k)
		}
	}
	for k := range to {
		if _, ok := from[k]; !ok {
			fresh = append(fresh, k)
		}
	}
	sort.Strings(gone)
	sort.Strings(fresh)
	sort.Strings(kept)
	return gone, fresh, kept
}

func countBy[T any](recs map[string]T, unitOf func(T) unit) map[string]int {
	out := make(map[string]int)
	for _, r := range recs {
		out[unitOf(r).id]++
	}
	return out
}

func repoKey(r model.Repo) string { return strings.ToLower(strings.TrimSpace(r.FullName)) }

func repoUnit(r model.Repo) unit {
	switch strings.ToLower(r.Relation) {
	case "org":
		return unitOrgRepos
	case "contributed":
		return unitSeenRepos
	}
	return unitOwnedRepos
}

func repoRef(r model.Repo) RepoRef {
	return RepoRef{FullName: r.FullName, Relation: r.Relation, Fork: r.Fork, CreatedAt: r.CreatedAt}
}

// contributedTo is the set of repositories a scan's contribution rows name.
func contributedTo(r *model.Report) map[string]bool {
	out := make(map[string]bool, len(r.RepoContribs))
	for _, rc := range r.RepoContribs {
		out[strings.ToLower(strings.TrimSpace(rc.Repo))] = true
	}
	return out
}

func orgKey(o model.Org) string { return strings.ToLower(strings.TrimSpace(o.Login)) }

func isInferred(o model.Org) bool { return strings.EqualFold(o.Membership, "inferred") }

func orgUnit(o model.Org) unit {
	if isInferred(o) {
		return unitInferredOrgs
	}
	return unitListedOrgs
}

func orgRef(o model.Org) OrgRef {
	return OrgRef{Login: o.Login, Name: o.Name, Membership: o.Membership, RepoCount: o.RepoCount}
}

// noTrail gives the reason a scan could not have inferred any organization.
// They are inferred from the contribution rows, so a scan that holds none of
// those did not look and find nothing: it had nothing to look at. That holds
// even when no collector warned, which is the case for a collector skipped
// with --skip.
func noTrail(r *model.Report) string {
	if len(r.RepoContribs) == 0 {
		return "it holds no per repository contributions to infer them from"
	}
	return ""
}

func advisoryKey(a model.Advisory) string { return strings.ToLower(strings.TrimSpace(a.GHSAID)) }

func advisoryRef(a model.Advisory) AdvisoryRef {
	return AdvisoryRef{
		GHSAID: a.GHSAID, CVEID: a.CVEID, Severity: a.Severity, Summary: a.Summary,
		Repository: a.Repository, TargetRole: a.TargetRole, PublishedAt: a.PublishedAt,
		Inferred: a.Prov.Confidence == model.Inferred,
	}
}

func emailKey(e model.Email) string { return strings.ToLower(strings.TrimSpace(e.Address)) }

func emailRef(e model.Email) EmailRef {
	seen := make(map[string]bool, len(e.Sources))
	var kinds []string
	for _, s := range e.Sources {
		if s.Kind != "" && !seen[s.Kind] {
			seen[s.Kind] = true
			kinds = append(kinds, s.Kind)
		}
	}
	sort.Strings(kinds)
	return EmailRef{Address: e.Address, Sources: kinds, NoReply: e.NoReply, Inferred: e.Prov.Confidence == model.Inferred}
}

// identityKey is the login and the pivot that reached it. A noreply address
// can prove a second account whose login could not be resolved, and all such
// records would share the empty login, so those fall back to the account id.
func identityKey(i model.Identity) string {
	who := strings.ToLower(strings.TrimSpace(i.Login))
	switch {
	case who != "":
	case i.UserID != 0:
		who = "id:" + strconv.FormatInt(i.UserID, 10)
	default:
		who = "via:" + strings.ToLower(strings.TrimSpace(i.Via))
	}
	return who + "|" + i.Pivot
}

func identityRef(i model.Identity) IdentityRef {
	return IdentityRef{Login: i.Login, Pivot: i.Pivot, Via: i.Via, UserID: i.UserID, Inferred: i.Prov.Confidence == model.Inferred}
}

// keyKey is the kind and the fingerprint. GitHub gives SSH keys no
// fingerprint, so those are told apart by the key itself.
func keyKey(k model.Key) string {
	id := strings.ToLower(strings.TrimSpace(k.Fingerprint))
	if id == "" {
		id = keyMaterial(k)
	}
	if id == "" && k.ID != 0 {
		id = "id:" + strconv.FormatInt(k.ID, 10)
	}
	if id == "" {
		return ""
	}
	return strings.ToLower(k.Kind) + "|" + id
}

// keyMaterial is the part of the key text that identifies the key. An SSH
// public key line may end in a comment, and the API and the .keys page are
// not obliged to agree on it, so only the type and the key blob count.
func keyMaterial(k model.Key) string {
	material := strings.TrimSpace(k.Material)
	if !strings.EqualFold(k.Kind, "ssh") {
		return material
	}
	if f := strings.Fields(material); len(f) >= 2 {
		return f[0] + " " + f[1]
	}
	return material
}

func keyRef(k model.Key) KeyRef {
	ref := KeyRef{Kind: k.Kind, Fingerprint: k.Fingerprint, Algorithm: k.Algorithm, BitLength: k.BitLength}
	if k.CreatedAt != nil {
		ref.CreatedAt = *k.CreatedAt
	}
	if ref.Fingerprint == "" && strings.EqualFold(k.Kind, "ssh") {
		ref.Fingerprint = sshFingerprint(k.Material)
	}
	return ref
}

// sshFingerprint returns the SHA256 fingerprint of an OpenSSH public key
// line, or "" when the line does not hold a key blob.
func sshFingerprint(line string) string {
	f := strings.Fields(line)
	if len(f) < 2 {
		return ""
	}
	blob, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

func relationKey(r model.Relation) string { return strings.ToLower(strings.TrimSpace(r.Login)) }

// band reads the strength label off the record, and works it out for a run
// stored before the label was written into records. Comparing "" against
// "strong" would otherwise report every account as having changed band.
func band(r model.Relation) string {
	if r.Band != "" {
		return r.Band
	}
	return r.Strength()
}

func relationRef(r model.Relation) RelationRef {
	return RelationRef{Login: r.Login, Name: r.Name, Score: r.Score, Band: band(r), Inferred: r.Prov.Confidence == model.Inferred}
}

// presenceKey identifies one account on one service, exactly as presenceKey
// in internal/collect does when it merges them into the report. The two must
// agree: a key derived differently here would match nothing across two scans,
// and every row would read as added and removed at once. The handle decides,
// without case, and a row that has none is known by its address.
func presenceKey(p model.Presence) string {
	id := strings.ToLower(strings.TrimSpace(p.Handle))
	if id == "" {
		id = strings.ToLower(strings.TrimRight(strings.TrimSpace(p.URL), "/"))
	}
	if id == "" {
		return ""
	}
	return strings.ToLower(p.Platform) + "\x00" + id
}

// basisOrder ranks the reasons an account elsewhere is tied to this one,
// strongest first, in the order internal/collect keeps them in. It is held
// here as well because the ranking there is unexported, and what it ranks,
// the Basis constants, is in the model where both can read it.
var basisOrder = func() func(string) int {
	order := map[string]int{
		model.BasisProof:    0,
		model.BasisLogin:    1,
		model.BasisDeclared: 2,
		model.BasisPackages: 3,
		model.BasisAddress:  4,
		model.BasisSameName: 5,
	}
	return func(basis string) int {
		if r, ok := order[strings.ToLower(strings.TrimSpace(basis))]; ok {
			return r
		}
		// A basis this version does not know ranks below the weakest one it
		// does, so an unknown value can never be announced as a strengthening.
		return len(order)
	}
}()

func presenceRef(p model.Presence) PresenceRef {
	return PresenceRef{
		Platform: p.Platform, Handle: p.Handle, URL: p.URL, Name: p.Name,
		Basis: p.Basis, Via: p.Via, Inferred: p.Prov.Confidence == model.Inferred,
	}
}

// removedKey is the repository and the commit id. The id alone would be
// tempting, and wrong: the same commit can be pushed out of a branch in a
// repository and in a fork of it, which is two pushes by two people, and one
// of them would be dropped.
func removedKey(rc model.RemovedCommit) string {
	sha := strings.ToLower(strings.TrimSpace(rc.SHA))
	if sha == "" {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(rc.Repo)) + "\x00" + sha
}

func removedRef(rc model.RemovedCommit) RemovedCommitRef {
	return RemovedCommitRef{
		Repo: rc.Repo, Ref: rc.Ref, SHA: rc.SHA, AuthorLogin: rc.AuthorLogin,
		AuthoredAt: rc.AuthoredAt, RemovedAt: rc.RemovedAt,
	}
}

// snapshotKey is the moment the copy was taken, which is what the archive
// files a copy under. A copy with no time is known by its address instead.
func snapshotKey(s model.Snapshot) string {
	if !s.At.IsZero() {
		return s.At.UTC().Format(time.RFC3339)
	}
	return strings.ToLower(strings.TrimSpace(s.URL))
}

// packageKey is the registry and the name. Registries differ on case, and npm
// and crates.io both refuse a name that differs from an existing one only in
// case, so lowering it cannot merge two packages that exist side by side.
func packageKey(p model.Package) string {
	name := strings.ToLower(strings.TrimSpace(p.Name))
	if name == "" {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(p.Registry)) + "\x00" + name
}

func packageRef(p model.Package) PackageRef {
	return PackageRef{
		Registry: p.Registry, Name: p.Name, Version: p.Version, Repo: p.Repo,
		Inferred: p.Prov.Confidence == model.Inferred,
	}
}

// threadKey is the repository and the number, which is how GitHub addresses
// every thread. A record missing either cannot be matched to anything.
func threadKey(repo string, number int) string {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" || number == 0 {
		return ""
	}
	return repo + "#" + strconv.Itoa(number)
}

func issueKey(i model.Issue) string { return threadKey(i.Repo, i.Number) }

func issueRef(i model.Issue) IssueRef {
	return IssueRef{Repo: i.Repo, Number: i.Number, Title: i.Title, Role: i.Role, State: i.State}
}

func mentionKey(m model.Mention) string { return threadKey(m.Repo, m.Number) }

func mentionRef(m model.Mention) ThreadRef {
	return ThreadRef{Repo: m.Repo, Number: m.Number, Title: m.Title, Kind: m.Kind, Author: m.Author}
}

func discussionKey(d model.Discussion) string { return threadKey(d.Repo, d.Number) }

func discussionRef(d model.Discussion) ThreadRef {
	return ThreadRef{Repo: d.Repo, Number: d.Number, Title: d.Title, Kind: d.Role, Author: d.Author}
}

// accessKey is the repository, without case, the way threadMarks names one:
// the two are looked up in each other.
func accessKey(a model.Access) string { return strings.ToLower(strings.TrimSpace(a.Repo)) }

func accessRef(a model.Access) AccessRef {
	return AccessRef{
		Repo: a.Repo, Owner: a.Owner, Standing: a.Standing, OrgPublic: copyBool(a.OrgPublic),
		Threads: a.Threads, FirstSeen: a.FirstSeen, LastSeen: a.LastSeen,
	}
}

func isCollaborator(standing string) bool {
	return strings.EqualFold(strings.TrimSpace(standing), model.StandingCollaborator)
}

// unlisted reports the row that is the finding: the collaborator mark in a
// repository whose owner's public member list was checked and does not hold
// the account. A list nobody checked is not a list the account is missing
// from, and an owner that is not an organization has no list at all.
func unlisted(a model.Access) bool {
	return isCollaborator(a.Standing) && a.OrgPublic != nil && !*a.OrgPublic
}

// copyBool keeps a result from pointing into the report it was read from.
func copyBool(v *bool) *bool {
	if v == nil {
		return nil
	}
	b := *v
	return &b
}

// signingKey is the kind and the key. A PGP key id is hex, which is printed
// in either case, so keys are compared without it. An SSH fingerprint is
// base64, where case carries meaning, and it is lowered all the same: two
// fingerprints of one account that differ only in case do not happen, and one
// rule is easier to keep right than two.
func signingKey(k model.SigningKey) string {
	key := strings.ToLower(strings.TrimSpace(k.Key))
	if key == "" {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(k.Kind)) + "\x00" + key
}

func signingRef(k model.SigningKey) SigningKeyRef {
	return SigningKeyRef{
		Kind: k.Kind, Key: k.Key, Commits: k.Commits,
		FirstUsed: k.FirstUsed, LastUsed: k.LastUsed, Listed: copyBool(k.Listed),
	}
}

// isWebKey reports GitHub's own key, which signs what is committed on its
// website. It is recorded beside the account's keys and is not one of them.
func isWebKey(k model.SigningKey) bool {
	return strings.EqualFold(strings.TrimSpace(k.Kind), "web")
}

func byYear(years []model.ContribYear) map[int]model.ContribYear {
	out := make(map[int]model.ContribYear, len(years))
	for _, y := range years {
		if _, dup := out[y.Year]; !dup {
			out[y.Year] = y
		}
	}
	return out
}

func delta(from, to int) Delta { return Delta{From: from, To: to, Change: to - from} }

// listYears writes years as ranges, so a scan that skipped a decade costs one
// phrase in a caveat and not ten.
func listYears(years []int) string {
	ys := append([]int(nil), years...)
	sort.Ints(ys)
	var parts []string
	for i := 0; i < len(ys); {
		j := i
		for j+1 < len(ys) && ys[j+1] == ys[j]+1 {
			j++
		}
		if j == i {
			parts = append(parts, strconv.Itoa(ys[i]))
		} else {
			parts = append(parts, strconv.Itoa(ys[i])+" to "+strconv.Itoa(ys[j]))
		}
		i = j + 1
	}
	return strings.Join(parts, ", ")
}

// counterKey is the collector and the label together, because two collectors
// may use one label.
func counterKey(s model.Stat) string {
	if s.Label == "" {
		return ""
	}
	return s.Collector + "\x00" + s.Label
}

// counterName avoids brackets: it ends up in evidence, which a renderer
// escapes, and an escaped bracket is noise in a terminal.
func counterName(s model.Stat) string {
	if s.Collector == "" {
		return s.Label
	}
	return s.Label + ", counted by " + s.Collector
}

// capped keeps the first n lines and says how many were dropped.
func capped(lines []string, n int) []string {
	if len(lines) <= n {
		return lines
	}
	return append(lines[:n:n], fmt.Sprintf("and %d more", len(lines)-n))
}

// joinAnd joins labels the way a sentence does: "a, b and c".
func joinAnd(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

func capitalise(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
