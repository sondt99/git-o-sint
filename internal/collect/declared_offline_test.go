package collect

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

const (
	declaredRepoPath   = "/repos/target/target"
	declaredReadmePath = "/repos/target/target/readme"
)

// declaredAnswers is what the fake GitHub says to each of the collector's
// questions. An empty field is the answer of an account with nothing there:
// valid, and empty. noReadme makes the README a 404.
type declaredAnswers struct {
	owner      string
	sponsoring string
	funding    string
	readme     string
	noReadme   bool
	// sponsorPage is the sponsoring tab, which is read before GraphQL is.
	// By default it fails, so a test that says nothing about it exercises
	// the GraphQL path it was written for.
	sponsorPage       string
	sponsorPageStatus int
}

// The three GraphQL questions are told apart by a field only one of them asks.
const (
	declaredOwnerMark      = "pinnedItems"
	declaredSponsoringMark = "sponsorshipsAsSponsor"
	declaredFundingMark    = "fundingLinks"
)

func declaredFake(t *testing.T, a declaredAnswers) *fakeGitHub {
	t.Helper()
	gh := newFakeGitHub(t)
	if a.owner == "" {
		a.owner = declaredOwner(t, nil)
	}
	if a.sponsoring == "" {
		a.sponsoring = declaredSponsorships(t, false)
	}
	if a.funding == "" {
		a.funding = declaredFunding(t, 0, false, "")
	}
	if a.sponsorPageStatus == 0 {
		a.sponsorPageStatus = http.StatusNotFound
	}
	sponsorTab(gh, "target", a.sponsorPageStatus, a.sponsorPage)
	gh.graphql(declaredOwnerMark).reply(http.StatusOK, a.owner)
	gh.graphql(declaredSponsoringMark).reply(http.StatusOK, a.sponsoring)
	gh.graphql(declaredFundingMark).reply(http.StatusOK, a.funding)
	gh.rest(declaredRepoPath).reply(http.StatusOK, `{"full_name":"target/target","private":false}`)
	if a.noReadme {
		gh.rest(declaredReadmePath).reply(http.StatusNotFound, `{"message":"Not Found"}`)
	} else {
		gh.rest(declaredReadmePath).reply(http.StatusOK, readmeRecord(t, a.readme))
	}
	return gh
}

// sponsorTab routes the sponsoring tab, which the collector reads before it
// asks GraphQL. A test that is not about sponsorships gives it a 404.
func sponsorTab(gh *fakeGitHub, login string, status int, body string) {
	gh.web("/"+login).whereContains("tab", "sponsoring").reply(status, body)
}

// readmeRecord is the README as the contents API returns it: base64, broken
// into lines of sixty characters.
func readmeRecord(t *testing.T, text string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(text))
	var lines []string
	for len(encoded) > 60 {
		lines, encoded = append(lines, encoded[:60]), encoded[60:]
	}
	lines = append(lines, encoded)
	return toJSON(t, map[string]any{
		"name": "README.md", "path": "README.md", "size": len(text), "type": "file",
		"content": strings.Join(lines, "\n") + "\n", "encoding": "base64",
	})
}

// declaredOwner is the answer to the profile fields question for a user
// account with nothing set. over replaces or adds fields.
func declaredOwner(t *testing.T, over map[string]any) string {
	owner := map[string]any{
		"__typename": "User", "pronouns": nil, "status": nil,
		"isBountyHunter": false, "isCampusExpert": false, "isDeveloperProgramMember": false,
		"isEmployee": false, "isGitHubStar": false, "hasSponsorsListing": false,
		"watching":                 map[string]any{"totalCount": 0},
		"sponsorshipsAsMaintainer": map[string]any{"totalCount": 0},
		"pinnedItems":              map[string]any{"nodes": []any{}},
	}
	for k, v := range over {
		owner[k] = v
	}
	return toJSON(t, map[string]any{"data": map[string]any{"repositoryOwner": owner}})
}

func declaredSponsorship(level, login string) map[string]any {
	return map[string]any{"privacyLevel": level, "sponsorable": map[string]any{"login": login}}
}

func declaredSponsorships(t *testing.T, more bool, nodes ...any) string {
	if nodes == nil {
		nodes = []any{}
	}
	return toJSON(t, map[string]any{"data": map[string]any{"repositoryOwner": map[string]any{
		"sponsorshipsAsSponsor": map[string]any{"pageInfo": map[string]any{"hasNextPage": more}, "nodes": nodes},
	}}})
}

// fundingRepo is one repository of the funding files answer. links alternate
// platform and address.
func fundingRepo(name string, private bool, links ...string) map[string]any {
	list := make([]any, 0, len(links)/2)
	for i := 0; i+1 < len(links); i += 2 {
		list = append(list, map[string]any{"platform": links[i], "url": links[i+1]})
	}
	return map[string]any{"nameWithOwner": name, "isPrivate": private, "fundingLinks": list}
}

func declaredFunding(t *testing.T, total int, more bool, cursor string, repos ...map[string]any) string {
	nodes := make([]any, 0, len(repos))
	for _, r := range repos {
		nodes = append(nodes, r)
	}
	return toJSON(t, map[string]any{"data": map[string]any{"repositoryOwner": map[string]any{
		"repositories": map[string]any{
			"totalCount": total,
			"pageInfo":   map[string]any{"hasNextPage": more, "endCursor": cursor},
			"nodes":      nodes,
		},
	}}})
}

// graphQLRefusal is GitHub refusing a whole query: errors and no data.
func graphQLRefusal(message string) string {
	return fmt.Sprintf(`{"data":null,"errors":[{"type":"INSUFFICIENT_SCOPES","message":%q}]}`, message)
}

// presenceBy indexes the report's rows by "platform handle", the handle in
// lower case. A row with no handle is filed under its address.
func presenceBy(report model.Report) map[string]model.Presence {
	out := make(map[string]model.Presence, len(report.Presence))
	for _, p := range report.Presence {
		id := strings.ToLower(p.Handle)
		if id == "" {
			id = p.URL
		}
		out[p.Platform+" "+id] = p
	}
	return out
}

func presenceKeys(report model.Report) []string {
	out := make([]string, 0, len(report.Presence))
	for key := range presenceBy(report) {
		out = append(out, key)
	}
	sortStrings(out)
	return out
}

// TestDeclaredReadsWhatTheProfileSays is the whole of the profile fields for
// an account that set them all.
func TestDeclaredReadsWhatTheProfileSays(t *testing.T) {
	gh := declaredFake(t, declaredAnswers{noReadme: true, owner: declaredOwner(t, map[string]any{
		"pronouns":                 "they/them",
		"status":                   map[string]any{"message": "Shipping", "emoji": ":dart:", "emojiHTML": "<div>&#127919;</div>"},
		"isGitHubStar":             true,
		"isCampusExpert":           true,
		"isBountyHunter":           true,
		"isDeveloperProgramMember": true,
		"isEmployee":               true,
		"hasSponsorsListing":       true,
		"watching":                 map[string]any{"totalCount": 42},
		"sponsorshipsAsMaintainer": map[string]any{"totalCount": 7},
		"pinnedItems": map[string]any{"nodes": []any{
			map[string]any{"__typename": "Repository", "nameWithOwner": "target/app", "isPrivate": false},
			map[string]any{"__typename": "Repository", "nameWithOwner": "acme-corp/platform", "isPrivate": false},
			map[string]any{"__typename": "Gist", "name": "5d52fb081b3570c81e3a", "isPublic": true, "files": []any{map[string]any{"name": "notes.md"}}},
		}},
	})})

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	e := report.Extras
	if e == nil {
		t.Fatal("no extras were recorded")
	}
	if e.Pronouns != "they/them" || e.Watching != 42 || e.Sponsors == nil || *e.Sponsors != 7 {
		t.Errorf("extras = %+v", e)
	}
	// The status is shown as the profile shows it: the character, not the
	// short code GitHub also sends.
	if want := "\U0001F3AF Shipping"; e.Status != want {
		t.Errorf("status = %q, want %q", e.Status, want)
	}
	wantFlags := []string{"GitHub Star", "Campus Expert", "Bounty hunter", "Developer Program member", "GitHub employee", "Has a sponsors listing"}
	if !reflect.DeepEqual(e.Flags, wantFlags) {
		t.Errorf("flags = %v, want %v", e.Flags, wantFlags)
	}
	// A pinned gist is known by its file, as on the profile. Its name in the
	// API is a string of hex digits.
	if want := []string{"target/app", "acme-corp/platform", "notes.md"}; !reflect.DeepEqual(e.Pinned, want) {
		t.Errorf("pinned = %v, want %v", e.Pinned, want)
	}
	if e.Prov.Confidence != model.Verified || e.Prov.Source == "" {
		t.Errorf("provenance = %+v", e.Prov)
	}
	if len(gapsOf(report, "declared")) != 0 {
		t.Errorf("everything was read, but gaps were recorded: %v", gapsOf(report, "declared"))
	}

	// The two counts GitHub answers relative to the token are asked for in
	// their public form, and the query goes by owner so an organization
	// answers too.
	var query string
	for _, r := range gh.requests() {
		if strings.Contains(r.GraphQL, declaredOwnerMark) {
			query = r.GraphQL
			if r.Variables["login"] != "target" {
				t.Errorf("the query was asked about %v", r.Variables["login"])
			}
		}
	}
	for _, want := range []string{"repositoryOwner(login:$login)", "watching(privacy:PUBLIC)", "sponsorshipsAsMaintainer(includePrivate:false)", "isPrivate", "isPublic"} {
		if !strings.Contains(query, want) {
			t.Errorf("the profile query does not carry %q", want)
		}
	}
}

