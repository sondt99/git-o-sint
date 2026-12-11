// Package model holds the typed records every collector emits and every
// consumer (CLI export, TUI, Web) reads. Nothing in here knows about HTTP.
package model

import (
	"encoding/json"
	"time"
)

// Confidence separates facts the API confirmed from conclusions we inferred.
// The UIs must never render the two identically.
type Confidence string

const (
	// Verified means an API or document stated this directly.
	Verified Confidence = "verified"
	// Inferred means we deduced this from indirect signals and could be wrong.
	Inferred Confidence = "inferred"
)

// Provenance travels with every record so a reader can audit where it came from.
type Provenance struct {
	Source     string     `json:"source"`
	FetchedAt  time.Time  `json:"fetched_at"`
	Confidence Confidence `json:"confidence"`
	Note       string     `json:"note,omitempty"`
}

// Profile is the target's account identity.
type Profile struct {
	Login     string `json:"login"`
	ID        int64  `json:"id"`
	NodeID    string `json:"node_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Company   string `json:"company,omitempty"`
	Blog      string `json:"blog,omitempty"`
	Location  string `json:"location,omitempty"`
	Email     string `json:"email,omitempty"`
	Bio       string `json:"bio,omitempty"`
	Twitter   string `json:"twitter_username,omitempty"`
	AvatarURL string `json:"avatar_url,omitempty"`
	Type      string `json:"type,omitempty"`
	SiteAdmin bool   `json:"site_admin"`
	// Hireable is nil when the account does not say. The API field is
	// nullable, and flattening null to false would turn "not stated" into
	// "stated: not for hire", which is a different fact.
	Hireable    *bool      `json:"hireable"`
	PublicRepos int        `json:"public_repos"`
	PublicGists int        `json:"public_gists"`
	Followers   int        `json:"followers"`
	Following   int        `json:"following"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	Prov        Provenance `json:"_prov"`
}

// Repo is one repository, owned by the target or by an org they belong to.
type Repo struct {
	FullName    string `json:"full_name"`
	Owner       string `json:"owner"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Homepage    string `json:"homepage,omitempty"`
	Private     bool   `json:"private"`
	Fork        bool   `json:"fork"`
	Archived    bool   `json:"archived"`
	Disabled    bool   `json:"disabled"`
	Stars       int    `json:"stargazers_count"`
	// Watchers and OpenIssues are nil when the source did not report them,
	// so a number never fetched cannot be read as a measured zero.
	Watchers      *int           `json:"watchers_count,omitempty"`
	Forks         int            `json:"forks_count"`
	OpenIssues    *int           `json:"open_issues_count,omitempty"`
	SizeKB        int            `json:"size"`
	Language      string         `json:"language,omitempty"`
	Languages     map[string]int `json:"languages,omitempty"`
	Topics        []string       `json:"topics,omitempty"`
	License       string         `json:"license,omitempty"`
	DefaultBranch string         `json:"default_branch,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	PushedAt      time.Time      `json:"pushed_at"`
	// ID is GitHub's number for the repository. It stays the same when the
	// repository is renamed or handed to another owner, which its name does
	// not, so it is what tells "renamed" from "one gone and another new".
	// Zero when the source that listed the repository did not give it.
	ID int64 `json:"id,omitempty"`
	// Relation records why this repo is in the report: "owned", "org",
	// "contributed", or "collaborator" for another account's repository the
	// target was added to.
	Relation string `json:"relation"`
	// Partial is true when only the repository's name and owner are known,
	// for example a repository seen in a commit search result. Its stars,
	// language and dates are then unknown, not zero.
	Partial bool       `json:"partial,omitempty"`
	Prov    Provenance `json:"_prov"`
}

