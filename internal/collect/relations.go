package collect

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
)

// Relations ranks how strongly the target interacts with every other account
// the scan touched.
//
// The ranking is a weighted sum, and a weighted sum is an opinion. So every
// signal keeps its raw count in the output, the weights are published with the
// record, and nothing is collapsed into a single opaque number. A reader who
// disagrees with the weighting can recompute it from the same data.
//
// Signal strength is ordered by how much deliberate, costly interaction it
// implies. Writing a commit together is near proof of direct collaboration.
// Clicking a star is nearly free, so it is worth almost nothing on its own and
// only matters in volume.
type Relations struct{}

// Name implements Collector.
func (Relations) Name() string { return "relations" }

// Weight constants. These are an editorial choice, stated openly rather than
// buried, and they travel with every record in RelationSignal.Weight.
const (
	wCoAuthor      = 12.0 // wrote a commit together
	wMutualFollow  = 10.0 // both sides opted in
	wPRIntoTheirs  = 6.0  // contributed into an account's own repository
	wCoContributor = 5.0  // worked in the same codebase
	wSharedOrg     = 4.0  // institutional link
	wReviewed      = 6.0  // read and judged their code
	wFollow        = 3.0  // one directional interest
	wCommented     = 2.0  // took part in a thread they opened
	wNamed         = 2.0  // opened a thread that names the target
	wStargazer     = 1.0  // cheapest possible action
)

const (
	sigCoAuthor      = "co_author"
	sigMutualFollow  = "mutual_follow"
	sigPRIntoTheirs  = "pr_into_their_repo"
	sigCoContributor = "co_contributor"
	sigSharedOrg     = "shared_org"
	sigFollows       = "target_follows_them"
	sigFollowedBy    = "they_follow_target"
	sigStargazer     = "starred_their_repos"
	sigReviewed      = "reviewed_their_pr"
	sigCommented     = "commented_on_their_thread"
	sigTargetStarred = "target_starred_their_repos"
	// sigNamedBy is worded for what is actually known. A search result says
	// a thread names the target and not who in it did, so the one person
	// known is whoever opened the thread.
	sigNamedBy = "named_target_in_their_thread"
)

const (
	// relMemberPages and relContributorPages cap pages of 100 read from an
	// organization's public members and from a repository's contributors.
	relMemberPages      = 5
	relContributorPages = 2
)

// relTrailerOnly opens the note of a relationship that rests on co-author
// trailers alone.
const relTrailerOnly = "named only in commit trailers: no follow, shared repository, review or thread connects the two accounts, which is how a tool that signs the commits it helped write appears"

// relNamedCap bounds how many threads by one person count towards the
// ranking. A maintainer whose weekly announcement thanks the same people
// would otherwise outrank someone the target writes code with.
const relNamedCap = 5

// relAccount accumulates every signal observed for one other account.
type relAccount struct {
	login     string
	name      string
	avatar    string
	kind      string
	counts    map[string]int
	details   map[string]string
	repos     map[string]struct{}
	orgs      map[string]struct{}
	follows   bool
	followedB bool
}

type relBuilder struct {
	mu     sync.Mutex
	target string
	by     map[string]*relAccount
}

func newRelBuilder(target string) *relBuilder {
	return &relBuilder{target: strings.ToLower(target), by: make(map[string]*relAccount)}
}

// get returns the accumulator for login, creating it on first sight. It
// refuses the target itself and empty logins, which would otherwise show the
// account relating to itself.
func (b *relBuilder) get(login string) *relAccount {
	key := strings.ToLower(strings.TrimSpace(login))
	if key == "" || key == b.target {
		return nil
	}
	a, ok := b.by[key]
	if !ok {
		a = &relAccount{
			login:   login,
			counts:  make(map[string]int),
			details: make(map[string]string),
			repos:   make(map[string]struct{}),
			orgs:    make(map[string]struct{}),
		}
		b.by[key] = a
	}
	return a
}

func (b *relBuilder) add(login, signal string, n int, repo string) {
	if n <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	a := b.get(login)
	if a == nil {
		return
	}
	a.counts[signal] += n
	if repo != "" {
		a.repos[repo] = struct{}{}
	}
}

