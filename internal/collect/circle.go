package collect

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/sondt99/gosint/internal/model"
)

// Circle reads what the accounts around this one say about themselves.
//
// A person follows colleagues, neighbours and the people whose work they
// use, far more than strangers. So where the accounts an account follows say
// they are, and who they say they work for, is a lead about the account's
// own place and employer, and it survives an account that says nothing about
// itself at all.
//
// It is a lead and only that, for two reasons that are in every note this
// writes. A location and a company are free text the other account typed,
// often a joke and never checked by anybody. And following somebody is not
// working with them: the tally is a shape, not a roster.
//
// No account is ever named in what this produces. The output is counts of
// what people wrote, and a reader who wants the accounts themselves has the
// relationship ranking, which is built from measured interaction.
type Circle struct{}

// Name implements Collector.
func (Circle) Name() string { return "circle" }

const (
	circleSource = "graphql:user.following / user.followers"
	// circlePage is how many accounts one page carries. GitHub allows a
	// hundred and the fields asked for are two short strings each.
	circlePage = 100
	// circleTop is how many values of each tally are kept. Past this the
	// tail is noise: one account saying one thing.
	circleTop = 15
	// circleValueMax caps one value. These are free text fields and a
	// profile can hold a paragraph in either of them.
	circleValueMax = 80
)

// circleQuery reads one page of each list. After the first page the two are
// paged apart, because they run out at different points: an account with
// four hundred followers and six followed accounts would otherwise keep
// asking for followed accounts that are not there.
const circleQuery = `query($login:String!,$n:Int!,$after:String,$want:Boolean!,$afterF:String,$wantF:Boolean!){
  user(login:$login){
    following(first:$n, after:$after) @include(if:$want){
      totalCount
      pageInfo{ hasNextPage endCursor }
      nodes{ __typename company location }
    }
    followers(first:$n, after:$afterF) @include(if:$wantF){
      totalCount
      pageInfo{ hasNextPage endCursor }
      nodes{ __typename company location }
    }
  }
}`

type circleNode struct {
	Typename string `json:"__typename"`
	Company  string `json:"company"`
	Location string `json:"location"`
}