// TestDeclaredPinnedPrivateItemsNeverReachTheReport: a token that may see a
// pinned private repository or secret gist is shown it. Nobody else is.
func TestDeclaredPinnedPrivateItemsNeverReachTheReport(t *testing.T) {
	gh := declaredFake(t, declaredAnswers{noReadme: true, owner: declaredOwner(t, map[string]any{
		"pinnedItems": map[string]any{"nodes": []any{
			map[string]any{"__typename": "Repository", "nameWithOwner": "target/app", "isPrivate": false},
			map[string]any{"__typename": "Repository", "nameWithOwner": "acme-corp/unreleased-product", "isPrivate": true},
			map[string]any{"__typename": "Gist", "name": "aaaa1111", "isPublic": false, "files": []any{map[string]any{"name": "salary-notes.txt"}}},
			// Neither flag stated: not proof of being public.
			map[string]any{"__typename": "Repository", "nameWithOwner": "acme-corp/flagless-repo"},
			map[string]any{"__typename": "Gist", "name": "bbbb2222", "files": []any{map[string]any{"name": "flagless-gist.txt"}}},
			nil,
		}},
	})})

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if report.Extras == nil || !reflect.DeepEqual(report.Extras.Pinned, []string{"target/app"}) {
		t.Fatalf("pinned = %+v, want the public repository alone", report.Extras)
	}
	text := reportText(t, report)
	for _, secret := range []string{"unreleased-product", "salary-notes", "aaaa1111", "flagless-repo", "flagless-gist", "bbbb2222"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q reached the report", secret)
		}
	}
	if !hasWithheld(report, "declared", "4 pinned item(s) were left out") {
		t.Errorf("the private pins were dropped without a word: %v", report.Warnings)
	}
}

// TestDeclaredSponsorshipsKeepOnlyPublicOnes: the rule is on the privacy
// level each sponsorship states, so it holds whatever GitHub chooses to show
// the token. The count is of what was kept.
func TestDeclaredSponsorshipsKeepOnlyPublicOnes(t *testing.T) {
	gh := declaredFake(t, declaredAnswers{noReadme: true, sponsoring: declaredSponsorships(t, false,
		declaredSponsorship("PUBLIC", "a-friend"),
		declaredSponsorship("PRIVATE", "quiet-maintainer"),
		declaredSponsorship("", "unlabelled-maintainer"),
		declaredSponsorship("PUBLIC", "acme-corp"),
		declaredSponsorship("PUBLIC", "A-Friend"),
		map[string]any{"privacyLevel": "PUBLIC", "sponsorable": nil},
		nil,
	)})

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	e := report.Extras
	if e == nil || !reflect.DeepEqual(e.Sponsoring, []string{"a-friend", "acme-corp"}) || e.SponsoringTotal != 2 {
		t.Fatalf("sponsoring = %+v, want the two public ones and a count of two", e)
	}
	text := reportText(t, report)
	for _, secret := range []string{"quiet-maintainer", "unlabelled-maintainer"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q, sponsored in private, reached the report", secret)
		}
	}
	if !hasWithheld(report, "declared", "2 sponsorship(s) the account keeps private") {
		t.Errorf("the private sponsorships were dropped without a word: %v", report.Warnings)
	}
	for _, r := range gh.requests() {
		if !strings.Contains(r.GraphQL, declaredSponsoringMark) {
			continue
		}
		if !strings.Contains(r.GraphQL, "privacyLevel") {
			t.Error("the sponsorships were asked for without their privacy level")
		}
		// A total from GitHub would count the private ones in.
		if strings.Contains(r.GraphQL, "totalCount") {
			t.Error("the sponsorships query asks GitHub for a total")
		}
	}
}

func TestDeclaredSponsorshipsPastTheFirstPageAreAFloor(t *testing.T) {
	gh := declaredFake(t, declaredAnswers{noReadme: true, sponsoring: declaredSponsorships(t, true, declaredSponsorship("PUBLIC", "a-friend"))})
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !hasGap(task.Report(), "declared", "only the first 100 sponsorships were read") {
		t.Errorf("the unread sponsorships are not recorded: %v", task.Report().Warnings)
	}
}

// TestDeclaredSponsorshipsWithoutTheScopeAreLeftOut: the privacy level takes
// a scope many tokens lack, and GitHub then refuses the whole query. The
// sponsorships are left out and said to be, and the rest is still read.
func TestDeclaredSponsorshipsWithoutTheScopeAreLeftOut(t *testing.T) {
	gh := declaredFake(t, declaredAnswers{
		noReadme: true,
		owner:    declaredOwner(t, map[string]any{"pronouns": "she/her"}),
		sponsoring: graphQLRefusal("Your token has not been granted the required scopes to execute this query. " +
			"The 'privacyLevel' field requires one of the following scopes: ['read:user']"),
	})
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if report.Extras == nil || report.Extras.Pronouns != "she/her" {
		t.Fatalf("the refusal of one query cost the other its answer: %+v", report.Extras)
	}
	if report.Extras.Sponsoring != nil || report.Extras.SponsoringTotal != 0 {
		t.Errorf("sponsorships were listed unchecked: %+v", report.Extras)
	}
	if gaps := gapsOf(report, "declared"); len(gaps) != 1 || !strings.Contains(gaps[0], "could not be read") {
		t.Errorf("gaps = %v, want the one saying they were not read", gaps)
	}
}

