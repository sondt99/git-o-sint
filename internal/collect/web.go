package collect

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/outside"
)

// Web reads what the open web holds about the account: the copies of its
// profile page the Wayback Machine kept over the years, and the Hacker News
// stories that link to it or to its repositories.
//
// Both are other people's records of the account, which is what makes them
// worth reading: a display name the account has since changed is still on the
// page as it was archived. Both are asked by name, so each service learns
// which account is being looked up, and a scan can be told not to ask.
//
// The two parts are independent. One failing is one gap and the other runs.
type Web struct{}

// Name implements Collector.
func (Web) Name() string { return "web" }

const (
	webArchiveSource = "web.archive.org cdx"
	webStorySource   = "hn.algolia.com search"

	// webArchiveBudget is all the time the archive part may take. The Wayback
	// Machine is slow and uneven: measured on 2026-12-11, one archived page
	// took between 3 and 9 seconds to arrive. Without a budget five pages
	// could hold a scan for most of a minute, for the least certain part of
	// the report.
	webArchiveBudget = 25 * time.Second
	// webArchiveLimit is how many captures are asked for, one a year. GitHub
	// opened in 2008, so the list is nowhere near it.
	webArchiveLimit = 40
	// webPageMax bounds an archived page once unpacked. A profile page is
	// about 200 kB (measured).
	webPageMax = 8 << 20
	// webStoryPage is how many stories one search request returns.
	webStoryPage = 100
)

// webArchiveContext bounds the archive part. It is a variable so that a test
// can end the budget at a moment of its choosing and not by waiting for it.
var webArchiveContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, webArchiveBudget)
}

// Collect implements Collector.
func (w Web) Collect(ctx context.Context, t *Task) error {
	if t.outsideOff(w.Name(), "what the open web holds about this account") {
		return nil
	}
	w.archive(ctx, t)
	if err := ctx.Err(); err != nil {
		return err
	}
	w.stories(ctx, t)
	return ctx.Err()
}

