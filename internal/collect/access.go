package collect

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// Access reads where the account stands above a contributor.
//
// GitHub marks every issue, pull request and comment with its author's
// standing in that repository, author_association, and the mark is public.
// It is the most direct evidence there is of where an account works: listed
// organizations are the ones a person chose to show, and this is where GitHub
// says they have been let in.
//
// Measured on 2026-12-12, each of these decides something below:
//
//   - The mark answers relative to the caller. For one account whose
//     membership of an organization is not public, the same 31 threads read
//     MEMBER to the account's own token and COLLABORATOR to a caller with no
//     token, and the organization's public member list answered 404 for the
//     account.
//   - Seen from outside, MEMBER is shown exactly where the membership is
//     public. One account read MEMBER in four organizations and those four
//     were its whole public organization list, with a token from outside
//     them and with no token alike: the two agreed on every one of 100
//     threads. In two organizations, each of the 9 authors shown as MEMBER
//     was in the public member list and neither of the 2 shown as
//     COLLABORATOR was.
//   - The mark is today's standing, stamped on every thread however old. One
//     account's threads in one repository all read COLLABORATOR, from its
//     first pull request there twelve years ago to this month's. So the
//     dates on a row date the threads, never the access.
//   - It is a fact about one repository. In one organization the same
//     account read COLLABORATOR in two repositories and CONTRIBUTOR in a
//     third.
//   - OWNER was only seen on a repository standing under the author's own
//     name. An organization's founder read MEMBER on its repositories.
//   - The account's own comments are served by GraphQL alone, one point a
//     page, newest page first, and the answer holds rows from private
//     repositories when the token can see them.
//
// It runs after Orgs, PullRequests and Issues, because it reads what they
// left in the report. With a token it asks GitHub for the comments and for
// what kind of account a few repository owners are. With none it asks
// nothing at all: the anonymous allowance is shared by every visitor of a
// deployment, and the threads the report already holds cost no request.
type Access struct{}

// Name implements Collector.
func (Access) Name() string { return "access" }

// GitHub's words for a standing that is access. They are the same on the
// REST API and on GraphQL.
const (
	assocOwner        = "OWNER"
	assocMember       = "MEMBER"
	assocCollaborator = "COLLABORATOR"
)

// assocBelow are the standings that are not access: the author wrote
// something the repository took, or nothing at all, and nobody let them in.
var assocBelow = map[string]struct{}{
	"CONTRIBUTOR":            {},
	"FIRST_TIME_CONTRIBUTOR": {},
	"FIRST_TIMER":            {},
	"MANNEQUIN":              {},
	"NONE":                   {},
}

// GitHub's words for what kind of account owns a repository: the type of a
// user record, and the __typename of an owner on GraphQL.
const (
	ownerOrg    = "Organization"
	ownerPerson = "User"
)

const (
	accessSearchSource  = "author_association on GET /search/issues"
	accessCommentSource = "authorAssociation on graphql:user.issueComments"
	// accessOwnerLookups caps how many repository owners are asked about, one
	// core request each, to tell an organization from a person.
	accessOwnerLookups = 10
	// orgMembershipPublic is how orgs.go marks a membership GitHub itself
	// lists, as against one inferred from where the account commits.
	orgMembershipPublic = "public"
	// orgListWhat is what orgs.go calls the list of public organizations in
	// the gap it records when the list could not be read to its end. A test
	// runs that collector into such a failure, so a change of its wording
	// cannot pass unnoticed here.
	orgListWhat = "the list of public organizations"
)

// standingWord cleans a standing as it arrived. GitHub sends one of eight
// upper case words. Anything not shaped like one is not a standing, and is
// dropped rather than carried into a report as it came.
func standingWord(raw string) string {
	word := strings.ToUpper(strings.TrimSpace(raw))
	if word == "" || len(word) > 32 {
		return ""
	}
	for i := 0; i < len(word); i++ {
		if c := word[i]; (c < 'A' || c > 'Z') && c != '_' {
			return ""
		}
	}
	return word
}

