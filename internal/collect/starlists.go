package collect

import (
	"bytes"
	"context"
	"errors"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
)

// The named lists an account sorts its stars into.
//
// A star says the account looked at a repository. A list says what it took
// the repository for, in the account's own words: tools it uses, things to
// read, a field it follows.
//
// They are read from the stars tab of the profile, which shows them to a
// visitor who is not signed in. Measured: the REST API answers 404 for
// /users/{login}/lists, and GraphQL has them (user.lists, each with an
// isPrivate flag) for a caller with a token only. The page needs no token,
// and being fetched without one it cannot hold a list the account keeps
// private: the client sends its token to the API host and nowhere else.
//
// Measured on 2026-12-12, signed out, on fifteen well known accounts:
//   - https://github.com/{login}?tab=stars answers 200. An account with
//     lists has a heading "Lists (N)" and, for each list, a link to
//     /stars/{login}/lists/{slug} that holds the name in a heading, the
//     description in a span when there is one, and "N repositories".
//   - A list with nothing in it shows no count, and its own page shows no
//     repository either.
//   - An account with no lists has none of that, and the rest of the page is
//     the same. Every one of the fifteen carried the frame the starred
//     repositories sit in, the account with no star at all included. So that
//     frame is what tells "no lists" from "not the page this reads".
//   - The same address answers 404 for an organization, which has no stars.
//   - The page of one list adds the repositories in it and nothing more
//     about the list. The report keeps a list's name, description and count,
//     and all three are on the tab, so no second request is made per list.
//
// The page is not an API and changes without notice. Every way it can stop
// being what this reads is a gap that names this parser, never an empty
// answer: "it has no lists" must not be what a broken reader says.

const (
	starListSource = "github.com/{login}?tab=stars"
	// starListParser is how a gap names the code that has to be updated when
	// GitHub changes the page.
	starListParser = "the star lists parser (starlists.go)"
	// starListFrame is the element the starred repositories are listed in.
	starListFrame = "user-starred-repos"

	// A name and a description are the account's own text. GitHub bounds
	// them, and these only keep a page that is not GitHub's from filling the
	// report.
	starListNameMax = 200
	starListTextMax = 500
)

var (
	// starListLink is one list as the tab links it: the link and all it holds.
	starListLink = regexp.MustCompile(`(?is)<a\b[^>]*?\bhref=["'](?:https://github\.com)?/stars/([^"'/?#\s]+)/lists/([^"'/?#\s]+)/?["'][^>]*>(.*?)</a>`)
	// starListAny is a list's address wherever and however the page writes
	// it: in a link, in some other attribute, or in the JSON a page carries
	// for its own script, where every slash has a backslash before it. It is
	// what says the page holds lists at all, whether or not the markup
	// around them is still what starListLink expects.
	starListAny     = regexp.MustCompile(`(?i)\\?/stars\\?/([A-Za-z0-9-]+)\\?/lists\\?/([^"'/?#\s<>&\\]+)`)
	starListHeading = regexp.MustCompile(`(?is)<h[1-6]\b[^>]*>(.*?)</h[1-6]>`)
	starListSpan    = regexp.MustCompile(`(?is)<span\b[^>]*>(.*?)</span>`)
	starListTag     = regexp.MustCompile(`(?s)<[^>]*>`)
	// starListCount is a piece of text that is a count and nothing else. A
	// description may well say "my 5 repositories", and that is not one.
	starListCount = regexp.MustCompile(`(?i)^([0-9][0-9,]*) repositor(?:y|ies)$`)
	// starListTotal is the number the page itself gives above the lists.
	starListTotal = regexp.MustCompile(`(?is)>\s*Lists\s*<span\b[^>]*>\s*\(\s*([0-9][0-9,]*)\s*\)\s*</span>`)
	// starListSlug is what a list's name in its address may look like.
	starListSlug = regexp.MustCompile(`^[A-Za-z0-9%][A-Za-z0-9%._~-]{0,199}$`)
)

// starListPage is what the stars tab said about the account's lists.
type starListPage struct {
	lists []model.StarList
	// stated is how many lists the page says the account has, and -1 when it
	// does not say.
	stated int
	// linked is how many different lists of the account the page links,
	// whether or not they could be read.
	linked int
	// uncounted is how many lists carry a repository count in a form this
	// does not read.
	uncounted int
	// known is set when the page is recognisably a stars tab.
	known bool
}