func (b *relBuilder) meta(login, name, avatar, kind string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := b.get(login)
	if a == nil {
		return
	}
	if name != "" {
		a.name = name
	}
	if avatar != "" {
		a.avatar = avatar
	}
	if kind != "" {
		a.kind = kind
	}
}

func (b *relBuilder) org(login, org string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := b.get(login)
	if a == nil {
		return
	}
	a.orgs[org] = struct{}{}
	a.counts[sigSharedOrg] = len(a.orgs)
}

func (b *relBuilder) follow(login string, targetFollows, followsTarget bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := b.get(login)
	if a == nil {
		return
	}
	if targetFollows {
		a.follows = true
	}
	if followsTarget {
		a.followedB = true
	}
}

type relUser struct {
	Login     string `json:"login"`
	ID        int64  `json:"id"`
	Type      string `json:"type"`
	AvatarURL string `json:"avatar_url"`
}

type relContributor struct {
	Login         string `json:"login"`
	Type          string `json:"type"`
	AvatarURL     string `json:"avatar_url"`
	Contributions int    `json:"contributions"`
}

// coAuthorNoReply pulls a login out of a GitHub privacy address. The numeric
// prefix is the immutable account id and the suffix is the login at the time
// the commit was written, which is the only deterministic way to resolve a
// Co-authored-by trailer to an account without spending a search call.
//
// Go uses RE2, which has no lookahead, so the login shape is validated by
// validGitHubLogin rather than by the pattern.
var coAuthorNoReply = regexp.MustCompile(`(?i)^(?:([0-9]+)\+)?([A-Za-z0-9-]{1,39})@users\.noreply\.github\.com$`)

// validGitHubLogin applies the rules GitHub enforces on account names:
// alphanumerics and single hyphens, never leading or trailing, at most 39
// characters. Rejecting a malformed candidate matters because a bad login
// would be reported as a real account.
func validGitHubLogin(s string) bool {
	if len(s) == 0 || len(s) > 39 {
		return false
	}
	if s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	return !strings.Contains(s, "--")
}

var coAuthorTrailer = regexp.MustCompile(`^(.*?)\s*<([^>]+)>$`)