// Org is an organization the target belongs to or contributed into.
type Org struct {
	Login       string `json:"login"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Blog        string `json:"blog,omitempty"`
	Location    string `json:"location,omitempty"`
	Email       string `json:"email,omitempty"`
	PublicRepos int    `json:"public_repos"`
	// Membership is "public" when the API listed it, "inferred" when we only
	// saw the target commit into the org's repos.
	Membership string     `json:"membership"`
	RepoCount  int        `json:"repo_count"`
	Prov       Provenance `json:"_prov"`
}

// RepoContribution is per repo, per year commit or PR volume.
type RepoContribution struct {
	Repo    string `json:"repo"`
	Year    int    `json:"year"`
	Commits int    `json:"commits"`
	PRs     int    `json:"prs"`
	IsFork  bool   `json:"is_fork"`
	Owned   bool   `json:"owned"`
	// OwnerType is "Organization" or "User" as GitHub reports it, or empty
	// when the source did not say. It exists because a repository's owner is
	// not always an organization: committing into a friend's personal
	// repository is a relationship with a person, not a hidden membership.
	OwnerType string `json:"owner_type,omitempty"`
	// Prov says where the row came from. Rows from the GraphQL calendar are
	// yearly totals; rows from the commit search sample are a floor.
	Prov Provenance `json:"_prov"`
}

// ContribYear is one year window of the contributions calendar.
type ContribYear struct {
	Year         int `json:"year"`
	Commits      int `json:"commits"`
	PRs          int `json:"prs"`
	Reviews      int `json:"reviews"`
	Issues       int `json:"issues"`
	ReposCreated int `json:"repos_created"`
	// PrivateContributions counts contributions, not repositories. GitHub
	// exposes this number and never which repositories it covers.
	PrivateContributions int        `json:"private_contributions"`
	Saturated            bool       `json:"saturated,omitempty"`
	Prov                 Provenance `json:"_prov"`
}

// Commit is a single authored commit, deduplicated by SHA across the corpus.
type Commit struct {
	SHA         string    `json:"sha"`
	Repo        string    `json:"repo"`
	Message     string    `json:"message"`
	AuthorName  string    `json:"author_name,omitempty"`
	AuthorEmail string    `json:"author_email,omitempty"`
	AuthorLogin string    `json:"author_login,omitempty"`
	AuthoredAt  time.Time `json:"authored_at"`
	CommittedAt time.Time `json:"committed_at"`
	// Verified is GitHub's verdict on the commit's signature. Nil means it
	// was not measured: a commit found by search comes without it, and that
	// is not the same as a commit GitHub looked at and found unsigned.
	Verified  *bool      `json:"gpg_verified,omitempty"`
	CoAuthors []string   `json:"co_authors,omitempty"`
	URL       string     `json:"url,omitempty"`
	Prov      Provenance `json:"_prov"`
}

// PullRequest is a PR the target authored.
type PullRequest struct {
	Repo      string     `json:"repo"`
	Number    int        `json:"number"`
	Title     string     `json:"title"`
	State     string     `json:"state"`
	Merged    bool       `json:"merged"`
	Draft     bool       `json:"draft"`
	CreatedAt time.Time  `json:"created_at"`
	ClosedAt  *time.Time `json:"closed_at,omitempty"`
	URL       string     `json:"url"`
	Labels    []string   `json:"labels,omitempty"`
	Comments  int        `json:"comments"`
	Prov      Provenance `json:"_prov"`
}

// Release is a tag or release cut by the target.
type Release struct {
	Repo        string `json:"repo"`
	TagName     string `json:"tag_name"`
	Name        string `json:"name,omitempty"`
	AuthorLogin string `json:"author_login"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	// TargetCommitish is the branch or commit the release was cut from.
	TargetCommitish string `json:"target_commitish,omitempty"`
	// Body is the release notes, truncated. Notes often carry sign offs and
	// the names of people who worked on the release.
	Body        string     `json:"body,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	PublishedAt time.Time  `json:"published_at"`
	URL         string     `json:"url,omitempty"`
	Prov        Provenance `json:"_prov"`
}

// AdvisoryCredit is one person credited on an advisory, with their role.
type AdvisoryCredit struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// Advisory is a security advisory where the target appears in the credits.
type Advisory struct {
	GHSAID      string           `json:"ghsa_id"`
	CVEID       string           `json:"cve_id,omitempty"`
	Summary     string           `json:"summary"`
	Severity    string           `json:"severity"`
	CVSSScore   float64          `json:"cvss_score,omitempty"`
	CVSSVector  string           `json:"cvss_vector,omitempty"`
	CWEs        []string         `json:"cwes,omitempty"`
	Repository  string           `json:"repository,omitempty"`
	URL         string           `json:"url,omitempty"`
	PublishedAt time.Time        `json:"published_at"`
	UpdatedAt   time.Time        `json:"updated_at"`
	WithdrawnAt *time.Time       `json:"withdrawn_at,omitempty"`
	Credits     []AdvisoryCredit `json:"credits,omitempty"`
	// TargetRole is the target's own credit role on this advisory.
	TargetRole string     `json:"target_role,omitempty"`
	Prov       Provenance `json:"_prov"`
}

// EmailSource records one place an address was observed.
type EmailSource struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref,omitempty"`
}