// archive lists the archived copies of the profile page, one a year, and
// opens a few of them to read the display name the page carried then.
func (w Web) archive(ctx context.Context, t *Task) {
	actx, cancel := webArchiveContext(ctx)
	defer cancel()

	t.Say(w.Name(), "asking the Wayback Machine for archived copies of the profile")
	// The filter is applied before the collapse (measured): a year whose
	// first capture was a redirect still gives its first real page.
	list := "https://web.archive.org/cdx/search/cdx?url=" + url.QueryEscape("github.com/"+t.Target) +
		"&output=json&fl=timestamp,statuscode&filter=statuscode:200&collapse=timestamp:4&limit=" + strconv.Itoa(webArchiveLimit)
	var (
		body []byte
		rows [][]string
		// With no time left nothing is asked. A real connection would refuse
		// a spent context anyway, and this does not leave it to the transport.
		err = actx.Err()
	)
	if err == nil {
		body, err = t.Outside.Get(actx, list)
	}
	// A page nobody archived is answered with an empty list (measured), and
	// an empty answer is read the same way. Anything else that is not a list
	// is a failure: a missing endpoint must not pass for an account with no
	// history.
	if err == nil && len(bytes.TrimSpace(body)) > 0 {
		if jerr := json.Unmarshal(body, &rows); jerr != nil {
			err = fmt.Errorf("web.archive.org answered something that is not the expected list: %w", jerr)
		}
	}
	if errors.Is(err, outside.ErrNotFound) {
		err = errors.New("web.archive.org has nothing at the address its list is served from")
	}
	if err != nil {
		if ctx.Err() == nil {
			t.Warn(w.Name(), "the Wayback Machine's list of archived copies of the profile could not be read (%s), so none listed here does not mean none exists",
				webWhy(actx, err))
		}
		return
	}

	shots, stamps, junk := webCaptures(rows, t.Target)
	var created time.Time
	if p := t.SnapshotProfile(); p != nil {
		created = p.CreatedAt
	}

	// Which copies are opened, and what each one said.
	var (
		opened  = make([]bool, len(shots))
		names   = make([]string, len(shots))
		picks   = webPick(len(shots), t.Opts.ArchiveSnapshots)
		failed  = make(map[string]int)
		reasons []string
	)
	fail := func(why string, n int) {
		if _, known := failed[why]; !known {
			reasons = append(reasons, why)
		}
		failed[why] += n
	}
	for n, i := range picks {
		if ctx.Err() != nil {
			break
		}
		if actx.Err() != nil {
			fail(webWhy(actx, nil), len(picks)-n)
			break
		}
		t.Say(w.Name(), "reading the profile as archived in %d", shots[i].At.Year())
		page, err := t.Outside.Get(actx, shots[i].URL)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			if actx.Err() != nil {
				fail(webWhy(actx, nil), len(picks)-n)
				break
			}
			fail(webFailure(err), 1)
			continue
		}
		name, err := webReadCapture(page, t.Target, stamps[i])
		if err != nil {
			fail(err.Error(), 1)
			continue
		}
		opened[i], names[i] = true, name
	}

	var (
		openedCount int
		ownOpened   int
		older       int
		seen        = make(map[string]bool)
		ownNames    []string
	)
	for i := range shots {
		s := &shots[i]
		note := "listed by the Wayback Machine. The page itself was not opened"
		if opened[i] {
			openedCount++
			s.Name = names[i]
			note = "the archived page was opened and its title gives no display name"
			if s.Name != "" {
				note = "the display name is read from the title of the archived page"
			}
		}
		switch {
		case created.IsZero():
			// Without the date there is no telling whose page it was.
			s.Prov = Prov(webArchiveSource, model.Inferred, note+
				". The account's creation date was not read, so this copy could not be checked against it: it may show somebody who held the name earlier")
		case s.At.Before(created):
			// A name is handed on when its holder gives it up. A page
			// archived before this account existed is that earlier holder's.
			older++
			s.Prov = Prov(webArchiveSource, model.Inferred, note+
				". Archived before this account was created on "+created.Format("2006-01-02")+
				": somebody else held the name then, and what the page shows is about them")
		default:
			s.Prov = Prov(webArchiveSource, model.Verified, note)
			if opened[i] {
				ownOpened++
				if s.Name != "" && !seen[s.Name] {
					seen[s.Name] = true
					ownNames = append(ownNames, fmt.Sprintf("%s (first seen %d)", s.Name, s.At.Year()))
				}
			}
		}
	}
	if len(shots) > 0 {
		t.SetSnapshots(shots)
	}
	if ctx.Err() != nil {
		return
	}

	// Everything that keeps this part from being whole goes into one gap:
	// the pages that were not opened, and what was wrong with the list.
	var unread, listed, said []string
	if unpicked := len(shots) - len(picks); unpicked > 0 {
		unread = append(unread, fmt.Sprintf("%d left unopened by the limit of %d a scan", unpicked, max(t.Opts.ArchiveSnapshots, 0)))
	}
	for _, why := range reasons {
		unread = append(unread, fmt.Sprintf("%d not read: %s", failed[why], why))
	}
	if len(unread) > 0 {
		said = append(said, fmt.Sprintf("the profile page was opened in %d of %d archived copies, so what the others showed is not known (%s)",
			openedCount, len(shots), strings.Join(unread, "; ")))
	}
	if junk > 0 {
		listed = append(listed, fmt.Sprintf("%d row(s) of the list were not copies of the profile page and were dropped", junk))
	}
	if len(shots) >= webArchiveLimit {
		listed = append(listed, fmt.Sprintf("it was cut at %d copies and may hold more", webArchiveLimit))
	}
	if len(listed) > 0 {
		said = append(said, "the Wayback Machine's list of archived copies may be short: "+strings.Join(listed, "; "))
	}
	if len(said) > 0 {
		t.Warn(w.Name(), "%s", strings.Join(said, ". Also, "))
	}

	t.AddStats(model.Stat{
		Label: "Archived copies of the profile",
		Value: len(shots),
		Note:  fmt.Sprintf("one a year at most, as the Wayback Machine lists them. %d were opened", openedCount),
	})
	// Counted only when a page of the account's own was opened: with none,
	// zero names would be a number nobody measured.
	if ownOpened > 0 {
		t.AddStats(model.Stat{
			Label: "Names the archived profile showed",
			Value: len(ownNames),
			Note:  fmt.Sprintf("distinct display names in the title of %d archived copies taken after the account was created", ownOpened),
		})
	}
	if len(ownNames) > 1 {
		t.Note(w.Name(), "the archived profile showed %d display names over the years: %s", len(ownNames), strings.Join(ownNames, ", "))
	}
	if older > 0 {
		t.Note(w.Name(), "%d archived copy/copies are older than the account, which was created on %s. Somebody else held the name then: "+
			"those copies are marked as leads, and no name on them is counted as this account's", older, created.Format("2006-01-02"))
	}
}

