package collect

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
)

// Declared reads what the account says about itself beyond the profile
// record: its pronouns and status, the programmes GitHub lists it in, what it
// pinned, who it sponsors, where its funding files send money, and every
// address its profile README links to.
//
// It asks GitHub and nobody else. An address the account wrote down is
// recorded and never opened: the account chooses what it links to, and a tool
// that opens whatever it is pointed at can be pointed anywhere.
//
// The parts are independent. One of them failing is one gap, and the others
// still run.
type Declared struct{}

// Name implements Collector.
func (Declared) Name() string { return "declared" }

const (
	declaredOwnerSource   = "graphql:repositoryOwner"
	declaredSponsorSource = "GET /{login}?tab=sponsoring, or graphql:repositoryOwner.sponsorshipsAsSponsor"
	declaredFundingSource = "graphql:repository.fundingLinks"

	// declaredFundingPage is how many repositories one request reads funding
	// links from. GitHub opens a file in each repository to answer, which is
	// slow: measured on 2026-12-11, 25 repositories took 1.9 seconds and 100
	// took 6.2, and with the rest of the profile in the same query a hundred
	// answered 502 once and timed out once. GraphQL gives up at 10 seconds, so
	// this stays well under it and has a request to itself.
	declaredFundingPage  = 50
	declaredFundingPages = 2

	// declaredSponsoringPage is the most sponsorships one request returns.
	declaredSponsoringPage = 100

	// A README is the account's own text and can link to anything, any number
	// of times. The caps keep one page of badges and bookmarks from burying
	// the handful of links that say who the account is elsewhere.
	declaredWebsiteCap  = 20
	declaredAccountCap  = 100
	declaredHomepageCap = 30

	// declaredViaShown is how many places a link was read from are named on
	// its row before the rest are counted.
	declaredViaShown = 3
)

// declaredOwnerQuery asks for the account as a repository owner and not as a
// user, so that an organization answers too: asked as a user, an organization
// is "Could not resolve to a User" (measured). What only a user has sits in
// the first fragment.
//
// Two of the fields are narrowed on purpose, because GitHub answers relative
// to the token and not to the public:
//   - watching is asked with privacy:PUBLIC. The bare count includes private
//     repositories the token's own account watches.
//   - sponsors are counted through sponsorshipsAsMaintainer with
//     includePrivate:false. Measured on a well known account: 174 that way,
//     174 for sponsors{totalCount}, 183 with includePrivate:true.
const declaredOwnerQuery = `query($login:String!){
  repositoryOwner(login:$login){
    __typename
    ... on User{
      pronouns
      status{ message emoji emojiHTML }
      isBountyHunter isCampusExpert isDeveloperProgramMember isEmployee isGitHubStar
      watching(privacy:PUBLIC){ totalCount }
    }
    ... on ProfileOwner{
      pinnedItems(first:6){
        nodes{
          __typename
          ... on Repository{ nameWithOwner isPrivate }
          ... on Gist{ name isPublic files(limit:1){ name } }
        }
      }
    }
    ... on Sponsorable{
      hasSponsorsListing
      sponsorshipsAsMaintainer(includePrivate:false){ totalCount }
    }
  }
}`

// declaredSponsoringQuery reads who the account sponsors, with the privacy
// level of each sponsorship, which is the only field that tells a public one
// from a private one.
//
// It is a request of its own because privacyLevel needs the read:user scope,
// and a token without it does not get a partial answer: the whole query is
// refused (measured with a token holding repo, read:org and gist). In one
// query with the rest, a missing scope would have cost the pronouns and the
// pinned items too.
const declaredSponsoringQuery = `query($login:String!,$n:Int!){
  repositoryOwner(login:$login){
    ... on Sponsorable{
      sponsorshipsAsSponsor(first:$n, activeOnly:true){
        pageInfo{ hasNextPage }
        nodes{
          privacyLevel
          sponsorable{ ... on User{ login } ... on Organization{ login } }
        }
      }
    }
  }
}`

// declaredFundingQuery reads the funding file of the account's own public
// repositories, most starred first.
const declaredFundingQuery = `query($login:String!,$n:Int!,$after:String){
  repositoryOwner(login:$login){
    repositories(first:$n, after:$after, ownerAffiliations:OWNER, privacy:PUBLIC, isFork:false, orderBy:{field:STARGAZERS,direction:DESC}){
      totalCount
      pageInfo{ hasNextPage endCursor }
      nodes{ nameWithOwner isPrivate fundingLinks{ platform url } }
    }
  }
}`

// declaredPin is one pinned item. The two privacy flags are pointers so that
// an item which does not say it is public is treated as one that is not.
type declaredPin struct {
	Typename      string `json:"__typename"`
	NameWithOwner string `json:"nameWithOwner"`
	IsPrivate     *bool  `json:"isPrivate"`
	// Name is the gist's id, a string of hex digits, and not a file name
	// (measured). The file name is what a visitor sees on the profile.
	Name     string `json:"name"`
	IsPublic *bool  `json:"isPublic"`
	Files    []struct {
		Name string `json:"name"`
	} `json:"files"`
}

type declaredCount struct {
	TotalCount int `json:"totalCount"`
}

type declaredOwnerResult struct {
	Owner *struct {
		Typename string `json:"__typename"`
		Pronouns string `json:"pronouns"`
		Status   *struct {
			Message   string `json:"message"`
			Emoji     string `json:"emoji"`
			EmojiHTML string `json:"emojiHTML"`
		} `json:"status"`
		IsBountyHunter           bool           `json:"isBountyHunter"`
		IsCampusExpert           bool           `json:"isCampusExpert"`
		IsDeveloperProgramMember bool           `json:"isDeveloperProgramMember"`
		IsEmployee               bool           `json:"isEmployee"`
		IsGitHubStar             bool           `json:"isGitHubStar"`
		HasSponsorsListing       bool           `json:"hasSponsorsListing"`
		Watching                 *declaredCount `json:"watching"`
		Sponsors                 *declaredCount `json:"sponsorshipsAsMaintainer"`
		PinnedItems              struct {
			Nodes []*declaredPin `json:"nodes"`
		} `json:"pinnedItems"`
	} `json:"repositoryOwner"`
}

type declaredSponsoringResult struct {
	Owner *struct {
		Sponsorships *struct {
			PageInfo struct {
				HasNextPage bool `json:"hasNextPage"`
			} `json:"pageInfo"`
			Nodes []*struct {
				PrivacyLevel string `json:"privacyLevel"`
				Sponsorable  *struct {
					Login string `json:"login"`
				} `json:"sponsorable"`
			} `json:"nodes"`
		} `json:"sponsorshipsAsSponsor"`
	} `json:"repositoryOwner"`
}

type declaredFundingResult struct {
	Owner *struct {
		Repositories struct {
			TotalCount int `json:"totalCount"`
			PageInfo   struct {
				HasNextPage bool   `json:"hasNextPage"`
				EndCursor   string `json:"endCursor"`
			} `json:"pageInfo"`
			Nodes []*struct {
				NameWithOwner string `json:"nameWithOwner"`
				IsPrivate     *bool  `json:"isPrivate"`
				FundingLinks  []struct {
					Platform string `json:"platform"`
					URL      string `json:"url"`
				} `json:"fundingLinks"`
			} `json:"nodes"`
		} `json:"repositories"`
	} `json:"repositoryOwner"`
}