// Collect implements Collector.
func (r Relations) Collect(ctx context.Context, t *Task) error {
	if !t.Opts.Relations {
		t.Warn(r.Name(), "relationships were not ranked in this scan")
		return nil
	}
	b := newRelBuilder(t.Target)

	// 1. Follow graph. Cheap, and the only signal both parties opted into.
	t.Say(r.Name(), "reading the follow graph")
	followPages := t.Opts.FollowPages
	if followPages <= 0 {
		followPages = 10
	}
	// followsRead stays true only while both lists were read. A count of
	// mutual follows needs both, and is not published from one.
	followsRead := true
	following, moreFollowing, err := readList[relUser](ctx, t, r.Name(), "the following list", fmt.Sprintf("/users/%s/following", t.Target), followPages)
	if err != nil {
		followsRead = false
		t.Warn(r.Name(), "following list failed: %v", err)
	}
	if moreFollowing {
		t.Warn(r.Name(), "following list truncated at %d accounts: the follow signal is a floor, not a total", len(following))
	}
	for _, u := range following {
		b.follow(u.Login, true, false)
		b.meta(u.Login, "", u.AvatarURL, u.Type)
	}
	followers, moreFollowers, err := readList[relUser](ctx, t, r.Name(), "the followers list", fmt.Sprintf("/users/%s/followers", t.Target), followPages)
	if err != nil {
		followsRead = false
		t.Warn(r.Name(), "followers list failed: %v", err)
	}
	for _, u := range followers {
		b.follow(u.Login, false, true)
		b.meta(u.Login, "", u.AvatarURL, u.Type)
	}
	if moreFollowers {
		t.Warn(r.Name(), "follower list truncated at %d accounts: the follow signal is a floor, not a total", len(followers))
	}

	// 2. Shared organizations. One call per public org.
	for _, o := range t.SnapshotOrgs() {
		if o.Membership != "public" {
			continue
		}
		members, moreMembers, err := readList[relUser](ctx, t, r.Name(), "public members of "+o.Login, fmt.Sprintf("/orgs/%s/public_members", o.Login), relMemberPages)
		if err != nil {
			t.Warn(r.Name(), "public members of %s failed: %v", o.Login, err)
			continue
		}
		if moreMembers {
			t.Warn(r.Name(), "read the first %d public members of %s and stopped, so members beyond them are not counted as sharing it", len(members), o.Login)
		}
		for _, u := range members {
			b.org(u.Login, o.Login)
			b.meta(u.Login, "", u.AvatarURL, u.Type)
		}
	}

	// 3. Co-contributors. This is the core "who do they code with" signal:
	// everyone who committed into a repository the target also committed into.
	repos := relRepoWorklist(t)
	if n := t.Opts.ContributorRepos; n > 0 && len(repos) > n {
		t.Warn(r.Name(), "co-contributor scan capped at %d repositories, %d lower ranked repositories were not read", n, len(repos)-n)
		repos = repos[:n]
	}
	t.Say(r.Name(), "reading contributors of %d repositories", len(repos))
	// Workers only collect what went wrong. It is reported afterwards, in
	// order: warned from inside the workers, the same scan listed the same
	// failures in a different order every time it ran.
	var cmu sync.Mutex
	contribFailed := make(map[string]string)
	contribCut := make(map[string]string)
	relEachRepo(ctx, repos, 6, func(full string) {
		people, morePeople, err := readList[relContributor](ctx, t, r.Name(), "contributors of "+full, fmt.Sprintf("/repos/%s/contributors?per_page=100", full), relContributorPages)
		if err != nil {
			cmu.Lock()
			contribFailed[full] = err.Error()
			cmu.Unlock()
			return
		}
		if morePeople {
			cmu.Lock()
			contribCut[full] = ""
			cmu.Unlock()
		}
		for _, p := range people {
			if strings.EqualFold(p.Login, t.Target) || p.Type == "Bot" || strings.HasSuffix(p.Login, "[bot]") {
				continue
			}
			b.add(p.Login, sigCoContributor, 1, full)
			b.meta(p.Login, "", p.AvatarURL, p.Type)
		}
	})
	for _, full := range sortedStrings(contribFailed) {
		t.Warn(r.Name(), "contributors of %s failed: %s", full, contribFailed[full])
	}
	if cut := sortedStrings(contribCut); len(cut) > 0 {
		named := cut
		if len(named) > 5 {
			named = append(append([]string(nil), cut[:5]...), fmt.Sprintf("and %d more", len(cut)-5))
		}
		t.Warn(r.Name(), "only the %d most active contributors were read from %s, so the less active contributors there are missing from the ranking", relContributorPages*100, strings.Join(named, ", "))
	}

	// 4. Co-authors. Strongest signal available, and free: the trailers are
	// already in commit messages the commits collector fetched.
	// pending holds trailers written with a real address, by address, with
	// the repositories they were seen in. Those need a lookup to resolve.
	pending := make(map[string][]string)
	unreadable := 0
	// tools counts commits a tool co-signed, by the tool's name.
	tools := make(map[string]int)
	for _, c := range t.SnapshotCommits() {
		// A person is credited once for a commit, however many trailers
		// name them. Two spellings of one privacy address on one commit
		// used to count as two co-authored commits, at the highest weight
		// there is.
		credited := make(map[string]struct{})
		for _, trailer := range c.CoAuthors {
			// An app first. Its login has brackets in it, so it is not a
			// login a person could have and the next check would turn it
			// away as an address nobody can be found behind.
			if app, ok := relAppFromTrailer(trailer); ok {
				if _, dup := credited[strings.ToLower(app)]; !dup {
					credited[strings.ToLower(app)] = struct{}{}
					tools[app]++
				}
				continue
			}
			if login, ok := relLoginFromTrailer(trailer); ok {
				key := strings.ToLower(login)
				_, placeholder := placeholderLogins[key]
				_, dup := credited[key]
				// The accounts GitHub signs for when it cannot name a
				// person are not collaborators, on this path as on the
				// lookup path.
				if dup || placeholder || strings.EqualFold(login, t.Target) {
					continue
				}
				credited[key] = struct{}{}
				if name, isTool := toolName(login); isTool {
					tools[name]++
					continue
				}
				b.add(login, sigCoAuthor, 1, c.Repo)
				continue
			}
			addr := relAddressFromTrailer(trailer)
			if addr == "" {
				// Not an address a lookup can be made for. Still a
				// co-author the ranking does not have.
				unreadable++
				continue
			}
			if _, dup := credited["@"+addr]; dup {
				continue
			}
			credited["@"+addr] = struct{}{}
			if login, known := toolByAddress[addr]; known {
				// The address a known tool commits under. No lookup is
				// spent on it.
				name, _ := toolName(login)
				tools[name]++
				continue
			}
			pending[addr] = append(pending[addr], c.Repo)
		}
	}
	relResolveCoAuthors(ctx, t, b, pending, unreadable, tools)
	if len(tools) > 0 {
		names := make([]string, 0, len(tools))
		total := 0
		for name, n := range tools {
			names = append(names, name)
			total += n
		}
		// Most used first, the name settling a tie.
		sort.Slice(names, func(i, j int) bool {
			if tools[names[i]] != tools[names[j]] {
				return tools[names[i]] > tools[names[j]]
			}
			return names[i] < names[j]
		})
		for _, name := range names {
			t.AddStats(model.Stat{Label: "Commits co-signed by a tool", Text: name, Value: tools[name],
				Note: "commits whose co-author trailer names " + name + ", which is a tool and not a person. Counted here, and not as a collaborator"})
		}
		t.Note(r.Name(), "%d commit(s) name a tool as co-author (%s). A tool that writes or helps write a commit signs it this way. They are counted as tools the account uses, and are left out of the ranking of people", total, strings.Join(names, ", "))
	}

	// 5. Pull requests the target opened into an account's own repository.
	orgNames := make(map[string]struct{})
	for _, o := range t.SnapshotOrgs() {
		orgNames[strings.ToLower(o.Login)] = struct{}{}
	}
	for _, pr := range t.SnapshotPRs() {
		owner, _, ok := strings.Cut(pr.Repo, "/")
		if !ok || strings.EqualFold(owner, t.Target) {
			continue
		}
		// An owner we already know to be an organization is not a person, so
		// the PR says nothing about a one to one relationship.
		if _, isOrg := orgNames[strings.ToLower(owner)]; isOrg {
			continue
		}
		b.add(owner, sigPRIntoTheirs, 1, pr.Repo)
	}

	// 6. Stargazers of the target's own repositories. Weakest and most
	// expensive signal, so it is capped hard and weighted near zero.
	if t.Anonymous() {
		// Measured on 2026-12-11: GET /repos/{owner}/{repo}/stargazers answers
		// 401 to a caller with no token. Asking anyway would spend two of the
		// 60 hourly requests to learn nothing.
		t.Warn(r.Name(), "who starred this account's repositories was not read: GitHub only lists stargazers for a caller with a token")
	} else if t.Opts.StargazerRepos > 0 && t.Opts.StargazerPages > 0 {
		own := relOwnedByStars(t)
		if n := t.Opts.StargazerRepos; len(own) > n {
			t.Warn(r.Name(), "stargazers were read for the %d most starred repositories, %d others were not read", n, len(own)-n)
			own = own[:n]
		}
		t.Say(r.Name(), "reading stargazers of %d repositories", len(own))
		truncated, unlisted := 0, 0
		starFailed := make(map[string]string)
		var tmu sync.Mutex
		relEachRepo(ctx, own, 4, func(full string) {
			people, morePeople, err := readList[relUser](ctx, t, r.Name(), "stargazers of "+full, fmt.Sprintf("/repos/%s/stargazers?per_page=100", full), t.Opts.StargazerPages)
			if err != nil {
				// GitHub answers "not found" for the stargazers of some
				// repositories that plainly exist. That is one fact about
				// the account's repositories, said once below, and not a
				// separate failure for each of them.
				if errors.Is(err, ghclient.ErrNotFound) || errors.Is(err, ghclient.ErrForbidden) {
					tmu.Lock()
					unlisted++
					tmu.Unlock()
					return
				}
				tmu.Lock()
				starFailed[full] = err.Error()
				tmu.Unlock()
				return
			}
			if morePeople {
				tmu.Lock()
				truncated++
				tmu.Unlock()
			}
			for _, u := range people {
				b.add(u.Login, sigStargazer, 1, full)
				b.meta(u.Login, "", u.AvatarURL, u.Type)
			}
		})
		for _, full := range sortedStrings(starFailed) {
			t.Warn(r.Name(), "stargazers of %s failed: %s", full, starFailed[full])
		}
		if truncated > 0 {
			t.Warn(r.Name(), "stargazer list hit the page cap on %d repositories: star counts here are a floor, not a total", truncated)
		}
		if unlisted > 0 {
			t.Warn(r.Name(), "GitHub would not list who starred %d of the account's repositories, so nobody who starred those is counted", unlisted)
		}
	} else {
		t.Warn(r.Name(), "who starred this account's repositories was not read in this scan")
	}

	// 7. Whose repositories the target itself starred. The mirror image of
	// the stargazer signal, and free: the stars collector already read them.
	known := make(map[string]struct{})
	for _, o := range t.SnapshotOrgs() {
		known[strings.ToLower(o.Login)] = struct{}{}
	}
	for _, st := range t.SnapshotStarred() {
		if _, isOrg := known[strings.ToLower(st.Owner)]; isOrg {
			continue
		}
		b.add(st.Owner, sigTargetStarred, 1, st.Repo)
	}

	// 8 and 9. Conversation: whose pull requests the target reviewed, and
	// whose threads it commented on. A lot of real working relationships
	// live here and nowhere else.
	relReviews(ctx, t, b)
	relComments(ctx, t, b)
	relThreads(t, b)

	relations, found := b.rankAll(t.Opts.RelationTop)
	if found > len(relations) {
		t.Warn(r.Name(), "%d accounts had at least one interaction with this one, and the %d strongest are listed: the rest are not in this report", found, len(relations))
	}
	relNames(ctx, t, relations)
	t.SetRelations(relations)
	trailerOnly := 0
	for _, rel := range relations {
		if strings.HasPrefix(rel.Prov.Note, relTrailerOnly) {
			trailerOnly++
		}
	}
	if trailerOnly > 0 {
		t.Note(r.Name(), "%d ranked account(s) are named only in commit trailers, with nothing else connecting them to this account. They are marked as inferred: a coding assistant or another tool that signs the commits it helped write looks exactly like this, and the data has no field to tell it from a person", trailerOnly)
	}

	mutual, coAuthors := 0, 0
	for _, rel := range relations {
		if rel.Mutual {
			mutual++
		}
		for _, s := range rel.Signals {
			if s.Kind == sigCoAuthor {
				coAuthors++
			}
		}
	}
	t.AddStats(
		model.Stat{Label: "Related accounts ranked", Value: len(relations),
			Note: fmt.Sprintf("the strongest of %d accounts with at least one measured interaction", found)},
		model.Stat{Label: "Direct co-authors", Value: coAuthors,
			Note: "accounts among those ranked that share a commit with the target, the strongest collaboration evidence"},
	)
	if followsRead {
		// Only when both lists were read. With one of them failed this
		// published "Mutual follows: 0", which nobody had measured.
		t.AddStats(model.Stat{Label: "Mutual follows", Value: mutual,
			Note: "among those ranked, both accounts followed each other, the only signal both sides opted into"})
	}
	return nil
}