// webWhy words a failure of the archive part. When the budget is what ended
// it, that is the reason, whatever error the request came back with.
func webWhy(actx context.Context, err error) string {
	if actx.Err() != nil {
		return fmt.Sprintf("the %d seconds given to the Wayback Machine ran out", int(webArchiveBudget/time.Second))
	}
	return webFailure(err)
}

// webFailure words why one archived page could not be fetched.
func webFailure(err error) string {
	switch {
	case errors.Is(err, outside.ErrNotFound):
		return "the Wayback Machine did not have the copy it listed"
	case errors.Is(err, context.DeadlineExceeded):
		return "the Wayback Machine did not answer in time"
	}
	return err.Error()
}

var webStamp = regexp.MustCompile(`^\d{14}$`)

// webCaptures turns the rows of the list into snapshots, oldest first. stamps
// holds the Wayback Machine's own timestamp of each, which is its key. junk
// counts rows that are not a capture of a page: the header is expected and is
// not one of them.
func webCaptures(rows [][]string, login string) (shots []model.Snapshot, stamps []string, junk int) {
	type capture struct {
		at    time.Time
		stamp string
	}
	var (
		found []capture
		seen  = make(map[string]bool)
	)
	for _, row := range rows {
		if len(row) > 0 && row[0] == "timestamp" {
			continue
		}
		if len(row) == 0 || !webStamp.MatchString(row[0]) || (len(row) > 1 && row[1] != "200") {
			junk++
			continue
		}
		at, err := time.Parse("20060102150405", row[0])
		if err != nil {
			junk++
			continue
		}
		if seen[row[0]] {
			continue
		}
		seen[row[0]] = true
		found = append(found, capture{at.UTC(), row[0]})
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].at.Before(found[j].at) })
	for _, c := range found {
		// Not the raw capture (the "id_" form), though it is smaller: the
		// Wayback Machine sometimes answers a request for one capture with a
		// redirect to another (measured: a page of 2013 answered with the one
		// of 2014), and the raw bytes do not say which capture they are. The
		// page as the Wayback Machine presents it does.
		shots = append(shots, model.Snapshot{
			At:  c.at,
			URL: "https://web.archive.org/web/" + c.stamp + "/https://github.com/" + url.PathEscape(login),
		})
		stamps = append(stamps, c.stamp)
	}
	return shots, stamps, junk
}

// webPick chooses which of n captures to open when only k may be: the newest
// and the oldest, and the rest spread evenly between them. It returns them in
// the order they are to be read, the two ends first, so that a budget that
// runs out has been spent on the copies that say the most.
func webPick(n, k int) []int {
	if n <= 0 || k <= 0 {
		return nil
	}
	if k > n {
		k = n
	}
	if k == 1 {
		return []int{n - 1}
	}
	picks := append(make([]int, 0, k), n-1, 0)
	for i := 1; i < k-1; i++ {
		// Rounded to the nearest. k is at most n, so the steps are at least
		// one apart and no copy is picked twice.
		picks = append(picks, (i*(n-1)+(k-1)/2)/(k-1))
	}
	return picks
}

var (
	// webMarker is the line the Wayback Machine writes at the top of every
	// page it presents: the address that was archived and the timestamp of
	// the capture. Measured on captures from 2008 to 2026, the address in
	// three spellings: with http, with https, and with ":80" after the host.
	webMarker = regexp.MustCompile(`__wm\.wombat\("([^"]*)","(\d{14})"`)
	// webFooter is the comment it writes at the bottom, the older of the two
	// markers and the one to fall back on.
	webFooter = regexp.MustCompile(`FILE ARCHIVED ON (\d{2}:\d{2}:\d{2} [A-Z][a-z]{2} \d{1,2}, \d{4})`)
	webTitle  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
)