// Collect implements Collector.
func (d Declared) Collect(ctx context.Context, t *Task) error {
	links := newDeclaredLinks()

	// The order is the order of trust in where a link was read. When one
	// account is reached twice the row keeps what the first place said, so the
	// profile, which GitHub itself lays out, goes before a README.
	d.fromProfile(t, links)
	if t.Anonymous() {
		// Not merely rate limited: GitHub gives a caller with no token a
		// GraphQL limit of 0, so asking would only produce refusals. The
		// sponsoring tab is not GraphQL, and is read below.
		t.Warn(d.Name(), "pronouns, status, programme flags, pinned items and funding links were not read: "+
			"they are GraphQL only and GitHub gives a caller with no token no GraphQL at all. "+
			"The profile README, the accounts this one sponsors and what the profile itself links to were still read")
	}
	d.extras(ctx, t)
	if !t.Anonymous() {
		d.funding(ctx, t, links)
	}
	d.readme(ctx, t, links)
	d.fromRepos(t, links)

	// What was read before a cancellation is still true, so it is kept.
	if len(links.rows) > 0 {
		t.AddPresence(links.rows...)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	t.AddStats(model.Stat{
		Label: "Links the account declares",
		Value: len(links.rows),
		Note:  links.statNote(),
	})
	return nil
}

// extras reads the profile fields and, in a second request, the sponsorships.
func (d Declared) extras(ctx context.Context, t *Task) {
	if ctx.Err() != nil {
		return
	}
	t.Say(d.Name(), "reading what the profile says beyond the user record")
	var (
		extras model.Extras
		read   bool
	)
	// Every profile field but the sponsorships is GraphQL only, which a
	// caller with no token does not have.
	if !t.Anonymous() {
		extras, read = d.owner(ctx, t)
	}
	sponsoring, total, _ := d.sponsoring(ctx, t)
	// A record with every field empty says nothing and would show as an
	// empty section. The sponsoring page answering with no rows is a
	// measured zero, but on its own it is not a record worth writing: with
	// no token nothing else here can be read at all.
	if !read && len(sponsoring) == 0 {
		return
	}
	if !read {
		extras.Prov = Prov(declaredSponsorSource, model.Verified,
			"only the sponsorships were read: the rest of the profile fields failed, as the gaps say")
	}
	extras.Sponsoring, extras.SponsoringTotal = sponsoring, total
	t.SetExtras(extras)
}

// owner reads the profile fields. read is false when nothing came back.
func (d Declared) owner(ctx context.Context, t *Task) (extras model.Extras, read bool) {
	var res declaredOwnerResult
	err := graphQL(ctx, t, d.Name(), "the profile fields", declaredOwnerQuery, map[string]any{"login": t.Target}, &res)
	if err != nil {
		if ctx.Err() == nil {
			t.Warn(d.Name(), "pronouns, status, programme flags and pinned items could not be read (%v), so their absence here means nothing", err)
		}
		return extras, false
	}
	o := res.Owner
	if o == nil {
		t.Warn(d.Name(), "pronouns, status, programme flags and pinned items were not read: GitHub's GraphQL API answered that it has no account by this name")
		return extras, false
	}

	extras.Pronouns = strings.TrimSpace(o.Pronouns)
	if o.Status != nil {
		extras.Status = declaredStatus(o.Status.Message, o.Status.Emoji, o.Status.EmojiHTML)
	}
	for _, flag := range []struct {
		set  bool
		word string
	}{
		{o.IsGitHubStar, "GitHub Star"},
		{o.IsCampusExpert, "Campus Expert"},
		{o.IsBountyHunter, "Bounty hunter"},
		{o.IsDeveloperProgramMember, "Developer Program member"},
		{o.IsEmployee, "GitHub employee"},
		{o.HasSponsorsListing, "Has a sponsors listing"},
	} {
		if flag.set {
			extras.Flags = append(extras.Flags, flag.word)
		}
	}
	if o.Watching != nil {
		extras.Watching = o.Watching.TotalCount
	}
	if o.Sponsors != nil {
		extras.Sponsors = intPtr(o.Sponsors.TotalCount)
	}

	// A pinned private repository or secret gist is on the profile only for
	// those who may see it, and the token running the scan may be one of
	// them. It is counted and left out. An item that does not say which it is
	// goes the same way: the flag missing is no proof that it is public.
	hidden := 0
	for _, pin := range o.PinnedItems.Nodes {
		switch {
		case pin == nil:
			// GitHub hands over nothing for an item the caller may not see.
		case pin.Typename == "Repository":
			if pin.IsPrivate == nil || *pin.IsPrivate || pin.NameWithOwner == "" {
				hidden++
				continue
			}
			extras.Pinned = append(extras.Pinned, pin.NameWithOwner)
		case pin.Typename == "Gist":
			if pin.IsPublic == nil || !*pin.IsPublic {
				hidden++
				continue
			}
			name := pin.Name
			if len(pin.Files) > 0 && pin.Files[0].Name != "" {
				name = pin.Files[0].Name
			}
			if name != "" {
				extras.Pinned = append(extras.Pinned, name)
			}
		}
	}
	if hidden > 0 {
		t.Withheld(d.Name(), "%d pinned item(s) were left out: a private repository or a secret gist is pinned only for those who may see it, and here that was the token running the scan", hidden)
	}

	note := "pronouns, status and programme flags as GitHub reports them. Watched repositories are counted among public ones only, and sponsors among public sponsorships only"
	if o.Typename == "Organization" {
		note = "an organization: pronouns, status, programme flags and watched repositories belong to user accounts and are not part of this record"
	}
	extras.Prov = Prov(declaredOwnerSource, model.Verified, note)
	return extras, true
}

// sponsoring reads the accounts this one sponsors in public.
//
// The plain sponsoring connection was not used. Whether it shows a private
// sponsorship to a token that belongs to the sponsor could not be measured
// without asking GitHub about the person running the tool, and its schema
// says only "this entity is sponsoring". sponsorshipsAsSponsor states the
// privacy level of each row, so the rule here does not depend on what GitHub
// decides to show: a row is kept when it says PUBLIC and dropped otherwise.
//
// The total is counted from the rows kept and never taken from totalCount,
// which would count the private ones in.
// sponsoringPage reads the account's sponsoring tab, which GitHub serves to
// anyone, signed in or not. Everything on it is public by construction, so
// there is no private sponsorship to tell apart and no scope to hold: the
// GraphQL path needs read:user for exactly that, and a scan with no token
// has no GraphQL at all.
//
// Measured on live accounts: the page answers 200 whether or not the account
// sponsors anybody, one row per sponsorship, each with the sponsored account
// and the date it began. An account sponsoring nobody has no rows, which is
// an answer and not a failure. The sidebar of the same page carries
// unrelated accounts, so rows are found by the sponsorship date they carry
// and not by scanning the page for links.
func (d Declared) sponsoringPage(ctx context.Context, t *Task) (logins []string, read bool, err error) {
	body, err := t.Client.GetHTML(ctx, "/"+t.Target, url.Values{"tab": []string{"sponsoring"}})
	if err != nil {
		// Said nothing about here: GraphQL may still answer, and a gap is
		// only a gap once nothing has.
		return nil, false, err
	}
	seen := make(map[string]bool)
	for _, row := range declaredSponsorRow.Split(string(body), -1) {
		// The date is what makes a block a sponsorship row.
		if !declaredSponsorSince.MatchString(row) {
			continue
		}
		// Both checks: validGitHubLogin alone accepts a name with a space
		// in it, which no account has and a page could still print.
		m := declaredSponsorWho.FindStringSubmatch(row)
		if m == nil || !validGitHubLogin(m[2]) || !plainLogin(m[2]) {
			continue
		}
		key := strings.ToLower(m[2])
		if seen[key] {
			continue
		}
		seen[key] = true
		logins = append(logins, m[2])
	}
	if n := declaredSponsorCount.FindStringSubmatch(declaredSpace.ReplaceAllString(string(body), " ")); n != nil {
		// The page states the number itself, above the list. If the two
		// disagree, the page changed shape and the list is not to be
		// trusted as complete.
		if stated, err := strconv.Atoi(n[1]); err == nil && stated != len(logins) {
			t.Warn(d.Name(), "the page says this account sponsors %d, and %d could be read from it, so the list is incomplete or the page has changed shape", stated, len(logins))
		}
	}
	return logins, true, nil
}

func (d Declared) sponsoringGraph(ctx context.Context, t *Task) (logins []string, total int, read bool) {
	if ctx.Err() != nil {
		return nil, 0, false
	}
	var res declaredSponsoringResult
	err := graphQL(ctx, t, d.Name(), "the sponsorships", declaredSponsoringQuery,
		map[string]any{"login": t.Target, "n": declaredSponsoringPage}, &res)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, 0, false
	case err != nil && strings.Contains(err.Error(), "read:user"):
		// Not a gap: the page below says the same thing without a scope.
		return nil, 0, false
	case err != nil:
		return nil, 0, false
	case res.Owner == nil || res.Owner.Sponsorships == nil:
		return nil, 0, false
	}

	private := 0
	seen := make(map[string]bool)
	for _, s := range res.Owner.Sponsorships.Nodes {
		if s == nil {
			continue
		}
		if s.PrivacyLevel != "PUBLIC" {
			private++
			continue
		}
		if s.Sponsorable == nil || s.Sponsorable.Login == "" || seen[strings.ToLower(s.Sponsorable.Login)] {
			continue
		}
		seen[strings.ToLower(s.Sponsorable.Login)] = true
		logins = append(logins, s.Sponsorable.Login)
	}
	if private > 0 {
		t.Withheld(d.Name(), "%d sponsorship(s) the account keeps private were left out, of the list and of the count: only a token that may see them is shown them", private)
	}
	if res.Owner.Sponsorships.PageInfo.HasNextPage {
		t.Warn(d.Name(), "only the first %d sponsorships were read, so the accounts this one sponsors are listed in part and their count is a floor", declaredSponsoringPage)
	}
	return logins, len(logins), true
}