// parseStarLists reads the lists out of a stars tab, in the order the page
// gives them. A link to a list of another account is not one of this
// account's, however alike the two names are.
func parseStarLists(body []byte, login string) starListPage {
	text := string(body)
	page := starListPage{stated: -1, known: bytes.Contains(body, []byte(starListFrame))}
	if m := starListTotal.FindStringSubmatch(text); m != nil {
		if n, err := strconv.Atoi(strings.ReplaceAll(m[1], ",", "")); err == nil {
			page.stated = n
		}
	}

	linked := make(map[string]bool)
	for _, m := range starListAny.FindAllStringSubmatch(text, -1) {
		if strings.EqualFold(m[1], login) {
			linked[strings.ToLower(strings.TrimSuffix(m[2], "/"))] = true
		}
	}
	page.linked = len(linked)

	read := make(map[string]bool)
	for _, m := range starListLink.FindAllStringSubmatch(text, -1) {
		owner, slug, inner := m[1], m[2], m[3]
		if !strings.EqualFold(owner, login) || !plainLogin(owner) || !starListSlug.MatchString(slug) || read[strings.ToLower(slug)] {
			continue
		}
		heading := starListHeading.FindStringSubmatchIndex(inner)
		if heading == nil {
			continue
		}
		name := starListText(inner[heading[2]:heading[3]], starListNameMax)
		if name == "" {
			continue
		}
		read[strings.ToLower(slug)] = true
		list := model.StarList{
			Name: name, Slug: slug, URL: "https://github.com/stars/" + owner + "/lists/" + slug,
			Prov: Prov(starListSource, model.Verified, "a list the account's stars tab shows to a visitor who is not signed in, under the name and the description the account gave it"),
		}

		// After the name come the description, when the list has one, and
		// the count, when the list holds anything.
		rest := inner[heading[1]:]
		if span := starListSpan.FindStringSubmatchIndex(rest); span != nil {
			if said := starListText(rest[span[2]:span[3]], starListTextMax); !starListCount.MatchString(said) {
				list.Description = said
				rest = rest[:span[0]] + " " + rest[span[1]:]
			}
		}
		counted, mentioned := false, false
		for _, piece := range starListTag.Split(rest, -1) {
			piece = starListText(piece, starListTextMax)
			if c := starListCount.FindStringSubmatch(piece); c != nil {
				if n, err := strconv.Atoi(strings.ReplaceAll(c[1], ",", "")); err == nil {
					list.Repos, counted = n, true
				}
			} else if strings.Contains(strings.ToLower(piece), "repositor") {
				mentioned = true
			}
		}
		if mentioned && !counted {
			page.uncounted++
		}
		page.lists = append(page.lists, list)
	}
	return page
}

// starListText turns a piece of the page into plain text of a bounded
// length: the markup taken off, the entities read, the space folded.
func starListText(raw string, limit int) string {
	text := html.UnescapeString(starListTag.ReplaceAllString(raw, " "))
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit]) + "..."
	}
	return text
}

// lists reads the lists the account sorts its stars into and writes them to
// the report. It never fails the collector: whatever goes wrong is a gap.
func (s Stars) lists(ctx context.Context, t *Task) {
	if !t.Opts.StarLists {
		t.Warn(s.Name(), "the lists this account sorts its stars into were not read in this scan")
		return
	}
	if ctx.Err() != nil {
		return
	}
	// Only a user has stars. Measured: the stars tab of an organization
	// answers 404, so there is nothing to ask and nothing to report.
	if p := t.SnapshotProfile(); p != nil && strings.EqualFold(p.Type, "Organization") {
		return
	}

	t.Say(s.Name(), "reading the lists the stars are sorted into")
	body, err := t.Client.GetHTML(ctx, "/"+url.PathEscape(t.Target), url.Values{"tab": {"stars"}})
	switch {
	case err != nil && ctx.Err() != nil:
		return
	case errors.Is(err, ghclient.ErrNotFound):
		// No stars tab under this name. Measured: that is the answer for an
		// organization, and for a name no account has. Either way there is
		// no list for the public to see.
		return
	case err != nil:
		t.Warn(s.Name(), "the lists this account sorts its stars into could not be read (%v), so none being listed here means nothing", err)
		return
	}

	page := parseStarLists(body, t.Target)
	read := len(page.lists)
	switch {
	case page.linked == 0 && page.stated < 0 && !page.known:
		t.Warn(s.Name(), "the stars tab came back as a page %s does not recognise: it holds no list and not the frame the starred repositories sit in. GitHub changed the page or asked for a sign in, so whether the account has lists is unknown", starListParser)
		return
	case read == 0 && (page.linked > 0 || page.stated > 0):
		t.Warn(s.Name(), "the stars tab shows the account has %d named list(s), and %s could read none of them: GitHub changed the markup of the page and the parser needs updating", max(page.linked, page.stated), starListParser)
		return
	case read < page.linked:
		t.Warn(s.Name(), "the stars tab links %d named list(s) and %s could read %d of them, so %d are missing: GitHub changed the markup of the page and the parser needs updating", page.linked, starListParser, read, page.linked-read)
	case page.stated >= 0 && page.stated != read:
		t.Warn(s.Name(), "the stars tab says the account has %d list(s) and %s read %d from it, so the list is incomplete or the page has changed shape", page.stated, starListParser, read)
	}
	if page.uncounted > 0 {
		t.Warn(s.Name(), "the number of repositories in %d list(s) is written in a form %s does not read, so it is missing from them", page.uncounted, starListParser)
	}

	// An account with no lists is an answer, and replaces whatever an earlier
	// scan stored.
	t.SetStarLists(page.lists)
	t.AddStats(model.Stat{Label: "Star lists", Value: read,
		Note: "named lists the account sorts its stars into, as its stars tab shows them to a visitor who is not signed in"})
}
