package collect

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/limiter"
	"github.com/sondt99/gosint/internal/model"
)

// Advisories collects the security advisories the target is credited on,
// together with the repository each advisory affects.
//
// Both obvious routes are dead ends, measured live on 2026-12-11:
//
//   - GraphQL SecurityAdvisory has no credits field at all (introspection
//     confirmed), so credit cannot be queried there.
//   - REST GET /advisories?credit=<user> silently ignores the credit filter
//     and returns 100 unrelated advisories, which is worse than an error
//     because it looks like a successful answer.
//
// The only working route is the github.com advisory search page, which does
// honour "credit:<user>", followed by GET /advisories/{ghsa_id} for the
// structured record. That makes this the one HTML scraping surface in the
// tool, so it carries a control assertion: see advScrapeIDs.
type Advisories struct{}

// Name identifies this collector in warnings and progress output.
func (Advisories) Name() string { return "advisories" }

const (
	// advMaxPages bounds the HTML walk. The search page paginates, and a
	// runaway loop here would hammer github.com rather than the API.
	advMaxPages = 20
	// advSource is the provenance source for the structured records.
	advSource = "advisories/{ghsa_id}"
	// advSearchSource is the provenance source for the credit discovery step.
	advSearchSource = "github.com/advisories?query=credit"
)

// advGHSA matches a GHSA identifier anywhere in the page markup. The ids are
// the only stable thing on that page: class names and DOM shape are not.
var advGHSA = regexp.MustCompile(`(?i)GHSA-[0-9a-z]{4}-[0-9a-z]{4}-[0-9a-z]{4}`)