// sponsoring reads who the account sponsors publicly. The page is tried
// first: it needs no token and no scope, and carries only public
// sponsorships. GraphQL is the fallback, for the case where the page has
// changed shape under us.
func (d Declared) sponsoring(ctx context.Context, t *Task) (logins []string, total int, read bool) {
	if ctx.Err() != nil {
		return nil, 0, false
	}
	logins, ok, err := d.sponsoringPage(ctx, t)
	if ok {
		return logins, len(logins), true
	}
	if ctx.Err() != nil {
		return nil, 0, false
	}
	if !t.Anonymous() {
		if logins, total, ok := d.sponsoringGraph(ctx, t); ok {
			return logins, total, true
		}
	}
	// Neither way answered: now it is a gap.
	t.Warn(d.Name(), "the accounts this one sponsors could not be read (%v), so their absence here means nothing", err)
	return nil, 0, false
}

// The sponsoring tab's shape, measured on live pages. A row is a block of
// the page's table that carries a sponsorship date; the account it names is
// taken from the hovercard address, which GitHub writes on both a user and
// an organization.
var (
	declaredSpace        = regexp.MustCompile(`\s+`)
	declaredSponsorRow   = regexp.MustCompile(`<div class="d-table table-fixed`)
	declaredSponsorSince = regexp.MustCompile(`(?i)Sponsoring\s+since`)
	declaredSponsorWho   = regexp.MustCompile(`data-hovercard-url="/(users|orgs)/([^/"]+)/hovercard`)
	declaredSponsorCount = regexp.MustCompile(`is sponsoring <strong>(\d+)</strong>`)
)

// declaredTag matches an HTML tag, to take the markup off emojiHTML.
var declaredTag = regexp.MustCompile(`<[^>]*>`)

// declaredStatus joins a status emoji and its message into one line. GitHub
// gives the emoji twice: as a short code like ":dart:" and as HTML holding the
// character itself. The character is what the profile shows. A custom emoji
// is an image and has no character, so its short code stands in.
func declaredStatus(message, code, emojiHTML string) string {
	emoji := strings.TrimSpace(html.UnescapeString(declaredTag.ReplaceAllString(emojiHTML, "")))
	if emoji == "" {
		emoji = strings.TrimSpace(code)
	}
	return strings.TrimSpace(emoji + " " + strings.TrimSpace(message))
}

// funding reads the funding files of the account's repositories and records
// where they send money.
func (d Declared) funding(ctx context.Context, t *Task, links *declaredLinks) {
	if ctx.Err() != nil {
		return
	}
	t.Say(d.Name(), "reading funding files")
	type tally struct {
		platform, url, first string
		repos                int
	}
	var (
		order   []*tally
		byLink  = make(map[string]*tally)
		after   any
		read    int
		total   int
		more    bool
		private int
	)
	for page := 0; page < declaredFundingPages; page++ {
		var res declaredFundingResult
		err := graphQL(ctx, t, d.Name(), "the funding files", declaredFundingQuery,
			map[string]any{"login": t.Target, "n": declaredFundingPage, "after": after}, &res)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if page == 0 {
				t.Warn(d.Name(), "funding files could not be read (%v), so no funding link here does not mean there is none", err)
				return
			}
			t.Warn(d.Name(), "funding files were read in the %d most starred repositories and then the read failed (%v), so links named only in the others are missing", read, err)
			more = false
			break
		}
		if res.Owner == nil {
			t.Warn(d.Name(), "funding files were not read: GitHub's GraphQL API answered that it has no account by this name")
			return
		}
		repos := res.Owner.Repositories
		total = repos.TotalCount
		for _, r := range repos.Nodes {
			if r == nil {
				continue
			}
			// The query asks for public repositories. This is for the day it
			// is answered with something else.
			if r.IsPrivate == nil || *r.IsPrivate {
				private++
				continue
			}
			read++
			for _, f := range r.FundingLinks {
				key := f.Platform + "\x00" + f.URL
				row := byLink[key]
				if row == nil {
					row = &tally{platform: f.Platform, url: strings.TrimSpace(f.URL), first: r.NameWithOwner}
					byLink[key] = row
					order = append(order, row)
				}
				row.repos++
			}
		}
		more = repos.PageInfo.HasNextPage
		if !more || repos.PageInfo.EndCursor == "" {
			break
		}
		after = repos.PageInfo.EndCursor
	}
	if private > 0 {
		t.Withheld(d.Name(), "%d private repository/repositories were left out of the funding files read: only the token running the scan can see them", private)
	}
	if more {
		t.Warn(d.Name(), "funding files were read in the %d most starred of the account's %d repositories, so a link named only in one of the others is missing", read, total)
	}

	// A service that takes money for a package and not for a person has an
	// address for each package. Measured: one account's funding files named
	// more than eighty of them on one service. They say one thing, that the
	// account takes funding there, so they are one row that says how many.
	type group struct{ at, addresses int }
	var (
		rows   []model.Presence
		groups = make(map[string]*group)
	)
	for _, row := range order {
		lk, ok := declaredFundingLink(row.platform, row.url, t.Target)
		if !ok {
			continue
		}
		if lk.kind == linkNoAccount {
			if g := groups[lk.platform]; g != nil {
				g.addresses++
				rows[g.at].Detail = fmt.Sprintf("%d different addresses on this service are named in the funding files, and the first is shown", g.addresses)
				continue
			}
			groups[lk.platform] = &group{at: len(rows), addresses: 1}
		}
		p := lk.presence("funding file of "+row.first, Prov(declaredFundingSource, model.Verified,
			"the repository's funding file names it. Whoever can push to the repository wrote that file"))
		if row.repos > 1 {
			p.Detail = fmt.Sprintf("named in the funding files of %d repositories", row.repos)
		}
		rows = append(rows, p)
	}
	for _, p := range rows {
		links.add("funding files", p)
	}
}