// standings turns the standing GitHub showed this scan into the one an
// outside observer is shown, for every record that keeps one.
//
// A report records what the public can see, and the standing answers
// relative to the caller: see the measurements on Access. MEMBER is kept
// only for an organization the report holds as publicly listed for the
// account, and recorded as COLLABORATOR anywhere else. Kept as it arrived, a
// scan run with a token that is shown the membership, the account's own for
// one, would publish what its holder chose not to show.
//
// OWNER of a repository that stands under somebody else's name is treated
// the same way, since such a standing could only be held through whoever
// owns the repository. None was seen, so what an outsider is shown for it
// was never measured, and the weaker word is the one that cannot give
// anything away.
//
// It is applied where a standing enters the report, by each collector that
// keeps one, so that no record anywhere carries what only a token was shown.
type standings struct {
	// target is the account, in lower case.
	target string
	// anonymous is set when the scan has no token: it is then an outside
	// observer itself.
	anonymous bool
	// public holds the organizations the report lists publicly for the
	// account, in lower case.
	public map[string]struct{}
	// replaced holds the repositories, in lower case, where a standing of
	// the account's own was recorded as collaborator in place of the word
	// the scan was shown.
	replaced map[string]struct{}
	// others counts threads somebody else opened whose standing was
	// recorded as collaborator for the same reason.
	others int
}

func newStandings(t *Task) *standings {
	s := &standings{
		target:    strings.ToLower(t.Target),
		anonymous: t.Anonymous(),
		public:    make(map[string]struct{}),
		replaced:  make(map[string]struct{}),
	}
	for _, o := range t.SnapshotOrgs() {
		if o.Membership == orgMembershipPublic && o.Login != "" {
			s.public[strings.ToLower(o.Login)] = struct{}{}
		}
	}
	return s
}

// own returns the standing to record for a thread or comment the account
// itself wrote, and whether it stands in for a word only this scan was
// shown.
func (s *standings) own(repo, raw string) (shown string, replaced bool) {
	word := standingWord(raw)
	if word != assocMember && word != assocOwner {
		return word, false
	}
	if !ValidRepoName(repo) {
		// No repository, so no owner to hold the standing against: it cannot
		// be shown to be public, and is not recorded at all.
		return "", false
	}
	owner, _, _ := splitRepo(repo)
	key := strings.ToLower(owner)
	if word == assocOwner && key == s.target {
		return word, false
	}
	if _, listed := s.public[key]; listed {
		return word, false
	}
	s.replaced[strings.ToLower(repo)] = struct{}{}
	return assocCollaborator, true
}

// other returns the standing to record for a thread somebody else opened.
//
// Their public organizations are not known here, so their membership cannot
// be checked the way the account's own is. With a token it is recorded as
// COLLABORATOR, which is what an outside observer is shown when the
// membership is not public and gives nothing away when it is. With no token
// the scan was shown only what the public is, and the word stays.
func (s *standings) other(repo, author, raw string) string {
	word := standingWord(raw)
	if s.anonymous {
		return word
	}
	switch word {
	case assocMember:
	case assocOwner:
		// The owner of a repository under their own name: the name says so.
		if owner, _, ok := splitRepo(repo); ok && author != "" && strings.EqualFold(owner, author) {
			return word
		}
	default:
		return word
	}
	s.others++
	return assocCollaborator
}

// withheld puts on record, once for a collector, that standings were
// replaced. It names no repository and no organization: the count is all a
// reader needs to know the rows are as the public sees them.
func (s *standings) withheld(t *Task, collector, what string) {
	if n := len(s.replaced); n > 0 {
		t.Withheld(collector, "in %d repository/repositories the %s carried a standing held through the organization that owns the repository, MEMBER or OWNER, and the report does not hold that organization as publicly listed for the account. Such a standing is kept only where the membership is known to be public, so it was recorded as COLLABORATOR, which is what an outside observer is shown when the membership is not", n, what)
	}
	if s.others > 0 {
		t.Withheld(collector, "%d thread(s) somebody else opened carried a standing held through the organization that owns the repository. Whether that membership is public cannot be checked from here, so it was recorded as COLLABORATOR, which is what an outside observer is shown when it is not", s.others)
	}
}

