package collect

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

// circleAnswer builds one page of GitHub's answer. A nil list is a field
// that did not come back at all.
func circleAnswer(t *testing.T, following, followers *circleList) string {
	t.Helper()
	user := map[string]any{}
	if following != nil {
		user["following"] = following
	}
	if followers != nil {
		user["followers"] = followers
	}
	return toJSON(t, map[string]any{"data": map[string]any{"user": user}})
}

// circlePageOf makes a list page from pairs of location and company.
func circlePageOf(total int, more bool, cursor string, pairs ...[2]string) *circleList {
	l := &circleList{TotalCount: total}
	l.PageInfo.HasNextPage, l.PageInfo.EndCursor = more, cursor
	for _, p := range pairs {
		l.Nodes = append(l.Nodes, &circleNode{Typename: "User", Location: p[0], Company: p[1]})
	}
	return l
}

func circleTask(t *testing.T, gh *fakeGitHub) *Task {
	t.Helper()
	opts := DefaultOptions()
	opts.CirclePages = 2
	return NewTask(tokenClient(t, gh), "target", opts)
}

func circleOf(t *testing.T, report model.Report) model.Circle {
	t.Helper()
	if report.Circle == nil {
		t.Fatalf("no circle was recorded: %v", report.Warnings)
	}
	return *report.Circle
}

func values(in []model.Tally) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		out = append(out, v.Value)
	}
	return out
}