// relNames fills in the display name of each ranked account.
//
// None of the endpoints the signals come from return a name, only a login, and
// a list of logins is hard to read as a list of people. One request per
// account would cost a hundred core calls, so the names are fetched through
// GraphQL instead, fifty accounts to a query using aliases. That needs a
// token: GraphQL is unavailable to an anonymous caller, who gets logins only.
//
// repositoryOwner is used rather than user because some ranked accounts are
// organizations, and user() answers null for those.
func relNames(ctx context.Context, t *Task, relations []model.Relation) {
	if t.Anonymous() || len(relations) == 0 {
		return
	}
	const chunk = 50
	for start := 0; start < len(relations); start += chunk {
		end := start + chunk
		if end > len(relations) {
			end = len(relations)
		}
		var q strings.Builder
		q.WriteString("query{")
		asked := 0
		for i := start; i < end; i++ {
			login := relations[i].Login
			// The login is written into the query text, so it is held to
			// GitHub's own username rules first. Anything else is skipped.
			if !validGitHubLogin(login) || !plainLogin(login) {
				continue
			}
			fmt.Fprintf(&q, "u%d:repositoryOwner(login:%q){login ... on User{name} ... on Organization{name}}", i, login)
			asked++
		}
		q.WriteString("}")
		if asked == 0 {
			continue
		}
		var out map[string]*struct {
			Login string `json:"login"`
			Name  string `json:"name"`
		}
		if err := graphQL(ctx, t, "relations", "display names of the ranked accounts", q.String(), nil, &out); err != nil {
			if ctx.Err() == nil {
				t.Warn("relations", "display names for the ranked accounts could not be read (%v), so they are listed by username only", err)
			}
			return
		}
		for i := start; i < end; i++ {
			if node := out[fmt.Sprintf("u%d", i)]; node != nil && node.Name != "" {
				relations[i].Name = node.Name
			}
		}
	}
}