// orgListRead reports whether the report can be relied on for which
// organizations the account lists publicly.
//
// "Not in the public list" is a finding only when the list was read. The
// collector that reads it can be left out by request, and it can fail: the
// anonymous allowance of a deployment is shared by every visitor and runs
// out. Either way the report holds no public organization, and every public
// membership would come out here as access with no public membership, which
// is the opposite of what is true.
func orgListRead(t *Task, public map[string]struct{}) bool {
	report := t.Report()
	orgs := Orgs{}.Name()
	if report.Plan == nil || !slices.Contains(report.Plan.Collectors, orgs) {
		return false
	}
	for _, w := range report.Warnings {
		if w.Collector != orgs || !w.IsGap() {
			continue
		}
		// With organizations listed, that collector also records gaps about
		// their details and repositories, which leave the list whole. With
		// none listed, it returns before it could record any gap but a
		// failure to read the list.
		if len(public) == 0 || strings.Contains(w.Message, orgListWhat) {
			return false
		}
	}
	return true
}

// The three places a standing is read from.
const (
	accessFromPR = iota
	accessFromIssue
	accessFromComment
)

// accessMark is one thread or comment of the account, with the standing
// GitHub stamped on it.
type accessMark struct {
	repo string
	word string
	at   time.Time
	from int
}

// accessRead is everything read for standing, before any of it is judged.
type accessRead struct {
	marks []accessMark
	// count is how many marks each of the three places gave.
	count [3]int
	// unmarked counts threads and comments that carry no standing that can
	// be read as the account's.
	unmarked int
	// broken counts rows that name no repository.
	broken int
	// owners is what the comments said each repository owner is, by owner
	// in lower case.
	owners map[string]string
	// comments counts the comments GitHub handed over, kept or not.
	comments int
	// private counts comments in private repositories, which are dropped.
	private int
	// more is set when the scan's own cap stopped the comments while GitHub
	// held older ones. stuck is set when GitHub said it held older ones and
	// gave no cursor to ask for them with.
	more, stuck bool
}

func (r *accessRead) add(from int, repo, raw string, at time.Time) {
	if !ValidRepoName(repo) {
		r.broken++
		return
	}
	word := standingWord(raw)
	if word == "" {
		r.unmarked++
		return
	}
	r.marks = append(r.marks, accessMark{repo: repo, word: word, at: at, from: from})
	r.count[from]++
}

// accessCommentsQuery reads the account's own comments, newest page first.
//
// totalCount is left out on purpose: it counts what the caller can see,
// private repositories included, so it is not a number about the account.
const accessCommentsQuery = `query($l:String!,$cursor:String){
  user(login:$l){
    issueComments(last:100, before:$cursor){
      pageInfo{ hasPreviousPage startCursor }
      nodes{ createdAt authorAssociation repository{ nameWithOwner isPrivate owner{ __typename login } } }
    }
  }
}`

// accessCommentsResult is the envelope GraphQL returns for
// accessCommentsQuery. A node, and the repository of one, can come back
// null when part of the answer was refused.
type accessCommentsResult struct {
	User *struct {
		IssueComments struct {
			PageInfo struct {
				HasPreviousPage bool   `json:"hasPreviousPage"`
				StartCursor     string `json:"startCursor"`
			} `json:"pageInfo"`
			Nodes []*struct {
				CreatedAt         time.Time `json:"createdAt"`
				AuthorAssociation string    `json:"authorAssociation"`
				Repository        *struct {
					NameWithOwner string `json:"nameWithOwner"`
					IsPrivate     bool   `json:"isPrivate"`
					Owner         struct {
						Typename string `json:"__typename"`
						Login    string `json:"login"`
					} `json:"owner"`
				} `json:"repository"`
			} `json:"nodes"`
		} `json:"issueComments"`
	} `json:"user"`
}