// TestCircleCountsWhatThoseAccountsWrote: the commonest location and company
// among the accounts this one follows, which is the lead the collector is
// for.
func TestCircleCountsWhatThoseAccountsWrote(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql("following").reply(http.StatusOK, circleAnswer(t,
		circlePageOf(3, false, "", [2]string{"Hanoi", "Acme"}, [2]string{"Hanoi", "@Acme"}, [2]string{"Berlin", ""}),
		circlePageOf(2, false, "", [2]string{"Hanoi", ""}, [2]string{"", "Other"})))

	task := circleTask(t, gh)
	if err := runCollector(task, Circle{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	c := circleOf(t, report)

	if c.FollowingTotal != 3 || c.FollowingRead != 3 || c.FollowersTotal != 2 || c.FollowersRead != 2 {
		t.Errorf("read %d of %d followed and %d of %d followers", c.FollowingRead, c.FollowingTotal, c.FollowersRead, c.FollowersTotal)
	}
	// Commonest first. Berlin was seen once and is kept, because there are
	// far fewer than circleTop values here and a small circle reported as
	// empty would say less than the truth.
	if got, want := values(c.FollowingLocations), []string{"Hanoi", "Berlin"}; !reflect.DeepEqual(got, want) {
		t.Errorf("locations = %v, want %v", got, want)
	}
	if c.FollowingLocations[0].Count != 2 || c.FollowingLocations[1].Count != 1 {
		t.Errorf("counts = %+v", c.FollowingLocations)
	}
	// A leading "@" on a company is dropped, so the two spellings are one.
	if got, want := values(c.FollowingCompanies), []string{"Acme"}; !reflect.DeepEqual(got, want) {
		t.Errorf("companies = %v, want %v", got, want)
	}
	if c.FollowingCompanies[0].Count != 2 {
		t.Errorf("Acme counted %d times, want 2", c.FollowingCompanies[0].Count)
	}
	// Both lists are counted, apart.
	if got, want := values(c.FollowerCompanies), []string{"Other"}; !reflect.DeepEqual(got, want) {
		t.Errorf("follower companies = %v, want %v", got, want)
	}
	// Nothing here is a finding.
	if c.Prov.Confidence != model.Inferred {
		t.Errorf("confidence = %q, want inferred", c.Prov.Confidence)
	}
	for _, want := range []string{"free text", "self stated", "not working with it"} {
		if !strings.Contains(c.Prov.Note, want) {
			t.Errorf("the note does not say %q: %s", want, c.Prov.Note)
		}
	}
	if s, ok := statOf(report, "Commonest location among accounts it follows"); !ok || s.Text != "Hanoi" || s.Value != 2 {
		t.Errorf("the lead is not a counter: %+v (found %v)", s, ok)
	}
}

// TestCircleFoldsOnlyWhatIsSafe: spacing and case are the same value, and
// near spellings are not. A wrong merge would invent a majority nobody
// wrote.
func TestCircleFoldsOnlyWhatIsSafe(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql("following").reply(http.StatusOK, circleAnswer(t,
		circlePageOf(6, false, "",
			[2]string{"Ha Noi", ""}, [2]string{"  ha  noi  ", ""}, [2]string{"HA NOI", ""},
			[2]string{"Hanoi", ""}, [2]string{"Ha Noi, Vietnam", ""},
			[2]string{"\t\n ", ""}),
		nil))

	task := circleTask(t, gh)
	if err := runCollector(task, Circle{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	c := circleOf(t, task.Report())
	// The three spellings of one value are one, and the two near ones are
	// their own.
	if len(c.FollowingLocations) != 3 {
		t.Fatalf("locations = %+v, want three distinct values", c.FollowingLocations)
	}
	if c.FollowingLocations[0].Count != 3 {
		t.Fatalf("the commonest was counted %d times, want the three spellings folded into one", c.FollowingLocations[0].Count)
	}
	// Three spellings, each seen once: the one GitHub answered with first
	// is shown, rather than the one capitals happen to sort before.
	if got := c.FollowingLocations[0].Value; got != "Ha Noi" {
		t.Errorf("shown as %q, want the spelling seen first", got)
	}
	// Six accounts were read; five stated a location, and three distinct
	// values came of it.
	if s, _ := statOf(task.Report(), "Distinct locations among accounts it follows"); s.Value != 3 {
		t.Errorf("distinct locations = %d, want 3: the near spellings are their own", s.Value)
	}
}

// TestCircleNamesNobody is what makes this collector publishable at all: it
// counts what people wrote and never says who wrote it.
func TestCircleNamesNobody(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql("following").reply(http.StatusOK, circleAnswer(t,
		circlePageOf(2, false, "", [2]string{"Hanoi", "Acme"}, [2]string{"Hanoi", "Acme"}),
		circlePageOf(1, false, "", [2]string{"Berlin", "Acme"})))
	// The answer carries logins, as GitHub's does, and none may survive.
	gh.graphql("followers").reply(http.StatusOK, `{"data":{"user":{"followers":{"totalCount":1,"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[{"__typename":"User","login":"a-bystander","location":"Berlin","company":"Acme"}]}}}}`)

	task := circleTask(t, gh)
	if err := runCollector(task, Circle{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	blob, err := json.Marshal(task.Report())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(blob), "a-bystander") {
		t.Errorf("an account around the target was named in the report")
	}
}

// TestCircleSaysWhenAListWasReadInPart: otherwise "the commonest location"
// is read as the majority of a list that was cut at two hundred of five
// thousand.
func TestCircleSaysWhenAListWasReadInPart(t *testing.T) {
	gh := newFakeGitHub(t)
	page := 0
	gh.graphql("following").replyFunc(func(r fakeRequest) fakeReply {
		page++
		// Always more to come, so the cap is what stops it.
		return fakeReply{Status: http.StatusOK, Body: circleAnswer(t,
			circlePageOf(5000, true, "cursor-"+string(rune('0'+page)), [2]string{"Hanoi", ""}),
			circlePageOf(1, false, "", [2]string{"Berlin", ""}))}
	})

	task := circleTask(t, gh) // CirclePages is 2
	if err := runCollector(task, Circle{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if page != 2 {
		t.Errorf("%d pages were asked for, want the cap of 2", page)
	}
	if !hasGap(report, "circle", "read 2 of the 5000 account(s) this one follows") {
		t.Errorf("a list read in part is not recorded: %v", gapsOf(report, "circle"))
	}
	// The followers list ran out on the first page, so nothing is claimed
	// about it being short.
	for _, g := range gapsOf(report, "circle") {
		if strings.Contains(g, "follower(s)") {
			t.Errorf("a list that was read in full is reported as short: %s", g)
		}
	}
	// A cursor really was carried between the pages.
	if n := len(gh.requests()); n != 2 {
		t.Errorf("%d requests", n)
	}
}

// TestCircleStopsAskingForAListThatRanOut: an account with six followed
// accounts and four hundred followers must not keep asking for followed
// accounts that are not there.
func TestCircleStopsAskingForAListThatRanOut(t *testing.T) {
	gh := newFakeGitHub(t)
	var wanted [][2]bool
	gh.graphql("following").replyFunc(func(r fakeRequest) fakeReply {
		w, _ := r.Variables["want"].(bool)
		wf, _ := r.Variables["wantF"].(bool)
		wanted = append(wanted, [2]bool{w, wf})
		var following, followers *circleList
		if w {
			following = circlePageOf(1, false, "", [2]string{"Hanoi", ""})
		}
		if wf {
			followers = circlePageOf(400, true, "f-cursor", [2]string{"Berlin", ""})
		}
		return fakeReply{Status: http.StatusOK, Body: circleAnswer(t, following, followers)}
	})

	task := circleTask(t, gh)
	if err := runCollector(task, Circle{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	want := [][2]bool{{true, true}, {false, true}}
	if !reflect.DeepEqual(wanted, want) {
		t.Errorf("asked for %v, want the followed list dropped once it ran out", wanted)
	}
}

// TestCircleHandlesWhatGitHubCanSend: organizations, nulls, empty fields and
// a field that did not come back.
func TestCircleHandlesWhatGitHubCanSend(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql("following").reply(http.StatusOK, `{"data":{"user":{"following":{
	  "totalCount":4,"pageInfo":{"hasNextPage":false,"endCursor":""},
	  "nodes":[
	    {"__typename":"Organization","location":"Hanoi","company":null},
	    {"__typename":"User","location":null,"company":null},
	    null,
	    {"__typename":"User","location":"","company":"   "}
	  ]}}}}`)

	task := circleTask(t, gh)
	if err := runCollector(task, Circle{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	c := circleOf(t, task.Report())
	// An organization is read like anybody else: its location is as much a
	// lead as a person's. The null node is not counted.
	if c.FollowingRead != 3 {
		t.Errorf("read %d accounts, want the 3 that were there", c.FollowingRead)
	}
	if len(c.FollowingLocations) != 1 || c.FollowingLocations[0].Value != "Hanoi" {
		t.Errorf("locations = %+v", c.FollowingLocations)
	}
	if len(c.FollowingCompanies) != 0 {
		t.Errorf("companies = %+v, want none: null and blank are not values", c.FollowingCompanies)
	}
	// The followers field never came back, which is not a reason to claim
	// anything about followers.
	if c.FollowersTotal != 0 || c.FollowersRead != 0 || len(c.FollowerLocations) != 0 {
		t.Errorf("followers were claimed from an answer that had none: %+v", c)
	}
}

// TestCircleDropsAValueTooLongToBeOne: a profile can hold a paragraph in
// either field, and a tally of paragraphs is not a tally.
func TestCircleDropsAValueTooLongToBeOne(t *testing.T) {
	long := strings.Repeat("a", circleValueMax+1)
	gh := newFakeGitHub(t)
	gh.graphql("following").reply(http.StatusOK, circleAnswer(t,
		circlePageOf(2, false, "", [2]string{long, "Acme"}, [2]string{"Hanoi", "Acme"}), nil))

	task := circleTask(t, gh)
	if err := runCollector(task, Circle{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	c := circleOf(t, report)
	for _, v := range c.FollowingLocations {
		if len([]rune(v.Value)) > circleValueMax {
			t.Errorf("a value of %d characters was kept", len([]rune(v.Value)))
		}
	}
	if !hasNote(report, "circle", "too long to count") {
		t.Errorf("what was left out is not recorded: %v", report.Warnings)
	}
}

// TestCircleIsOffWithoutATokenAndWhenTold: GitHub gives a caller with no
// token no GraphQL at all, so asking would only produce a refusal.
func TestCircleIsOffWithoutATokenAndWhenTold(t *testing.T) {
	for _, tc := range []struct {
		name      string
		anonymous bool
		pages     int
		want      string
	}{
		{"no token", true, 2, "GraphQL only"},
		{"turned off", false, 0, "was not read in this scan"},
		{"the anonymous plan", true, DefaultOptions().Anonymous().CirclePages, "not read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			opts := DefaultOptions()
			opts.CirclePages = tc.pages
			client := tokenClient(t, gh)
			if tc.anonymous {
				client = anonymousClient(t, gh)
			}
			task := NewTask(client, "target", opts)
			if err := runCollector(task, Circle{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if task.Report().Circle != nil {
				t.Errorf("a circle was recorded without reading one")
			}
			if !hasGap(task.Report(), "circle", tc.want) {
				t.Errorf("gaps = %v, want one saying %q", gapsOf(task.Report(), "circle"), tc.want)
			}
			if n := len(gh.requests()); n != 0 {
				t.Errorf("%d requests were made", n)
			}
		})
	}
}

// TestCircleKeepsWhatArrivedWhenTheRestFailed.
func TestCircleKeepsWhatArrivedWhenTheRestFailed(t *testing.T) {
	gh := newFakeGitHub(t)
	page := 0
	gh.graphql("following").replyFunc(func(fakeRequest) fakeReply {
		page++
		if page == 1 {
			return fakeReply{Status: http.StatusOK, Body: circleAnswer(t,
				circlePageOf(300, true, "c1", [2]string{"Hanoi", ""}), nil)}
		}
		return fakeReply{Status: http.StatusInternalServerError, Body: `{"message":"boom"}`}
	})

	task := circleTask(t, gh)
	if err := runCollector(task, Circle{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	c := circleOf(t, report)
	if c.FollowingRead != 1 || len(c.FollowingLocations) != 1 {
		t.Errorf("what arrived before the failure was lost: %+v", c)
	}
	if !hasGap(report, "circle", "could not be read") {
		t.Errorf("the failure is not recorded: %v", gapsOf(report, "circle"))
	}
}

// TestCircleTopRule: singletons are kept only while there are not enough
// values seen more than once, because a list of singletons says nothing.
func TestCircleTopRule(t *testing.T) {
	c := newTally()
	// Three values seen twice, and ten seen once.
	for _, v := range []string{"a", "a", "b", "b", "c", "c"} {
		c.add(v)
	}
	for i := 0; i < 10; i++ {
		c.add(string(rune('m' + i)))
	}
	got := values(c.top(3))
	if !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("top(3) = %v, want the three repeated values", got)
	}
	// Fewer repeated than asked for: the singletons fill the rest, so a
	// small circle is not reported as empty.
	only := newTally()
	only.add("x")
	only.add("y")
	if got := values(only.top(5)); len(got) != 2 {
		t.Errorf("top(5) of two singletons = %v, want both", got)
	}
	if got := newTally().top(5); got != nil {
		t.Errorf("top of nothing = %v", got)
	}
	if got := c.top(0); got != nil {
		t.Errorf("top(0) = %v", got)
	}
}

// TestCircleTiesAreSettledSoTwoScansAgree.
func TestCircleTiesAreSettledSoTwoScansAgree(t *testing.T) {
	first := ""
	for i := 0; i < 8; i++ {
		c := newTally()
		for _, v := range []string{"Zurich", "Zurich", "Austin", "Austin", "Berlin", "Berlin"} {
			c.add(v)
		}
		got := strings.Join(values(c.top(3)), ",")
		if i == 0 {
			first = got
			continue
		}
		if got != first {
			t.Fatalf("a tie came out as %q and then %q", first, got)
		}
	}
	if first != "Austin,Berlin,Zurich" {
		t.Errorf("tie order = %q, want it settled by the value", first)
	}
}

// TestCircleWhenGitHubsOwnCountIsBehindItsList: measured on a live account,
// GitHub answered totalCount 61 and then handed over 64 accounts. "Read 64
// of 61" is nonsense to a reader, and quietly raising the count would hide
// that the two disagreed.
func TestCircleWhenGitHubsOwnCountIsBehindItsList(t *testing.T) {
	gh := newFakeGitHub(t)
	pairs := make([][2]string, 0, 5)
	for i := 0; i < 5; i++ {
		pairs = append(pairs, [2]string{"Hanoi", ""})
	}
	gh.graphql("following").reply(http.StatusOK, circleAnswer(t,
		circlePageOf(3, false, "", pairs...), nil))

	task := circleTask(t, gh)
	if err := runCollector(task, Circle{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	c := circleOf(t, report)
	if c.FollowingRead != 5 || c.FollowingTotal != 5 {
		t.Errorf("read %d of %d, want 5 of 5: the number actually read is the one to show", c.FollowingRead, c.FollowingTotal)
	}
	if !hasNote(report, "circle", "came back lower than the number of accounts it then handed over, by 2") {
		t.Errorf("the disagreement is not recorded: %v", report.Warnings)
	}
	// More arrived than was claimed, so nothing is missing and no gap says
	// the list was read in part.
	for _, g := range gapsOf(report, "circle") {
		if strings.Contains(g, "stopped there") {
			t.Errorf("a list that was read whole is reported as short: %s", g)
		}
	}
}
