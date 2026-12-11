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
	Counters   []CounterChange `json:"counters,omitempty"`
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
)

// watched lists, in pipeline order, the collectors whose warnings bear on
// something this package compares.
var watched = []string{"profile", "orgs", "repos", "contribs", "commits", "prs", "advisories", "emails", "relations"}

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
// the caller read off the data itself.
func (s *scan) why(collector, structural string) reason {
	switch {
	case len(s.gaps[collector]) > 0:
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
	c.res.Advisories.Added, c.res.Advisories.Removed = presence(c, unitAdvisories, from.Advisories, to.Advisories, advisoryKey, advisoryRef)
	c.res.Emails.Added, c.res.Emails.Removed = presence(c, unitEmails, from.Emails, to.Emails, emailKey, emailRef)
	c.res.Identities.Added, c.res.Identities.Removed = presence(c, unitIdentities, from.Identities, to.Identities, identityKey, identityRef)
	c.res.Keys.Added, c.res.Keys.Removed = presence(c, unitKeys, from.Keys, to.Keys, keyKey, keyRef)
	c.relations()
	c.contributions()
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