// Email is one address attributed to the target.
type Email struct {
	Address string        `json:"address"`
	Names   []string      `json:"names,omitempty"`
	Count   int           `json:"count"`
	NoReply bool          `json:"github_noreply"`
	UserID  int64         `json:"github_user_id,omitempty"`
	Sources []EmailSource `json:"sources,omitempty"`
	FirstAt *time.Time    `json:"first_seen,omitempty"`
	LastAt  *time.Time    `json:"last_seen,omitempty"`
	Prov    Provenance    `json:"_prov"`
}

// Key is a public SSH or GPG key published on the profile.
type Key struct {
	Kind        string     `json:"kind"`
	ID          int64      `json:"id,omitempty"`
	Fingerprint string     `json:"fingerprint,omitempty"`
	Algorithm   string     `json:"algorithm,omitempty"`
	BitLength   int        `json:"bit_length,omitempty"`
	Material    string     `json:"material,omitempty"`
	Emails      []string   `json:"emails,omitempty"`
	CreatedAt   *time.Time `json:"created_at,omitempty"`
	Prov        Provenance `json:"_prov"`
}

// SocialAccount is a link the target published on their profile.
type SocialAccount struct {
	Provider string     `json:"provider"`
	URL      string     `json:"url"`
	Prov     Provenance `json:"_prov"`
}

// Identity is a candidate alternate account discovered by pivoting.
type Identity struct {
	Login     string `json:"login"`
	Name      string `json:"name,omitempty"`
	AvatarURL string `json:"avatar_url,omitempty"`
	// Pivot explains the link: "email", "name", "noreply-id".
	Pivot string `json:"pivot"`
	// UserID is the numeric account id when the pivot produced one. A
	// privacy address carries it even when the login behind it cannot be
	// resolved, and the id outlives any change of username.
	UserID int64      `json:"github_user_id,omitempty"`
	Via    string     `json:"via,omitempty"`
	Prov   Provenance `json:"_prov"`
}