// Collect implements Collector.
func (a Access) Collect(ctx context.Context, t *Task) error {
	read := accessRead{owners: make(map[string]string)}
	a.threads(t, &read)
	// A scan stopped while the comments were being read keeps what it has:
	// the threads were in the report already, and what they say stays true.
	stopped := a.comments(ctx, t, &read)

	if read.private > 0 {
		t.Withheld(a.Name(), "%d of this account's comments sit in private repositories and were left out: only the token running this scan can see them", read.private)
	}
	if read.more {
		t.Warn(a.Name(), "read the newest %d of this account's own comments and stopped at the scan's own cap, while GitHub held older ones: a repository it only commented in before those cannot appear", read.comments)
	}
	if read.stuck {
		t.Warn(a.Name(), "read the newest %d of this account's own comments. GitHub said it held older ones and gave no cursor that leads to them, so they were not read", read.comments)
	}
	if read.unmarked > 0 {
		t.Warn(a.Name(), "%d pull request(s), issue(s) or comment(s) carry no standing that can be read as the account's, so they say nothing here. A pull request an agent opened in the account's name carries the agent's standing, and a report continued from a scan made before the standing was kept holds its threads without one", read.unmarked)
	}
	if read.broken > 0 {
		t.Warn(a.Name(), "%d row(s) name no repository, and were not read for standing", read.broken)
	}
	if len(read.marks) == 0 {
		if stopped == nil {
			t.Warn(a.Name(), "nothing in the report carries a standing of this account to read: no pull request, issue or comment with one. An empty list here says nothing about where it has access")
		}
		return stopped
	}

	shown := newStandings(t)
	listRead := orgListRead(t, shown.public)

	repos := make(map[string]*accessRepo)
	own := make(map[string]struct{})
	// concealed and unlisted hold the repositories where a standing was
	// replaced: against a public list that was read, and against one that
	// was not.
	concealed := make(map[string]struct{})
	unlisted := make(map[string]struct{})
	odd := make(map[string]int)
	above, below := 0, 0
	for _, m := range read.marks {
		word, replaced := shown.own(m.repo, m.word)
		owner, _, _ := splitRepo(m.repo)
		key := strings.ToLower(m.repo)
		standing := ""
		switch word {
		case assocOwner:
			if strings.ToLower(owner) == shown.target {
				// True, and it says nothing: the account owns its own
				// repositories. Counted, never listed.
				own[key] = struct{}{}
				above++
				continue
			}
			standing = model.StandingOwner
		case assocMember:
			standing = model.StandingMember
		case assocCollaborator:
			standing = model.StandingCollaborator
		default:
			if _, known := assocBelow[word]; known {
				below++
			} else {
				odd[word]++
			}
			continue
		}
		above++
		if replaced {
			if listRead {
				concealed[key] = struct{}{}
			} else {
				unlisted[key] = struct{}{}
			}
		}
		r := repos[key]
		if r == nil {
			r = &accessRepo{name: m.repo, owner: owner, tally: make(map[string]*accessTally)}
			repos[key] = r
		}
		r.add(standing, m)
	}

	kinds := a.knownOwners(t, &read, shown)
	untyped := accessUntyped(repos, kinds)
	// Asking is pointless when the public list was not read: an owner known
	// to be an organization still could not be checked against it. A scan
	// that was stopped asks nothing either: the client refuses to send.
	if len(untyped) > 0 && listRead && !t.Anonymous() {
		t.Say(a.Name(), "asking what kind of account %d repository owner(s) are", min(len(untyped), accessOwnerLookups))
		if err := a.lookUp(ctx, t, untyped, kinds); err != nil {
			stopped = err
		}
		untyped = accessUntyped(repos, kinds)
	}

	rows := make([]model.Access, 0, len(repos))
	hidden := make(map[string]struct{})
	// collaborators counts the rows recorded as collaborator, and untypedRows
	// those of them whose owner nothing told apart.
	collaborators, untypedRows := 0, 0
	for _, r := range repos {
		row, kind := r.row(kinds, shown.public, listRead)
		if accessHidden(row) {
			hidden[strings.ToLower(r.owner)] = struct{}{}
		}
		if row.Standing == model.StandingCollaborator {
			collaborators++
			if kind == "" {
				untypedRows++
			}
		}
		rows = append(rows, row)
	}
	// Organizations with no public membership first: they are the finding.
	// The name settles the rest, so two scans list the rows alike.
	sort.Slice(rows, func(i, j int) bool {
		hi, hj := accessHidden(rows[i]), accessHidden(rows[j])
		if hi != hj {
			return hi
		}
		if rows[i].Threads != rows[j].Threads {
			return rows[i].Threads > rows[j].Threads
		}
		return strings.ToLower(rows[i].Repo) < strings.ToLower(rows[j].Repo)
	})
	if len(rows) > 0 {
		t.SetAccess(rows)
	}

	if n := len(concealed); n > 0 {
		if t.Anonymous() {
			// No token, so nothing here was shown to this scan alone. The
			// public list and the threads were read at different moments
			// and one of them has moved.
			t.Warn(a.Name(), "%d repository/repositories carried a standing held through the organization that owns them, MEMBER or OWNER, though that organization is not in the account's public organization list as this scan read it. The two readings disagree, so the weaker one was recorded: collaborator", n)
		} else {
			t.Withheld(a.Name(), "%d repository/repositories carried a standing held through the organization that owns them, MEMBER or OWNER, where the account does not list that organization publicly. That membership was visible only to the token running this scan: an outside observer is shown COLLABORATOR on the same threads, so it was recorded as collaborator, the access the public can see", n)
		}
	}
	if !listRead && collaborators > 0 {
		also := ""
		if n := len(unlisted); n > 0 {
			also = fmt.Sprintf(". %d of those repositories carried a standing held through the organization that owns them, MEMBER or OWNER: collaborator is the most an outside observer is certain to be shown there", n)
		}
		t.Warn(a.Name(), "the list of organizations this account shows publicly was not read in this scan, or not to its end, so the %d row(s) recorded as collaborator do not say whether a membership is public%s", collaborators, also)
	} else if len(untyped) > 0 && stopped == nil {
		// A scan that was stopped says so itself, and the runner records it:
		// the reasons below are not why its owners went unchecked.
		why := fmt.Sprintf("the scan asks about %d at most, and a lookup can fail", accessOwnerLookups)
		if t.Anonymous() {
			why = "that takes a request each, out of an allowance every scan with no token shares"
		}
		t.Warn(a.Name(), "%d repository owner(s) were not checked for being an organization: %s. The %d row(s) under them do not say whether the access is to an organization, so the count of organizations without a public membership is a floor", len(untyped), why, untypedRows)
	}
	if len(odd) > 0 {
		words := make([]string, 0, len(odd))
		n := 0
		for w, c := range odd {
			words = append(words, w)
			n += c
		}
		sort.Strings(words)
		t.Warn(a.Name(), "%d thread(s) carry a standing this version has no meaning for (%s), and were left out", n, strings.Join(words, ", "))
	}

	orgNote := "organizations whose repositories the account has been given access to, and whose public member list it is not in. An outside collaborator or a member who does not show the membership: GitHub does not say which"
	if !listRead || len(untyped) > 0 {
		orgNote += ". A floor: not every owner could be checked"
	}
	t.AddStats(
		model.Stat{Label: "Repositories with more than a contributor's standing", Value: len(rows) + len(own),
			Note: fmt.Sprintf("owner, member or collaborator on the threads read. %d of them are the account's own, which are not listed", len(own))},
		model.Stat{Label: "Organizations it has access to without a public membership", Value: len(hidden), Note: orgNote},
		model.Stat{Label: "Threads read for standing", Value: len(read.marks),
			Note: fmt.Sprintf("%d pull request(s), %d issue(s) the account opened and %d of its own comments. %d carried owner, member or collaborator, and %d a contributor's standing or none, which is not access",
				read.count[accessFromPR], read.count[accessFromIssue], read.count[accessFromComment], above, below)},
	)
	t.Note(a.Name(), "standing was read from the threads this scan holds: %d pull request(s), %d issue(s) the account opened and %d of its own comments. A repository where it wrote none of those cannot appear, whatever access it has there. GitHub stamps today's standing on every thread, however old, so the dates on a row are those of the threads and not of when access was given",
		read.count[accessFromPR], read.count[accessFromIssue], read.count[accessFromComment])
	return stopped
}