type circleList struct {
	TotalCount int `json:"totalCount"`
	PageInfo   struct {
		HasNextPage bool   `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []*circleNode `json:"nodes"`
}

type circleResult struct {
	User *struct {
		Following *circleList `json:"following"`
		Followers *circleList `json:"followers"`
	} `json:"user"`
}

// circleSide is one of the two lists as it is being read.
type circleSide struct {
	total  int
	read   int
	cursor string
	more   bool
	done   bool
	// place and firm count what the accounts wrote, keyed on a folded form
	// so that spacing and case do not split one value into two.
	place *tally
	firm  *tally
}

func newSide() *circleSide {
	return &circleSide{place: newTally(), firm: newTally(), more: true}
}

// Collect implements Collector.
func (c Circle) Collect(ctx context.Context, t *Task) error {
	pages := t.Opts.CirclePages
	if pages <= 0 {
		t.Warn(c.Name(), "what the accounts around this one say about themselves was not read in this scan")
		return nil
	}
	if t.Anonymous() {
		// Not merely smaller: GitHub gives a caller with no token a GraphQL
		// allowance of zero, so asking would only produce a refusal.
		t.Warn(c.Name(), "what the accounts around this one say about themselves was not read: both lists are GraphQL only, and GitHub gives a caller with no token no GraphQL at all")
		return nil
	}

	following, followers := newSide(), newSide()
	asked := 0
	for page := 0; page < pages; page++ {
		if ctx.Err() != nil {
			break
		}
		wantFollowing, wantFollowers := !following.done, !followers.done
		if !wantFollowing && !wantFollowers {
			break
		}
		vars := map[string]any{
			"login": t.Target, "n": circlePage,
			"after": nil, "want": wantFollowing,
			"afterF": nil, "wantF": wantFollowers,
		}
		if following.cursor != "" {
			vars["after"] = following.cursor
		}
		if followers.cursor != "" {
			vars["afterF"] = followers.cursor
		}
		var res circleResult
		if err := graphQL(ctx, t, c.Name(), "the accounts around this one", circleQuery, vars, &res); err != nil {
			if ctx.Err() != nil {
				break
			}
			t.Warn(c.Name(), "the accounts around this one could not be read (%v), so what is here is what had arrived", err)
			break
		}
		asked++
		if res.User == nil {
			t.Warn(c.Name(), "the accounts around this one were not read: GitHub's GraphQL API answered that it has no account by this name")
			break
		}
		if wantFollowing {
			following.take(res.User.Following)
		}
		if wantFollowers {
			followers.take(res.User.Followers)
		}
	}

	if asked == 0 {
		return ctx.Err()
	}
	// Measured on a live account: GitHub answered totalCount 61 and then
	// handed back 64 nodes. Its count lags its own list. Printing "read 64
	// of 61" would be nonsense to a reader, and raising the count silently
	// would hide that the two disagreed, so the larger is shown as the
	// total and the disagreement is said once.
	disagreed := following.reconcile() + followers.reconcile()
	out := model.Circle{
		FollowingTotal: following.total, FollowingRead: following.read,
		FollowersTotal: followers.total, FollowersRead: followers.read,
		FollowingLocations: following.place.top(circleTop),
		FollowingCompanies: following.firm.top(circleTop),
		FollowerLocations:  followers.place.top(circleTop),
		FollowerCompanies:  followers.firm.top(circleTop),
		Prov: Prov(circleSource, model.Inferred,
			"counted from what the accounts around this one wrote in their own profiles. A location and a company are free text, self stated and checked by nobody, and following an account is not working with it: this is a shape, not a roster. Near spellings are counted apart, because merging them would be a judgement and a wrong merge invents a majority"),
	}
	t.SetCircle(out)

	// A list read in part must never let "the most common location" be read
	// as the majority of a list that was cut short.
	if following.more {
		t.Warn(c.Name(), "read %d of the %d account(s) this one follows and stopped there, so the counts below cover the newest part of that list and not all of it", following.read, following.total)
	}
	if followers.more {
		t.Warn(c.Name(), "read %d of the %d follower(s) and stopped there, so the counts below cover the newest part of that list and not all of it", followers.read, followers.total)
	}
	if disagreed > 0 {
		t.Note(c.Name(), "GitHub's own count of these lists came back lower than the number of accounts it then handed over, by %d. Its count lags the list; the number actually read is the one shown", disagreed)
	}
	if n := following.place.unreadable + followers.place.unreadable + following.firm.unreadable + followers.firm.unreadable; n > 0 {
		t.Note(c.Name(), "%d profile field(s) were too long to count and were left out", n)
	}

	stats := []model.Stat{
		{Label: "Followed accounts read", Value: following.read,
			Note: "of " + countOf(following.total, "account") + " this one follows"},
		{Label: "Followers read", Value: followers.read,
			Note: "of " + countOf(followers.total, "follower")},
	}
	// The followed accounts come first: who somebody chooses to follow says
	// more than who happened to follow them.
	if top := following.place.top(1); len(top) > 0 {
		stats = append(stats, model.Stat{Label: "Commonest location among accounts it follows", Text: top[0].Value, Value: top[0].Count,
			Note: "of " + countOf(following.place.counted, "account") + " that stated one. A lead about where this account is, never a finding: it is what other people typed about themselves"})
	}
	if top := following.firm.top(1); len(top) > 0 {
		stats = append(stats, model.Stat{Label: "Commonest company among accounts it follows", Text: top[0].Value, Value: top[0].Count,
			Note: "of " + countOf(following.firm.counted, "account") + " that stated one. A lead about where this account works, never a finding"})
	}
	stats = append(stats,
		model.Stat{Label: "Distinct locations among accounts it follows", Value: following.place.distinct()},
		model.Stat{Label: "Distinct companies among accounts it follows", Value: following.firm.distinct()})
	t.AddStats(stats...)
	return ctx.Err()
}

// reconcile squares the count GitHub stated with the number of accounts it
// actually handed over, and returns how far the two were apart.
func (s *circleSide) reconcile() int {
	if s.read <= s.total {
		return 0
	}
	off := s.read - s.total
	s.total = s.read
	// Whatever the count said, the list did end: more arrived than it
	// claimed, so nothing is missing.
	s.more = false
	return off
}

// take folds one page of a list into the side.
func (s *circleSide) take(list *circleList) {
	if list == nil {
		// The field was asked for and did not come back. Nothing more will
		// come of asking again.
		s.done, s.more = true, s.more && s.read < s.total
		return
	}
	if list.TotalCount > s.total {
		s.total = list.TotalCount
	}
	for _, n := range list.Nodes {
		if n == nil {
			continue
		}
		// An organization can be followed, and says the same two things
		// about itself. Its location is as much a lead as a person's, and
		// its company field is almost always empty.
		s.read++
		s.place.add(n.Location)
		s.firm.add(n.Company)
	}
	s.cursor = list.PageInfo.EndCursor
	if !list.PageInfo.HasNextPage || s.cursor == "" {
		s.done, s.more = true, false
		return
	}
	s.more = true
}

// tally counts free text values, folding only what is safe to fold.
type tally struct {
	// byKey holds the counts under a folded key, and the spelling seen most
	// often under that key, which is what a reader is shown.
	byKey map[string]*tallyEntry
	// counted is how many accounts stated a value at all.
	counted int
	// unreadable is how many values were past circleValueMax.
	unreadable int
}

type tallyEntry struct {
	count int
	// spelling counts how often each spelling of this value was seen, and
	// order records which was seen first, so a tie between spellings is
	// settled the same way on every scan and not by map iteration.
	spelling map[string]int
	order    map[string]int
	seen     int
}

func newTally() *tally { return &tally{byKey: map[string]*tallyEntry{}} }

// circleFold is the only normalising done: trim, collapse inner space, drop a
// leading "@" from a company, and compare without case.
//
// Nothing further. Merging "Hanoi" with "Ha Noi, Vietnam", or "Google" with
// "Google LLC", is a judgement, and a wrong merge invents a majority that
// nobody wrote.
func circleFold(s string) (key, shown string, ok bool) {
	shown = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	shown = strings.TrimSpace(strings.TrimPrefix(shown, "@"))
	if shown == "" {
		return "", "", false
	}
	if len([]rune(shown)) > circleValueMax {
		return "", "", false
	}
	return strings.ToLower(shown), shown, true
}

func (c *tally) add(raw string) {
	key, shown, ok := circleFold(raw)
	if !ok {
		if strings.TrimSpace(raw) != "" {
			c.unreadable++
		}
		return
	}
	c.counted++
	e := c.byKey[key]
	if e == nil {
		e = &tallyEntry{spelling: map[string]int{}, order: map[string]int{}}
		c.byKey[key] = e
	}
	e.count++
	if _, ok := e.spelling[shown]; !ok {
		e.order[shown] = e.seen
		e.seen++
	}
	e.spelling[shown]++
}

func (c *tally) distinct() int { return len(c.byKey) }

// top returns the commonest values, most first.
//
// A value seen once is kept only while fewer than n have been seen more than
// once: a list of singletons says nothing about where anybody is, and a tail
// of them would crowd out the values that do.
func (c *tally) top(n int) []model.Tally {
	if len(c.byKey) == 0 || n <= 0 {
		return nil
	}
	out := make([]model.Tally, 0, len(c.byKey))
	repeated := 0
	for _, e := range c.byKey {
		if e.count > 1 {
			repeated++
		}
		out = append(out, model.Tally{Value: bestSpelling(e), Count: e.count})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		// A tie is settled by the value, so two scans of the same account
		// produce the same list.
		return strings.ToLower(out[i].Value) < strings.ToLower(out[j].Value)
	})
	keep := n
	if repeated >= n {
		// Enough values were seen more than once: the singletons add
		// nothing, so they are left out.
		keep = repeated
		if keep > n {
			keep = n
		}
		trimmed := out[:0]
		for _, v := range out {
			if v.Count > 1 && len(trimmed) < keep {
				trimmed = append(trimmed, v)
			}
		}
		return trimmed
	}
	if len(out) > keep {
		out = out[:keep]
	}
	return out
}

// bestSpelling is the spelling seen most often under one folded key.
//
// A tie goes to the one seen first, rather than to the one that sorts first:
// sorting would show "HA NOI" over "Ha Noi" for no better reason than that
// capitals come earlier in ASCII. First seen is as arbitrary a rule, but it
// is the order GitHub answered in, and it is stable across scans.
func bestSpelling(e *tallyEntry) string {
	best, bestN, bestAt := "", -1, 0
	for s, n := range e.spelling {
		at := e.order[s]
		if n > bestN || (n == bestN && at < bestAt) {
			best, bestN, bestAt = s, n, at
		}
	}
	return best
}

// countOf writes a count with its noun, for a note that reads as a sentence.
func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}
