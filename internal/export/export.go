// Package export renders a finished report. Every format reads the same typed
// records, so no format can quietly disagree with another.
package export

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// JSON writes the whole report as indented JSON.
func JSON(w io.Writer, r *model.Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// NDJSON writes one JSON object per line, each tagged with its record kind so
// the stream can be split by type downstream.
func NDJSON(w io.Writer, r *model.Report) error {
	enc := json.NewEncoder(w)
	emit := func(kind string, v any) error {
		return enc.Encode(map[string]any{"kind": kind, "target": r.Target, "record": v})
	}
	if r.Profile != nil {
		if err := emit("profile", r.Profile); err != nil {
			return err
		}
	}
	for _, v := range r.Orgs {
		if err := emit("org", v); err != nil {
			return err
		}
	}
	for _, v := range r.Repos {
		if err := emit("repo", v); err != nil {
			return err
		}
	}
	for _, v := range r.Contribs {
		if err := emit("contrib_year", v); err != nil {
			return err
		}
	}
	for _, v := range r.RepoContribs {
		if err := emit("repo_contrib", v); err != nil {
			return err
		}
	}
	for _, v := range r.Commits {
		if err := emit("commit", v); err != nil {
			return err
		}
	}
	for _, v := range r.PRs {
		if err := emit("pull_request", v); err != nil {
			return err
		}
	}
	for _, v := range r.Releases {
		if err := emit("release", v); err != nil {
			return err
		}
	}
	for _, v := range r.Advisories {
		if err := emit("advisory", v); err != nil {
			return err
		}
	}
	for _, v := range r.Emails {
		if err := emit("email", v); err != nil {
			return err
		}
	}
	for _, v := range r.Keys {
		if err := emit("key", v); err != nil {
			return err
		}
	}
	for _, v := range r.Identities {
		if err := emit("identity", v); err != nil {
			return err
		}
	}
	for _, v := range r.Gists {
		if err := emit("gist", v); err != nil {
			return err
		}
	}
	for _, v := range r.Warnings {
		if err := emit("warning", v); err != nil {
			return err
		}
	}
	return nil
}

// CSVSection names a flattenable part of the report.
type CSVSection string

const (
	SectionRepos      CSVSection = "repos"
	SectionCommits    CSVSection = "commits"
	SectionPRs        CSVSection = "prs"
	SectionAdvisories CSVSection = "advisories"
	SectionEmails     CSVSection = "emails"
	SectionContribs   CSVSection = "contribs"
	SectionOrgs       CSVSection = "orgs"
	SectionRelations  CSVSection = "relations"
	SectionStarred    CSVSection = "starred"
	SectionActivity   CSVSection = "activity"
	SectionReleases   CSVSection = "releases"
	SectionIdentities CSVSection = "identities"
	SectionKeys       CSVSection = "keys"
	SectionWarnings   CSVSection = "warnings"
	SectionMentions   CSVSection = "mentions"
	SectionDiscussion CSVSection = "discussions"
)

// csvTable is one section laid out as a table: its column names, and the
// rows a report yields for it.
type csvTable struct {
	section CSVSection
	header  []string
	rows    func(r *model.Report) [][]string
}

// csvTables is every section that can be written as CSV, in the order they
// are offered. Adding a section is adding an entry here: the list of known
// sections, the command line help and the check on a requested name are all
// read from it.
var csvTables = []csvTable{
	{SectionRepos,
		[]string{"full_name", "relation", "fork", "archived", "stars", "forks", "language", "license", "created_at", "pushed_at", "confidence"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Repos {
				out = append(out, []string{v.FullName, v.Relation, b(v.Fork), b(v.Archived), itoa(v.Stars), itoa(v.Forks), v.Language, v.License, d(v.CreatedAt), d(v.PushedAt), string(v.Prov.Confidence)})
			}
			return out
		}},
	{SectionCommits,
		[]string{"sha", "repo", "authored_at", "author_name", "author_email", "gpg_verified", "co_authors", "subject"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Commits {
				out = append(out, []string{v.SHA, v.Repo, d(v.AuthoredAt), v.AuthorName, v.AuthorEmail, verdict(v.Verified), strconv.Itoa(len(v.CoAuthors)), subject(v.Message)})
			}
			return out
		}},
	{SectionPRs,
		[]string{"repo", "number", "state", "merged", "created_at", "title", "url"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.PRs {
				out = append(out, []string{v.Repo, itoa(v.Number), v.State, b(v.Merged), d(v.CreatedAt), v.Title, v.URL})
			}
			return out
		}},
	{SectionAdvisories,
		[]string{"ghsa_id", "cve_id", "severity", "cvss", "repository", "target_role", "published_at", "summary"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Advisories {
				out = append(out, []string{v.GHSAID, v.CVEID, v.Severity, fmt.Sprintf("%.1f", v.CVSSScore), v.Repository, v.TargetRole, d(v.PublishedAt), v.Summary})
			}
			return out
		}},
	{SectionEmails,
		[]string{"address", "count", "github_noreply", "github_user_id", "names", "sources", "first_seen", "last_seen"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Emails {
				kinds := make([]string, 0, len(v.Sources))
				for _, s := range v.Sources {
					kinds = append(kinds, s.Kind)
				}
				out = append(out, []string{v.Address, itoa(v.Count), b(v.NoReply), strconv.FormatInt(v.UserID, 10), strings.Join(v.Names, "|"), strings.Join(uniq(kinds), "|"), dp(v.FirstAt), dp(v.LastAt)})
			}
			return out
		}},
	{SectionContribs,
		[]string{"year", "commits", "prs", "reviews", "issues", "private_contributions", "saturated"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Contribs {
				out = append(out, []string{itoa(v.Year), itoa(v.Commits), itoa(v.PRs), itoa(v.Reviews), itoa(v.Issues), itoa(v.PrivateContributions), b(v.Saturated)})
			}
			return out
		}},
	{SectionOrgs,
		[]string{"login", "name", "membership", "repo_count", "confidence", "note"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Orgs {
				out = append(out, []string{v.Login, v.Name, v.Membership, itoa(v.RepoCount), string(v.Prov.Confidence), v.Prov.Note})
			}
			return out
		}},
	{SectionRelations,
		[]string{"rank", "login", "name", "score", "normalized", "strength", "mutual_follow", "co_author", "co_contributor", "pr_into_their_repo", "reviewed_their_pr", "commented_on_their_thread", "shared_org", "named_target_in_their_thread", "starred_their_repos", "target_starred_their_repos", "shared_repos", "confidence"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Relations {
				sig := map[string]int{}
				for _, s := range v.Signals {
					sig[s.Kind] = s.Count
				}
				out = append(out, []string{
					itoa(v.Rank), v.Login, v.Name, fmt.Sprintf("%.1f", v.Score), fmt.Sprintf("%.1f", v.Normalized),
					v.Strength(), b(v.Mutual), itoa(sig["co_author"]), itoa(sig["co_contributor"]),
					itoa(sig["pr_into_their_repo"]), itoa(sig["reviewed_their_pr"]), itoa(sig["commented_on_their_thread"]),
					itoa(sig["shared_org"]), itoa(sig["named_target_in_their_thread"]), itoa(sig["starred_their_repos"]), itoa(sig["target_starred_their_repos"]),
					strings.Join(v.SharedRepos, "|"), string(v.Prov.Confidence),
				})
			}
			return out
		}},
	{SectionStarred,
		[]string{"repo", "owner", "starred_at", "language", "stars"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Starred {
				out = append(out, []string{v.Repo, v.Owner, d(v.StarredAt), v.Language, itoa(v.Stars)})
			}
			return out
		}},
	{SectionActivity,
		[]string{"at", "kind", "repo", "detail"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Activity {
				out = append(out, []string{v.At.UTC().Format(time.RFC3339), v.Kind, v.Repo, v.Detail})
			}
			return out
		}},
	{SectionReleases,
		[]string{"repo", "tag", "name", "author", "draft", "prerelease", "target", "published_at", "url"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Releases {
				out = append(out, []string{v.Repo, v.TagName, v.Name, v.AuthorLogin, b(v.Draft), b(v.Prerelease), v.TargetCommitish, d(v.PublishedAt), v.URL})
			}
			return out
		}},
	{SectionIdentities,
		// "matched_by" is how the account was tied to the target and "via"
		// is the value that matched. Confidence is a column of its own
		// because nearly every row here is a lead and must not be read as a
		// second account the target is known to own.
		[]string{"login", "name", "matched_by", "via", "github_user_id", "confidence", "note"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Identities {
				id := ""
				if v.UserID != 0 {
					id = strconv.FormatInt(v.UserID, 10)
				}
				out = append(out, []string{v.Login, v.Name, v.Pivot, v.Via, id, string(v.Prov.Confidence), v.Prov.Note})
			}
			return out
		}},
	{SectionKeys,
		// The key material itself is left out: it is long, it is in the JSON
		// export, and the fingerprint is what a key is searched for by.
		[]string{"kind", "id", "algorithm", "bit_length", "fingerprint", "emails", "created_at"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Keys {
				id, bits := "", ""
				if v.ID != 0 {
					id = strconv.FormatInt(v.ID, 10)
				}
				if v.BitLength != 0 {
					bits = itoa(v.BitLength)
				}
				out = append(out, []string{v.Kind, id, v.Algorithm, bits, v.Fingerprint, strings.Join(v.Emails, "|"), dp(v.CreatedAt)})
			}
			return out
		}},
	{SectionMentions,
		// "opened_by" is who opened the thread, which is not always who
		// wrote the mention: a search result does not say.
		[]string{"kind", "repo", "number", "title", "opened_by", "state", "comments", "created_at", "updated_at", "confidence", "excerpt", "url"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Mentions {
				out = append(out, []string{v.Kind, v.Repo, itoa(v.Number), v.Title, v.Author, v.State, itoa(v.Comments), d(v.CreatedAt), d(v.UpdatedAt), string(v.Prov.Confidence), v.Excerpt, v.URL})
			}
			return out
		}},
	{SectionDiscussion,
		[]string{"role", "repo", "number", "title", "opened_by", "comments", "created_at", "updated_at", "url"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Discussions {
				out = append(out, []string{v.Role, v.Repo, itoa(v.Number), v.Title, v.Author, itoa(v.Comments), d(v.CreatedAt), d(v.UpdatedAt), v.URL})
			}
			return out
		}},
	{SectionWarnings,
		// One row per remark, with its kind, so a batch of scans can be
		// filtered down to the gaps in a spreadsheet.
		[]string{"kind", "collector", "message", "at"},
		func(r *model.Report) (out [][]string) {
			for _, g := range r.GroupedWarnings() {
				for _, v := range g.Warnings {
					at := ""
					if !v.At.IsZero() {
						at = v.At.UTC().Format(time.RFC3339)
					}
					out = append(out, []string{string(g.Kind), v.Collector, v.Message, at})
				}
			}
			return out
		}},
}

// Sections lists every CSV section available, in the order they are offered.
func Sections() []CSVSection {
	out := make([]CSVSection, 0, len(csvTables))
	for _, t := range csvTables {
		out = append(out, t.section)
	}
	return out
}

// CSV writes one section as comma separated values. CSV is deliberately per
// section: a report is not a single flat table and pretending otherwise loses
// data.
//
// The header row is written even when the section is empty, so a file with
// only a header means "this section held nothing" and an unknown section is
// the only case that writes nothing at all.
func CSV(w io.Writer, r *model.Report, section CSVSection) error {
	for _, t := range csvTables {
		if t.section != section {
			continue
		}
		cw := safeCSV{csv.NewWriter(w)}
		if err := cw.Write(t.header); err != nil {
			return err
		}
		for _, row := range t.rows(r) {
			if err := cw.Write(row); err != nil {
				return err
			}
		}
		cw.Flush()
		return cw.Error()
	}
	return fmt.Errorf("export: unknown csv section %q", section)
}

// safeCSV defuses spreadsheet formula injection.
//
// Almost every text field in a report is chosen by the account being scanned:
// its bio, its repository names, its commit subjects. A spreadsheet treats a
// cell that begins with =, +, - or @ as a formula, so a target could plant
// one and have it run on the analyst's machine the moment the export is
// opened. Such cells are prefixed with an apostrophe, which spreadsheets read
// as "this is text".
type safeCSV struct{ w *csv.Writer }

func (s safeCSV) Write(record []string) error {
	for i, cell := range record {
		record[i] = csvCell(cell)
	}
	return s.w.Write(record)
}

func (s safeCSV) Flush()       { s.w.Flush() }
func (s safeCSV) Error() error { return s.w.Error() }

func csvCell(v string) string {
	if v == "" {
		return v
	}
	switch v[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + v
	}
	return v
}

// Markdown renders a human readable report. Inferred records are marked
// inline, because the whole point is that a guess must never read like a fact.
func Markdown(w io.Writer, r *model.Report) error {
	p := func(format string, args ...any) { fmt.Fprintf(w, format+"\n", args...) }

	p("# gosint report: %s", escape(r.Target))
	p("")
	p("Scanned %s, finished in %s.", r.StartedAt.Format(time.RFC3339), r.FinishedAt.Sub(r.StartedAt).Round(time.Second))
	p("")

	if pr := r.Profile; pr != nil {
		p("## Profile")
		p("")
		p("| Field | Value |")
		p("|---|---|")
		row := func(k, v string) {
			if strings.TrimSpace(v) != "" {
				p("| %s | %s |", k, escape(v))
			}
		}
		row("Login", pr.Login)
		row("Account ID", strconv.FormatInt(pr.ID, 10))
		row("Name", pr.Name)
		row("Company", pr.Company)
		row("Location", pr.Location)
		row("Blog", pr.Blog)
		row("Public email", pr.Email)
		row("Bio", pr.Bio)
		row("Joined", d(pr.CreatedAt))
		row("Followers", itoa(pr.Followers))
		p("")
	}

	if len(r.Stats) > 0 {
		p("## Summary")
		p("")
		p("| Metric | Value | Note |")
		p("|---|---:|---|")
		for _, s := range r.Stats {
			// A counter can carry a word as well as a number, such as a
			// language or a time zone, and the row means nothing without it.
			label := escape(s.Label)
			if s.Text != "" {
				label += " " + escape(s.Text)
			}
			p("| %s | %d | %s |", label, s.Value, escape(s.Note))
		}
		p("")
	}

	if len(r.Advisories) > 0 {
		p("## Security advisories credited")
		p("")
		p("| GHSA | CVE | Severity | Repository | Role |")
		p("|---|---|---|---|---|")
		for _, a := range r.Advisories {
			id := escape(a.GHSAID)
			if strings.HasPrefix(a.URL, "https://github.com/advisories/") && !strings.ContainsAny(a.URL, " ()<>\"") {
				id = "[" + id + "](" + a.URL + ")"
			}
			p("| %s | %s | %s | %s | %s |", id, dash(escape(a.CVEID)), dash(escape(a.Severity)), dash(escape(trimRepo(a.Repository))), dash(escape(a.TargetRole)))
		}
		p("")
	}

	if len(r.Orgs) > 0 {
		p("## Organizations")
		p("")
		p("| Org | Membership | Repos | Confidence |")
		p("|---|---|---:|---|")
		for _, o := range r.Orgs {
			mark := string(o.Prov.Confidence)
			if o.Prov.Confidence == model.Inferred {
				mark = "**inferred**"
			}
			p("| %s | %s | %d | %s |", escape(o.Login), escape(o.Membership), o.RepoCount, mark)
		}
		p("")
		p("Inferred membership means the target commits into that organization without publicly listing it. Treat it as a lead, not a fact.")
		p("")
	}

	if len(r.Emails) > 0 {
		p("## Email addresses")
		p("")
		p("| Address | Sightings | Sources | First seen | Last seen |")
		p("|---|---:|---|---|---|")
		for _, e := range r.Emails {
			kinds := make([]string, 0, len(e.Sources))
			for _, s := range e.Sources {
				kinds = append(kinds, s.Kind)
			}
			p("| %s | %d | %s | %s | %s |", codeSpan(e.Address), e.Count, escape(strings.Join(uniq(kinds), ", ")), dp(e.FirstAt), dp(e.LastAt))
		}
		p("")
	}

	if len(r.Identities) > 0 {
		p("## Candidate alternate accounts")
		p("")
		p("| Login | Pivot | Via | Confidence |")
		p("|---|---|---|---|")
		for _, i := range r.Identities {
			p("| %s | %s | %s | %s |", escape(i.Login), escape(i.Pivot), escape(i.Via), string(i.Prov.Confidence))
		}
		p("")
	}

	if len(r.Relations) > 0 {
		p("## Relationship ranking")
		p("")
		p("Score is a weighted sum of measured interactions, not a measurement of a real relationship. Every raw count is kept so the number can be recomputed or disputed. Weights: co-author 12, following each other 10, pull request into their repository 6, review of their pull request 6, shared repository 5, shared organization 4, one way follow 3, comment on their thread 2, star in either direction 1.")
		p("")
		p("| # | Account | Score | Strength | Co-author | Shared repos | PRs in | Reviews | Threads | Shared orgs | Stars from | Stars to | Follow |")
		p("|---:|---|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|---|")
		for i, v := range r.Relations {
			if i >= 40 {
				p("")
				p("%d more ranked accounts omitted. Use the JSON or CSV export for the full list.", len(r.Relations)-40)
				break
			}
			sig := map[string]int{}
			for _, s := range v.Signals {
				sig[s.Kind] = s.Count
			}
			follow := ""
			switch {
			case v.Mutual:
				follow = "mutual"
			case v.Follows:
				follow = "target follows"
			case v.FollowedBy:
				follow = "follows target"
			}
			account := escape(v.Login)
			if v.Name != "" {
				account = escape(v.Name) + " (" + account + ")"
			}
			p("| %d | %s | %.0f | %s | %d | %d | %d | %d | %d | %d | %d | %d | %s |",
				v.Rank, account, v.Score, v.Strength(), sig["co_author"], sig["co_contributor"],
				sig["pr_into_their_repo"], sig["reviewed_their_pr"], sig["commented_on_their_thread"],
				sig["shared_org"], sig["starred_their_repos"], sig["target_starred_their_repos"], follow)
		}
		p("")
	}

	if len(r.Mentions) > 0 {
		p("## Named by others (%d threads)", len(r.Mentions))
		p("")
		p("Public threads, opened by someone else, in which this account is named. The thread is what is listed: a search result does not say where in it the account is named or by whom, so \"opened by\" is not always who wrote the mention. A discussion is found by its text, and is marked inferred unless the passage that matched addresses the account by name.")
		p("")
		const shown = 40
		for i, m := range r.Mentions {
			if i == shown {
				p("- and %d more, all of them in the JSON and CSV output", len(r.Mentions)-shown)
				break
			}
			kind := strings.ReplaceAll(m.Kind, "_", " ")
			line := fmt.Sprintf("- %s %s#%d, opened by %s, %s: %s", kind, escape(m.Repo), m.Number, escape(m.Author), d(m.UpdatedAt), escape(m.Title))
			if m.Prov.Confidence == model.Inferred {
				line += " _(inferred: a text match)_"
			}
			p("%s", line)
			if m.Excerpt != "" {
				p("  - \"%s\"", escape(m.Excerpt))
			}
		}
		p("")
	}

	if len(r.Discussions) > 0 {
		opened := 0
		for _, v := range r.Discussions {
			if v.Role == "opened" {
				opened++
			}
		}
		p("## Discussions (%d opened, %d commented in)", opened, len(r.Discussions)-opened)
		p("")
		const shown = 40
		for i, v := range r.Discussions {
			if i == shown {
				p("- and %d more, all of them in the JSON and CSV output", len(r.Discussions)-shown)
				break
			}
			if v.Role == "opened" {
				p("- opened %s#%d, %s: %s", escape(v.Repo), v.Number, d(v.UpdatedAt), escape(v.Title))
			} else {
				p("- commented in %s#%d, opened by %s, %s: %s", escape(v.Repo), v.Number, escape(v.Author), d(v.UpdatedAt), escape(v.Title))
			}
		}
		p("")
	}

	if len(r.Activity) > 0 {
		first, last := r.Activity[len(r.Activity)-1].At, r.Activity[0].At
		p("## Recent public activity")
		p("")
		p("A window, not a history: %d events from %s to %s. GitHub keeps only the newest few hundred.", len(r.Activity), d(first), d(last))
		p("")
		kinds := map[string]int{}
		var order []string
		for _, a := range r.Activity {
			if _, seen := kinds[a.Kind]; !seen {
				order = append(order, a.Kind)
			}
			kinds[a.Kind]++
		}
		sort.SliceStable(order, func(i, j int) bool { return kinds[order[i]] > kinds[order[j]] })
		p("| What | Count |")
		p("|---|---:|")
		for _, k := range order {
			p("| %s | %d |", escape(k), kinds[k])
		}
		p("")
	}

	if len(r.Starred) > 0 {
		p("## Starred (newest 20 of %d read)", len(r.Starred))
		p("")
		p("| Repository | Starred on | Language |")
		p("|---|---|---|")
		for i, s := range r.Starred {
			if i >= 20 {
				break
			}
			p("| %s | %s | %s |", escape(s.Repo), d(s.StarredAt), dash(escape(s.Language)))
		}
		p("")
	}

	if len(r.Contribs) > 0 {
		p("## Contributions by year")
		p("")
		p("| Year | Commits | PRs | Reviews | Private (count only) |")
		p("|---:|---:|---:|---:|---:|")
		total := 0
		for _, c := range r.Contribs {
			p("| %d | %d | %d | %d | %d |", c.Year, c.Commits, c.PRs, c.Reviews, c.PrivateContributions)
			total += c.PrivateContributions
		}
		p("")
		if total > 0 {
			p("%d private contributions are visible as a count only. GitHub never exposes which repositories they belong to.", total)
			p("")
		}
	}

	if len(r.Repos) > 0 {
		p("## Repositories (top 40 by stars)")
		p("")
		p("| Repository | Relation | Stars | Language | Last push |")
		p("|---|---|---:|---|---|")
		rs := append([]model.Repo(nil), r.Repos...)
		sort.Slice(rs, func(i, j int) bool { return rs[i].Stars > rs[j].Stars })
		for i, v := range rs {
			if i >= 40 {
				p("")
				p("%d more repositories omitted from this table. Use the JSON or CSV export for the full list.", len(rs)-40)
				break
			}
			p("| %s | %s | %d | %s | %s |", escape(v.FullName), escape(v.Relation), v.Stars, dash(escape(v.Language)), d(v.PushedAt))
		}
		p("")
	}

	// Three kinds of remark, kept apart because they ask different things of
	// the reader. Only the first means a section above may be missing data.
	if groups := r.GroupedWarnings(); len(groups) > 0 {
		p("## Gaps and notes")
		p("")
		for _, g := range groups {
			p("### %s (%d)", g.Title, len(g.Warnings))
			p("")
			p("%s", g.Meaning)
			p("")
			for _, w := range g.Warnings {
				p("- `%s`: %s", w.Collector, escape(w.Message))
			}
			p("")
		}
	}

	p("---")
	p("")
	p("Generated by gosint. Public data only. Keep use authorized.")
	return nil
}

func b(v bool) string { return strconv.FormatBool(v) }

// verdict writes a yes or no that may not have been measured. Unknown is an
// empty cell, not "false": a spreadsheet filter on false should find the
// commits GitHub looked at and found unsigned, and no others.
func verdict(v *bool) string {
	if v == nil {
		return ""
	}
	return strconv.FormatBool(*v)
}
func itoa(v int) string { return strconv.Itoa(v) }

func d(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02")
}

func dp(t *time.Time) string {
	if t == nil {
		return ""
	}
	return d(*t)
}

func dash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func trimRepo(u string) string {
	return strings.TrimPrefix(strings.TrimPrefix(u, "https://github.com/"), "http://github.com/")
}

func subject(msg string) string {
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	return strings.TrimSpace(msg)
}

// mdEscaper neutralises Markdown in text the scanned account controls.
//
// A report is usually opened in a Markdown previewer. Without this, a target
// could put an image reference in its bio or a repository description and
// have the analyst's machine fetch it on preview, which reveals the analyst's
// address and the fact that they are being looked at. Angle brackets become
// entities so raw HTML cannot be smuggled through either.
var mdEscaper = strings.NewReplacer(
	"\\", "\\\\",
	"`", "\\`",
	"*", "\\*",
	"_", "\\_",
	"[", "\\[",
	"]", "\\]",
	"(", "\\(",
	")", "\\)",
	"!", "\\!",
	"#", "\\#",
	"|", "\\|",
	"<", "&lt;",
	">", "&gt;",
	"\r", " ",
	"\n", " ",
)

func escape(s string) string { return mdEscaper.Replace(s) }

// codeSpan sets untrusted text as inline code. A backtick inside would end
// the span early and let the rest through as live Markdown, so it is swapped
// for an apostrophe.
func codeSpan(s string) string {
	s = strings.NewReplacer("`", "'", "|", "\\|", "\r", " ", "\n", " ").Replace(s)
	return "`" + s + "`"
}

func uniq(xs []string) []string {
	seen := make(map[string]struct{}, len(xs))
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		if _, ok := seen[x]; ok {
			continue
		}
		seen[x] = struct{}{}
		out = append(out, x)
	}
	return out
}