// Gist is a public gist owned by the target.
type Gist struct {
	ID          string     `json:"id"`
	Description string     `json:"description,omitempty"`
	Files       []string   `json:"files,omitempty"`
	Public      bool       `json:"public"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	URL         string     `json:"url"`
	Prov        Provenance `json:"_prov"`
}

// Star is one repository the account starred, with the moment it did.
//
// A single star means almost nothing. A dated list of them shows what the
// account was reading about and when, and whose work it keeps returning to.
type Star struct {
	Repo      string     `json:"repo"`
	Owner     string     `json:"owner"`
	StarredAt time.Time  `json:"starred_at"`
	Language  string     `json:"language,omitempty"`
	Stars     int        `json:"stargazers_count"`
	Prov      Provenance `json:"_prov"`
}

// Activity is one recent public event. The events feed is a short window,
// about 300 events at most, so this is what the account did lately and never
// a history.
type Activity struct {
	Kind   string     `json:"kind"`
	Repo   string     `json:"repo"`
	At     time.Time  `json:"at"`
	Detail string     `json:"detail,omitempty"`
	Prov   Provenance `json:"_prov"`
}

// Mention is a public thread in which the account is named by somebody else:
// an issue, a pull request or a discussion that the account did not open.
//
// It is the thread that is recorded, not the sentence. A search result says
// that a thread mentions the account and does not say where in it or by
// whom, so Author is who opened the thread and may not be who wrote the
// mention. Excerpt, when the source gave one, is the passage that matched.
type Mention struct {
	// Kind is "issue", "pull_request" or "discussion".
	Kind      string     `json:"kind"`
	Repo      string     `json:"repo"`
	Number    int        `json:"number"`
	Title     string     `json:"title,omitempty"`
	Author    string     `json:"author,omitempty"`
	State     string     `json:"state,omitempty"`
	Comments  int        `json:"comments,omitempty"`
	Excerpt   string     `json:"excerpt,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	URL       string     `json:"url"`
	Prov      Provenance `json:"_prov"`
}

// Discussion is a public discussion the account took part in: one it opened,
// or one somebody else opened that it commented in.
type Discussion struct {
	// Role is "opened" or "commented".
	Role   string `json:"role"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title,omitempty"`
	// Author is who opened the discussion: the account itself when Role is
	// "opened", somebody else when it is "commented".
	Author    string     `json:"author,omitempty"`
	Comments  int        `json:"comments,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	URL       string     `json:"url"`
	Prov      Provenance `json:"_prov"`
}

// RelationSignal is one measurable interaction channel between the target and
// another account. Every signal keeps its raw Count so a reader can audit the
// score instead of trusting it.
// Issue is one issue the account opened, or one it commented in without
// having opened it.
type Issue struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title,omitempty"`
	// Role is "opened" or "commented".
	Role      string     `json:"role"`
	Author    string     `json:"author,omitempty"`
	State     string     `json:"state,omitempty"`
	Comments  int        `json:"comments,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	URL       string     `json:"url"`
	Prov      Provenance `json:"_prov"`
}

// The reasons a Presence is tied to the account, strongest first. They are
// part of the report format.
const (
	// BasisProof: a proof both sides can be checked against, such as a
	// signed statement posted from each account.
	BasisProof = "proof"
	// BasisLogin: the other service signs its users in with their GitHub
	// account, and reports this one.
	BasisLogin = "github_login"
	// BasisDeclared: the account itself links to it, in its profile, its
	// profile README or a funding file.
	BasisDeclared = "declared"
	// BasisPackages: it publishes the packages built from the account's
	// repositories.
	BasisPackages = "packages"
	// BasisAddress: it is registered to an address the account commits
	// under.
	BasisAddress = "address"
	// BasisSameName: it has the same name and nothing else ties the two. A
	// lead to check, never a finding.
	BasisSameName = "same_name"
)

// Presence is an account, a profile or a page outside GitHub that is tied to
// the target, with the reason it is.
type Presence struct {
	// Platform is the service, in lower case: "keybase", "crates.io",
	// "npm", "gitlab", "twitter", "website" and so on.
	Platform string `json:"platform"`
	Handle   string `json:"handle,omitempty"`
	URL      string `json:"url,omitempty"`
	// Name is the display name it carries there.
	Name   string `json:"name,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Basis is one of the Basis constants.
	Basis string `json:"basis"`
	// Via says where the tie was read: "keybase", "profile readme",
	// "funding file", "npm registry".
	Via  string     `json:"via,omitempty"`
	Prov Provenance `json:"_prov"`
}