// plainLogin reports whether s uses only the characters a GitHub login can
// contain. validGitHubLogin checks the hyphen rules and the length; this
// checks the alphabet, and both must hold before a login is written into a
// query.
func plainLogin(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return s != ""
}

// rank converts accumulated counts into scored, sorted relations.
// rank returns the strongest relationships, at most top of them.
func (b *relBuilder) rank(top int) []model.Relation {
	out, _ := b.rankAll(top)
	return out
}

// rankAll is rank that also says how many accounts had any relationship at
// all, which is what a cut list has to be measured against.
func (b *relBuilder) rankAll(top int) ([]model.Relation, int) {
	b.mu.Lock()
	defer b.mu.Unlock()

	out := make([]model.Relation, 0, len(b.by))
	for _, a := range b.by {
		rel := model.Relation{
			Login:      a.login,
			Name:       a.name,
			AvatarURL:  a.avatar,
			Type:       a.kind,
			Follows:    a.follows,
			FollowedBy: a.followedB,
			Mutual:     a.follows && a.followedB,
		}

		addSignal := func(kind string, count int, weight float64, detail string) {
			if count <= 0 {
				return
			}
			score := float64(count) * weight
			rel.Signals = append(rel.Signals, model.RelationSignal{
				Kind: kind, Count: count, Weight: weight, Score: score, Detail: detail,
			})
			rel.Score += score
		}

		switch {
		case rel.Mutual:
			addSignal(sigMutualFollow, 1, wMutualFollow, "both accounts follow each other")
		case a.follows:
			addSignal(sigFollows, 1, wFollow, "the target follows this account")
		case a.followedB:
			addSignal(sigFollowedBy, 1, wFollow, "this account follows the target")
		}

		addSignal(sigCoAuthor, a.counts[sigCoAuthor], wCoAuthor, "commits co-authored with the target")
		addSignal(sigCoContributor, a.counts[sigCoContributor], wCoContributor, "repositories both accounts committed to")
		addSignal(sigPRIntoTheirs, a.counts[sigPRIntoTheirs], wPRIntoTheirs, "pull requests the target opened into this account's repositories")
		addSignal(sigSharedOrg, a.counts[sigSharedOrg], wSharedOrg, "organizations both accounts publicly belong to")
		addSignal(sigReviewed, a.counts[sigReviewed], wReviewed, "pull requests by this account that the target reviewed")
		addSignal(sigCommented, a.counts[sigCommented], wCommented, "public threads opened by this account that the target commented on")
		addSignal(sigNamedBy, min(a.counts[sigNamedBy], relNamedCap), wNamed, "public threads opened by this account that name the target")
		addSignal(sigStargazer, a.counts[sigStargazer], wStargazer, "repositories of the target this account starred")
		addSignal(sigTargetStarred, a.counts[sigTargetStarred], wStargazer, "repositories of this account the target starred")

		if rel.Score <= 0 {
			continue
		}
		rel.SharedRepos = sortedKeys(a.repos)
		rel.SharedOrgs = sortedKeys(a.orgs)
		// A score built only from stars or a one way follow is a weak lead, so
		// it is labelled inferred. Anything involving shared code or a mutual
		// follow is a directly observed interaction.
		conf := model.Inferred
		if a.counts[sigCoAuthor] > 0 || a.counts[sigCoContributor] > 0 || a.counts[sigPRIntoTheirs] > 0 ||
			a.counts[sigReviewed] > 0 || a.counts[sigCommented] > 0 || rel.Mutual {
			conf = model.Verified
		}
		note := "score is a weighted sum of the signals listed on this record, not a measurement of a real world relationship"
		// Named in commit trailers and connected in no other way at all.
		// A person one writes commits with nearly always shows up somewhere
		// else too: as a contributor to the same repository, a follow, a
		// review, a thread. An account that never does is very often a tool
		// that signs the commits it helped write. There is no field that
		// says so, and none is guessed: the record says what was and was not
		// seen, and is not presented as an observed collaboration.
		if len(rel.Signals) == 1 && a.counts[sigCoAuthor] > 0 {
			conf = model.Inferred
			note = relTrailerOnly + ". " + note
		}
		rel.Prov = Prov("relations", conf, note)
		out = append(out, rel)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return strings.ToLower(out[i].Login) < strings.ToLower(out[j].Login)
	})

	if len(out) > 0 {
		best := out[0].Score
		for i := range out {
			if best > 0 {
				out[i].Normalized = out[i].Score / best * 100
			}
			out[i].Rank = i + 1
			out[i].Band = out[i].Strength()
		}
	}
	found := len(out)
	if top > 0 && len(out) > top {
		out = out[:top]
	}
	return out, found
}