// declaredFundingLink turns one funding link into a row. GitHub names the
// platform itself, so its word is used; the handle is read from the address
// when the address is one the table knows.
//
// ok is false for the account's own GitHub Sponsors page, which is not
// somewhere else, and for an address that cannot be used.
func declaredFundingLink(platform, raw, target string) (lk link, ok bool) {
	platform = strings.ToLower(strings.TrimSpace(platform))
	if platform == "github" {
		// Measured: GitHub writes this one as https://github.com/<name>, and
		// a project often names its maintainers' accounts here.
		u, err := url.Parse(raw)
		if err != nil || !strings.EqualFold(u.Hostname(), "github.com") {
			return lk, false
		}
		name := strings.TrimPrefix(strings.Trim(u.Path, "/"), "sponsors/")
		if !validGitHubLogin(name) || strings.Contains(name, "/") || strings.EqualFold(name, target) {
			return lk, false
		}
		return link{kind: linkAccount, platform: "github", handle: name, url: raw}, true
	}
	lk = classifyLink(raw)
	switch {
	case lk.kind == linkIgnored:
		// Not an address anyone can visit, or a GitHub one, or a picture.
		return lk, false
	case platform == "custom" || platform == "":
		// A custom link is any address at all, so it is sorted the way a
		// link in a README is.
		return lk, true
	case lk.kind == linkAccount && lk.platform == platform:
		return lk, true
	default:
		// The platform is GitHub's word and the address is not one the table
		// reads a name out of: tidelift.com/funding/github/npm/x, say.
		return link{kind: linkNoAccount, platform: platform, url: raw}, true
	}
}

// readme reads the profile README and records what it links to.
func (d Declared) readme(ctx context.Context, t *Task, links *declaredLinks) {
	if ctx.Err() != nil {
		return
	}
	login := url.PathEscape(t.Target)
	repoPath := "/repos/" + login + "/" + login

	// A profile README is the README of the public repository named after the
	// account. A token that belongs to the account also reads that repository
	// when it is private, where the same file is shown to nobody. The README
	// record does not say which it is, so the repository is checked first.
	// With no token there is nothing private to be handed.
	if !t.Anonymous() && !d.readmeRepoListed(t) {
		var repo struct {
			Private *bool `json:"private"`
		}
		err := t.Client.GetJSON(ctx, repoPath, &repo)
		switch {
		case errors.Is(err, ghclient.ErrNotFound):
			// No such repository: the account has no profile README.
			return
		case err != nil:
			if ctx.Err() == nil {
				t.Warn(d.Name(), "the profile README was not read: its repository could not be checked for being public (%v)", err)
			}
			return
		case repo.Private == nil:
			t.Warn(d.Name(), "the profile README was not read: GitHub did not say whether its repository is public")
			return
		case *repo.Private:
			t.Withheld(d.Name(), "the repository named after the account is private, so its README is not a profile README anybody can see. It was left unread")
			return
		}
	}

	t.Say(d.Name(), "reading the profile README")
	var doc struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		Size     int    `json:"size"`
	}
	source := "GET " + repoPath + "/readme"
	err := t.Client.GetJSON(ctx, repoPath+"/readme", &doc)
	switch {
	case errors.Is(err, ghclient.ErrNotFound):
		// 404 is the answer for an account with no profile README.
		return
	case err != nil:
		if ctx.Err() == nil {
			t.Warn(d.Name(), "the profile README could not be read (%v), so links it holds are missing", err)
		}
		return
	}
	// GitHub sends a file of up to a megabyte inside the record, and for a
	// larger one leaves the content empty.
	raw, err := base64.StdEncoding.DecodeString(doc.Content)
	if doc.Encoding != "base64" || err != nil || (len(raw) == 0 && doc.Size > 0) {
		t.Warn(d.Name(), "the profile README could not be read: GitHub did not send its text (%d bytes, encoding %q), so links it holds are missing", doc.Size, doc.Encoding)
		return
	}

	var (
		accounts  = make(map[string]bool)
		sites     = make(map[string]*declaredSite)
		siteOrder []string
		noAccount int
		overCap   int
	)
	for _, address := range readmeLinks(string(raw)) {
		lk := classifyLink(address)
		switch lk.kind {
		case linkIgnored:
		case linkNoAccount:
			noAccount++
		case linkWebsite:
			site := sites[lk.host]
			if site == nil {
				site = &declaredSite{link: lk, pages: make(map[string]bool)}
				sites[lk.host] = site
				siteOrder = append(siteOrder, lk.host)
			}
			site.pages[strings.TrimRight(lk.url, "/")] = true
			// The shortest address is the one nearest the front page.
			if len(lk.url) < len(site.link.url) {
				site.link = lk
			}
		default:
			p := lk.presence("profile readme", declaredProv(lk, source, declaredReadmeNote(lk)))
			key := presenceKey(p)
			if !accounts[key] && len(accounts) >= declaredAccountCap {
				overCap++
				continue
			}
			accounts[key] = true
			links.add("the profile readme", p)
		}
	}
	for i, host := range siteOrder {
		if i >= declaredWebsiteCap {
			break
		}
		site := sites[host]
		p := site.link.presence("profile readme", Prov(source, model.Verified,
			"the profile README links to this site. The link was recorded and not followed, and a link says the account points there, not that the site is its own"))
		if n := len(site.pages); n > 1 {
			p.Detail = fmt.Sprintf("%d different pages of this site are linked", n)
		}
		links.add("the profile readme", p)
	}

	if len(siteOrder) > declaredWebsiteCap {
		t.Warn(d.Name(), "the profile README links to %d other sites and the first %d are listed, so %d are missing", len(siteOrder), declaredWebsiteCap, len(siteOrder)-declaredWebsiteCap)
	}
	if overCap > 0 {
		t.Warn(d.Name(), "the profile README names more than %d accounts on other services and %d link(s) past that were not listed", declaredAccountCap, overCap)
	}
	if noAccount > 0 {
		t.Note(d.Name(), "%d link(s) in the profile README go to a known service without naming an account there (a video, a post, a package, a share button) and are not listed", noAccount)
	}
}

// declaredSite is one website a README links to, however many of its pages.
type declaredSite struct {
	link  link
	pages map[string]bool
}

// readmeRepoListed reports whether the repository the profile README lives
// in is already in the report. The report takes public repositories only, so
// one that is in it needs no second look.
func (d Declared) readmeRepoListed(t *Task) bool {
	want := t.Target + "/" + t.Target
	for _, r := range t.SnapshotRepos() {
		if strings.EqualFold(r.FullName, want) && !r.Private {
			return true
		}
	}
	return false
}

func declaredReadmeNote(lk link) string {
	if lk.kind == linkEmail {
		return "an address the profile README links to with mailto. The README is the account's own, the address may be anybody's"
	}
	return "the profile README links to it. The link was recorded and not followed, so nothing here confirms who holds the account it names"
}

// declaredProv stamps a row. A service told only from the shape of an address
// is a lead whatever the source: the page was not opened, so nothing says
// what runs there.
func declaredProv(lk link, source, note string) model.Provenance {
	if lk.guessed {
		return Prov(source, model.Inferred,
			"the address has the shape of a Mastodon account, a host and then @name. It was not opened, so which service runs there is a guess")
	}
	return Prov(source, model.Verified, note)
}