// TestDeclaredFundingLinks: each link in a funding file is an account
// somewhere, read from the address where the address has one.
func TestDeclaredFundingLinks(t *testing.T) {
	gh := declaredFake(t, declaredAnswers{noReadme: true, funding: declaredFunding(t, 3, false, "",
		fundingRepo("target/app", false,
			"GITHUB", "https://github.com/target",
			"GITHUB", "https://github.com/a-friend",
			"PATREON", "https://patreon.com/target",
			"OPEN_COLLECTIVE", "https://opencollective.com/target-app",
			"KO_FI", "https://ko-fi.com/target",
			"BUY_ME_A_COFFEE", "https://buymeacoffee.com/target",
			"LIBERAPAY", "https://liberapay.com/target",
			"CUSTOM", "https://example.com/donate",
			"CUSTOM", "https://www.paypal.me/target",
			"TIDELIFT", "https://tidelift.com/funding/github/npm/app",
		),
		fundingRepo("target/lib", false,
			"GITHUB", "https://github.com/Target",
			"PATREON", "https://patreon.com/target",
			"TIDELIFT", "https://tidelift.com/funding/github/npm/lib",
			"CUSTOM", "javascript:alert(1)",
			"CUSTOM", "https://github.com/target/app/blob/main/DONATE.md",
		),
		fundingRepo("target/internal-billing", true, "PATREON", "https://patreon.com/quiet-backer"),
	)})

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	got := presenceBy(report)
	want := []string{
		"buy_me_a_coffee target", "github a-friend", "ko_fi target", "liberapay target", "open_collective target-app",
		"patreon target", "paypal target", "tidelift https://tidelift.com/funding/github/npm/app", "website example.com",
	}
	if keys := presenceKeys(report); !reflect.DeepEqual(keys, want) {
		t.Fatalf("rows = %v\nwant   %v", keys, want)
	}
	for key, p := range got {
		if p.Basis != model.BasisDeclared || p.Prov.Confidence != model.Verified {
			t.Errorf("%s is recorded as %q, %q", key, p.Basis, p.Prov.Confidence)
		}
	}
	patreon := got["patreon target"]
	if patreon.Via != "funding file of target/app" || patreon.Detail != "named in the funding files of 2 repositories" || patreon.URL != "https://patreon.com/target" {
		t.Errorf("patreon row = %+v", patreon)
	}
	// One row for a service that has an address for each package, saying how
	// many addresses there were.
	if d := got["tidelift https://tidelift.com/funding/github/npm/app"].Detail; !strings.Contains(d, "2 different addresses") {
		t.Errorf("tidelift detail = %q", d)
	}
	// The account's own sponsors page is not somewhere else, in any spelling.
	if _, listed := got["github target"]; listed {
		t.Error("the account's own GitHub Sponsors page is listed as an account elsewhere")
	}
	text := reportText(t, report)
	for _, never := range []string{"quiet-backer", "internal-billing", "javascript:", "DONATE.md"} {
		if strings.Contains(text, never) {
			t.Errorf("%q reached the report", never)
		}
	}
	if !hasWithheld(report, "declared", "1 private repository/repositories were left out of the funding files") {
		t.Errorf("the private repository was dropped without a word: %v", report.Warnings)
	}
	if s, ok := statOf(report, "Links the account declares"); !ok || s.Value != len(want) || !strings.Contains(s.Note, "from funding files") {
		t.Errorf("counter = %+v (found %v), want %d", s, ok, len(want))
	}
	for _, r := range gh.requests() {
		if strings.Contains(r.GraphQL, declaredFundingMark) {
			for _, ask := range []string{"privacy:PUBLIC", "ownerAffiliations:OWNER", "isFork:false"} {
				if !strings.Contains(r.GraphQL, ask) {
					t.Errorf("the funding query does not carry %q", ask)
				}
			}
		}
	}
}

// TestDeclaredFundingIsReadInPages: fifty repositories a request, because
// GitHub opens a file in each, and what lies past the last page is a gap.
func TestDeclaredFundingIsReadInPages(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(declaredOwnerMark).reply(http.StatusOK, declaredOwner(t, nil))
	gh.graphql(declaredSponsoringMark).reply(http.StatusOK, declaredSponsorships(t, false))
	gh.rest(declaredRepoPath).reply(http.StatusNotFound, `{"message":"Not Found"}`)
	sponsorTab(gh, "target", http.StatusOK, "")
	var cursors []any
	gh.graphql(declaredFundingMark).replyFunc(func(r fakeRequest) fakeReply {
		cursors = append(cursors, r.Variables["after"])
		if r.Variables["n"] != float64(declaredFundingPage) {
			t.Errorf("a page of %v repositories was asked for", r.Variables["n"])
		}
		if r.Variables["after"] == nil {
			return fakeReply{Status: http.StatusOK, Body: declaredFunding(t, 240, true, "cursor-1",
				fundingRepo("target/app", false, "KO_FI", "https://ko-fi.com/target"))}
		}
		return fakeReply{Status: http.StatusOK, Body: declaredFunding(t, 240, true, "cursor-2",
			fundingRepo("target/lib", false, "PATREON", "https://patreon.com/target"))}
	})

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if want := []any{nil, "cursor-1"}; !reflect.DeepEqual(cursors, want) {
		t.Errorf("pages asked with cursors %v, want %v and no third page", cursors, want)
	}
	if keys := presenceKeys(report); !reflect.DeepEqual(keys, []string{"ko_fi target", "patreon target"}) {
		t.Errorf("rows = %v", keys)
	}
	if !hasGap(report, "declared", "the 2 most starred of the account's 240 repositories") {
		t.Errorf("the repositories left unread are not recorded: %v", gapsOf(report, "declared"))
	}
}

// TestDeclaredOnePartFailingLeavesTheOthers: each part that fails is one gap
// in its own words, and none of them is read as "nothing there".
func TestDeclaredOnePartFailingLeavesTheOthers(t *testing.T) {
	refusal := `{"data":null,"errors":[{"message":"Something went wrong"}]}`
	cases := map[string]struct {
		answers declaredAnswers
		gap     string
		check   func(t *testing.T, report model.Report)
	}{
		"profile fields": {
			answers: declaredAnswers{owner: refusal, sponsoring: declaredSponsorships(t, false, declaredSponsorship("PUBLIC", "a-friend")),
				readme: "[me](https://twitter.com/target)"},
			gap: "pronouns, status, programme flags and pinned items could not be read",
			check: func(t *testing.T, report model.Report) {
				if report.Extras == nil || !reflect.DeepEqual(report.Extras.Sponsoring, []string{"a-friend"}) {
					t.Errorf("the sponsorships were read and lost: %+v", report.Extras)
				}
				if report.Extras != nil && !strings.Contains(report.Extras.Prov.Note, "only the sponsorships were read") {
					t.Errorf("the record does not say how little of it was read: %q", report.Extras.Prov.Note)
				}
				if _, ok := presenceBy(report)["twitter target"]; !ok {
					t.Error("the README was not read")
				}
			},
		},
		"profile fields in the wrong shape": {
			answers: declaredAnswers{owner: `{"data":{"repositoryOwner":{"__typename":"User","pinnedItems":"none","watching":7}}}`, noReadme: true},
			gap:     "pronouns, status, programme flags and pinned items could not be read",
		},
		"no account by that name": {
			answers: declaredAnswers{owner: `{"data":{"repositoryOwner":null}}`, noReadme: true},
			gap:     "has no account by this name",
		},
		"sponsorships": {
			answers: declaredAnswers{sponsoring: refusal, owner: declaredOwner(t, map[string]any{"pronouns": "he/him"}), noReadme: true},
			gap:     "the accounts this one sponsors could not be read",
			check: func(t *testing.T, report model.Report) {
				if report.Extras == nil || report.Extras.Pronouns != "he/him" {
					t.Errorf("the profile fields were read and lost: %+v", report.Extras)
				}
			},
		},
		"funding files": {
			answers: declaredAnswers{funding: refusal, readme: "[me](https://twitter.com/target)"},
			gap:     "funding files could not be read",
			check: func(t *testing.T, report model.Report) {
				if _, ok := presenceBy(report)["twitter target"]; !ok {
					t.Error("the README was not read")
				}
			},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			gh := declaredFake(t, c.answers)
			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			if err := runCollector(task, Declared{}); err != nil {
				t.Fatalf("Collect: %v: one part failing must not fail the collector", err)
			}
			report := task.Report()
			if gaps := gapsOf(report, "declared"); len(gaps) != 1 || !strings.Contains(gaps[0], c.gap) {
				t.Errorf("gaps = %v, want one containing %q", gaps, c.gap)
			}
			if c.check != nil {
				c.check(t, report)
			}
		})
	}
}

// TestDeclaredEverythingFailingRecordsNoExtras: a record of empty fields
// would read as an account that set none of them.
func TestDeclaredEverythingFailingRecordsNoExtras(t *testing.T) {
	refusal := `{"data":null,"errors":[{"message":"Something went wrong"}]}`
	gh := declaredFake(t, declaredAnswers{owner: refusal, sponsoring: refusal, funding: refusal, noReadme: true})
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if report.Extras != nil {
		t.Errorf("extras were recorded from answers that never came: %+v", report.Extras)
	}
	if n := len(gapsOf(report, "declared")); n != 3 {
		t.Errorf("%d gaps, want one for each part that failed: %v", n, gapsOf(report, "declared"))
	}
}