// Package is something published to a package registry from one of the
// account's repositories.
type Package struct {
	// Registry is "npm", "pypi" or "crates.io".
	Registry    string `json:"registry"`
	Name        string `json:"name"`
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url"`
	// Repo is the repository of the account the package says it is built
	// from, as "owner/name". Empty when the tie is the publishing account
	// and not a repository.
	Repo string `json:"repo,omitempty"`
	// Publisher and Maintainers are account names on the registry.
	Publisher   string     `json:"publisher,omitempty"`
	Maintainers []string   `json:"maintainers,omitempty"`
	Downloads   int        `json:"downloads,omitempty"`
	UpdatedAt   time.Time  `json:"updated_at"`
	Prov        Provenance `json:"_prov"`
}

// RemovedCommit is a commit that a later push took out of a branch: a force
// push, an amend or a reset. GitHub keeps serving it by its id.
type RemovedCommit struct {
	Repo string `json:"repo"`
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	// ReplacedBy is where the branch pointed after the push.
	ReplacedBy  string `json:"replaced_by,omitempty"`
	Message     string `json:"message,omitempty"`
	AuthorName  string `json:"author_name,omitempty"`
	AuthorLogin string `json:"author_login,omitempty"`
	// AuthorEmail is set only on a commit GitHub attributes to the target.
	AuthorEmail string    `json:"author_email,omitempty"`
	AuthoredAt  time.Time `json:"authored_at"`
	// RemovedAt is when the push that removed it happened.
	RemovedAt time.Time  `json:"removed_at"`
	URL       string     `json:"url"`
	Prov      Provenance `json:"_prov"`
}

// Snapshot is an archived copy of the account's profile page.
type Snapshot struct {
	At  time.Time `json:"at"`
	URL string    `json:"url"`
	// Name is the display name the page carried then, when it was read.
	Name string     `json:"name,omitempty"`
	Prov Provenance `json:"_prov"`
}