// fromProfile restates as presence what the profile collector already read,
// so that one section of the report holds every link the account declares.
// It makes no request.
func (d Declared) fromProfile(t *Task, links *declaredLinks) {
	const place = "the profile"
	if p := t.SnapshotProfile(); p != nil {
		source := "GET /users/" + t.Target
		if lk := classifyLink(declaredWithScheme(p.Blog)); lk.kind != linkIgnored {
			links.add(place, lk.presence("profile", declaredProv(lk, source, "the website field of the profile")))
		}
		if name := strings.TrimPrefix(strings.TrimSpace(p.Twitter), "@"); name != "" {
			lk := link{kind: linkAccount, platform: "twitter", handle: name, url: "https://twitter.com/" + url.PathEscape(name)}
			links.add(place, lk.presence("profile", Prov(source, model.Verified, "the twitter field of the profile")))
		}
	}
	for _, s := range t.SnapshotSocial() {
		lk := classifyLink(declaredWithScheme(s.URL))
		if lk.kind == linkIgnored {
			continue
		}
		// GitHub sorts these links itself. Where the table does not know the
		// host, GitHub's word for the service is better than "website", and
		// it settles what the shape of the address only suggested.
		provider := strings.ToLower(strings.TrimSpace(s.Provider))
		if provider != "" && provider != "generic" && (lk.kind == linkWebsite || lk.guessed) {
			if !lk.guessed {
				lk.kind, lk.handle = linkNoAccount, ""
			}
			lk.platform, lk.guessed = provider, false
		}
		links.add(place, lk.presence("profile", declaredProv(lk, "GET /users/"+t.Target+"/social_accounts",
			"listed among the social accounts of the profile")))
	}
}

// fromRepos restates the homepage of each repository the account owns, and
// adds the account's github.io site when a repository of that name exists.
// It makes no request.
func (d Declared) fromRepos(t *Task, links *declaredLinks) {
	source := "GET /users/" + t.Target + "/repos"
	site := strings.ToLower(t.Target) + ".github.io"
	hasSite, withHomepage, taken := false, 0, 0
	for _, r := range t.SnapshotRepos() {
		if r.Relation != "owned" {
			continue
		}
		if strings.EqualFold(r.Name, site) {
			hasSite = true
		}
		if r.Fork {
			// A fork carries the homepage of the project it was forked from.
			continue
		}
		lk := classifyLink(declaredWithScheme(r.Homepage))
		if lk.kind == linkIgnored {
			continue
		}
		withHomepage++
		if taken >= declaredHomepageCap {
			continue
		}
		taken++
		links.add("repository homepages", lk.presence("homepage of "+r.FullName,
			declaredProv(lk, source, "the homepage field of the repository")))
	}
	if withHomepage > taken {
		t.Warn(d.Name(), "%d of the account's repositories name a homepage and the first %d were read, so %d homepage(s) are missing", withHomepage, taken, withHomepage-taken)
	}
	if hasSite {
		// The repository is a fact, the site is what follows from it: nothing
		// was fetched, and a repository of this name with Pages turned off
		// serves nothing.
		lk := link{kind: linkWebsite, platform: "website", handle: site, host: site, url: "https://" + site}
		links.add("repository homepages", lk.presence("repository "+t.Target+"/"+site, Prov(source, model.Inferred,
			"the account owns a repository of this name, which is where GitHub serves a personal site from. The site was not opened, so it may not be published")))
	}
}

// declaredWithScheme makes an address out of a profile field. GitHub shows
// "example.com" typed into the website field as a link, so it is one.
func declaredWithScheme(field string) string {
	field = strings.TrimSpace(field)
	if field == "" || strings.Contains(field, "://") || strings.HasPrefix(strings.ToLower(field), "mailto:") {
		return field
	}
	return "https://" + field
}

// declaredLinks gathers the rows of one scan. A link read in two places is
// one row that names both.
type declaredLinks struct {
	rows  []model.Presence
	index map[string]int
	vias  map[string][]string
	// places counts the rows each place handed over, in the order the places
	// were first read, for the counter's note.
	places []string
	from   map[string]int
}

func newDeclaredLinks() *declaredLinks {
	return &declaredLinks{index: make(map[string]int), vias: make(map[string][]string), from: make(map[string]int)}
}

func (l *declaredLinks) add(place string, p model.Presence) {
	if p.Platform == "" || (p.Handle == "" && p.URL == "") {
		return
	}
	if _, known := l.from[place]; !known {
		l.places = append(l.places, place)
	}
	l.from[place]++

	key := presenceKey(p)
	i, seen := l.index[key]
	if !seen {
		l.index[key] = len(l.rows)
		l.vias[key] = []string{p.Via}
		l.rows = append(l.rows, p)
		return
	}
	have := &l.rows[i]
	// A row that was a guess is replaced by one a source states outright.
	if have.Prov.Confidence == model.Inferred && p.Prov.Confidence == model.Verified {
		*have = p
	}
	if have.Detail == "" {
		have.Detail = p.Detail
	}
	vias := l.vias[key]
	for _, v := range vias {
		if v == p.Via {
			return
		}
	}
	vias = append(vias, p.Via)
	l.vias[key] = vias
	shown := vias
	if len(shown) > declaredViaShown {
		shown = shown[:declaredViaShown]
	}
	have.Via = strings.Join(shown, ", ")
	if extra := len(vias) - len(shown); extra > 0 {
		have.Via += fmt.Sprintf(" and %d more", extra)
	}
}

// statNote says how many rows each place handed over.
func (l *declaredLinks) statNote() string {
	if len(l.places) == 0 {
		return "nothing the account links to was found in its profile, its profile README, its funding files or its repository homepages"
	}
	parts := make([]string, 0, len(l.places))
	for _, place := range l.places {
		parts = append(parts, fmt.Sprintf("%d from %s", l.from[place], place))
	}
	return strings.Join(parts, ", ") + ". A link read in two places is listed once. None of them was opened"
}

// What follows sorts an address into a service and an account name. It is
// used for every address the account wrote down, wherever it was read.

// linkKind says what an address turned out to be.
type linkKind int

const (
	// linkIgnored: an image, a badge, a GitHub address, or nothing usable.
	linkIgnored linkKind = iota
	// linkNoAccount: on a known service, without naming an account there.
	linkNoAccount
	linkAccount
	linkWebsite
	linkEmail
)

// link is one address, sorted.
type link struct {
	kind     linkKind
	platform string
	handle   string
	// host is the site of a linkWebsite, without a leading "www.".
	host string
	url  string
	// guessed is set when the service was told from the shape of the address
	// alone, on a host the table does not know.
	guessed bool
	// detail says what the name is when it is not a person's account.
	detail string
}

func (lk link) presence(via string, prov model.Provenance) model.Presence {
	return model.Presence{Platform: lk.platform, Handle: lk.handle, URL: lk.url, Detail: lk.detail, Basis: model.BasisDeclared, Via: via, Prov: prov}
}

// linkSub says what a subdomain of a service's host is.
type linkSub int

const (
	// subOther: something else that happens to live under the same name.
	subOther linkSub = iota
	// subSame: the same service, as m.example.com or uk.example.com are.
	subSame
	// subHandle: the account's name, as in name.example.com.
	subHandle
)

// handleFn reads an account name out of an address on a known host. It gets
// the path split on its slashes. "" means the address names no account.
type handleFn func(host string, seg []string, q url.Values) string

// linkRule is how one service writes the address of an account.
type linkRule struct {
	platform string
	handle   handleFn
	sub      linkSub
}

// linkFirst takes the first part of the path, unless it is one of the words
// the service uses for its own pages.
func linkFirst(reserved ...string) handleFn {
	return func(_ string, seg []string, _ url.Values) string {
		if len(seg) == 0 {
			return ""
		}
		for _, word := range reserved {
			if strings.EqualFold(seg[0], word) {
				return ""
			}
		}
		return seg[0]
	}
}