func TestDeclaredOrganizationIsReadAsOne(t *testing.T) {
	gh := declaredFake(t, declaredAnswers{noReadme: true, owner: toJSON(t, map[string]any{"data": map[string]any{"repositoryOwner": map[string]any{
		"__typename": "Organization", "hasSponsorsListing": true,
		"sponsorshipsAsMaintainer": map[string]any{"totalCount": 3},
		"pinnedItems": map[string]any{"nodes": []any{
			map[string]any{"__typename": "Repository", "nameWithOwner": "acme-corp/platform", "isPrivate": false},
		}},
	}}})})
	sponsorTab(gh, "acme-corp", http.StatusOK, "")
	task := NewTask(tokenClient(t, gh), "acme-corp", DefaultOptions())
	// The README lives in a repository named after the account.
	gh.rest("/repos/acme-corp/acme-corp").reply(http.StatusNotFound, `{"message":"Not Found"}`)
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	e := report.Extras
	if e == nil || !reflect.DeepEqual(e.Pinned, []string{"acme-corp/platform"}) || e.Sponsors == nil || *e.Sponsors != 3 {
		t.Fatalf("extras = %+v", e)
	}
	if !strings.Contains(e.Prov.Note, "an organization") {
		t.Errorf("the record does not say why it has no pronouns: %q", e.Prov.Note)
	}
	if len(gapsOf(report, "declared")) != 0 {
		t.Errorf("an organization answering as one is not a gap: %v", gapsOf(report, "declared"))
	}
}

// TestDeclaredWithoutATokenSaysWhatIsOutOfReach: GraphQL is closed to a
// caller with no token. The README and the profile's own links are not.
func TestDeclaredWithoutATokenSaysWhatIsOutOfReach(t *testing.T) {
	gh := newFakeGitHub(t)
	sponsorTab(gh, "target", http.StatusOK, "")
	gh.rest(declaredReadmePath).reply(http.StatusOK, readmeRecord(t, "Find me on [Mastodon](https://mastodon.social/@target)."))

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	task.SetProfile(model.Profile{Login: "target", Blog: "example.com"})
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if gaps := gapsOf(report, "declared"); len(gaps) != 1 || !strings.Contains(gaps[0], "GraphQL only") {
		t.Errorf("gaps = %v, want the one saying what a scan with no token cannot read", gaps)
	}
	if report.Extras != nil {
		t.Errorf("extras were recorded without having been read: %+v", report.Extras)
	}
	if keys := presenceKeys(report); !reflect.DeepEqual(keys, []string{"mastodon target@mastodon.social", "website example.com"}) {
		t.Errorf("rows = %v", keys)
	}
	// One request, for the README: sixty an hour is all such a caller has.
	if n := len(gh.requests()); n != 2 {
		t.Errorf("%d requests were made, want the README and the sponsoring tab", n)
	}
	for _, r := range gh.requests() {
		if r.URL.Path == "/graphql" || r.Header.Get("Authorization") != "" {
			t.Errorf("a scan with no token made a request it cannot make: %s", r.URL)
		}
	}
}

const declaredReadmeText = `# Hi, I am target

<!-- template by its author: https://twitter.com/template-author and https://ko-fi.com/template-author -->

<p align="center">
  <img src="https://example.org/photo.png" alt="me">
  <a href="https://www.youtube.com/@target-videos"><img src="https://img.shields.io/badge/YouTube-red?logo=youtube" /></a>
  <a href='https://www.instagram.com/target.pics/'>Instagram</a>
  <picture><source srcset="https://pictures.example.net/dark.webp"><img src="https://pictures.example.net/light"></picture>
</p>

- Twitter: [@target](https://twitter.com/Target), again as https://x.com/target and https://mobile.twitter.com/target/status/1.
- LinkedIn: <https://www.linkedin.com/in/target-dev/>
- Telegram (https://t.me/target_chat).
- Mastodon: [![Mastodon](https://img.shields.io/mastodon/follow/1)](https://mastodon.social/@target), and https://social.example.org/@target elsewhere
- Blog: [posts][blog] and [one post](https://blog.example.com/2026/a-post "A post"), talks at https://example.com/talks!
- Mail: [write to me](mailto:user@example.com?subject=Hello%20there)
- Bluesky https://bsky.app/profile/target.example.com, dev.to https://dev.to/target, ORCID https://orcid.org/0000-0002-1825-0097
- Newsletter: https://target.substack.com/ and reading https://en.wikipedia.org/wiki/Target_(disambiguation)
- Follow: https://twitter.com/intent/follow?screen_name=target and share https://twitter.com/intent/tweet?text=hello
- A talk: https://www.youtube.com/watch?v=abc123

![Stats](https://github-readme-stats.vercel.app/api?username=target)
![Mine](https://target-github-readme-stats-2.vercel.app/api?username=target)
![Views][views]
[code](https://github.com/target/app) and [raw](https://raw.githubusercontent.com/target/app/main/a.txt) and [gist](https://gist.github.com/target/abc)

Not mine: https://twitter.com.example.com/target and https://nottwitter.com/target and https://twitter.community/target
Local setup: http://localhost:3000/admin and http://192.168.1.10/panel
Ask &amp; answers: <a href="https://stackoverflow.com/users/12345/target?tab=profile&amp;sort=votes">Stack Overflow</a>

[blog]: https://blog.example.com/
[views]: https://counter.example.net/hits?user=target
`

// TestDeclaredReadmeLinks: every way a README writes a link, and every way
// one can be mistaken for something it is not.
func TestDeclaredReadmeLinks(t *testing.T) {
	gh := declaredFake(t, declaredAnswers{readme: declaredReadmeText})
	// Nothing the README points at is one of the services the scan may ask,
	// and none of them is asked: any request here fails the test.
	out := newFakeOutside(t)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	out.attach(task)
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	got := presenceBy(report)

	want := map[string]string{
		"youtube target-videos":              "https://www.youtube.com/@target-videos",
		"instagram target.pics":              "https://www.instagram.com/target.pics/",
		"twitter target":                     "https://twitter.com/Target",
		"linkedin target-dev":                "https://www.linkedin.com/in/target-dev/",
		"telegram target_chat":               "https://t.me/target_chat",
		"mastodon target@mastodon.social":    "https://mastodon.social/@target",
		"mastodon target@social.example.org": "https://social.example.org/@target",
		"email user@example.com":             "mailto:user@example.com",
		"bluesky target.example.com":         "https://bsky.app/profile/target.example.com",
		"dev.to target":                      "https://dev.to/target",
		"orcid 0000-0002-1825-0097":          "https://orcid.org/0000-0002-1825-0097",
		"substack target":                    "https://target.substack.com/",
		"stackoverflow 12345":                "https://stackoverflow.com/users/12345/target?tab=profile&sort=votes",
		"website blog.example.com":           "https://blog.example.com/",
		"website example.com":                "https://example.com/talks",
		"website en.wikipedia.org":           "https://en.wikipedia.org/wiki/Target_(disambiguation)",
		// A name that only looks like the service's is some other site.
		"website twitter.com.example.com": "https://twitter.com.example.com/target",
		"website nottwitter.com":          "https://nottwitter.com/target",
		"website twitter.community":       "https://twitter.community/target",
	}
	for key, address := range want {
		p, ok := got[key]
		if !ok {
			t.Errorf("no row for %q", key)
			continue
		}
		if p.URL != address {
			t.Errorf("%s is recorded at %q, want %q", key, p.URL, address)
		}
		if p.Basis != model.BasisDeclared || p.Via != "profile readme" {
			t.Errorf("%s is recorded as %q via %q", key, p.Basis, p.Via)
		}
	}
	if len(got) != len(want) {
		t.Errorf("rows = %v\nwant the %d above and no others: not a picture, a badge, a GitHub address, a commented out link, a share button or a machine on a private network",
			presenceKeys(report), len(want))
	}

	// A link is a statement by the account. A service told from the shape
	// of the address alone is a guess about it.
	for key, p := range got {
		wantConf := model.Verified
		if key == "mastodon target@social.example.org" {
			wantConf = model.Inferred
		}
		if p.Prov.Confidence != wantConf {
			t.Errorf("%s is recorded as %q, want %q", key, p.Prov.Confidence, wantConf)
		}
	}
	if d := got["website blog.example.com"].Detail; !strings.Contains(d, "2 different pages") {
		t.Errorf("two pages of one site: detail = %q", d)
	}
	// Left out, and said to be: the video and the share button.
	if !hasNote(report, "declared", "2 link(s) in the profile README go to a known service without naming an account") {
		t.Errorf("the links that name no account are not accounted for: %v", report.Warnings)
	}
	if len(gapsOf(report, "declared")) != 0 {
		t.Errorf("the README was read whole, but gaps were recorded: %v", gapsOf(report, "declared"))
	}

	// The README is read. Nothing it links to is followed.
	if out.total() != 0 {
		t.Errorf("%d request(s) left for services outside GitHub", out.total())
	}
	for _, r := range gh.requests() {
		switch {
		// The sponsoring tab is on the web host, and is the only page
		// this collector asks for.
		case r.URL.Host == fakeWebHost && r.URL.Path == "/target":
		case r.URL.Host != fakeAPIHost:
			t.Errorf("a request was made to %s", r.URL)
		case r.URL.Path != "/graphql" && r.URL.Path != declaredRepoPath && r.URL.Path != declaredReadmePath:
			t.Errorf("a request was made to %s", r.URL)
		}
	}
	if n := len(gh.requestsTo(declaredReadmePath)); n != 1 {
		t.Errorf("the README was requested %d times", n)
	}
}