// WebMention is a page outside GitHub that links to the account or to one of
// its repositories.
type WebMention struct {
	// Site is where it was posted, such as "hackernews".
	Site  string `json:"site"`
	Title string `json:"title,omitempty"`
	// URL is the page on that site. Link is what it points to on GitHub.
	URL       string     `json:"url"`
	Link      string     `json:"link,omitempty"`
	Author    string     `json:"author,omitempty"`
	Points    int        `json:"points,omitempty"`
	Comments  int        `json:"comments,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	Prov      Provenance `json:"_prov"`
}

// Extras is what the account says about itself beyond the profile record.
// All of it needs the GraphQL API, so a scan with no token has none.
type Extras struct {
	Pronouns string `json:"pronouns,omitempty"`
	Status   string `json:"status,omitempty"`
	// Flags are the programmes GitHub says the account is in, in words:
	// "GitHub Star", "Campus Expert".
	Flags []string `json:"flags,omitempty"`
	// Pinned is what the account chose to show first, as "owner/name" for a
	// repository and the file name for a gist.
	Pinned []string `json:"pinned,omitempty"`
	// Sponsors is how many accounts sponsor this one publicly. Nil when it
	// was not read.
	Sponsors *int `json:"sponsors,omitempty"`
	// Sponsoring lists the accounts this one sponsors publicly.
	Sponsoring      []string   `json:"sponsoring,omitempty"`
	SponsoringTotal int        `json:"sponsoring_total,omitempty"`
	Watching        int        `json:"watching,omitempty"`
	Prov            Provenance `json:"_prov"`
}

type RelationSignal struct {
	Kind   string  `json:"kind"`
	Count  int     `json:"count"`
	Weight float64 `json:"weight"`
	Score  float64 `json:"score"`
	Detail string  `json:"detail,omitempty"`
}

// Relation ranks how strongly the target interacts with one other account.
//
// The score is a weighted sum of signals, not a measurement of friendship. The
// weights are an editorial choice and are published in Signals so the number
// can be recomputed or disputed. Raw counts are always preserved.
type Relation struct {
	Login      string  `json:"login"`
	Name       string  `json:"name,omitempty"`
	AvatarURL  string  `json:"avatar_url,omitempty"`
	Type       string  `json:"type,omitempty"`
	Rank       int     `json:"rank"`
	Score      float64 `json:"score"`
	Normalized float64 `json:"normalized"`
	// Band is Strength() written into the record, so every consumer reads the
	// same label instead of re-deriving it and drifting apart.
	Band        string           `json:"strength"`
	Mutual      bool             `json:"mutual_follow"`
	Follows     bool             `json:"target_follows_them"`
	FollowedBy  bool             `json:"they_follow_target"`
	SharedRepos []string         `json:"shared_repos,omitempty"`
	SharedOrgs  []string         `json:"shared_orgs,omitempty"`
	Signals     []RelationSignal `json:"signals,omitempty"`
	Prov        Provenance       `json:"_prov"`
}

// Strength labels a score band, so a UI can group without inventing its own
// thresholds.
//
// The bands are ABSOLUTE, read off the score, and deliberately not relative to
// the strongest relation in the report. The first version normalised against
// the top score, and one outlier wrecked it: an account with 37 pull requests
// into a single repository scored 225, which pushed two accounts that follow
// each other and share a repository down to "peripheral". A label like
// "strong" has to mean the same thing in every report.
//
// The thresholds follow the weights. A mutual follow alone is 10, so 10 is
// where "weak" starts: the accounts know each other, with no measured work
// together. 20 needs a second kind of signal on top of that. 40 is several
// pieces of shared work.
func (r Relation) Strength() string {
	switch {
	case r.Score >= 40:
		return "strong"
	case r.Score >= 20:
		return "moderate"
	case r.Score >= 10:
		return "weak"
	default:
		return "peripheral"
	}
}

// Stat is a counter surfaced in the summary pane.
type Stat struct {
	Label string `json:"label"`
	Value int    `json:"value"`
	// Text carries a value that is not a number, such as a language name,
	// so it no longer has to be folded into the label.
	Text string `json:"text,omitempty"`
	Note string `json:"note,omitempty"`
	// Collector names the collector that produced the counter. Set by the
	// runner, so two collectors may use the same label without colliding.
	Collector string `json:"collector,omitempty"`
}

// Signed reports whether GitHub verified the commit's signature. It is false
// both for an unsigned commit and for one whose signature was never checked:
// use Verified itself to tell those apart.
func (c Commit) Signed() bool { return c.Verified != nil && *c.Verified }

// WarningKind says what a warning is telling the reader. The three kinds
// mean different things for the section they are about, and for a long time
// a warning did not say which it was: a reader, and the code comparing two
// scans, had to work it out from the wording.
type WarningKind string

const (
	// KindGap: the scan fell short of what it set out to do, or was asked to
	// leave part of it out. The section may be missing data, so an empty one
	// is not evidence of anything.
	KindGap WarningKind = "gap"
	// KindNote: the scan did what it meant to and is explaining the result.
	// "No advisory credits found, and the parser was checked" is a note: the
	// empty section is a real answer.
	KindNote WarningKind = "note"
	// KindWithheld: something was found and deliberately left out of the
	// report: a private repository, another person's address, a claim that
	// could not be verified. The section is as complete as it is meant to be.
	KindWithheld WarningKind = "withheld"
)

// Warning is something a collector has to tell the reader about its section,
// so that an empty section is never mistaken for an empty truth.
type Warning struct {
	Collector string `json:"collector"`
	// Kind is empty only in a report written before the field existed. Such
	// a report is classified when it is loaded: see Report.Upgrade.
	Kind    WarningKind `json:"kind,omitempty"`
	Message string      `json:"message"`
	At      time.Time   `json:"at"`
}

// IsGap reports whether the warning means its section may be incomplete.
// Anything that is not plainly a note or a withholding counts, an unknown
// kind included: mistaking a note for a gap only makes a reader more
// cautious, and the other mistake has them trust an empty section.
//
// A warning written before the field existed is judged by its wording, so the
// answer is right whether or not the report has been through Upgrade.
func (w Warning) IsGap() bool {
	kind := w.Kind
	if kind == "" {
		kind = legacyKind(w)
	}
	return kind != KindNote && kind != KindWithheld
}

// SchemaVersion is the shape of report this code writes. It goes up whenever
// something that reads stored reports would have to treat an older one
// differently, and Report.Upgrade is where that difference is then handled,
// once, so that nothing else has to guess at a report's age.
//
//	1  reports written before the field existed: no schema, no kind on a
//	   warning, no plan
//	2  a warning carries its kind, and the report records the plan it was
//	   collected under
const SchemaVersion = 2

// Plan is how a scan was asked to run. Without it a report could not say
// which collectors had run: one left out showed only as an empty section and
// a sentence in the warnings.
type Plan struct {
	// Collectors lists the collectors that ran, in order.
	Collectors []string `json:"collectors"`
	// Skipped lists the collectors left out by request.
	Skipped []string `json:"skipped,omitempty"`
	// Anonymous is set when the scan ran with no token, on the reduced plan.
	Anonymous bool `json:"anonymous,omitempty"`
	// Options is the collection options as they were applied, after any
	// reduction for a scan with no token. It is kept as written, because the
	// set of options grows and a reader only needs to compare or show them.
	Options json.RawMessage `json:"options,omitempty"`
}

// RepoHistory is what one repository's commit history says: who committed to
// it, how much and when, and, for one account it was asked about, every
// commit that account made there.
//
// It is a different thing from a Report. A Report is about an account and
// takes a little from each of its repositories. This is about one repository
// and reads it to the end.
type RepoHistory struct {
	Schema int    `json:"schema"`
	Tool   string `json:"tool"`
	Repo   string `json:"repo"`
	RepoID int64  `json:"repo_id,omitempty"`
	Fork   bool   `json:"fork,omitempty"`
	// Author is the account whose commits were read in full. Empty means the
	// whole history was read, every author.
	Author     string    `json:"author,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	// CommitsRead counts the commits read. Complete is false when the read
	// stopped at its cap with more history behind it.
	CommitsRead int        `json:"commits_read"`
	Complete    bool       `json:"complete"`
	Oldest      *time.Time `json:"oldest,omitempty"`
	Newest      *time.Time `json:"newest,omitempty"`
	// Authors summarises who committed. Other people are listed by account
	// and count, never by address.
	Authors []RepoAuthor `json:"authors,omitempty"`
	// Addresses and Commits are filled only for the account asked about.
	Addresses []RepoAddress `json:"addresses,omitempty"`
	Commits   []Commit      `json:"commits,omitempty"`
	Warnings  []Warning     `json:"warnings,omitempty"`
}