// threads takes the standing off the pull requests and issues the report
// already holds. It asks GitHub nothing.
func (a Access) threads(t *Task, read *accessRead) {
	for _, pr := range t.SnapshotPRs() {
		read.add(accessFromPR, pr.Repo, pr.Association, pr.CreatedAt)
	}
	for _, issue := range t.SnapshotIssues() {
		// On an issue the standing is that of whoever opened it. Read off an
		// issue the account only commented in, it would be somebody else's
		// standing credited to the account.
		if issue.Role != issueRoleOpened || (issue.Author != "" && !strings.EqualFold(issue.Author, t.Target)) {
			continue
		}
		read.add(accessFromIssue, issue.Repo, issue.Association, issue.CreatedAt)
	}
}

// comments reads the standing off the account's own comments. An error comes
// back only when the scan was cancelled: anything else is recorded as a gap
// and what was read is kept.
func (a Access) comments(ctx context.Context, t *Task, read *accessRead) error {
	pages := t.Opts.AccessCommentPages
	switch {
	case pages <= 0:
		t.Warn(a.Name(), "the standing on this account's own comments was not read in this scan, so a repository it only ever commented in cannot appear")
		return nil
	case t.Anonymous():
		// The limiter would refuse the request unsent. Said here in words a
		// reader can act on.
		t.Warn(a.Name(), "the standing on this account's own comments was not read: GitHub serves an account's comments through GraphQL only, which a caller with no token does not have. A repository it only ever commented in cannot appear")
		return nil
	}

	cursor := ""
	for page := 1; page <= pages; page++ {
		vars := map[string]any{"l": t.Target, "cursor": nil}
		if cursor != "" {
			vars["cursor"] = cursor
		}
		var out accessCommentsResult
		if err := graphQL(ctx, t, a.Name(), "this account's own comments", accessCommentsQuery, vars, &out); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			t.Warn(a.Name(), "this account's own comments could not be read past the first %d (%v), so a repository it only commented in may be missing", read.comments, err)
			return nil
		}
		if out.User == nil {
			t.Warn(a.Name(), "GitHub returned no account named %q when asked for its comments, so none was read", t.Target)
			return nil
		}
		list := out.User.IssueComments
		next := list.PageInfo.StartCursor
		if cursor != "" && next == cursor {
			// Asked for what lies before a cursor, GitHub answered with a
			// page that starts at it: the page already read. Counted again,
			// every comment on it would be two.
			read.stuck = true
			return nil
		}
		read.comments += len(list.Nodes)
		for _, n := range list.Nodes {
			if n == nil || n.Repository == nil {
				read.broken++
				continue
			}
			// GraphQL answers relative to the viewer: a token that can see a
			// private repository is handed the comments made in it. Nothing
			// of such a row is used, not even its owner.
			if n.Repository.IsPrivate {
				read.private++
				continue
			}
			repo := n.Repository.NameWithOwner
			read.add(accessFromComment, repo, n.AuthorAssociation, n.CreatedAt)
			if owner, _, ok := splitRepo(repo); ok && ValidRepoName(repo) && strings.EqualFold(owner, n.Repository.Owner.Login) {
				if kind := n.Repository.Owner.Typename; kind == ownerOrg || kind == ownerPerson {
					read.owners[strings.ToLower(owner)] = kind
				}
			}
		}
		t.Say(a.Name(), "comments: %d read", read.comments)

		switch {
		case !list.PageInfo.HasPreviousPage:
			return nil
		case next == "":
			// Older comments exist and nothing leads to them.
			read.stuck = true
			return nil
		case page == pages:
			read.more = true
			return nil
		}
		cursor = next
	}
	return nil
}