func TestReadmeLinksAreFoundInEveryForm(t *testing.T) {
	cases := map[string]struct {
		text string
		want []string
	}{
		"markdown link":               {"[a](https://example.com/a)", []string{"https://example.com/a"}},
		"markdown link, titled":       {`[a](https://example.com/a "the title")`, []string{"https://example.com/a"}},
		"two links touching":          {"[a](https://example.com/a)[b](https://example.org/b)", []string{"https://example.com/a", "https://example.org/b"}},
		"autolink":                    {"<https://example.com/a>", []string{"https://example.com/a"}},
		"bare":                        {"see https://example.com/a for more", []string{"https://example.com/a"}},
		"html anchor":                 {`<a href="https://example.com/a">a</a> <a href='https://example.org/b'>b</a>`, []string{"https://example.com/a", "https://example.org/b"}},
		"entity in an address":        {`<a href="https://example.com/a?x=1&amp;y=2">a</a>`, []string{"https://example.com/a?x=1&y=2"}},
		"entity for a space":          {"https://example.com/a&nbsp;next", []string{"https://example.com/a"}},
		"end of a sentence":           {"It is at https://example.com/a. Then https://example.org/b, and (https://example.net/c)!", []string{"https://example.com/a", "https://example.org/b", "https://example.net/c"}},
		"emphasis":                    {"**https://example.com/a**", []string{"https://example.com/a"}},
		"brackets of its own":         {"(https://example.com/wiki/A_(b))", []string{"https://example.com/wiki/A_(b)"}},
		"a handle ending in _":        {"https://example.com/name_", []string{"https://example.com/name_"}},
		"mailto":                      {"[mail](mailto:user@example.com)", []string{"mailto:user@example.com"}},
		"definition":                  {"[a][site]\n\n[site]: https://example.com/a", []string{"https://example.com/a"}},
		"image":                       {"![a](https://example.com/a.png)", nil},
		"image, not by its extension": {"![a](https://example.com/render?id=1)", nil},
		"linked image":                {"[![a](https://example.com/badge)](https://example.org/b)", []string{"https://example.org/b"}},
		"html image":                  {`<img alt="a" src="https://example.com/render?id=1">`, nil},
		"image by label":              {"![a][pic]\n\n[pic]: https://example.com/render?id=1", nil},
		"image by its own name":       {"![pic]\n\n[pic]: https://example.com/render?id=1", nil},
		"commented out":               {"<!-- [a](https://example.com/a)\n https://example.org/b -->", nil},
		"not an address":              {"ftp://example.com/a and example.com/b and http:/example.com", nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := readmeLinks(c.text); !reflect.DeepEqual(got, c.want) {
				t.Errorf("readmeLinks(%q) = %q, want %q", c.text, got, c.want)
			}
		})
	}
}

func TestClassifyLink(t *testing.T) {
	type want struct {
		kind             linkKind
		platform, handle string
	}
	cases := map[string]want{
		// The service's own ways of writing an account.
		"https://twitter.com/target":                         {linkAccount, "twitter", "target"},
		"https://x.com/@target":                              {linkAccount, "twitter", "target"},
		"https://www.twitter.com/target?lang=en":             {linkAccount, "twitter", "target"},
		"https://twitter.com/intent/user?screen_name=target": {linkAccount, "twitter", "target"},
		"https://uk.linkedin.com/in/target-dev":              {linkAccount, "linkedin", "target-dev"},
		"https://www.youtube.com/c/target":                   {linkAccount, "youtube", "target"},
		"https://youtube.com/channel/UCabc123":               {linkAccount, "youtube", "UCabc123"},
		"https://medium.com/@target":                         {linkAccount, "medium", "target"},
		"https://target.medium.com/a-post-123":               {linkAccount, "medium", "target"},
		"https://www.reddit.com/user/target/":                {linkAccount, "reddit", "target"},
		"https://old.reddit.com/u/target":                    {linkAccount, "reddit", "target"},
		"https://www.facebook.com/profile.php?id=1000123":    {linkAccount, "facebook", "1000123"},
		"https://www.twitch.tv/target":                       {linkAccount, "twitch", "target"},
		"https://keybase.io/target":                          {linkAccount, "keybase", "target"},
		"https://gitlab.com/target/project":                  {linkAccount, "gitlab", "target"},
		"https://www.kaggle.com/target":                      {linkAccount, "kaggle", "target"},
		"https://www.patreon.com/target":                     {linkAccount, "patreon", "target"},
		"https://ko-fi.com/target":                           {linkAccount, "ko_fi", "target"},
		"https://www.buymeacoffee.com/target":                {linkAccount, "buy_me_a_coffee", "target"},
		"https://opencollective.com/target":                  {linkAccount, "open_collective", "target"},
		"https://paypal.me/target":                           {linkAccount, "paypal", "target"},
		"https://www.paypal.com/paypalme/target":             {linkAccount, "paypal", "target"},
		"https://discord.gg/AbCd123":                         {linkAccount, "discord", "AbCd123"},
		"https://fosstodon.org/@target":                      {linkAccount, "mastodon", "target@fosstodon.org"},
		"https://hachyderm.io/users/target":                  {linkAccount, "mastodon", "target@hachyderm.io"},
		"https://www.npmjs.com/~target":                      {linkAccount, "npm", "target"},
		"https://news.ycombinator.com/user?id=target":        {linkAccount, "hackernews", "target"},
		"https://thanks.dev/u/gh/target":                     {linkAccount, "thanks_dev", "target"},
		"HTTPS://Twitter.com/Target":                         {linkAccount, "twitter", "Target"},
		"mailto:User@Example.com":                            {linkEmail, "email", "user@example.com"},
		"https://example.com/@target/extra":                  {linkWebsite, "website", "example.com"},
		"https://target.github.io/blog":                      {linkWebsite, "website", "target.github.io"},
		"https://www.example.com:8443/a":                     {linkWebsite, "website", "example.com"},
		// On the service, and not an account there.
		"https://twitter.com/intent/tweet?text=hi":      {linkNoAccount, "twitter", ""},
		"https://twitter.com/share?url=x":               {linkNoAccount, "twitter", ""},
		"https://www.linkedin.com/company/acme-corp":    {linkNoAccount, "linkedin", ""},
		"https://www.reddit.com/r/programming":          {linkNoAccount, "reddit", ""},
		"https://www.npmjs.com/package/left-pad":        {linkNoAccount, "npm", ""},
		"https://medium.com/some-publication":           {linkNoAccount, "medium", ""},
		"https://mastodon.social/@target@other.example": {linkNoAccount, "mastodon", ""},
		"https://twitter.com/a b":                       {linkNoAccount, "twitter", ""},
		"https://orcid.org/not-an-id":                   {linkNoAccount, "orcid", ""},
		// A name that resembles a service's is not the service.
		"https://twitter.com.example.com/target":      {linkWebsite, "website", "twitter.com.example.com"},
		"https://faketwitter.com/target":              {linkWebsite, "website", "faketwitter.com"},
		"https://blog.twitter.com/target":             {linkWebsite, "website", "blog.twitter.com"},
		"https://linkedin.com.example.org/in/target":  {linkWebsite, "website", "linkedin.com.example.org"},
		"https://cdn.medium.com/target":               {linkWebsite, "website", "cdn.medium.com"},
		"https://es.stackoverflow.com/users/9/target": {linkWebsite, "website", "es.stackoverflow.com"},
		"https://honeybadger.example.com/":            {linkWebsite, "website", "honeybadger.example.com"},
		// GitHub itself, pictures, and things that are no address.
		"https://github.com/target":                           {},
		"https://gist.github.com/target/abc":                  {},
		"https://raw.githubusercontent.com/target/app/a.md":   {},
		"https://notgithub.com/target":                        {linkWebsite, "website", "notgithub.com"},
		"https://img.shields.io/badge/a-b-red":                {},
		"https://github-readme-stats.vercel.app/api?u=target": {},
		"https://visitor-badge.example.net/count":             {},
		"https://example.com/banner.SVG":                      {},
		"http://localhost:3000/":                              {},
		"http://10.0.0.5/admin":                               {},
		"http://[::1]/admin":                                  {},
		"javascript:alert(1)":                                 {},
		"ftp://example.com/file":                              {},
		"mailto:not-an-address":                               {},
		"mailto:a@example.com,b@example.com":                  {},
		"//example.com/a":                                     {},
		"":                                                    {},
	}
	for address, w := range cases {
		lk := classifyLink(address)
		if lk.kind != w.kind || lk.platform != w.platform || lk.handle != w.handle {
			t.Errorf("classifyLink(%q) = kind %d, %q, %q; want kind %d, %q, %q", address, lk.kind, lk.platform, lk.handle, w.kind, w.platform, w.handle)
		}
	}
	// The shape of a Mastodon address on a host nobody listed is a guess.
	if lk := classifyLink("https://social.example.org/@target"); !lk.guessed || lk.platform != "mastodon" || lk.handle != "target@social.example.org" {
		t.Errorf("an unlisted server gives %+v, want a guessed Mastodon account", lk)
	}
	if lk := classifyLink("https://mastodon.social/@target"); lk.guessed {
		t.Error("a listed server is recorded as a guess")
	}
	if lk := classifyLink("https://discord.gg/AbCd123"); !strings.Contains(lk.detail, "invitation") {
		t.Errorf("an invitation code reads as a user name: %+v", lk)
	}
}