// relLoginFromTrailer resolves a Co-authored-by trailer to a login, which is
// only deterministic for GitHub noreply addresses.
func relLoginFromTrailer(trailer string) (string, bool) {
	email := strings.TrimSpace(trailer)
	if m := coAuthorTrailer.FindStringSubmatch(trailer); len(m) == 3 {
		email = strings.TrimSpace(m[2])
	}
	if m := coAuthorNoReply.FindStringSubmatch(email); len(m) == 3 && validGitHubLogin(m[2]) {
		return m[2], true
	}
	return "", false
}

// relRepoWorklist orders repositories by how much the target contributed to
// them, so a capped scan reads the most informative repositories first.
func relRepoWorklist(t *Task) []string {
	weight := make(map[string]int)
	for _, rc := range t.SnapshotRepoContribs() {
		if rc.IsFork {
			continue
		}
		weight[rc.Repo] += rc.Commits + rc.PRs
	}
	for _, r := range t.SnapshotRepos() {
		// Only the target's own. The inventory also holds every public
		// repository of each organization it belongs to, and repositories
		// it was merely added to. Their contributors used to be ranked as
		// people the target "committed with", in repositories the target
		// may never have touched. Those count only through a contribution
		// row above, which is evidence that it did.
		if r.Fork || r.Relation != "owned" {
			continue
		}
		if _, ok := weight[r.FullName]; !ok {
			weight[r.FullName] = 0
		}
	}
	out := make([]string, 0, len(weight))
	for k := range weight {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if weight[out[i]] != weight[out[j]] {
			return weight[out[i]] > weight[out[j]]
		}
		return out[i] < out[j]
	})
	return out
}