// knownOwners gathers what the scan can already say about who owns the
// repositories, without asking: an organization the account lists publicly,
// an owner the comments typed, an owner the contributions typed.
func (a Access) knownOwners(t *Task, read *accessRead, shown *standings) map[string]string {
	kinds := make(map[string]string)
	set := func(owner, kind string) {
		key := strings.ToLower(owner)
		if key == "" || (kind != ownerOrg && kind != ownerPerson) {
			return
		}
		if _, known := kinds[key]; !known {
			kinds[key] = kind
		}
	}
	for org := range shown.public {
		set(org, ownerOrg)
	}
	for owner, kind := range read.owners {
		set(owner, kind)
	}
	for _, rc := range t.SnapshotRepoContribs() {
		if owner, _, ok := splitRepo(rc.Repo); ok {
			set(owner, rc.OwnerType)
		}
	}
	// The account itself is not an organization it could be a member of.
	set(shown.target, ownerPerson)
	return kinds
}

// accessUntyped lists the owners nothing has told apart yet, of the
// repositories whose row would be collaborator. The owners with the most
// threads come first, so a cap on asking falls on the least of them.
func accessUntyped(repos map[string]*accessRepo, kinds map[string]string) []string {
	threads := make(map[string]int)
	spelled := make(map[string]string)
	for _, r := range repos {
		standing, tally := r.strongest()
		if standing != model.StandingCollaborator {
			continue
		}
		key := strings.ToLower(r.owner)
		if _, known := kinds[key]; known {
			continue
		}
		threads[key] += tally.threads
		spelled[key] = r.owner
	}
	out := make([]string, 0, len(threads))
	for key := range threads {
		out = append(out, key)
	}
	sort.Slice(out, func(i, j int) bool {
		if threads[out[i]] != threads[out[j]] {
			return threads[out[i]] > threads[out[j]]
		}
		return out[i] < out[j]
	})
	for i, key := range out {
		out[i] = spelled[key]
	}
	return out
}