// webReadCapture reads the display name out of one archived profile page. It
// first makes sure the page is the capture that was asked for: a name read
// from another year's page and filed under this one would put the name in a
// year it was never seen in, and across the day the account was created it
// would hand one person's name to another.
func webReadCapture(body []byte, login, stamp string) (name string, err error) {
	page, err := webInflate(body)
	if err != nil {
		return "", err
	}
	got, err := webCaptureStamp(page, login)
	if err != nil {
		return "", err
	}
	if got != stamp {
		return "", errors.New("the Wayback Machine answered with a different capture than the one asked for")
	}
	return webTitleName(page, login), nil
}

// webInflate unpacks a page that arrived compressed. The Wayback Machine
// serves some captures with the compression they were stored in and says so
// in a header (measured). The HTTP client undoes that on its own, and this is
// for the capture whose header does not say.
func webInflate(body []byte) ([]byte, error) {
	if len(body) < 2 || body[0] != 0x1f || body[1] != 0x8b {
		return body, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("the page came compressed and could not be unpacked")
	}
	defer zr.Close()
	page, err := io.ReadAll(io.LimitReader(zr, webPageMax+1))
	if err != nil {
		return nil, errors.New("the page came compressed and could not be unpacked")
	}
	if len(page) > webPageMax {
		return nil, errors.New("the page is larger than a profile page can be")
	}
	return page, nil
}

// webCaptureStamp returns the timestamp of the capture a page says it is.
func webCaptureStamp(page []byte, login string) (string, error) {
	if m := webMarker.FindSubmatch(page); m != nil {
		// The marker stands before anything of the archived page, so the
		// first one is the Wayback Machine's own and not text from a profile.
		u, err := url.Parse(string(m[1]))
		host := ""
		if err == nil {
			host = strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
		}
		if host != "github.com" || !strings.EqualFold(strings.Trim(u.Path, "/"), login) {
			return "", errors.New("the page is a capture of another address")
		}
		return string(m[2]), nil
	}
	if m := webFooter.FindSubmatch(page); m != nil {
		at, err := time.Parse("15:04:05 Jan 2, 2006", string(m[1]))
		if err == nil {
			return at.Format("20060102150405"), nil
		}
	}
	return "", errors.New("the page does not say which capture it is")
}

// webTitleName takes the display name out of the title of a profile page.
//
// Measured on captures from 2008 to 2026, the title has been:
//
//	GitHub &mdash; Git 'R' Done           2008, no name at all
//	login's Profile - GitHub              2009 to 2011, no display name
//	login (Display Name) · GitHub         2013 onwards
//	login · GitHub                        the same years, for an account with no name set
//
// The form with a hyphen before "GitHub" and a name in brackets is accepted
// too. A title in any other form gives no name, which is an answer and not a
// failure. The login has to be the account's own: on a page that turned out
// to be about another account, the name in the brackets is that account's.
func webTitleName(page []byte, login string) string {
	m := webTitle.FindSubmatch(page)
	if m == nil {
		return ""
	}
	title := strings.Join(strings.Fields(html.UnescapeString(string(m[1]))), " ")
	rest, ok := strings.CutSuffix(title, " · GitHub")
	if !ok {
		rest, ok = strings.CutSuffix(title, " - GitHub")
	}
	if !ok {
		return ""
	}
	who, name, found := strings.Cut(rest, " (")
	if !found || !strings.EqualFold(who, login) || !strings.HasSuffix(name, ")") {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(name, ")"))
}

// webHit is one story of the Hacker News search. The two counts are pointers
// because a story can have neither yet.
type webHit struct {
	Title      string `json:"title"`
	URL        string `json:"url"`
	Author     string `json:"author"`
	Points     *int   `json:"points"`
	Comments   *int   `json:"num_comments"`
	CreatedAt  string `json:"created_at"`
	CreatedAtI int64  `json:"created_at_i"`
	ObjectID   string `json:"objectID"`
}

var webStoryID = regexp.MustCompile(`^\d{1,12}$`)