// linkAfter takes the part that follows one of the given words: the name in
// /in/name or /users/name.
func linkAfter(words ...string) handleFn {
	return func(_ string, seg []string, _ url.Values) string {
		if len(seg) < 2 {
			return ""
		}
		for _, word := range words {
			if strings.EqualFold(seg[0], word) {
				return seg[1]
			}
		}
		return ""
	}
}

// linkThird takes the third part of the path when the first is the given
// word: the name in /u/gh/name, where the part between says which service the
// name is from.
func linkThird(word string) handleFn {
	return func(_ string, seg []string, _ url.Values) string {
		if len(seg) < 3 || !strings.EqualFold(seg[0], word) {
			return ""
		}
		return seg[2]
	}
}

// linkAt takes the first part of the path when it is written @name.
func linkAt(_ string, seg []string, _ url.Values) string {
	if len(seg) == 0 || !strings.HasPrefix(seg[0], "@") {
		return ""
	}
	return seg[0]
}

// linkTilde is linkAt for the services that write ~name.
func linkTilde(_ string, seg []string, _ url.Values) string {
	if len(seg) == 0 || !strings.HasPrefix(seg[0], "~") {
		return ""
	}
	return seg[0][1:]
}

// linkQuery takes the name from a query parameter of one page: the id in
// /user?id=name.
func linkQuery(page, param string) handleFn {
	return func(_ string, seg []string, q url.Values) string {
		if len(seg) == 0 || !strings.EqualFold(seg[0], page) {
			return ""
		}
		return q.Get(param)
	}
}

// linkAny tries each reading in turn.
func linkAny(fns ...handleFn) handleFn {
	return func(host string, seg []string, q url.Values) string {
		for _, fn := range fns {
			if h := fn(host, seg, q); h != "" {
				return h
			}
		}
		return ""
	}
}

// linkFedi reads the name out of host/@name or host/users/name, the two ways
// a Mastodon server writes an account.
func linkFedi(host string, seg []string, q url.Values) string {
	name := strings.TrimPrefix(linkAny(linkAt, linkAfter("users"))(host, seg, q), "@")
	// @name@other.host is somebody on another server, seen through this one.
	if strings.Contains(name, "@") {
		return ""
	}
	return name
}

// linkFediPlatform is the one platform whose accounts are written with the
// server they live on, name@host: the same name on another server is another
// account.
const linkFediPlatform = "mastodon"

// linkTwitter reads a profile address, and the follow button a great many
// READMEs carry in place of one.
func linkTwitter(host string, seg []string, q url.Values) string {
	if len(seg) >= 2 && strings.EqualFold(seg[0], "intent") && (strings.EqualFold(seg[1], "follow") || strings.EqualFold(seg[1], "user")) {
		return q.Get("screen_name")
	}
	return linkFirst("intent", "share", "home", "i", "search", "hashtag", "explore", "settings", "login", "signup", "compose", "messages", "notifications")(host, seg, q)
}

var linkOrcidID = regexp.MustCompile(`^\d{4}-\d{4}-\d{4}-\d{3}[\dXx]$`)

func linkOrcid(_ string, seg []string, _ url.Values) string {
	if len(seg) == 0 || !linkOrcidID.MatchString(seg[0]) {
		return ""
	}
	return seg[0]
}

// linkNone is for a service whose accounts are subdomains and nothing else.
func linkNone(string, []string, url.Values) string { return "" }