// lookUp asks GitHub what kind of account the first few owners are. An error
// comes back only when the scan was cancelled. An owner that could not be
// asked about stays unknown, and the caller says how many did.
func (a Access) lookUp(ctx context.Context, t *Task, owners []string, kinds map[string]string) error {
	for i, owner := range owners {
		if i >= accessOwnerLookups {
			break
		}
		// The name goes into a request path. ValidRepoName let it through as
		// half of a repository name, and that allows nothing a path could be
		// bent with, but the check belongs next to the request.
		if !validGitHubLogin(owner) || !plainLogin(owner) {
			continue
		}
		var account struct {
			Type string `json:"type"`
		}
		if err := t.Client.GetJSON(ctx, "/users/"+url.PathEscape(owner), &account); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Renamed or deleted since the thread was read, refused, or the
			// allowance is spent: the owner stays unknown. A spent allowance
			// is not hammered by going on, because the limiter then refuses
			// each further request without sending it.
			continue
		}
		if account.Type == ownerOrg || account.Type == ownerPerson {
			kinds[strings.ToLower(owner)] = account.Type
		}
	}
	return nil
}

// accessTally is the threads and comments of one repository that carry one
// standing.
type accessTally struct {
	threads     int
	first, last time.Time
	// search and comments say which source the marks came from.
	search, comments bool
}

// accessRepo is one repository and what its threads say, by standing.
type accessRepo struct {
	// name and owner are kept as GitHub spelled them on the first mark.
	name, owner string
	tally       map[string]*accessTally
}