// advRecord is the GET /advisories/{ghsa_id} payload. Only mapped fields are
// declared.
type advRecord struct {
	GHSAID   string `json:"ghsa_id"`
	CVEID    string `json:"cve_id"`
	Summary  string `json:"summary"`
	Severity string `json:"severity"`
	CVSS     *struct {
		Score        *float64 `json:"score"`
		VectorString string   `json:"vector_string"`
	} `json:"cvss"`
	CWEs []struct {
		CWEID string `json:"cwe_id"`
	} `json:"cwes"`
	SourceCodeLocation string     `json:"source_code_location"`
	HTMLURL            string     `json:"html_url"`
	PublishedAt        time.Time  `json:"published_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	WithdrawnAt        *time.Time `json:"withdrawn_at"`
	Credits            []struct {
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		Type string `json:"type"`
	} `json:"credits"`
}

// Collect discovers credited advisories and fetches each structured record.
func (a Advisories) Collect(ctx context.Context, t *Task) error {
	login := t.Target

	t.Say(a.Name(), "searching advisory credits for %s", login)
	ids, cut, err := advScrapeIDs(ctx, t, "credit:"+login, advMaxPages)
	if err != nil {
		return err
	}
	if cut {
		t.Warn(a.Name(), "the credit search was stopped at its cap of %d pages while new advisories were still arriving, so the list of %d is short", advMaxPages, len(ids))
	}

	if len(ids) == 0 {
		// CONTROL ASSERTION. Zero ids has two completely different causes: the
		// target really has no credits, or GitHub changed the page and the
		// parser is now blind. Those must never look alike, so probe a page
		// that is guaranteed to be non empty.
		// One page is enough to prove the parser still finds ids. This used
		// to walk the whole unfiltered index, 20 pages of it, which cost
		// every account with no advisories about 18 seconds for nothing.
		control, _, cerr := advScrapeIDs(ctx, t, "", 1)
		if cerr != nil {
			return fmt.Errorf("advisories: credit search returned nothing and the control fetch failed, so the result cannot be trusted: %w", cerr)
		}
		if len(control) == 0 {
			// The unfiltered advisory index is never empty. If no GHSA id can
			// be found there either, the scraper is broken, not the target.
			return fmt.Errorf("advisories: HTML parser is broken: the unfiltered /advisories page yielded zero GHSA ids, so the advisory HTML parser needs updating (GitHub changed the page)")
		}
		// The parser works, so this is a real answer about this target.
		t.Note(a.Name(), "no advisory credits found for %s (parser verified against the unfiltered advisory index, which returned %d ids)", login, len(control))
		return nil
	}

	t.Say(a.Name(), "found %d credited advisory id(s)", len(ids))

	var out []model.Advisory
	// listed holds advisories known only from the credit search. The search
	// costs no API quota, each full record costs one core call, and an
	// anonymous run has 60 of those per hour in total. So when the detail
	// budget runs out the ids are still reported, marked inferred, because
	// "86 advisories credit this account" is the headline fact and must not
	// be lost to a rate limit.
	var listed []model.Advisory
	listOnly := func(id, why string) {
		listed = append(listed, model.Advisory{
			GHSAID: id,
			URL:    "https://github.com/advisories/" + id,
			Prov:   Prov("github.com/advisories?query=credit:"+login, model.Inferred, why),
		})
	}
	dropped := 0
	budgetGone := false
	// unread counts the records that were asked for and did not come back,
	// with the last reason given.
	unread, unreadWhy := 0, ""
	for i, id := range ids {
		if budgetGone {
			listOnly(id, "listed by the credit search; the full record was not fetched because the request budget ran out")
			continue
		}
		if limit := t.Opts.AdvisoryDetailCap; limit > 0 && i >= limit {
			listOnly(id, "listed by the credit search; the full record was not fetched to stay inside the request budget")
			continue
		}
		var rec advRecord
		if err := t.Client.GetJSON(ctx, "/advisories/"+url.PathEscape(id), &rec); err != nil {
			if ctx.Err() != nil {
				return err
			}
			if errors.Is(err, limiter.ErrExhausted) {
				budgetGone = true
				listOnly(id, "listed by the credit search; the full record was not fetched because the request budget ran out")
				continue
			}
			// Still credited, by the search that found it. Dropping it here
			// made the count of credits depend on which records happened to
			// load: two found and both failing read as "credited on 0".
			listOnly(id, "listed by the credit search; its full record could not be fetched")
			unread, unreadWhy = unread+1, err.Error()
			continue
		}
		adv, credited := advToModel(rec, id, login)
		if !credited {
			// Defensive: the HTML search is a text search, so a loose match
			// could surface an advisory the target is not actually on.
			dropped++
			t.Note(a.Name(), "dropped %s: the structured credits do not include %s, so the HTML search matched it loosely", id, login)
			continue
		}
		out = append(out, adv)
	}

	if unread > 0 {
		t.Warn(a.Name(), "%d advisory record(s) could not be fetched (%s), so they are listed by id only, without severity, repository or credit role", unread, unreadWhy)
	}
	if skipped := len(listed) - unread; skipped > 0 {
		t.Warn(a.Name(), "%d of %d credited advisories are listed by id only: the credit search found them, but their full records (severity, affected repository, credit role) were not fetched. Run with a token to read them all", skipped, len(listed)+len(out))
	}
	if len(out) > 0 {
		t.AddAdvisories(out...)
	}
	if len(listed) > 0 {
		t.AddAdvisories(listed...)
	}
	withRepo := 0
	for _, adv := range out {
		if adv.Repository != "" {
			withRepo++
		}
	}
	note := "credited via the advisory HTML credit search"
	if dropped > 0 {
		note += ", " + strconv.Itoa(dropped) + " loose match(es) dropped"
	}
	if len(listed) > 0 {
		note += ", " + strconv.Itoa(len(out)) + " confirmed against structured credits and " + strconv.Itoa(len(listed)) + " listed by id only"
	}
	t.AddStats(
		model.Stat{Label: "Advisories credited", Value: len(out) + len(listed), Note: note},
		model.Stat{Label: "Advisories with affected repo", Value: withRepo, Note: "source_code_location was populated"},
	)
	return nil
}

// advScrapeIDs walks the github.com advisory search pages for one query and
// returns the deduplicated, sorted GHSA ids it saw. An empty query fetches the
// unfiltered index, which is how the control assertion probes the parser.
//
// The walk stops as soon as a page contributes no NEW id, which covers both
// the end of the result set and a page that silently repeats the first one.
//
// cut reports that the walk ended at maxPages with its last page still
// bringing new ids, which is the search having more to give than was read.
func advScrapeIDs(ctx context.Context, t *Task, query string, maxPages int) (ids []string, cut bool, err error) {
	seen := make(map[string]struct{})
	for page := 1; page <= maxPages; page++ {
		v := url.Values{}
		if query != "" {
			v.Set("query", query)
		}
		if page > 1 {
			v.Set("page", strconv.Itoa(page))
		}
		body, err := t.Client.GetHTML(ctx, "/advisories", v)
		if err != nil {
			if page == 1 {
				return nil, false, fmt.Errorf("advisories: advisory search page fetch failed: %w", err)
			}
			// A later page failing still leaves the earlier pages usable.
			t.Warn(Advisories{}.Name(), "advisory search page %d failed (%v), so the credit list may be short", page, err)
			break
		}
		fresh := 0
		for _, m := range advGHSA.FindAllString(string(body), -1) {
			id := advNormaliseID(m)
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			fresh++
		}
		if fresh == 0 {
			break
		}
		cut = page == maxPages
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, cut, nil
}

// advNormaliseID puts an id into GitHub's canonical casing, so the same
// advisory found in a link and in body text dedupes to one entry.
func advNormaliseID(raw string) string {
	return "GHSA-" + strings.ToLower(strings.TrimPrefix(strings.ToUpper(raw), "GHSA-"))
}

// advToModel maps one advisory record and reports whether the target really
// appears in its credits. The role they were credited under lands in
// Advisory.TargetRole.
func advToModel(rec advRecord, fallbackID, login string) (model.Advisory, bool) {
	id := rec.GHSAID
	if id == "" {
		id = fallbackID
	}

	credits := make([]model.AdvisoryCredit, 0, len(rec.Credits))
	role := ""
	credited := false
	for _, c := range rec.Credits {
		credits = append(credits, model.AdvisoryCredit{Login: c.User.Login, Type: c.Type})
		if strings.EqualFold(c.User.Login, login) {
			credited = true
			role = c.Type
		}
	}
	if len(credits) == 0 {
		credits = nil
	}

	cwes := make([]string, 0, len(rec.CWEs))
	for _, c := range rec.CWEs {
		if c.CWEID != "" {
			cwes = append(cwes, c.CWEID)
		}
	}
	if len(cwes) == 0 {
		cwes = nil
	}

	var score float64
	var vector string
	if rec.CVSS != nil {
		if rec.CVSS.Score != nil {
			score = *rec.CVSS.Score
		}
		vector = rec.CVSS.VectorString
	}

	note := "credit discovered via " + advSearchSource
	if role != "" {
		note += ", credited as " + role
	}

	return model.Advisory{
		GHSAID:      id,
		CVEID:       rec.CVEID,
		Summary:     rec.Summary,
		Severity:    rec.Severity,
		CVSSScore:   score,
		CVSSVector:  vector,
		CWEs:        cwes,
		Repository:  rec.SourceCodeLocation,
		URL:         rec.HTMLURL,
		PublishedAt: rec.PublishedAt,
		UpdatedAt:   rec.UpdatedAt,
		WithdrawnAt: rec.WithdrawnAt,
		Credits:     credits,
		TargetRole:  role,
		// The record itself is stated by the API, so Verified. The discovery
		// step was HTML, but every field below was then confirmed against the
		// structured endpoint, including the credit itself.
		Prov: Prov(advSource, model.Verified, note),
	}, credited
}