// linkRules is every service an address is recognised on, by host. A host
// that is not here is a website. The platform names of the funding services
// are GitHub's own words for them in lower case, so that a link in a funding
// file and the same link in a README come out as one row.
var linkRules = map[string]linkRule{
	"twitter.com":  {"twitter", linkTwitter, subSame},
	"x.com":        {"twitter", linkTwitter, subSame},
	"linkedin.com": {"linkedin", linkAfter("in", "pub"), subSame},
	"youtube.com":  {"youtube", linkAny(linkAt, linkAfter("c", "user", "channel")), subSame},
	"t.me":         {"telegram", linkAny(linkAfter("s"), linkFirst("s", "share", "joinchat", "addstickers", "addemoji", "proxy", "socks", "iv", "login")), subOther},
	"telegram.me":  {"telegram", linkAny(linkAfter("s"), linkFirst("s", "share", "joinchat", "addstickers", "addemoji", "proxy", "socks", "iv", "login")), subOther},
	"medium.com":   {"medium", linkAt, subHandle},
	"dev.to":       {"dev.to", linkFirst("t", "search", "top", "latest", "tags", "settings", "new", "about", "faq"), subOther},
	// Its sister sites in other languages number their users separately, so
	// a subdomain is not the same service.
	"stackoverflow.com": {"stackoverflow", linkAfter("users"), subOther},
	"instagram.com":     {"instagram", linkFirst("p", "reel", "reels", "explore", "stories", "tv", "accounts", "direct"), subSame},
	"facebook.com": {"facebook", linkAny(linkQuery("profile.php", "id"), linkFirst("profile.php", "sharer", "sharer.php", "share", "share.php",
		"groups", "pages", "events", "people", "watch", "dialog", "login", "hashtag", "marketplace", "gaming")), subSame},
	"fb.com":       {"facebook", linkFirst(), subSame},
	"fb.me":        {"facebook", linkFirst(), subOther},
	"twitch.tv":    {"twitch", linkFirst("videos", "directory", "downloads", "p", "settings", "subscriptions"), subSame},
	"reddit.com":   {"reddit", linkAfter("user", "u"), subSame},
	"keybase.io":   {"keybase", linkFirst("team", "docs", "download", "blog"), subOther},
	"gitlab.com":   {"gitlab", linkFirst("users", "explore", "groups", "help", "-", "dashboard", "projects"), subOther},
	"bsky.app":     {"bluesky", linkAfter("profile"), subOther},
	"kaggle.com":   {"kaggle", linkFirst("competitions", "datasets", "code", "c", "learn", "discussions", "models", "docs", "organizations"), subSame},
	"orcid.org":    {"orcid", linkOrcid, subOther},
	"threads.net":  {"threads", linkAt, subOther},
	"threads.com":  {"threads", linkAt, subOther},
	"tiktok.com":   {"tiktok", linkAt, subSame},
	"linktr.ee":    {"linktree", linkFirst(), subOther},
	"about.me":     {"about.me", linkFirst(), subOther},
	"wa.me":        {"whatsapp", linkFirst(), subOther},
	"calendly.com": {"calendly", linkFirst(), subOther},
	"gravatar.com": {"gravatar", linkFirst("avatar", "profiles"), subSame},

	"patreon.com":      {"patreon", linkAny(linkAfter("join", "c"), linkFirst("join", "c", "posts", "bePatron", "user", "login", "signup", "home", "creators", "m", "collection")), subSame},
	"ko-fi.com":        {"ko_fi", linkFirst("s", "post", "home", "explore", "about", "gold"), subOther},
	"buymeacoffee.com": {"buy_me_a_coffee", linkFirst("button-api", "widget", "about", "explore"), subOther},
	"opencollective.com": {"open_collective", linkFirst("search", "discover", "home", "pricing", "dashboard", "signin", "create"),
		subOther},
	"liberapay.com": {"liberapay", linkFirst("explore", "about", "sign-in", "search"), subSame},
	"polar.sh":      {"polar", linkFirst("login", "signup", "dashboard", "docs"), subOther},
	"paypal.me":     {"paypal", linkFirst(), subOther},
	"paypal.com":    {"paypal", linkAfter("paypalme"), subSame},

	"discord.gg":     {"discord", linkFirst(), subOther},
	"discord.com":    {"discord", linkAfter("invite"), subOther},
	"discordapp.com": {"discord", linkAfter("invite"), subOther},
	"thanks.dev":     {"thanks_dev", linkAny(linkThird("u"), linkFirst("u", "d", "about", "docs")), subOther},
	"issuehunt.io":   {"issuehunt", linkAfter("r"), subOther},

	// The servers below are well known ones. An account on any other server
	// is told from the shape of its address and recorded as a guess.
	"mastodon.social":  {"mastodon", linkFedi, subOther},
	"mastodon.online":  {"mastodon", linkFedi, subOther},
	"mastodon.world":   {"mastodon", linkFedi, subOther},
	"mstdn.social":     {"mastodon", linkFedi, subOther},
	"mstdn.jp":         {"mastodon", linkFedi, subOther},
	"mas.to":           {"mastodon", linkFedi, subOther},
	"fosstodon.org":    {"mastodon", linkFedi, subOther},
	"hachyderm.io":     {"mastodon", linkFedi, subOther},
	"infosec.exchange": {"mastodon", linkFedi, subOther},
	"techhub.social":   {"mastodon", linkFedi, subOther},
	"floss.social":     {"mastodon", linkFedi, subOther},

	"npmjs.com":      {"npm", linkTilde, subOther},
	"pypi.org":       {"pypi", linkAfter("user"), subOther},
	"crates.io":      {"crates.io", linkAfter("users"), subOther},
	"hub.docker.com": {"docker", linkAfter("u", "r"), subOther},
	"huggingface.co": {"huggingface", linkFirst("spaces", "datasets", "models", "docs", "blog", "join", "login", "pricing", "tasks", "papers",
		"learn", "posts", "collections", "settings", "organizations"), subOther},
	"bitbucket.org": {"bitbucket", linkFirst("account", "dashboard", "product", "snippets", "site"), subOther},
	"codeberg.org":  {"codeberg", linkFirst("explore", "user", "org", "repo", "assets", "api"), subOther},
	"sr.ht":         {"sourcehut", linkTilde, subOther},
	"codepen.io":    {"codepen", linkFirst("pen", "collection", "topic", "trending", "challenges", "spark"), subOther},

	"leetcode.com": {"leetcode", linkAny(linkAfter("u"), linkFirst("u", "problems", "contest", "discuss", "explore", "problemset", "tag", "company",
		"studyplan", "accounts", "graphql")), subOther},
	"hackerrank.com": {"hackerrank", linkAny(linkAfter("profile"), linkFirst("profile", "challenges", "domains", "contests", "certificates",
		"skills-verification", "dashboard", "leaderboard", "interview", "auth", "work", "x")), subOther},
	"codeforces.com": {"codeforces", linkAfter("profile"), subOther},
	"exercism.org":   {"exercism", linkAfter("profiles"), subOther},
	"hackerone.com": {"hackerone", linkFirst("reports", "hacktivity", "directory", "bug-bounty-programs", "users", "security", "product",
		"company", "blog", "opportunities"), subOther},
	"bugcrowd.com":         {"bugcrowd", linkAny(linkAfter("h"), linkFirst("h", "engagements", "programs", "user", "resources", "blog", "products", "customers", "solutions")), subOther},
	"tryhackme.com":        {"tryhackme", linkAfter("p"), subOther},
	"app.hackthebox.com":   {"hackthebox", linkAfter("profile", "users"), subOther},
	"ctftime.org":          {"ctftime", linkAfter("user"), subOther},
	"credly.com":           {"credly", linkAfter("users"), subSame},
	"news.ycombinator.com": {"hackernews", linkQuery("user", "id"), subOther},
	"scholar.google.com":   {"google_scholar", linkQuery("citations", "user"), subOther},
	"researchgate.net":     {"researchgate", linkAfter("profile"), subSame},

	"substack.com":       {"substack", linkAt, subHandle},
	"tumblr.com":         {"tumblr", linkFirst("explore", "tagged", "search", "dashboard", "login", "register"), subHandle},
	"wordpress.com":      {"wordpress", linkNone, subHandle},
	"hashnode.dev":       {"hashnode", linkNone, subHandle},
	"hashnode.com":       {"hashnode", linkAt, subOther},
	"itch.io":            {"itch.io", linkNone, subHandle},
	"soundcloud.com":     {"soundcloud", linkFirst("discover", "stream", "search", "upload", "you", "tags", "charts"), subOther},
	"open.spotify.com":   {"spotify", linkAfter("user", "artist"), subOther},
	"steamcommunity.com": {"steam", linkAfter("id", "profiles"), subOther},
	"behance.net":        {"behance", linkFirst("gallery", "search", "galleries", "joblist"), subSame},
	"dribbble.com":       {"dribbble", linkFirst("shots", "tags", "search", "jobs", "designers", "stories"), subOther},
	"producthunt.com":    {"producthunt", linkAt, subSame},
	"wakatime.com":       {"wakatime", linkAt, subOther},
}

// linkDetails says, for the hosts where the name in the address is not a
// person's account, what it is. Without it an invitation code reads in the
// report like somebody's user name.
var linkDetails = map[string]string{
	"discord.gg":     "an invitation to a server, not an account",
	"discord.com":    "an invitation to a server, not an account",
	"discordapp.com": "an invitation to a server, not an account",
	"wa.me":          "a telephone number, which is how this service addresses an account",
}

// linkSameSub is what a subdomain has to be called to count as the service
// itself: the mobile and old style front doors. Two letters, a country or a
// language, count too. Anything else under the name (cdn, blog, status,
// developer) is some other site and is filed as a website.
var linkSameSub = map[string]bool{"m": true, "mobile": true, "old": true, "new": true, "touch": true, "web": true}

// linkOwnSub is a subdomain that is the service's own and never an account.
var linkOwnSub = map[string]bool{
	"www": true, "cdn": true, "api": true, "blog": true, "help": true, "support": true, "about": true, "open": true,
	"static": true, "assets": true, "images": true, "img": true, "media": true, "docs": true, "status": true, "app": true,
}

// linkBadgeHosts serve pictures: counters, badges, statistics cards. A link
// to one is decoration and says nothing about the account. Matched on the
// name and on anything under it.
var linkBadgeHosts = []string{
	"shields.io", "badgen.net", "badge.fury.io", "forthebadge.com", "komarev.com", "demolab.com", "skillicons.dev",
	"visitor-badge.laobi.icu", "visitcount.itsvg.in", "hits.seeyoufarm.com", "hits.sh", "capsule-render.vercel.app",
	"github-profile-trophy.vercel.app", "i.imgur.com", "cdn.jsdelivr.net", "cdn.buymeacoffee.com",
}

// linkGitHubHosts are GitHub itself. The report is about what the account
// links to elsewhere, and its own repositories are read by other collectors.
// github.io is not among them: that is a website the account publishes.
var linkGitHubHosts = []string{"github.com", "githubusercontent.com", "githubassets.com", "github.blog", "git.io"}

var linkImagePath = regexp.MustCompile(`(?i)\.(?:png|jpe?g|gif|svg|webp|ico|bmp|avif)$`)

// linkHandleOK is what an account name may look like. A name that is not of
// this shape is not taken for one.
var linkHandleOK = regexp.MustCompile(`^[\p{L}\p{N}._+~-]{1,100}$`)

var linkAddressOK = regexp.MustCompile(`^[^\s@<>()",;:]+@[^\s@<>()",;:]+\.[^\s@<>()",;:.]+$`)

// hostIs reports whether host is name or lies under it. The comparison is on
// whole labels, so twitter.com.example.com is not twitter.com and neither is
// nottwitter.com.
func hostIs(host, name string) bool {
	return host == name || strings.HasSuffix(host, "."+name)
}