func (r *accessRepo) add(standing string, m accessMark) {
	tally := r.tally[standing]
	if tally == nil {
		tally = &accessTally{}
		r.tally[standing] = tally
	}
	tally.threads++
	if m.from == accessFromComment {
		tally.comments = true
	} else {
		tally.search = true
	}
	// A mark with no date still counts, and dates nothing.
	if m.at.IsZero() {
		return
	}
	if tally.first.IsZero() || m.at.Before(tally.first) {
		tally.first = m.at
	}
	if m.at.After(tally.last) {
		tally.last = m.at
	}
}

// accessStrength orders the standings a row can carry, strongest first.
var accessStrength = []string{model.StandingOwner, model.StandingMember, model.StandingCollaborator}

// strongest picks the standing a repository's row carries. One reading of
// one repository gives one standing, since the mark is the standing at the
// moment it is read. Two can only meet when the threads were read at
// different moments, as in a scan continued from an earlier one.
func (r *accessRepo) strongest() (string, *accessTally) {
	for _, standing := range accessStrength {
		if tally := r.tally[standing]; tally != nil {
			return standing, tally
		}
	}
	return "", &accessTally{}
}

// row builds the record of one repository, and returns with it the kind of
// account that owns the repository, "" when nothing told.
func (r *accessRepo) row(kinds map[string]string, public map[string]struct{}, listRead bool) (model.Access, string) {
	standing, tally := r.strongest()
	key := strings.ToLower(r.owner)
	kind := kinds[key]
	_, listed := public[key]

	var orgPublic *bool
	var note string
	given := "GitHub marks the account's threads here COLLABORATOR, as an outside observer is shown them: the account has been given access to this repository. "
	switch {
	case standing == model.StandingMember:
		orgPublic = boolPtr(true)
		note = fmt.Sprintf("GitHub marks the account's threads here MEMBER, and %s is in the account's public organization list: a membership it shows", r.owner)
	case standing == model.StandingOwner:
		orgPublic = boolPtr(true)
		note = fmt.Sprintf("GitHub marks the account OWNER of this repository, which stands under %s and not under the account's own name. %s is in the account's public organization list", r.owner, r.owner)
	case kind == ownerPerson:
		note = given + fmt.Sprintf("%s is a personal account, so this is access one person gave another and says nothing about an organization", r.owner)
	case kind != ownerOrg:
		note = given + fmt.Sprintf("Whether %s is an organization was not checked in this scan, so this row says nothing about a membership", r.owner)
	case listed:
		orgPublic = boolPtr(true)
		note = given + fmt.Sprintf("%s is an organization the account lists publicly", r.owner)
	case !listRead:
		note = given + fmt.Sprintf("%s is an organization. The account's public organization list was not read in this scan, so whether a membership is public is not known", r.owner)
	default:
		orgPublic = boolPtr(false)
		note = given + fmt.Sprintf("%s is an organization, and the account is not in its public member list. That is true of an outside collaborator and of a member who does not show the membership, and GitHub does not say which", r.owner)
	}
	for _, other := range accessStrength {
		if also := r.tally[other]; also != nil && other != standing {
			note += fmt.Sprintf(". %d other thread(s) here read %s, at another moment", also.threads, other)
		}
	}
	note += ". The dates are those of the threads read: GitHub stamps today's standing on old threads too, so they do not say when access was given"

	source := accessSearchSource
	switch {
	case tally.search && tally.comments:
		source = accessSearchSource + " and " + accessCommentSource
	case tally.comments:
		source = accessCommentSource
	}
	return model.Access{
		Repo:      r.name,
		Owner:     r.owner,
		Standing:  standing,
		Threads:   tally.threads,
		FirstSeen: tally.first,
		LastSeen:  tally.last,
		OrgPublic: orgPublic,
		// GitHub states the standing outright. What it leaves open is in the
		// note, word for word.
		Prov: Prov(source, model.Verified, note),
	}, kind
}

// accessHidden reports whether a row is the finding: access to an
// organization's repository with no public membership beside it.
func accessHidden(row model.Access) bool {
	return row.OrgPublic != nil && !*row.OrgPublic
}