// TestDeclaredReadmeCapsAreGaps: a README can link to anything any number of
// times. What the caps cut is said.
func TestDeclaredReadmeCapsAreGaps(t *testing.T) {
	var text strings.Builder
	for i := 0; i < declaredWebsiteCap+5; i++ {
		fmt.Fprintf(&text, "- https://site-%02d.example.com/\n", i)
	}
	for i := 0; i < declaredAccountCap+3; i++ {
		fmt.Fprintf(&text, "- https://twitter.com/friend%03d\n", i)
	}
	gh := declaredFake(t, declaredAnswers{readme: text.String()})
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	sites, accounts := 0, 0
	for _, p := range report.Presence {
		if p.Platform == "website" {
			sites++
		} else {
			accounts++
		}
	}
	if sites != declaredWebsiteCap || accounts != declaredAccountCap {
		t.Errorf("%d sites and %d accounts were listed, want %d and %d", sites, accounts, declaredWebsiteCap, declaredAccountCap)
	}
	// The first ones are kept, in the order the README has them.
	if _, ok := presenceBy(report)["website site-00.example.com"]; !ok {
		t.Error("the first site of the README is not among those kept")
	}
	if !hasGap(report, "declared", "links to 25 other sites and the first 20 are listed, so 5 are missing") {
		t.Errorf("the sites cut are not recorded: %v", gapsOf(report, "declared"))
	}
	if !hasGap(report, "declared", "3 link(s) past that were not listed") {
		t.Errorf("the accounts cut are not recorded: %v", gapsOf(report, "declared"))
	}
}

// TestDeclaredPrivateProfileRepositoryIsNotRead: a token that belongs to the
// account can read the README of its private repository of the same name,
// which is shown to nobody. It is not a profile README and is left unread.
func TestDeclaredPrivateProfileRepositoryIsNotRead(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.graphql(declaredOwnerMark).reply(http.StatusOK, declaredOwner(t, nil))
	gh.graphql(declaredSponsoringMark).reply(http.StatusOK, declaredSponsorships(t, false))
	gh.graphql(declaredFundingMark).reply(http.StatusOK, declaredFunding(t, 0, false, ""))
	gh.rest(declaredRepoPath).reply(http.StatusOK, `{"full_name":"target/target","private":true}`)
	sponsorTab(gh, "target", http.StatusOK, "")
	// No route for the README: asking for it fails the test.

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if !hasWithheld(report, "declared", "the repository named after the account is private") {
		t.Errorf("the private README was skipped without a word: %v", report.Warnings)
	}
	if len(gapsOf(report, "declared")) != 0 || len(report.Presence) != 0 {
		t.Errorf("gaps = %v, rows = %v", gapsOf(report, "declared"), report.Presence)
	}
}