// RepoAuthor is one author of a repository's commits. Login is the account
// GitHub linked the commits to, and is empty when it linked none: then Names
// is all there is, and it is what the committer typed.
type RepoAuthor struct {
	Login   string    `json:"login,omitempty"`
	Names   []string  `json:"names,omitempty"`
	Commits int       `json:"commits"`
	Signed  int       `json:"signed"`
	First   time.Time `json:"first"`
	Last    time.Time `json:"last"`
}

// RepoAddress is one address the account asked about committed under in the
// repository.
type RepoAddress struct {
	Address string    `json:"address"`
	Names   []string  `json:"names,omitempty"`
	Commits int       `json:"commits"`
	NoReply bool      `json:"github_noreply"`
	First   time.Time `json:"first"`
	Last    time.Time `json:"last"`
}

// Report is the complete result of one scan.
type Report struct {
	// Schema is the SchemaVersion the report was written at. Zero means it
	// predates the field.
	Schema int `json:"schema,omitempty"`
	// RunID is the id the scan was stored under, on the machine that ran it.
	// It is zero for a scan that was not stored, which is every hosted one.
	RunID        int64              `json:"run_id,omitempty"`
	Target       string             `json:"target"`
	StartedAt    time.Time          `json:"started_at"`
	FinishedAt   time.Time          `json:"finished_at"`
	Tool         string             `json:"tool"`
	Plan         *Plan              `json:"plan,omitempty"`
	Profile      *Profile           `json:"profile,omitempty"`
	Orgs         []Org              `json:"orgs,omitempty"`
	Repos        []Repo             `json:"repos,omitempty"`
	Contribs     []ContribYear      `json:"contributions,omitempty"`
	RepoContribs []RepoContribution `json:"repo_contributions,omitempty"`
	Commits      []Commit           `json:"commits,omitempty"`
	PRs          []PullRequest      `json:"pull_requests,omitempty"`
	Releases     []Release          `json:"releases,omitempty"`
	Advisories   []Advisory         `json:"advisories,omitempty"`
	Emails       []Email            `json:"emails,omitempty"`
	Keys         []Key              `json:"keys,omitempty"`
	Social       []SocialAccount    `json:"social,omitempty"`
	Identities   []Identity         `json:"identities,omitempty"`
	Relations    []Relation         `json:"relations,omitempty"`
	Starred      []Star             `json:"starred,omitempty"`
	Activity     []Activity         `json:"recent_activity,omitempty"`
	Mentions     []Mention          `json:"mentions,omitempty"`
	Discussions  []Discussion       `json:"discussions,omitempty"`
	Issues       []Issue            `json:"issues,omitempty"`
	Extras       *Extras            `json:"extras,omitempty"`
	Presence     []Presence         `json:"elsewhere,omitempty"`
	Packages     []Package          `json:"packages,omitempty"`
	Removed      []RemovedCommit    `json:"removed_commits,omitempty"`
	Snapshots    []Snapshot         `json:"snapshots,omitempty"`
	WebMentions  []WebMention       `json:"web_mentions,omitempty"`
	Gists        []Gist             `json:"gists,omitempty"`
	Stats        []Stat             `json:"stats,omitempty"`
	Warnings     []Warning          `json:"warnings,omitempty"`
}