// stories reads the Hacker News stories whose link is the account's profile,
// one of its repositories or gists, or its github.io site.
func (w Web) stories(ctx context.Context, t *Task) {
	t.Say(w.Name(), "searching Hacker News for stories that link to the account")
	search := "https://hn.algolia.com/api/v1/search?query=" + url.QueryEscape("github.com/"+t.Target) +
		"&restrictSearchableAttributes=url&tags=story&hitsPerPage=" + strconv.Itoa(webStoryPage)
	var res struct {
		Hits   []json.RawMessage `json:"hits"`
		NbHits int               `json:"nbHits"`
	}
	if err := t.Outside.GetJSON(ctx, search, &res); err != nil {
		if ctx.Err() != nil {
			return
		}
		// A search that finds nothing still answers, with an empty list
		// (measured). So "not found" here is the endpoint, not the account.
		why := err.Error()
		if errors.Is(err, outside.ErrNotFound) {
			why = "hn.algolia.com answered with nothing where the search should be"
		}
		t.Warn(w.Name(), "Hacker News could not be searched for stories linking to the account (%s), so none listed here does not mean none exists", why)
		return
	}

	var (
		kept      []model.WebMention
		seen      = make(map[string]bool)
		malformed int
	)
	for _, raw := range res.Hits {
		var h webHit
		if err := json.Unmarshal(raw, &h); err != nil || !webStoryID.MatchString(h.ObjectID) {
			malformed++
			continue
		}
		// The search matches words (measured: a story about a site whose
		// address merely contains the account's name comes back too), so
		// each link is read and has to point at the account itself.
		what, ok := webStoryTarget(h.URL, t.Target)
		if !ok || seen[h.ObjectID] {
			continue
		}
		seen[h.ObjectID] = true
		at, err := time.Parse(time.RFC3339, h.CreatedAt)
		if err != nil && h.CreatedAtI > 0 {
			at = time.Unix(h.CreatedAtI, 0)
		}
		m := model.WebMention{
			Site:      "hackernews",
			Title:     strings.Join(strings.Fields(h.Title), " "),
			URL:       "https://news.ycombinator.com/item?id=" + h.ObjectID,
			Link:      h.URL,
			Author:    h.Author,
			CreatedAt: at.UTC(),
			Prov: Prov(webStorySource, model.Verified, "the story links to "+what+
				". A story about a repository is about the project, and anybody can post one: it does not say the account posted it or knows of it"),
		}
		if h.Points != nil {
			m.Points = *h.Points
		}
		if h.Comments != nil {
			m.Comments = *h.Comments
		}
		kept = append(kept, m)
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].CreatedAt.After(kept[j].CreatedAt) })
	if len(kept) > 0 {
		t.SetWebMentions(kept)
	}

	if res.NbHits > len(res.Hits) {
		t.Warn(w.Name(), "the Hacker News search matched %d stories and %d were read, so a story linking to the account may be among the rest", res.NbHits, len(res.Hits))
	}
	if malformed > 0 {
		t.Warn(w.Name(), "%d of the stories Hacker News returned were not in a shape that could be read and were dropped", malformed)
	}
	t.AddStats(model.Stat{
		Label: "Hacker News stories linking here",
		Value: len(kept),
		Note: fmt.Sprintf("of %d the search returned. It matches words, so a story is kept only when its link is the account's profile, "+
			"one of its repositories or gists, or its github.io site", len(res.Hits)),
	})
}

// webStoryTarget reports whether a story's link points at the account, and at
// what. The first part of the path has to be the account's name and nothing
// more: a name that merely starts the same is another account.
func webStoryTarget(raw, login string) (what string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if host == strings.ToLower(login)+".github.io" {
		return "the account's github.io site", true
	}
	if host != "github.com" && host != "gist.github.com" {
		return "", false
	}
	var seg []string
	for _, part := range strings.Split(u.Path, "/") {
		if part != "" {
			seg = append(seg, part)
		}
	}
	if len(seg) == 0 || !strings.EqualFold(seg[0], login) {
		return "", false
	}
	switch {
	case host == "gist.github.com":
		return "a gist of the account", true
	case len(seg) == 1:
		return "the account's profile page", true
	}
	return "a repository of the account", true
}