// relOwnedByStars lists repositories the target owns, most starred first.
func relOwnedByStars(t *Task) []string {
	type rs struct {
		name  string
		stars int
	}
	var list []rs
	prefix := strings.ToLower(t.Target) + "/"
	for _, r := range t.SnapshotRepos() {
		if r.Fork || !strings.HasPrefix(strings.ToLower(r.FullName), prefix) {
			continue
		}
		list = append(list, rs{r.FullName, r.Stars})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].stars > list[j].stars })
	out := make([]string, 0, len(list))
	for _, v := range list {
		if v.stars == 0 {
			continue
		}
		out = append(out, v.name)
	}
	return out
}

// relEachRepo runs fn over repos with a bounded worker pool.
func relEachRepo(ctx context.Context, repos []string, workers int, fn func(string)) {
	if len(repos) == 0 {
		return
	}
	if workers < 1 {
		workers = 1
	}
	ch := make(chan string)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for full := range ch {
				if ctx.Err() != nil {
					return
				}
				fn(full)
			}
		}()
	}
	for _, r := range repos {
		select {
		case <-ctx.Done():
			close(ch)
			wg.Wait()
			return
		case ch <- r:
		}
	}
	close(ch)
	wg.Wait()
}

// sortedStrings returns the keys of m in order.
func sortedStrings(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