// AddWarning records that a collector fell short: a gap.
func (r *Report) AddWarning(collector, msg string) {
	r.AddNotice(KindGap, collector, msg)
}

// AddNotice records a warning of the given kind.
func (r *Report) AddNotice(kind WarningKind, collector, msg string) {
	r.Warnings = append(r.Warnings, Warning{Collector: collector, Kind: kind, Message: msg, At: time.Now().UTC()})
}

// WarningGroup is the warnings of one kind, with the words that tell a
// reader what that kind means for the sections it names. The wording lives
// here so the Markdown report and the terminal say the same thing.
type WarningGroup struct {
	Kind     WarningKind
	Title    string
	Meaning  string
	Warnings []Warning
}

// GroupedWarnings returns the report's warnings by kind: gaps first, because
// they are the ones that change how the rest of the report should be read,
// then what was left out on purpose, then notes. A kind with nothing in it is
// omitted. Within a kind the order the scan recorded them is kept.
func (r *Report) GroupedWarnings() []WarningGroup {
	groups := []WarningGroup{
		{Kind: KindGap, Title: "Gaps",
			Meaning: "Where the scan fell short. A section named here may be missing data, so an empty one is not evidence that there is nothing."},
		{Kind: KindWithheld, Title: "Left out on purpose",
			Meaning: "Found and deliberately kept out of this report. The sections are as complete as they are meant to be."},
		{Kind: KindNote, Title: "Notes",
			Meaning: "Explanations of results that are complete as they stand."},
	}
	for _, w := range r.Warnings {
		kind := w.Kind
		if kind == "" {
			kind = legacyKind(w)
		}
		at := 0 // a kind this version does not know is read as a gap
		for i := range groups {
			if groups[i].Kind == kind {
				at = i
			}
		}
		groups[at].Warnings = append(groups[at].Warnings, w)
	}
	out := groups[:0]
	for _, g := range groups {
		if len(g.Warnings) > 0 {
			out = append(out, g)
		}
	}
	return out
}

// Gaps counts the warnings that mean a section may be incomplete.
func (r *Report) Gaps() int {
	n := 0
	for _, w := range r.Warnings {
		if w.IsGap() {
			n++
		}
	}
	return n
}