func TestDeclaredProfileRepositoryChecks(t *testing.T) {
	t.Run("already in the report as public: no second look", func(t *testing.T) {
		gh := newFakeGitHub(t)
		sponsorTab(gh, "target", http.StatusOK, "")
		gh.graphql(declaredOwnerMark).reply(http.StatusOK, declaredOwner(t, nil))
		gh.graphql(declaredSponsoringMark).reply(http.StatusOK, declaredSponsorships(t, false))
		gh.graphql(declaredFundingMark).reply(http.StatusOK, declaredFunding(t, 0, false, ""))
		gh.rest(declaredReadmePath).reply(http.StatusOK, readmeRecord(t, "https://keybase.io/target"))
		task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
		task.SetRepos([]model.Repo{{FullName: "Target/target", Owner: "Target", Name: "target", Relation: "owned"}})
		if err := runCollector(task, Declared{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if _, ok := presenceBy(task.Report())["keybase target"]; !ok {
			t.Errorf("the README was not read: %v", task.Report().Warnings)
		}
	})
	t.Run("no such repository: no README, and no gap", func(t *testing.T) {
		gh := newFakeGitHub(t)
		sponsorTab(gh, "target", http.StatusOK, "")
		gh.graphql(declaredOwnerMark).reply(http.StatusOK, declaredOwner(t, nil))
		gh.graphql(declaredSponsoringMark).reply(http.StatusOK, declaredSponsorships(t, false))
		gh.graphql(declaredFundingMark).reply(http.StatusOK, declaredFunding(t, 0, false, ""))
		gh.rest(declaredRepoPath).reply(http.StatusNotFound, `{"message":"Not Found"}`)
		task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
		if err := runCollector(task, Declared{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		if w := warningsOf(task.Report(), "declared"); len(w) != 0 {
			t.Errorf("an account with no profile README is an answer, not a warning: %v", w)
		}
	})
	t.Run("the check failing or saying nothing leaves the README unread", func(t *testing.T) {
		for name, reply := range map[string]fakeReply{
			"server error": {Status: http.StatusInternalServerError, Body: `{"message":"Server Error"}`},
			"no flag":      {Status: http.StatusOK, Body: `{"full_name":"target/target"}`},
		} {
			gh := newFakeGitHub(t)
			sponsorTab(gh, "target", http.StatusOK, "")
			gh.graphql(declaredOwnerMark).reply(http.StatusOK, declaredOwner(t, nil))
			gh.graphql(declaredSponsoringMark).reply(http.StatusOK, declaredSponsorships(t, false))
			gh.graphql(declaredFundingMark).reply(http.StatusOK, declaredFunding(t, 0, false, ""))
			gh.rest(declaredRepoPath).replyFunc(func(fakeRequest) fakeReply { return reply })
			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			if err := runCollector(task, Declared{}); err != nil {
				t.Fatalf("%s: Collect: %v", name, err)
			}
			if !hasGap(task.Report(), "declared", "the profile README was not read") {
				t.Errorf("%s: gaps = %v", name, gapsOf(task.Report(), "declared"))
			}
		}
	})
}

// TestDeclaredReadmeFailuresAreGaps: a README that could not be read is not
// a README with no links.
func TestDeclaredReadmeFailuresAreGaps(t *testing.T) {
	cases := map[string]fakeReply{
		"server error":       {Status: http.StatusInternalServerError, Body: `{"message":"Server Error"}`},
		"too large to send":  {Status: http.StatusOK, Body: `{"content":"","encoding":"none","size":2400000}`},
		"not base64":         {Status: http.StatusOK, Body: `{"content":"<html>not found</html>","encoding":"base64","size":22}`},
		"html, not a record": {Status: http.StatusOK, Body: `<html><body>Unicorn</body></html>`},
		"wrong types":        {Status: http.StatusOK, Body: `{"content":["a","b"],"encoding":7}`},
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			sponsorTab(gh, "target", http.StatusOK, "")
			gh.rest(declaredReadmePath).replyFunc(func(fakeRequest) fakeReply { return reply })
			task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
			if err := runCollector(task, Declared{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if !hasGap(task.Report(), "declared", "the profile README could not be read") {
				t.Errorf("gaps = %v", gapsOf(task.Report(), "declared"))
			}
		})
	}
	t.Run("no README is an answer", func(t *testing.T) {
		gh := newFakeGitHub(t)
		sponsorTab(gh, "target", http.StatusOK, "")
		gh.rest(declaredReadmePath).reply(http.StatusNotFound, `{"message":"Not Found"}`)
		task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
		if err := runCollector(task, Declared{}); err != nil {
			t.Fatalf("Collect: %v", err)
		}
		report := task.Report()
		if n := len(gapsOf(report, "declared")); n != 1 || !hasGap(report, "declared", "GraphQL only") {
			t.Errorf("%d gaps, want only the one about having no token: %v", n, gapsOf(report, "declared"))
		}
		if s, ok := statOf(report, "Links the account declares"); !ok || s.Value != 0 {
			t.Errorf("counter = %+v (found %v), want a measured zero", s, ok)
		}
	})
}

// TestDeclaredRestatesWhatTheReportHolds: the profile's own links, the
// homepages of its repositories and its github.io site become rows in the
// same section, without a request.
func TestDeclaredRestatesWhatTheReportHolds(t *testing.T) {
	gh := newFakeGitHub(t)
	sponsorTab(gh, "target", http.StatusOK, "")
	gh.rest(declaredReadmePath).reply(http.StatusOK, readmeRecord(t, "Docs at https://docs.example.com/guide and [twitter](https://twitter.com/target)"))

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	task.SetProfile(model.Profile{Login: "target", Blog: "example.com/about", Twitter: "Target"})
	task.AddSocial(
		model.SocialAccount{Provider: "linkedin", URL: "https://www.linkedin.com/in/target-dev"},
		model.SocialAccount{Provider: "mastodon", URL: "https://social.example.org/@target"},
		model.SocialAccount{Provider: "generic", URL: "https://portfolio.example.net/"},
		model.SocialAccount{Provider: "generic", URL: "https://github.com/target"},
	)
	task.SetRepos([]model.Repo{
		{FullName: "target/app", Owner: "target", Name: "app", Relation: "owned", Homepage: "https://docs.example.com"},
		{FullName: "target/lib", Owner: "target", Name: "lib", Relation: "owned", Homepage: "lib.example.com"},
		{FullName: "target/tool", Owner: "target", Name: "tool", Relation: "owned", Homepage: "https://github.com/target/tool#readme"},
		{FullName: "target/Target.github.io", Owner: "target", Name: "Target.github.io", Relation: "owned"},
		{FullName: "target/forked", Owner: "target", Name: "forked", Relation: "owned", Fork: true, Homepage: "https://upstream.example.org"},
		{FullName: "a-friend/shared", Owner: "a-friend", Name: "shared", Relation: "collaborator", Homepage: "https://a-friend.example.org"},
		{FullName: "acme-corp/platform", Owner: "acme-corp", Name: "platform", Relation: "org", Homepage: "https://acme-corp.example.org"},
	})
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	got := presenceBy(report)
	want := map[string]string{
		"website example.com":                "profile",
		"twitter target":                     "profile, profile readme",
		"linkedin target-dev":                "profile",
		"mastodon target@social.example.org": "profile",
		"website portfolio.example.net":      "profile",
		"website docs.example.com":           "profile readme, homepage of target/app",
		"website lib.example.com":            "homepage of target/lib",
		"website target.github.io":           "repository target/target.github.io",
	}
	if keys := presenceKeys(report); len(keys) != len(want) {
		t.Errorf("rows = %v, want %d: not a fork's homepage, not another owner's, not a GitHub address", keys, len(want))
	}
	for key, via := range want {
		p, ok := got[key]
		if !ok {
			t.Errorf("no row for %q", key)
			continue
		}
		if !strings.EqualFold(p.Via, via) || p.Basis != model.BasisDeclared {
			t.Errorf("%s is recorded via %q as %q, want via %q", key, p.Via, p.Basis, via)
		}
	}
	// GitHub's own word for the service settles what the address only
	// suggested: stated, not guessed.
	if p := got["mastodon target@social.example.org"]; p.Prov.Confidence != model.Verified {
		t.Errorf("an account GitHub lists as Mastodon is recorded as %q", p.Prov.Confidence)
	}
	// The site follows from a repository's name. Nobody looked at it.
	if p := got["website target.github.io"]; p.Prov.Confidence != model.Inferred || !strings.Contains(p.Prov.Note, "may not be published") {
		t.Errorf("the github.io site is recorded as %q: %q", p.Prov.Confidence, p.Prov.Note)
	}
	if p := got["website example.com"]; p.URL != "https://example.com/about" {
		t.Errorf("the website field is recorded at %q", p.URL)
	}
	s, ok := statOf(report, "Links the account declares")
	if !ok || s.Value != len(want) {
		t.Errorf("counter = %+v (found %v), want %d", s, ok, len(want))
	}
	for _, part := range []string{"5 from the profile", "2 from the profile readme", "3 from repository homepages", "listed once"} {
		if !strings.Contains(s.Note, part) {
			t.Errorf("the counter's note %q does not say %q", s.Note, part)
		}
	}
	if n := len(gh.requests()); n != 2 {
		t.Errorf("%d requests were made to restate what the report already held, want the README and the sponsoring tab", n)
	}
}

func TestDeclaredHomepageCapIsAGap(t *testing.T) {
	gh := newFakeGitHub(t)
	sponsorTab(gh, "target", http.StatusOK, "")
	gh.rest(declaredReadmePath).reply(http.StatusNotFound, `{"message":"Not Found"}`)
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	var repos []model.Repo
	for i := 0; i < declaredHomepageCap+4; i++ {
		name := fmt.Sprintf("project-%02d", i)
		repos = append(repos, model.Repo{FullName: "target/" + name, Owner: "target", Name: name, Relation: "owned", Homepage: "https://" + name + ".example.com"})
	}
	task.SetRepos(repos)
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Presence) != declaredHomepageCap {
		t.Errorf("%d homepages were listed, want %d", len(report.Presence), declaredHomepageCap)
	}
	if !hasGap(report, "declared", "34 of the account's repositories name a homepage and the first 30 were read, so 4 homepage(s) are missing") {
		t.Errorf("the homepages cut are not recorded: %v", gapsOf(report, "declared"))
	}
}

// TestDeclaredCancelledKeepsWhatItHad: nothing is asked once the scan is
// cancelled, what the report already held is still restated, and no counter
// is published for a read that did not finish.
func TestDeclaredCancelledKeepsWhatItHad(t *testing.T) {
	gh := newFakeGitHub(t)
	sponsorTab(gh, "target", http.StatusOK, "")
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetProfile(model.Profile{Login: "target", Twitter: "target"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	task.Begin("declared")
	err := Declared{}.Collect(ctx, task)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Collect = %v, want the cancellation", err)
	}
	report := task.Report()
	if len(gh.requests()) != 0 {
		t.Errorf("%d request(s) were made after the scan was cancelled", len(gh.requests()))
	}
	if _, ok := presenceBy(report)["twitter target"]; !ok {
		t.Error("what was already known was thrown away")
	}
	if _, ok := statOf(report, "Links the account declares"); ok {
		t.Error("a counter was published for a read that was cut short")
	}
	if len(warningsOf(report, "declared")) != 0 {
		t.Errorf("a cancellation was reported as something else: %v", warningsOf(report, "declared"))
	}
}

func TestDeclaredStatus(t *testing.T) {
	cases := []struct{ message, code, emojiHTML, want string }{
		{"Shipping", ":dart:", "<div>&#127919;</div>", "\U0001F3AF Shipping"},
		// A custom emoji is an image: there is no character to show.
		{"On call", ":acme:", `<div><img class="emoji" alt=":acme:" src="https://example.com/acme.png"></div>`, ":acme: On call"},
		{"  Away  ", "", "", "Away"},
		{"", ":palm_tree:", "<div>&#127796;</div>", "\U0001F334"},
		{"", "", "", ""},
	}
	for _, c := range cases {
		if got := declaredStatus(c.message, c.code, c.emojiHTML); got != c.want {
			t.Errorf("declaredStatus(%q, %q, %q) = %q, want %q", c.message, c.code, c.emojiHTML, got, c.want)
		}
	}
}

// sponsorRows builds the sponsoring tab as GitHub serves it, measured on
// live pages: a table whose every row carries the date the sponsorship
// began, and a sidebar of unrelated accounts around it.
func sponsorRows(stated int, who ...[2]string) string {
	var b strings.Builder
	b.WriteString(`<html><body>`)
	// The sidebar: accounts that are not sponsorships, in the same markup
	// a row uses, minus the date. A reader that scans the page for links
	// instead of for rows picks these up.
	b.WriteString(`<div class="d-table table-fixed col-12"><a data-hovercard-url="/users/a-bystander/hovercard" href="/a-bystander">a-bystander</a></div>`)
	fmt.Fprintf(&b, `<p><span>target</span> is sponsoring <strong>%d</strong> organizations and maintainers and has sponsored <strong>7</strong> in the past</p>`, stated)
	for _, w := range who {
		fmt.Fprintf(&b, `<div class="d-table table-fixed col-12 width-full">`+
			`<a data-hovercard-url="/%s/%s/hovercard" href="/%s"><span class="f4 Link--primary">A Name</span></a>`+
			`<div><span class="color-fg-muted text-small"> Sponsoring since May 9, 2024 </span></div></div>`, w[0], w[1], w[1])
	}
	b.WriteString(`</body></html>`)
	return b.String()
}

// TestDeclaredSponsorshipsComeFromThePublicPage: the page is public by
// construction, so it carries no private sponsorship and needs no scope and
// no token. It is read before GraphQL, which needs read:user for the same
// answer.
func TestDeclaredSponsorshipsComeFromThePublicPage(t *testing.T) {
	gh := declaredFake(t, declaredAnswers{
		sponsorPageStatus: http.StatusOK,
		sponsorPage:       sponsorRows(3, [2]string{"users", "a-friend"}, [2]string{"orgs", "acme-corp"}, [2]string{"users", "a-friend"}),
	})
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if report.Extras == nil {
		t.Fatal("no extras were recorded")
	}
	// The duplicate is one account; the sidebar is not a sponsorship.
	if got, want := report.Extras.Sponsoring, []string{"a-friend", "acme-corp"}; !reflect.DeepEqual(got, want) {
		t.Errorf("sponsoring = %v, want %v", got, want)
	}
	if report.Extras.SponsoringTotal != 2 {
		t.Errorf("total = %d, want 2", report.Extras.SponsoringTotal)
	}
	// The page answered, so GraphQL was never asked the same question.
	for _, r := range gh.requests() {
		if strings.Contains(r.GraphQL, declaredSponsoringMark) {
			t.Errorf("the sponsorship query was sent although the page had answered")
		}
	}
}

// TestDeclaredSponsorshipPageCountIsChecked: the page states the number
// above the list. If the rows read do not come to it, the page has changed
// shape and the list must not pass for the whole of it.
func TestDeclaredSponsorshipPageCountIsChecked(t *testing.T) {
	gh := declaredFake(t, declaredAnswers{
		sponsorPageStatus: http.StatusOK,
		sponsorPage:       sponsorRows(9, [2]string{"users", "a-friend"}),
	})
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !hasGap(task.Report(), "declared", "the page says this account sponsors 9, and 1 could be read") {
		t.Errorf("a list shorter than the page's own count is not reported: %v", gapsOf(task.Report(), "declared"))
	}
}

// TestDeclaredSponsorshipPageWithNobody: an account that sponsors nobody is
// served the same page without rows. That is an answer, not a failure, and
// GraphQL must not be asked to confirm it.
func TestDeclaredSponsorshipPageWithNobody(t *testing.T) {
	gh := declaredFake(t, declaredAnswers{
		sponsorPageStatus: http.StatusOK,
		sponsorPage:       `<html><body><p>target has no sponsorships</p></body></html>`,
	})
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if report.Extras != nil && len(report.Extras.Sponsoring) != 0 {
		t.Errorf("sponsoring = %v, want none", report.Extras.Sponsoring)
	}
	for _, w := range report.Warnings {
		if strings.Contains(w.Message, "sponsors") && w.Kind == model.KindGap {
			t.Errorf("an empty page is recorded as a gap: %s", w.Message)
		}
	}
	for _, r := range gh.requests() {
		if strings.Contains(r.GraphQL, declaredSponsoringMark) {
			t.Errorf("GraphQL was asked to confirm an answer the page had given")
		}
	}
}

// TestDeclaredSponsorshipPageWithNoToken: the whole point of reading the
// page is that a scan with no credential can read it.
func TestDeclaredSponsorshipPageWithNoToken(t *testing.T) {
	gh := declaredFake(t, declaredAnswers{
		sponsorPageStatus: http.StatusOK,
		sponsorPage:       sponsorRows(1, [2]string{"users", "a-friend"}),
	})
	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if report.Extras == nil || !reflect.DeepEqual(report.Extras.Sponsoring, []string{"a-friend"}) {
		t.Fatalf("sponsoring with no token = %+v", report.Extras)
	}
}

// TestDeclaredSponsorshipPageRefusesARowThatIsNotOne: a login GitHub could
// not have issued is not taken off the page, whatever the markup says.
func TestDeclaredSponsorshipPageRefusesARowThatIsNotOne(t *testing.T) {
	page := `<html><body><p>is sponsoring <strong>0</strong> organizations</p>` +
		`<div class="d-table table-fixed"><a data-hovercard-url="/users/../../etc/hovercard"></a><span>Sponsoring since May 9, 2024</span></div>` +
		`<div class="d-table table-fixed"><a data-hovercard-url="/users/-bad-/hovercard"></a><span>Sponsoring since May 9, 2024</span></div>` +
		`<div class="d-table table-fixed"><a data-hovercard-url="/users/a b/hovercard"></a><span>Sponsoring since May 9, 2024</span></div>` +
		`<div class="d-table table-fixed"><span>Sponsoring since May 9, 2024</span></div>` +
		`</body></html>`
	gh := declaredFake(t, declaredAnswers{sponsorPageStatus: http.StatusOK, sponsorPage: page})
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Declared{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if r := task.Report(); r.Extras != nil && len(r.Extras.Sponsoring) != 0 {
		t.Errorf("sponsoring = %v, want none of it", r.Extras.Sponsoring)
	}
}