// classifyLink sorts one address. It reads the address and nothing else: no
// request is ever made for it.
func classifyLink(raw string) link {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return link{}
	}
	if len(raw) > 7 && strings.EqualFold(raw[:7], "mailto:") {
		address, _, _ := strings.Cut(raw[7:], "?")
		if decoded, err := url.PathUnescape(address); err == nil {
			address = decoded
		}
		address = strings.TrimSpace(address)
		if !linkAddressOK.MatchString(address) {
			return link{}
		}
		return link{kind: linkEmail, platform: "email", handle: strings.ToLower(address), url: "mailto:" + address}
	}

	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return link{}
	}
	host := strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), "www.")
	// A name with no dot, or a bare number, is a machine on somebody's own
	// network: the localhost of a setup note, not a page anyone can visit.
	if !strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return link{}
	}
	for _, own := range linkGitHubHosts {
		if hostIs(host, own) {
			return link{}
		}
	}
	if linkIsPicture(host, u.Path) {
		return link{}
	}

	var seg []string
	for _, part := range strings.Split(u.Path, "/") {
		if part != "" {
			seg = append(seg, part)
		}
	}
	if rule, sub, ok := linkRuleFor(host); ok {
		service := host
		handle := ""
		if rule.sub == subHandle && sub != "" {
			handle = sub
		} else {
			if sub != "" {
				service = host[len(sub)+1:]
			}
			handle = rule.handle(service, seg, u.Query())
		}
		handle = strings.TrimPrefix(handle, "@")
		if !linkHandleOK.MatchString(handle) {
			return link{kind: linkNoAccount, platform: rule.platform, url: raw}
		}
		if rule.platform == linkFediPlatform {
			handle += "@" + service
		}
		return link{kind: linkAccount, platform: rule.platform, handle: handle, url: raw, detail: linkDetails[service]}
	}

	// host/@name on a host the table does not know is how Mastodon and its
	// relatives write an account. Other sites write theirs the same way, so
	// this is a guess and is marked as one.
	if len(seg) == 1 && strings.HasPrefix(seg[0], "@") && linkHandleOK.MatchString(seg[0][1:]) {
		return link{kind: linkAccount, platform: linkFediPlatform, handle: seg[0][1:] + "@" + host, url: raw, guessed: true}
	}
	return link{kind: linkWebsite, platform: "website", handle: host, host: host, url: raw}
}

// linkRuleFor finds the rule for a host: its own, or that of the service it
// is a subdomain of, when the service counts that subdomain as part of
// itself. sub is the subdomain, empty for the service's own host.
func linkRuleFor(host string) (rule linkRule, sub string, ok bool) {
	if rule, ok = linkRules[host]; ok {
		return rule, "", true
	}
	for parent := host; ; {
		dot := strings.IndexByte(parent, '.')
		if dot < 0 {
			return linkRule{}, "", false
		}
		parent = parent[dot+1:]
		rule, ok = linkRules[parent]
		if !ok {
			continue
		}
		sub = strings.TrimSuffix(host, "."+parent)
		switch {
		case rule.sub == subSame && (linkSameSub[sub] || len(sub) == 2):
			return rule, sub, true
		case rule.sub == subHandle && !linkOwnSub[sub] && !strings.Contains(sub, "."):
			return rule, sub, true
		}
		return linkRule{}, "", false
	}
}

// linkIsPicture reports whether an address is a picture and not a page: a
// badge service, a statistics card, or a file with an image extension.
func linkIsPicture(host, path string) bool {
	if linkImagePath.MatchString(path) {
		return true
	}
	for _, badge := range linkBadgeHosts {
		if hostIs(host, badge) {
			return true
		}
	}
	// Measured: people run their own copy of the statistics card services
	// under names like someone-github-readme-stats-2.vercel.app, so no list
	// of hosts holds them all. What they share is the word in the name, set
	// off by hyphens. A plain "readme" or "badge" inside a longer word is not
	// enough: honeybadger.io and the documentation hosts under readme.io are
	// real sites.
	for _, word := range strings.FieldsFunc(host, func(r rune) bool { return r == '.' }) {
		if strings.HasPrefix(word, "readme-") || strings.Contains(word, "-readme") ||
			strings.HasSuffix(word, "-badge") || strings.HasSuffix(word, "-badges") || strings.HasPrefix(word, "badge-") {
			return true
		}
	}
	return false
}

// What follows reads the addresses out of a README.

var (
	readmeComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	// readmeMedia is every tag whose address is something shown or loaded in
	// the page and not somewhere the reader is sent.
	readmeMedia = regexp.MustCompile(`(?is)<(?:img|source|video|audio|picture|embed|object|iframe|link|script|track)\b[^>]*>`)
	// readmeImage is ![alt](address), with or without a title.
	readmeImage = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	// readmeImageRef is ![alt][label], the same image with its address
	// written elsewhere in the file. readmeImageShort is ![label] alone.
	readmeImageRef   = regexp.MustCompile(`!\[([^\]]*)\]\[([^\]]*)\]`)
	readmeImageShort = regexp.MustCompile(`!\[([^\]]+)\]`)
	// readmeDefinition is the line that gives a label its address.
	readmeDefinition = regexp.MustCompile(`(?m)^ {0,3}\[([^\]]+)\]:[ \t]*\S.*$`)
	// readmeAddress finds an address wherever it stands: a Markdown link, an
	// autolink in angle brackets, an href, a definition, or bare text. It
	// stops at whatever ends an address in each of them.
	readmeAddress = regexp.MustCompile("(?i)\\b(?:https?://|mailto:)[^\\s<>\"'`\\[\\]]+")
)

// readmeLinks returns every address a README sends its reader to, in the
// order they appear. Pictures are left out, whether written in Markdown or in
// HTML, and so is anything inside an HTML comment: a profile built from a
// template often keeps the template author's links commented out, and those
// are not the account's.
//
// Each thing left out is blanked in place and not cut, so that two addresses
// on either side of it do not run together.
func readmeLinks(text string) []string {
	blank := func(re *regexp.Regexp, s string) string {
		return re.ReplaceAllStringFunc(s, func(m string) string { return strings.Repeat(" ", len(m)) })
	}
	text = blank(readmeComment, text)
	text = blank(readmeMedia, text)
	text = blank(readmeImage, text)

	// An image written by label has its address on a definition line, which
	// would otherwise be read as a link.
	pictures := make(map[string]bool)
	label := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
	for _, m := range readmeImageRef.FindAllStringSubmatch(text, -1) {
		name := m[2]
		if strings.TrimSpace(name) == "" {
			name = m[1]
		}
		pictures[label(name)] = true
	}
	text = blank(readmeImageRef, text)
	for _, m := range readmeImageShort.FindAllStringSubmatch(text, -1) {
		pictures[label(m[1])] = true
	}
	text = readmeDefinition.ReplaceAllStringFunc(text, func(line string) string {
		if m := readmeDefinition.FindStringSubmatch(line); m != nil && pictures[label(m[1])] {
			return strings.Repeat(" ", len(line))
		}
		return line
	})

	var out []string
	for _, found := range readmeAddress.FindAllString(text, -1) {
		// An entity can stand for a space, which ends the address as surely
		// as a typed one does.
		address := html.UnescapeString(found)
		if i := strings.IndexFunc(address, unicode.IsSpace); i >= 0 {
			address = address[:i]
		}
		if address = readmeTrim(address); address != "" {
			out = append(out, address)
		}
	}
	return out
}

// readmeTrim takes off what follows an address in running text and is not
// part of it: the full stop that ends the sentence, the bracket that closes
// the Markdown link. A closing bracket is kept when the address opened one,
// as an encyclopedia address does.
func readmeTrim(address string) string {
	for {
		trimmed := strings.TrimRight(address, ".,;:!?*~|\\")
		if strings.HasSuffix(trimmed, ")") && strings.Count(trimmed, ")") > strings.Count(trimmed, "(") {
			trimmed = trimmed[:len(trimmed)-1]
		}
		if trimmed == address {
			return address
		}
		address = trimmed
	}
}
