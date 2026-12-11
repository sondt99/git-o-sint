// Package model holds the typed records every collector emits and every
// consumer (CLI export, TUI, Web) reads. Nothing in here knows about HTTP.
package model

import "time"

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
	// Relation records why this repo is in the report: "owned", "org", "contributed".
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
	SHA         string     `json:"sha"`
	Repo        string     `json:"repo"`
	Message     string     `json:"message"`
	AuthorName  string     `json:"author_name,omitempty"`
	AuthorEmail string     `json:"author_email,omitempty"`
	AuthorLogin string     `json:"author_login,omitempty"`
	AuthoredAt  time.Time  `json:"authored_at"`
	CommittedAt time.Time  `json:"committed_at"`
	Verified    bool       `json:"gpg_verified"`
	CoAuthors   []string   `json:"co_authors,omitempty"`
	URL         string     `json:"url,omitempty"`
	Prov        Provenance `json:"_prov"`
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

// RelationSignal is one measurable interaction channel between the target and
// another account. Every signal keeps its raw Count so a reader can audit the
// score instead of trusting it.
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

// Warning is a non fatal problem a collector hit, surfaced to the user so an
// empty section is never mistaken for an empty truth.
type Warning struct {
	Collector string    `json:"collector"`
	Message   string    `json:"message"`
	At        time.Time `json:"at"`
}

// Report is the complete result of one scan.
type Report struct {
	Target       string             `json:"target"`
	StartedAt    time.Time          `json:"started_at"`
	FinishedAt   time.Time          `json:"finished_at"`
	Tool         string             `json:"tool"`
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
	Gists        []Gist             `json:"gists,omitempty"`
	Stats        []Stat             `json:"stats,omitempty"`
	Warnings     []Warning          `json:"warnings,omitempty"`
}

// AddWarning appends a collector warning to the report.
func (r *Report) AddWarning(collector, msg string) {
	r.Warnings = append(r.Warnings, Warning{Collector: collector, Message: msg, At: time.Now().UTC()})
}
