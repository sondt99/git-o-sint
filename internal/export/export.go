// Package export renders a finished report. Every format reads the same typed
// records, so no format can quietly disagree with another.
package export

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sondt99/gosint/internal/model"
)

// JSON writes the whole report as indented JSON.
func JSON(w io.Writer, r *model.Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// ndjsonKinds is every section of a report and the record kind it is written
// under. It is a table and not a run of loops so that a section cannot be
// added to the report and quietly left out of the stream: the test
// TestNDJSONWritesEverySection walks model.Report and fails on a section
// with no row here. A stream that drops a section without saying so is the
// failure this whole project is built to avoid, read as an empty truth by
// whatever consumes it.
//
// The one in each row is the slice from a report; a section holding a single
// record is written through a slice of one.
var ndjsonKinds = []struct {
	kind string
	rows func(r *model.Report) []any
}{
	{"profile", func(r *model.Report) []any {
		if r.Profile == nil {
			return nil
		}
		return []any{r.Profile}
	}},
	{"plan", func(r *model.Report) []any {
		if r.Plan == nil {
			return nil
		}
		return []any{r.Plan}
	}},
	{"extras", func(r *model.Report) []any {
		if r.Extras == nil {
			return nil
		}
		return []any{r.Extras}
	}},
	{"org", func(r *model.Report) []any { return ndjsonRows(r.Orgs) }},
	{"repo", func(r *model.Report) []any { return ndjsonRows(r.Repos) }},
	{"contrib_year", func(r *model.Report) []any { return ndjsonRows(r.Contribs) }},
	{"repo_contrib", func(r *model.Report) []any { return ndjsonRows(r.RepoContribs) }},
	{"commit", func(r *model.Report) []any { return ndjsonRows(r.Commits) }},
	{"pull_request", func(r *model.Report) []any { return ndjsonRows(r.PRs) }},
	{"release", func(r *model.Report) []any { return ndjsonRows(r.Releases) }},
	{"advisory", func(r *model.Report) []any { return ndjsonRows(r.Advisories) }},
	{"email", func(r *model.Report) []any { return ndjsonRows(r.Emails) }},
	{"key", func(r *model.Report) []any { return ndjsonRows(r.Keys) }},
	{"social", func(r *model.Report) []any { return ndjsonRows(r.Social) }},
	{"identity", func(r *model.Report) []any { return ndjsonRows(r.Identities) }},
	{"relation", func(r *model.Report) []any { return ndjsonRows(r.Relations) }},
	{"star", func(r *model.Report) []any { return ndjsonRows(r.Starred) }},
	{"activity", func(r *model.Report) []any { return ndjsonRows(r.Activity) }},
	{"mention", func(r *model.Report) []any { return ndjsonRows(r.Mentions) }},
	{"discussion", func(r *model.Report) []any { return ndjsonRows(r.Discussions) }},
	{"issue", func(r *model.Report) []any { return ndjsonRows(r.Issues) }},
	{"elsewhere", func(r *model.Report) []any { return ndjsonRows(r.Presence) }},
	{"package", func(r *model.Report) []any { return ndjsonRows(r.Packages) }},
	{"removed_commit", func(r *model.Report) []any { return ndjsonRows(r.Removed) }},
	{"snapshot", func(r *model.Report) []any { return ndjsonRows(r.Snapshots) }},
	{"web_mention", func(r *model.Report) []any { return ndjsonRows(r.WebMentions) }},
	{"access", func(r *model.Report) []any { return ndjsonRows(r.Access) }},
	{"unlinked_author", func(r *model.Report) []any { return ndjsonRows(r.Unlinked) }},
	{"signing_key", func(r *model.Report) []any { return ndjsonRows(r.Signing) }},
	{"calendar_day", func(r *model.Report) []any { return ndjsonRows(r.Calendar) }},
	{"circle", func(r *model.Report) []any {
		if r.Circle == nil {
			return nil
		}
		return []any{r.Circle}
	}},
	{"deployment", func(r *model.Report) []any { return ndjsonRows(r.Deployments) }},
	{"star_list", func(r *model.Report) []any { return ndjsonRows(r.StarLists) }},
	{"code_mention", func(r *model.Report) []any { return ndjsonRows(r.CodeMentions) }},
	{"fork", func(r *model.Report) []any { return ndjsonRows(r.Forks) }},
	{"gist", func(r *model.Report) []any { return ndjsonRows(r.Gists) }},
	{"stat", func(r *model.Report) []any { return ndjsonRows(r.Stats) }},
	{"warning", func(r *model.Report) []any { return ndjsonRows(r.Warnings) }},
}

// ndjsonRows widens a section to the slice the table hands back.
func ndjsonRows[T any](in []T) []any {
	out := make([]any, len(in))
	for i := range in {
		out[i] = in[i]
	}
	return out
}

// NDJSONKinds returns the record kind each section is written under, in the
// order the stream writes them.
func NDJSONKinds() []string {
	out := make([]string, 0, len(ndjsonKinds))
	for _, k := range ndjsonKinds {
		out = append(out, k.kind)
	}
	return out
}

// NDJSON writes one JSON object per line, each tagged with its record kind so
// the stream can be split by type downstream. Every section of the report is
// written: see ndjsonKinds.
func NDJSON(w io.Writer, r *model.Report) error {
	enc := json.NewEncoder(w)
	for _, k := range ndjsonKinds {
		for _, v := range k.rows(r) {
			if err := enc.Encode(map[string]any{"kind": k.kind, "target": r.Target, "record": v}); err != nil {
				return err
			}
		}
	}
	return nil
}

// CSVSection names a flattenable part of the report.
type CSVSection string

const (
	SectionRepos       CSVSection = "repos"
	SectionCommits     CSVSection = "commits"
	SectionPRs         CSVSection = "prs"
	SectionAdvisories  CSVSection = "advisories"
	SectionEmails      CSVSection = "emails"
	SectionContribs    CSVSection = "contribs"
	SectionOrgs        CSVSection = "orgs"
	SectionRelations   CSVSection = "relations"
	SectionStarred     CSVSection = "starred"
	SectionActivity    CSVSection = "activity"
	SectionReleases    CSVSection = "releases"
	SectionIdentities  CSVSection = "identities"
	SectionKeys        CSVSection = "keys"
	SectionWarnings    CSVSection = "warnings"
	SectionMentions    CSVSection = "mentions"
	SectionDiscussion  CSVSection = "discussions"
	SectionIssues      CSVSection = "issues"
	SectionElsewhere   CSVSection = "elsewhere"
	SectionPackages    CSVSection = "packages"
	SectionRemoved     CSVSection = "removed_commits"
	SectionSnapshots   CSVSection = "snapshots"
	SectionWebMentions CSVSection = "web_mentions"
	// The tables for what GitHub says in passing, on records that are about
	// something else.
	SectionAccess       CSVSection = "access"
	SectionUnlinked     CSVSection = "unlinked_authors"
	SectionSigning      CSVSection = "signing_keys"
	SectionCalendar     CSVSection = "calendar"
	SectionCircle       CSVSection = "circle"
	SectionDeployments  CSVSection = "deployments"
	SectionStarLists    CSVSection = "star_lists"
	SectionCodeMentions CSVSection = "code_mentions"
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
		// The three signature columns are what the signature itself carries,
		// not GitHub's verdict on it: "gpg_verified" is the verdict and
		// "sig_reason" is the word GitHub gives for it. A sig_kind of "web"
		// is GitHub's own key, which signs what is committed in a browser.
		[]string{"sha", "repo", "authored_at", "author_name", "author_email", "gpg_verified", "sig_kind", "sig_key", "sig_reason", "co_authors", "subject"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Commits {
				out = append(out, []string{v.SHA, v.Repo, d(v.AuthoredAt), v.AuthorName, v.AuthorEmail, verdict(v.Verified), v.SigKind, v.SigKey, v.SigReason, strconv.Itoa(len(v.CoAuthors)), subject(v.Message)})
			}
			return out
		}},
	{SectionPRs,
		// "association" is GitHub's word for the author's standing in the
		// repository when the thread was read, and it is empty where that
		// standing is not one of the three this report shows: see Access.
		[]string{"repo", "number", "state", "merged", "created_at", "association", "title", "url"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.PRs {
				out = append(out, []string{v.Repo, itoa(v.Number), v.State, b(v.Merged), d(v.CreatedAt), AssociationStanding(v.Association), v.Title, v.URL})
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
	{SectionIssues,
		// "association" is the standing of whoever opened the issue, so it
		// says something about this account only where the role is "opened".
		[]string{"role", "repo", "number", "title", "opened_by", "state", "comments", "created_at", "updated_at", "association", "url"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Issues {
				out = append(out, []string{v.Role, v.Repo, itoa(v.Number), v.Title, v.Author, v.State, itoa(v.Comments), d(v.CreatedAt), d(v.UpdatedAt), AssociationStanding(v.Association), v.URL})
			}
			return out
		}},
	{SectionElsewhere,
		// "basis" is why the row is tied to the account, and it is the column
		// to filter on before anything else: a same_name row is a lead
		// whatever the rest of it says. "lead" repeats that as a yes or no so
		// a spreadsheet does not have to know the list of bases.
		[]string{"basis", "lead", "platform", "handle", "name", "url", "detail", "via", "confidence", "note"},
		func(r *model.Report) (out [][]string) {
			for _, v := range PresenceByStrength(r.Presence) {
				out = append(out, []string{v.Basis, b(IsLead(v)), v.Platform, v.Handle, v.Name, v.URL, v.Detail, v.Via, string(v.Prov.Confidence), v.Prov.Note})
			}
			return out
		}},
	{SectionPackages,
		// "publisher" and "maintainers" are account names on the registry,
		// which are not GitHub logins.
		[]string{"registry", "name", "version", "repo", "publisher", "maintainers", "downloads", "updated_at", "confidence", "description", "url"},
		func(r *model.Report) (out [][]string) {
			for _, v := range PackagesByRegistry(r.Packages) {
				out = append(out, []string{v.Registry, v.Name, v.Version, v.Repo, v.Publisher, strings.Join(v.Maintainers, "|"), itoa(v.Downloads), d(v.UpdatedAt), string(v.Prov.Confidence), v.Description, v.URL})
			}
			return out
		}},
	{SectionRemoved,
		// "replaced_by" is where the branch pointed after the push that took
		// the commit out. "author_email" is filled only on a commit GitHub
		// attributes to the account itself.
		[]string{"repo", "ref", "sha", "replaced_by", "author_name", "author_login", "author_email", "authored_at", "removed_at", "subject", "url"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Removed {
				out = append(out, []string{v.Repo, v.Ref, v.SHA, v.ReplacedBy, v.AuthorName, v.AuthorLogin, v.AuthorEmail, d(v.AuthoredAt), d(v.RemovedAt), subject(v.Message), v.URL})
			}
			return out
		}},
	{SectionSnapshots,
		// Confidence is a column because it carries the one thing a reader
		// must not miss: an inferred copy is from before the account existed.
		[]string{"at", "name", "confidence", "note", "url"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Snapshots {
				out = append(out, []string{d(v.At), v.Name, string(v.Prov.Confidence), v.Prov.Note, v.URL})
			}
			return out
		}},
	{SectionWebMentions,
		// "url" is the page, "link" is what the page points to on GitHub.
		[]string{"site", "title", "posted_by", "points", "comments", "created_at", "link", "url"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.WebMentions {
				out = append(out, []string{v.Site, v.Title, v.Author, itoa(v.Points), itoa(v.Comments), d(v.CreatedAt), v.Link, v.URL})
			}
			return out
		}},
	{SectionAccess,
		// "org_public" is the owner's public member list, and it has three
		// answers: true, false, and an empty cell for one that was not
		// checked. Only false beside a standing of collaborator is the
		// finding, so a filter on it must not catch the unchecked rows.
		[]string{"repo", "owner", "standing", "org_public", "finding", "threads", "first_seen", "last_seen", "confidence", "note"},
		func(r *model.Report) (out [][]string) {
			for _, g := range AccessByOwner(r.Access) {
				for _, v := range g.Rows {
					out = append(out, []string{v.Repo, AccessOwner(v), v.Standing, verdict(v.OrgPublic), b(AccessFinding(v)), itoa(v.Threads), d(v.FirstSeen), d(v.LastSeen), string(v.Prov.Confidence), v.Prov.Note})
				}
			}
			return out
		}},
	{SectionUnlinked,
		// The address column is filled only on a row taken for the account.
		// On any other row it is somebody else's, and this tool does not
		// harvest other people's addresses into a list: see UnlinkedAddress.
		[]string{"repo", "name", "email", "commits", "match", "confidence", "note"},
		func(r *model.Report) (out [][]string) {
			taken, others := UnlinkedSplit(r.Unlinked)
			for _, v := range append(taken, others...) {
				out = append(out, []string{v.Repo, v.Name, UnlinkedAddress(v), itoa(v.Commits), v.Match, string(v.Prov.Confidence), v.Prov.Note})
			}
			return out
		}},
	{SectionSigning,
		// "listed" is the three answers again: an empty cell is a key whose
		// listing could not be checked, which is not the same as one the
		// profile does not list.
		[]string{"kind", "key", "commits", "first_used", "last_used", "listed", "lead", "confidence", "note"},
		func(r *model.Report) (out [][]string) {
			for _, v := range SigningByInterest(r.Signing) {
				out = append(out, []string{v.Kind, v.Key, itoa(v.Commits), d(v.FirstUsed), d(v.LastUsed), verdict(v.Listed), b(SigningLead(v)), string(v.Prov.Confidence), v.Prov.Note})
			}
			return out
		}},
	{SectionCalendar,
		// The one table that carries every day. The Markdown report and the
		// terminal show what the days add up to; this is where a reader goes
		// for the days themselves.
		[]string{"date", "count"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.Calendar {
				out = append(out, []string{v.Date, itoa(v.Count)})
			}
			return out
		}},
	{SectionCircle,
		// One row per value, because the four tallies are four lists of the
		// same shape and a column each would leave most of every row empty.
		// "read" and "total" are repeated on every row: a count read from
		// part of a list means something different from one read from all of
		// it, and a row lifted out of the table has to carry that with it.
		[]string{"list", "kind", "value", "count", "read", "total"},
		func(r *model.Report) (out [][]string) {
			for _, list := range CircleLists(r.Circle) {
				for _, t := range list.Tallies {
					out = append(out, []string{list.List, list.Kind, t.Value, itoa(t.Count), itoa(list.Read), itoa(list.Total)})
				}
			}
			return out
		}},
	{SectionDeployments,
		// "deployed_by" is the account or app that made them, and an app is
		// the interesting half: it names what puts the repository online.
		[]string{"repo", "environment", "host", "deployed_by", "count", "last_at", "confidence", "note"},
		func(r *model.Report) (out [][]string) {
			for _, g := range DeploymentsByRepo(r.Deployments) {
				for _, v := range g.Rows {
					out = append(out, []string{v.Repo, v.Environment, v.Host, v.By, itoa(v.Count), d(v.LastAt), string(v.Prov.Confidence), v.Prov.Note})
				}
			}
			return out
		}},
	{SectionStarLists,
		[]string{"name", "slug", "repos", "description", "url"},
		func(r *model.Report) (out [][]string) {
			for _, v := range r.StarLists {
				out = append(out, []string{v.Name, v.Slug, itoa(v.Repos), v.Description, v.URL})
			}
			return out
		}},
	{SectionCodeMentions,
		// "excerpt" is a passage of somebody else's file, carried as it was
		// read. Confidence is a column because an unchecked row is one GitHub
		// returned no passage for, and its words may sit apart in the file.
		[]string{"kind", "repo", "owner", "path", "confidence", "excerpt", "url", "note"},
		func(r *model.Report) (out [][]string) {
			for _, g := range CodeMentionsByKind(r.CodeMentions) {
				for _, v := range g.Rows {
					out = append(out, []string{v.Kind, v.Repo, v.Owner, v.Path, string(v.Prov.Confidence), v.Excerpt, v.URL, v.Prov.Note})
				}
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

	// What the account says about itself beyond the profile record is read by
	// another collector, so it can be there when the profile is not.
	extras := ExtrasFacts(r.Extras)
	if pr := r.Profile; pr != nil || len(extras) > 0 {
		p("## Profile")
		p("")
		p("| Field | Value |")
		p("|---|---|")
		row := func(k, v string) {
			if strings.TrimSpace(v) != "" {
				p("| %s | %s |", k, escape(v))
			}
		}
		if pr != nil {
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
		}
		for _, f := range extras {
			row(f.Label, f.Value)
		}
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

	// Access sits with the organizations: it is the other half of the same
	// question, and the half the account did not choose to show.
	mdAccess(p, r.Access)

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

	// Both read off the addresses on commits, so they sit under the addresses
	// themselves.
	mdUnlinked(p, r.Unlinked)
	mdSigning(p, r.Signing)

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

	mdCircle(p, r.Circle)
	mdElsewhere(p, r.Presence)
	mdPackages(p, r.Packages)
	mdSnapshots(p, r.Snapshots)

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

	mdCodeMentions(p, r.CodeMentions)
	mdWebMentions(p, r.WebMentions)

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

	mdIssues(p, r.Issues)
	mdRemoved(p, r.Removed)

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

	mdStarLists(p, r.StarLists)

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

	// The calendar is the same counter at a finer grain, so it follows the
	// years it adds up to.
	mdCalendar(p, r.Calendar)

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

	mdDeployments(p, r.Deployments)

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

// printer writes one line of the Markdown report.
type printer func(format string, args ...any)

// listed is how many rows of one list the Markdown report prints before it
// says how many more there are. The report is for reading; the JSON and CSV
// output carry every row.
const listed = 40

func more(p printer, total int) {
	p("- and %d more, all of them in the JSON and CSV output", total-listed)
}

// presenceBases is every reason an account elsewhere is tied to the target,
// strongest first, with the words a reader is given for it. The order of this
// list is the order rows are shown in. The words live here so the Markdown
// report and the terminal say the same thing about the same row.
var presenceBases = []struct{ basis, words string }{
	{model.BasisProof, "proved on both sides"},
	{model.BasisLogin, "signs in with this GitHub account"},
	{model.BasisDeclared, "the account links to it"},
	{model.BasisPackages, "publishes this account's packages"},
	{model.BasisAddress, "registered to an address the account commits under"},
	{model.BasisSameName, "same name only: a lead to check, nothing ties the two"},
}

// basisRank is a basis's place in presenceBases. One this version does not
// know ranks after a shared name: it has not said why the row is here.
func basisRank(basis string) int {
	for i, known := range presenceBases {
		if known.basis == basis {
			return i
		}
	}
	return len(presenceBases)
}

// KnownBasis reports whether basis is one of the reasons the report format
// defines. A row whose basis is not is a lead here, and is not carried at all
// by a server that is handed its report by a stranger.
func KnownBasis(basis string) bool {
	return basisRank(basis) < len(presenceBases)
}

// BasisWords says in words why a row is tied to the account. A basis this
// version does not know is not passed off as one it does: it is quoted and
// called what it is, a lead.
func BasisWords(basis string) string {
	for _, known := range presenceBases {
		if known.basis == basis {
			return known.words
		}
	}
	if strings.TrimSpace(basis) == "" {
		return "no basis recorded: a lead to check"
	}
	return fmt.Sprintf("unrecognised basis %q: a lead to check", basis)
}

// IsLead reports whether nothing that was checked ties the row to the
// account: it shares a name, or it does not say why it is here in any way
// this version understands. Every front end sets such a row apart, because
// read as a finding it puts a stranger's account in somebody's file.
func IsLead(p model.Presence) bool {
	return basisRank(p.Basis) >= basisRank(model.BasisSameName)
}

// PresenceByStrength returns the rows strongest tie first, leads last. The
// collectors keep them in that order already; a report loaded from a file is
// not bound to.
func PresenceByStrength(in []model.Presence) []model.Presence {
	out := append([]model.Presence(nil), in...)
	sort.SliceStable(out, func(i, j int) bool { return basisRank(out[i].Basis) < basisRank(out[j].Basis) })
	return out
}

// NewestFirst returns a copy of the rows ordered by the moment at gives,
// latest first. Rows of the same moment keep the order they came in.
func NewestFirst[T any](in []T, at func(T) time.Time) []T {
	out := append([]T(nil), in...)
	sort.SliceStable(out, func(i, j int) bool { return at(out[i]).After(at(out[j])) })
	return out
}

// IssueGroup is the issues the account took one part in.
type IssueGroup struct {
	// Title names the part, in the words a heading uses.
	Title  string
	Issues []model.Issue
}

// IssuesByRole splits the issues by the part the account took in them, each
// group newest first. A role that is neither of the two known ones gets a
// group of its own: listing it under "commented in" would be a claim nothing
// measured. A group with nothing in it is left out.
func IssuesByRole(in []model.Issue) []IssueGroup {
	groups := []IssueGroup{{Title: "Opened"}, {Title: "Commented in"}, {Title: "Part taken not recorded"}}
	for _, v := range NewestFirst(in, IssueMoment) {
		at := 2
		switch v.Role {
		case "opened":
			at = 0
		case "commented":
			at = 1
		}
		groups[at].Issues = append(groups[at].Issues, v)
	}
	out := groups[:0]
	for _, g := range groups {
		if len(g.Issues) > 0 {
			out = append(out, g)
		}
	}
	return out
}

// IssueMoment is the day an issue is listed under: its last activity, or the
// day it was opened when the source gave nothing later. For an issue the
// account only commented in, the source does not say when it commented.
func IssueMoment(v model.Issue) time.Time {
	if !v.UpdatedAt.IsZero() {
		return v.UpdatedAt
	}
	return v.CreatedAt
}

// PackagesByRegistry returns the packages one registry after another, and by
// name within a registry.
func PackagesByRegistry(in []model.Package) []model.Package {
	out := append([]model.Package(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Registry != out[j].Registry {
			return out[i].Registry < out[j].Registry
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

/* ------------------------------------------- what GitHub says in passing --- */

// The sections below are read off records that are about something else: the
// standing GitHub prints on a comment, the authors a repository lists apart,
// the key inside a signature. Each has a small vocabulary that is part of the
// report format, and the words for it live here so the Markdown report, the
// terminal and the server that is handed a report all read the same list.

// standings is every standing an access row can record, with the words a
// reader is given for it: a phrase for a sentence, and a short form for a
// column of a table. The words for a collaborator stop at "has been given
// access" because that is where GitHub's mark stops: measured, an outsider is
// shown the same mark for an outside collaborator and for a member of the
// owning organization who does not show the membership. So nothing here ever
// calls a collaborator a member.
var standings = []struct{ standing, words, short string }{
	{model.StandingCollaborator, "has been given access", "given access"},
	{model.StandingMember, "public member of the organization that owns it", "public member"},
	{model.StandingOwner, "owns the repository", "owner"},
}

// KnownStanding reports whether s is one of the standings the report format
// defines.
func KnownStanding(s string) bool {
	for _, known := range standings {
		if known.standing == s {
			return true
		}
	}
	return false
}

// StandingWords says in words what a standing is. One this version does not
// know is quoted and not passed off as one it does.
func StandingWords(s string) string {
	for _, known := range standings {
		if known.standing == s {
			return known.words
		}
	}
	if strings.TrimSpace(s) == "" {
		return "standing not recorded"
	}
	return fmt.Sprintf("unrecognised standing %q", s)
}

// StandingShort is StandingWords cut down to fit a column.
func StandingShort(s string) string {
	for _, known := range standings {
		if known.standing == s {
			return known.short
		}
	}
	if strings.TrimSpace(s) == "" {
		return "not recorded"
	}
	return fmt.Sprintf("%q", s)
}

// authorMatches is every reason an unlinked author is taken for the account
// itself, with the words a reader is given for it.
// Each phrase finishes "the row ...", so a sentence can be built out of one
// wherever a row is shown.
var authorMatches = []struct{ match, words string }{
	{"name", "carries a name the account commits under"},
	{"address", "carries an address the report already holds for this account"},
}

// KnownMatch reports whether m is one of the reasons the report format
// defines for taking an unlinked author for the account. The empty value is
// not one of them: it is how a row says nothing ties it to the account.
func KnownMatch(m string) bool {
	for _, known := range authorMatches {
		if known.match == m {
			return true
		}
	}
	return false
}

// MatchWords says in words why an unlinked author is taken for the account.
func MatchWords(m string) string {
	for _, known := range authorMatches {
		if known.match == m {
			return known.words
		}
	}
	return fmt.Sprintf("unrecognised reason %q", m)
}

// signingWeb is the kind recorded for GitHub's own key. It is no key of the
// account's: GitHub signs with it what is committed on its website.
const signingWeb = "web"

// signingKinds is every kind of key a signature can carry, with the name a
// reader is shown for it.
var signingKinds = []struct{ kind, label string }{
	{"pgp", "PGP"},
	{"ssh", "SSH"},
	{"x509", "X.509"},
	{signingWeb, "GitHub's own"},
}

// KnownSigningKind reports whether kind is one the report format defines.
func KnownSigningKind(kind string) bool {
	for _, known := range signingKinds {
		if known.kind == kind {
			return true
		}
	}
	return false
}

// SigningKindLabel names a kind of signing key for a reader.
func SigningKindLabel(kind string) string {
	for _, known := range signingKinds {
		if known.kind == kind {
			return known.label
		}
	}
	if strings.TrimSpace(kind) == "" {
		return "kind not recorded"
	}
	return fmt.Sprintf("unrecognised kind %q", kind)
}

// codeKinds is every reason a file in somebody else's repository is listed,
// in the order the groups are shown: a role the repository itself states,
// then what may be a second account of the same person, then a plain credit.
// The words live here so the Markdown report and the terminal say the same
// thing about the same group.
var codeKinds = []struct {
	kind, title, meaning string
	// lead is set when no row of the kind can be read as a finding.
	lead bool
}{
	{kind: "codeowners", title: "Code owner",
		meaning: "A CODEOWNERS file names the account, which makes it a required reviewer there: a maintainer role the repository itself states."},
	{kind: "address", title: "One of its addresses in a file", lead: true,
		meaning: "A file in somebody else's repository carries one of the account's addresses. That is a credit, a vendored copy of its work, or another account of the same person, and it cannot be told which from here: each row is a lead to check."},
	{kind: "login", title: "Named in a file",
		meaning: "An authors file or a manifest in somebody else's repository names the account: a credit that repository gives it."},
}

// KnownCodeKind reports whether kind is one the report format defines.
func KnownCodeKind(kind string) bool {
	for _, known := range codeKinds {
		if known.kind == kind {
			return true
		}
	}
	return false
}

// Fact is one labelled value.
type Fact struct{ Label, Value string }

// ExtrasFacts lays out what the account says about itself beyond the profile
// record, as rows for the profile block. Only what was read is listed: a
// sponsor count that was not read is left out, and one that was read as zero
// is shown, because those are different facts.
func ExtrasFacts(e *model.Extras) []Fact {
	if e == nil {
		return nil
	}
	var out []Fact
	add := func(label, value string) {
		if strings.TrimSpace(value) != "" {
			out = append(out, Fact{label, value})
		}
	}
	add("Pronouns", e.Pronouns)
	add("Status", e.Status)
	add("In GitHub programmes", strings.Join(e.Flags, ", "))
	add("Pinned", strings.Join(e.Pinned, ", "))
	if e.Sponsors != nil {
		add("Public sponsors", itoa(*e.Sponsors))
	}
	sponsoring := strings.Join(e.Sponsoring, ", ")
	switch n := len(e.Sponsoring); {
	case n == 0 && e.SponsoringTotal > 0:
		sponsoring = fmt.Sprintf("%s, none of them listed", plural(e.SponsoringTotal, "account", "accounts"))
	case e.SponsoringTotal > n:
		sponsoring += fmt.Sprintf(" (%d of %d listed)", n, e.SponsoringTotal)
	}
	add("Sponsoring", sponsoring)
	if e.Watching > 0 {
		add("Repositories watched", itoa(e.Watching))
	}
	return out
}

// RemovedNote is what a reader has to know before a list of removed commits,
// in the same words wherever the list is shown in full sentences.
const RemovedNote = "These are commits a later push took out of a branch: a force push, an amend or a reset. " +
	"One of them may have been rewritten and pushed again under another id, so a commit listed here is not proof that its work was thrown away. " +
	"GitHub still serves each of them by its id."

// CollaboratorNote is the sentence a collaborator row must never be read
// without, in the one place every front end takes it from. Measured: an
// outsider is shown the same mark for an outside collaborator and for a
// member of the owning organization who does not show the membership, so
// nothing anywhere may turn that mark into "is a member of".
const CollaboratorNote = "The collaborator mark means the account has been given access: that is true of an outside collaborator " +
	"and of a member of the owning organization who does not show the membership, and GitHub does not say which."

// AccessDatesNote says what the dates on an access row are. GitHub stamps
// today's standing on a thread written years ago, so they are the threads'
// dates and say nothing about when the access was given.
const AccessDatesNote = "The dates are those of the threads the scan read and not of the access itself: " +
	"GitHub stamps today's standing on old threads too."

// UnlinkedNote is the one thing that has to be said once about every
// unlinked author, whichever list it is in.
const UnlinkedNote = "A name on a commit is free text that anyone can write, and so is the address beside it."

// CalendarNote says what a day's number on the contribution calendar counts.
const CalendarNote = "The counts are GitHub's own and include private contributions where the account shows them, " +
	"so a day's count is activity and not a number of public commits."

// CircleNote says how far a tally of the accounts around this one goes.
const CircleNote = "These are free text the accounts typed into their own profiles, counted as written: near spellings are " +
	"counted apart, because merging them would be a judgement and a wrong merge invents a majority. " +
	"No account is named. It is a lead about this account's own place and employer, and nothing more."

/* ---------------------------------------------------------------- access --- */

// AccessFinding reports whether a row is the one this section exists for:
// the account marked as having been given access to an organization's
// repository, with no public membership of that organization beside it.
func AccessFinding(v model.Access) bool {
	return v.Standing == model.StandingCollaborator && v.OrgPublic != nil && !*v.OrgPublic
}

// AccessOwner is the owner a row is filed under: the one it records, or the
// one its repository name carries when the row does not say.
func AccessOwner(v model.Access) string {
	if o := strings.TrimSpace(v.Owner); o != "" {
		return o
	}
	if owner, _, ok := strings.Cut(v.Repo, "/"); ok && owner != "" {
		return owner
	}
	return "owner not recorded"
}

// AccessListing says what the owner's public member list answered. The three
// answers are kept apart: not checked is not the same as not listed, and only
// the second makes a collaborator row access with no public membership. The
// owner's name is returned as the record has it, for the caller to escape.
func AccessListing(orgPublic *bool, owner string) string {
	list := "the owner's public member list"
	if o := strings.TrimSpace(owner); o != "" {
		list = "the public member list of " + o
	}
	switch {
	case orgPublic == nil:
		// One phrase for both things nil can mean: an owner that is not an
		// organization has no list, and an organization's may not have been
		// read in this scan.
		return "no public member list was checked for its owner"
	case *orgPublic:
		return "in " + list
	}
	return "not in " + list
}

// AccessGroup is one owner's access rows.
type AccessGroup struct {
	Owner string
	// Finding is set on a group whose every row is one: see AccessFinding.
	Finding bool
	Rows    []model.Access
}

// AccessByOwner groups the rows by the owner of the repository, the findings
// first and the rest after. An owner with both kinds of row appears in both
// halves: the two say different things, and a reader must not have to pick
// the finding out of a list of ordinary ones.
func AccessByOwner(in []model.Access) []AccessGroup {
	var out []AccessGroup
	for _, finding := range []bool{true, false} {
		byOwner := map[string][]model.Access{}
		var owners []string
		for _, v := range in {
			if AccessFinding(v) != finding {
				continue
			}
			owner := AccessOwner(v)
			if _, seen := byOwner[owner]; !seen {
				owners = append(owners, owner)
			}
			byOwner[owner] = append(byOwner[owner], v)
		}
		sort.SliceStable(owners, func(i, j int) bool {
			if a, b := len(byOwner[owners[i]]), len(byOwner[owners[j]]); a != b {
				return a > b
			}
			return strings.ToLower(owners[i]) < strings.ToLower(owners[j])
		})
		for _, owner := range owners {
			rows := byOwner[owner]
			sort.SliceStable(rows, func(i, j int) bool {
				if rows[i].Threads != rows[j].Threads {
					return rows[i].Threads > rows[j].Threads
				}
				return strings.ToLower(rows[i].Repo) < strings.ToLower(rows[j].Repo)
			})
			out = append(out, AccessGroup{Owner: owner, Finding: finding, Rows: rows})
		}
	}
	return out
}

// AccessFacts is one row in words, ready to be read out after the repository
// name. Everything in it is escaped, because an owner's name is text GitHub
// holds for somebody else.
func AccessFacts(v model.Access) []string {
	facts := []string{escape(StandingWords(v.Standing))}
	// The owner's member list is what a collaborator row is read against. For
	// any other standing it adds nothing: a member row is a public membership
	// already, and the owner of a repository is not on a list.
	if v.Standing == model.StandingCollaborator {
		facts = append(facts, escape(AccessListing(v.OrgPublic, AccessOwner(v))))
	}
	if v.Threads > 0 {
		facts = append(facts, plural(v.Threads, "thread or comment", "threads or comments"))
	}
	return append(facts, firstLast(v.FirstSeen, v.LastSeen, "seen")...)
}

// firstLast writes when something was first and last observed. It is one fact
// when only one day is known or both fall on the same day: the same date
// printed twice would suggest a span that nobody measured.
func firstLast(first, last time.Time, verb string) []string {
	switch {
	case first.IsZero() && last.IsZero():
		return nil
	case first.IsZero():
		return []string{verb + " " + d(last)}
	case last.IsZero() || d(first) == d(last):
		return []string{verb + " " + d(first)}
	}
	return []string{"first " + verb + " " + d(first), "last " + verb + " " + d(last)}
}

func mdAccess(p printer, in []model.Access) {
	groups := AccessByOwner(in)
	if len(groups) == 0 {
		return
	}
	findings := 0
	for _, g := range groups {
		if g.Finding {
			findings += len(g.Rows)
		}
	}
	p("## Access to repositories (%d)", len(in))
	p("")
	p("Repositories where GitHub marks this account above a contributor. It marks every thread and comment with its author's standing in the repository, and anyone can read the mark. %s %s", CollaboratorNote, AccessDatesNote)
	p("")
	if findings > 0 {
		p("**Given access to an organization's repositories, with no public membership: %d.** The organization that owns them does not list this account among its public members, and GitHub's mark says it has been let in all the same. That is the finding this section is here for, and it is a lead: nothing read says whether the account is an outside collaborator or a member who keeps the membership private.", findings)
		p("")
	}
	rest := true
	for _, g := range groups {
		if !g.Finding && rest {
			rest = false
			if findings > 0 {
				// The blank line closes the list above: without it the
				// heading is swallowed into the last bullet.
				p("")
				p("**Elsewhere it stands above a contributor: %d**", len(in)-findings)
				p("")
			}
		}
		p("- %s (%d)", escape(g.Owner), len(g.Rows))
		for i, v := range g.Rows {
			if i == listed {
				p("  - and %d more, all of them in the JSON and CSV output", len(g.Rows)-listed)
				break
			}
			p("  - %s: %s", escape(v.Repo), strings.Join(AccessFacts(v), ", "))
		}
	}
	p("")
}

/* ------------------------------------------------------ unlinked authors --- */

// UnlinkedAddress is the address a row may show. A row that nothing ties to
// the account carries somebody else's address, and this tool does not harvest
// other people's addresses into a list. The rule is applied here rather than
// trusted from the record, so it holds for a report loaded from a file too.
func UnlinkedAddress(v model.UnlinkedAuthor) string {
	if !KnownMatch(v.Match) {
		return ""
	}
	return v.Email
}

// UnlinkedSplit separates the rows taken for the account from the rest. The
// two are not the same kind of thing: the first are leads about the account,
// the second are other people, and listing them together would make a count
// of the account's own addresses out of a list of strangers.
func UnlinkedSplit(in []model.UnlinkedAuthor) (taken, others []model.UnlinkedAuthor) {
	for _, v := range in {
		if KnownMatch(v.Match) {
			taken = append(taken, v)
		} else {
			others = append(others, v)
		}
	}
	return taken, others
}

func mdUnlinked(p printer, in []model.UnlinkedAuthor) {
	if len(in) == 0 {
		return
	}
	taken, others := UnlinkedSplit(in)
	p("## Unlinked commit authors (%d)", len(in))
	p("")
	p("Authors GitHub lists apart in a repository because the address on their commits belongs to no GitHub account at all. %s", UnlinkedNote)
	p("")
	if len(taken) > 0 {
		p("**Taken for this account: %d.** A lead and not a fact: each of these rows is here because the address or the name on the commits is one the report already holds for this account, which is not the same as GitHub saying so.", len(taken))
		p("")
		for i, v := range taken {
			if i == listed {
				more(p, len(taken))
				break
			}
			line := "- **lead** " + escape(v.Repo) + ": "
			if address := UnlinkedAddress(v); address != "" {
				line += codeSpan(address)
			} else {
				line += "no address recorded"
			}
			if v.Name != "" {
				line += ", under the name " + escape(v.Name)
			}
			line += ", " + plural(v.Commits, "commit", "commits")
			line += ". Taken for the account because it " + escape(MatchWords(v.Match))
			p("%s", line)
		}
		p("")
	}
	if len(others) > 0 {
		p("**Somebody else, or unknown: %d.** Nothing that was checked ties these to the account, so they are other people or unknown, and their addresses are not recorded here.", len(others))
		p("")
		for i, v := range others {
			if i == listed {
				more(p, len(others))
				break
			}
			p("- %s: %s, %s", escape(v.Repo), escape(orElse(v.Name, "(no name recorded)")), plural(v.Commits, "commit", "commits"))
		}
		p("")
	}
}

/* ---------------------------------------------------------- signing keys --- */

// SigningLead reports whether a key leads: the account signed commits with it
// and its profile does not list it now. GitHub's own key is never one, since
// it is no key of the account's to list.
func SigningLead(v model.SigningKey) bool {
	return v.Kind != signingWeb && v.Listed != nil && !*v.Listed
}

// SigningListing says what the account's profile answers about a key. Listed,
// not listed and could not be checked are three different things, and the
// third must never be printed as either of the other two.
func SigningListing(v model.SigningKey) string {
	if v.Kind == signingWeb {
		return "GitHub's own key, not one of the account's"
	}
	switch {
	case v.Listed == nil:
		return "could not be checked"
	case *v.Listed:
		return "listed"
	}
	return "not listed"
}

// SigningByInterest puts the keys the profile no longer lists first: that is
// the one thing here that is a finding rather than a count.
func SigningByInterest(in []model.SigningKey) []model.SigningKey {
	out := append([]model.SigningKey(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := SigningLead(out[i]), SigningLead(out[j]); a != b {
			return a
		}
		return out[i].Commits > out[j].Commits
	})
	return out
}

func mdSigning(p printer, in []model.SigningKey) {
	if len(in) == 0 {
		return
	}
	rows := SigningByInterest(in)
	leads, web := 0, 0
	for _, v := range rows {
		if SigningLead(v) {
			leads++
		}
		if v.Kind == signingWeb {
			web++
		}
	}
	p("## Signing keys (%d)", len(rows))
	p("")
	note := "Keys read out of the signatures on the commits this scan read, which are a sample of the account's commits and not all of them. " +
		"Whether the profile lists a key now has three answers and they are not the same: listed, not listed, and could not be checked."
	if leads > 0 {
		note += fmt.Sprintf(" A key marked **not listed** leads: the account signed commits with it and its profile does not show it now, which is a key rotated, removed, or never uploaded, and nothing read says which. That is the mark on %s below.", plural(leads, "key", "keys"))
	}
	if web > 0 {
		note += " GitHub's own key signs what is committed through its website, so a commit carrying it was made in a browser and not on a machine of this account's."
	}
	p("%s", note)
	p("")
	p("| Key | Kind | Commits | First used | Last used | On the profile |")
	p("|---|---|---:|---|---|---|")
	for i, v := range rows {
		if i == listed {
			p("")
			p("%d more keys omitted from this table. Use the JSON or CSV export for the full list.", len(rows)-listed)
			break
		}
		listing := escape(SigningListing(v))
		if SigningLead(v) {
			listing = "**" + listing + "**"
		}
		p("| %s | %s | %d | %s | %s | %s |", codeSpan(orElse(v.Key, "key not recorded")), escape(SigningKindLabel(v.Kind)), v.Commits, dash(d(v.FirstUsed)), dash(d(v.LastUsed)), listing)
	}
	p("")
}

/* -------------------------------------------------------------- calendar --- */

// CalendarMonth is one month of the contribution calendar added up.
type CalendarMonth struct {
	// Month is the month as the calendar dates it, YYYY-MM.
	Month string
	// Days is how many days of that month the calendar covered. A month at
	// either end of the span is usually a part of one, and without this a
	// part month reads as a quiet month.
	Days   int
	Active int
	Total  int
}

// CalendarWeekday is one day of the week added up over the whole span.
type CalendarWeekday struct {
	Weekday time.Weekday
	Days    int
	Active  int
	Total   int
}

// CalendarSummary is what a contribution calendar adds up to. The days
// themselves are hundreds of rows and belong in the CSV table; this is what a
// reader is shown instead.
type CalendarSummary struct {
	Days         int
	Active       int
	Total        int
	First, Last  string
	BusiestDay   string
	BusiestCount int
	// Unreadable is how many rows carry a date this version cannot read. They
	// are counted in Days and Total and left out of the months and weekdays,
	// and a section that shows those says so rather than letting them vanish.
	Unreadable int
	Months     []CalendarMonth
	// Weekdays holds all seven, Monday first, including days of the week the
	// calendar never saw: a weekday with no days observed is a fact about the
	// span and not an absence of activity.
	Weekdays []CalendarWeekday
}

// CalendarDigest adds a contribution calendar up. Both the Markdown report
// and the terminal read it, so neither can quietly say something different
// about the same days.
func CalendarDigest(in []model.CalendarDay) CalendarSummary {
	var s CalendarSummary
	// Monday first: a week of work reads from its start, and a row for a day
	// of the week the span never covered still has to be there to say so.
	week := make([]CalendarWeekday, 7)
	for i := range week {
		week[i].Weekday = time.Weekday((int(time.Monday) + i) % 7)
	}
	s.Weekdays = week
	if len(in) == 0 {
		return s
	}
	// A report loaded from a file is not bound to any order, and the span and
	// the months are read off the order.
	rows := append([]model.CalendarDay(nil), in...)
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Date < rows[j].Date })

	months := map[string]*CalendarMonth{}
	var order []string
	for _, v := range rows {
		s.Days++
		s.Total += v.Count
		if v.Count > 0 {
			s.Active++
		}
		if v.Count > s.BusiestCount {
			s.BusiestDay, s.BusiestCount = v.Date, v.Count
		}
		when, err := time.Parse("2006-01-02", v.Date)
		// Parse accepts a day that does not exist and rolls it over, so the
		// date has to come back the way it went in.
		if err != nil || when.Format("2006-01-02") != v.Date {
			s.Unreadable++
			continue
		}
		if s.First == "" {
			s.First = v.Date
		}
		s.Last = v.Date

		key := v.Date[:7]
		m := months[key]
		if m == nil {
			m = &CalendarMonth{Month: key}
			months[key] = m
			order = append(order, key)
		}
		at := (int(when.Weekday()) - int(time.Monday) + 7) % 7
		wd := &week[at]
		m.Days, wd.Days = m.Days+1, wd.Days+1
		m.Total, wd.Total = m.Total+v.Count, wd.Total+v.Count
		if v.Count > 0 {
			m.Active, wd.Active = m.Active+1, wd.Active+1
		}
	}
	// Newest month first, because the list is capped where it is shown and
	// the recent months are the ones a reader came for.
	for i := len(order) - 1; i >= 0; i-- {
		s.Months = append(s.Months, *months[order[i]])
	}
	return s
}

func mdCalendar(p printer, in []model.CalendarDay) {
	if len(in) == 0 {
		return
	}
	s := CalendarDigest(in)
	p("## Contribution calendar")
	p("")
	note := fmt.Sprintf("%s observed", plural(s.Days, "day", "days"))
	if s.First != "" {
		note += fmt.Sprintf(", %s to %s", s.First, s.Last)
	}
	note += fmt.Sprintf(", %d of them with a contribution. %s", s.Active, CalendarNote)
	if s.BusiestCount > 0 {
		// The busiest day is the one date here that need not be a date: it is
		// whatever the busiest row carried, and a row whose date could not be
		// read can still carry the largest count.
		note += fmt.Sprintf(" The busiest single day was %s, with %d.", escape(s.BusiestDay), s.BusiestCount)
	}
	note += " The days themselves are in the `calendar` table of the CSV export; what follows is what they add up to."
	if s.Unreadable > 0 {
		note += fmt.Sprintf(" %s carry a date this version cannot read, and are counted above but left out of the tables below.", plural(s.Unreadable, "day", "days"))
	}
	p("%s", note)
	p("")

	p("| Day of the week | Days observed | With a contribution | Contributions |")
	p("|---|---:|---:|---:|")
	for _, w := range s.Weekdays {
		p("| %s | %d | %d | %d |", w.Weekday, w.Days, w.Active, w.Total)
	}
	p("")

	if len(s.Months) == 0 {
		return
	}
	p("| Month | Days observed | With a contribution | Contributions |")
	p("|---|---:|---:|---:|")
	for i, m := range s.Months {
		if i == listed {
			p("")
			p("%d earlier months omitted from this table. Use the `calendar` table of the CSV export for every day.", len(s.Months)-listed)
			break
		}
		p("| %s | %d | %d | %d |", m.Month, m.Days, m.Active, m.Total)
	}
	p("")
}

/* ---------------------------------------------------------------- circle --- */

// CircleList is one of the four tallies the circle holds, with how much of
// the list behind it was read.
type CircleList struct {
	// List is "following" or "followers" and Kind is "location" or
	// "company". They are the two columns the CSV table is filtered on.
	List, Kind string
	// Title names the list for a reader and Label names its values.
	Title, Label string
	Read, Total  int
	// Partial is set when the list behind the tally was read in part, so the
	// counts cover a part of it and must never be read as the whole.
	Partial bool
	Tallies []model.Tally
}

// CircleLists lays the circle out, the followed accounts first: who somebody
// chooses to follow says more about them than who chose to follow them.
func CircleLists(c *model.Circle) []CircleList {
	if c == nil {
		return nil
	}
	out := []CircleList{
		{List: "following", Kind: "location", Title: "Accounts it follows", Label: "Location",
			Read: c.FollowingRead, Total: c.FollowingTotal, Tallies: c.FollowingLocations},
		{List: "following", Kind: "company", Title: "Accounts it follows", Label: "Company",
			Read: c.FollowingRead, Total: c.FollowingTotal, Tallies: c.FollowingCompanies},
		{List: "followers", Kind: "location", Title: "Accounts that follow it", Label: "Location",
			Read: c.FollowersRead, Total: c.FollowersTotal, Tallies: c.FollowerLocations},
		{List: "followers", Kind: "company", Title: "Accounts that follow it", Label: "Company",
			Read: c.FollowersRead, Total: c.FollowersTotal, Tallies: c.FollowerCompanies},
	}
	for i := range out {
		out[i].Partial = out[i].Total > out[i].Read
	}
	return out
}

// CircleRead says how much of one of the two lists was read, in words. It is
// said beside every tally, because a count taken from part of a list is not
// the same claim as one taken from all of it.
func CircleRead(v CircleList) string {
	if v.Partial {
		return fmt.Sprintf("%d of %d read, so the counts cover that part of the list and not all of it", v.Read, v.Total)
	}
	return fmt.Sprintf("%d of %d read", v.Read, v.Total)
}

func mdCircle(p printer, c *model.Circle) {
	lists := CircleLists(c)
	if len(lists) == 0 {
		return
	}
	p("## The circle")
	p("")
	p("What the accounts around this one say about themselves, added up. %s", CircleNote)
	p("")
	for _, list := range lists {
		if list.Kind != "location" {
			continue
		}
		p("### %s (%s)", list.Title, CircleRead(list))
		p("")
		shown := false
		for _, v := range lists {
			if v.List != list.List || len(v.Tallies) == 0 {
				continue
			}
			shown = true
			p("| %s | Accounts |", v.Label)
			p("|---|---:|")
			for i, t := range v.Tallies {
				if i == listed {
					p("")
					p("%d more values omitted from this table. Use the JSON or CSV export for the full list.", len(v.Tallies)-listed)
					break
				}
				p("| %s | %d |", escape(orElse(t.Value, "(blank)")), t.Count)
			}
			p("")
		}
		if !shown {
			p("None of the accounts read stated a location or a company.")
			p("")
		}
	}
}

/* ----------------------------------------------------------- deployments --- */

// DeploymentGroup is one repository's deployment environments.
type DeploymentGroup struct {
	Repo string
	Rows []model.Deployment
}

// DeploymentsByRepo groups the environments by repository, the busiest
// repository first.
func DeploymentsByRepo(in []model.Deployment) []DeploymentGroup {
	byRepo := map[string][]model.Deployment{}
	var repos []string
	for _, v := range in {
		if _, seen := byRepo[v.Repo]; !seen {
			repos = append(repos, v.Repo)
		}
		byRepo[v.Repo] = append(byRepo[v.Repo], v)
	}
	total := func(repo string) int {
		n := 0
		for _, v := range byRepo[repo] {
			n += v.Count
		}
		return n
	}
	sort.SliceStable(repos, func(i, j int) bool {
		if a, b := total(repos[i]), total(repos[j]); a != b {
			return a > b
		}
		return strings.ToLower(repos[i]) < strings.ToLower(repos[j])
	})
	out := make([]DeploymentGroup, 0, len(repos))
	for _, repo := range repos {
		rows := byRepo[repo]
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].LastAt.After(rows[j].LastAt) })
		out = append(out, DeploymentGroup{Repo: repo, Rows: rows})
	}
	return out
}

func mdDeployments(p printer, in []model.Deployment) {
	groups := DeploymentsByRepo(in)
	if len(groups) == 0 {
		return
	}
	p("## Deployments (%d)", len(in))
	p("")
	p("Where GitHub's own deployment records say this account's repositories are served, by repository. Who deploys is the half worth reading: an app, such as a hosting provider's, names the service that puts the repository online, where an account names only who pressed the button. A host is the host of the address the newest deployment's latest status names, and nothing here opened that address.")
	p("")
	for _, g := range groups {
		p("### %s (%s)", escape(orElse(g.Repo, "repository not recorded")), plural(len(g.Rows), "environment", "environments"))
		p("")
		p("| Environment | Host | Deployed by | Deployments | Last |")
		p("|---|---|---|---:|---|")
		for i, v := range g.Rows {
			if i == listed {
				p("")
				p("%d more environments omitted from this table. Use the JSON or CSV export for the full list.", len(g.Rows)-listed)
				break
			}
			by := dash(escape(v.By))
			if v.Prov.Confidence == model.Inferred {
				by += " _(inferred)_"
			}
			p("| %s | %s | %s | %d | %s |", escape(orElse(v.Environment, "not named")), dash(codeSpanIf(v.Host)), by, v.Count, dash(d(v.LastAt)))
		}
		p("")
	}
}

/* ------------------------------------------------------------ star lists --- */

func mdStarLists(p printer, in []model.StarList) {
	if len(in) == 0 {
		return
	}
	p("## Star lists (%d)", len(in))
	p("")
	p("The named lists this account sorts its starred repositories into, as its stars tab shows them to a visitor who is not signed in. The name and the description are the account's own words.")
	p("")
	for i, v := range in {
		if i == listed {
			more(p, len(in))
			break
		}
		line := "- " + mdLink(escape(orElse(v.Name, "(no name recorded)")), v.URL)
		if v.Repos > 0 {
			line += ", " + plural(v.Repos, "repository", "repositories")
		}
		p("%s", line)
		if v.Description != "" {
			p("  - %s", escape(v.Description))
		}
	}
	p("")
}

/* --------------------------------------------------------- code mentions --- */

// CodeGroup is the files of one kind, with the words a reader is given for
// the group as a whole.
type CodeGroup struct {
	Kind, Title, Meaning string
	// Lead is set where no row of the kind can be read as a finding.
	Lead bool
	Rows []model.CodeMention
}

// CodeMentionsByKind groups the files by what was searched for, in the order
// the report format lists them: a role the repository itself states, then
// what may be a second account of the same person, then a plain credit. A
// kind this version does not know is a group of its own and is a lead: it has
// not said what the file matched.
func CodeMentionsByKind(in []model.CodeMention) []CodeGroup {
	var out []CodeGroup
	for _, known := range codeKinds {
		var rows []model.CodeMention
		for _, v := range in {
			if v.Kind == known.kind {
				rows = append(rows, v)
			}
		}
		if len(rows) > 0 {
			out = append(out, CodeGroup{Kind: known.kind, Title: known.title, Meaning: known.meaning, Lead: known.lead, Rows: rows})
		}
	}
	var rest []model.CodeMention
	for _, v := range in {
		if !KnownCodeKind(v.Kind) {
			rest = append(rest, v)
		}
	}
	if len(rest) > 0 {
		out = append(out, CodeGroup{
			Title:   "Matched a search this version does not know",
			Meaning: "These rows do not say what was searched for in any way this version understands, so nothing here says why the file is listed: each is a lead to check.",
			Lead:    true, Rows: rest,
		})
	}
	return out
}

func mdCodeMentions(p printer, in []model.CodeMention) {
	groups := CodeMentionsByKind(in)
	if len(groups) == 0 {
		return
	}
	p("## Named in other people's files (%d)", len(in))
	p("")
	p("Files in repositories this account does not own that name it or carry one of its addresses. The passage under each row is a piece of somebody else's file, shown as code and not as text.")
	p("")
	for _, g := range groups {
		p("### %s (%d)", escape(g.Title), len(g.Rows))
		p("")
		p("%s", g.Meaning)
		p("")
		for i, v := range g.Rows {
			if i == listed {
				more(p, len(g.Rows))
				break
			}
			line := "- "
			if g.Lead {
				line += "**lead** "
			}
			line += mdLink(escape(v.Repo)+" "+codeSpan(v.Path), v.URL)
			// Said per row and not per group: a row GitHub returned no
			// passage for is weaker than its neighbours in the same group.
			if v.Prov.Confidence == model.Inferred {
				line += " _(no passage returned to check against)_"
			}
			p("%s", line)
			if v.Excerpt != "" {
				p("  - %s", codeSpan(v.Excerpt))
			}
		}
		p("")
	}
}

/* ------------------------------------------- standing marked on a thread --- */

// associations is every word GitHub writes for the standing of whoever opened
// a thread. It is part of the report format: a word not on this list is not
// one GitHub wrote, and is carried nowhere.
var associations = []string{
	"OWNER", "MEMBER", "COLLABORATOR", "CONTRIBUTOR",
	"FIRST_TIME_CONTRIBUTOR", "FIRST_TIMER", "NONE",
}

// KnownAssociation reports whether a is one of GitHub's own words for the
// standing marked on a thread.
func KnownAssociation(a string) bool {
	return slices.Contains(associations, a)
}

// AssociationStanding is the standing an association names, in the report's
// own vocabulary, or the empty string for a word that says nothing about
// where the account stands: a contributor, a first timer, or nobody. The
// three that do say something are the three an Access row records, and they
// are shown in the same words, so a collaborator is never called a member.
func AssociationStanding(a string) string {
	switch a {
	case "OWNER":
		return model.StandingOwner
	case "MEMBER":
		return model.StandingMember
	case "COLLABORATOR":
		return model.StandingCollaborator
	}
	return ""
}

// AssociationShort is what a thread's standing is called beside it, short
// enough to sit on the end of a line, and empty where there is nothing to
// say.
func AssociationShort(a string) string {
	if standing := AssociationStanding(a); standing != "" {
		return StandingShort(standing)
	}
	return ""
}

func mdElsewhere(p printer, in []model.Presence) {
	if len(in) == 0 {
		return
	}
	rows := PresenceByStrength(in)
	leads := 0
	for _, v := range rows {
		if IsLead(v) {
			leads++
		}
	}
	p("## Elsewhere (%d)", len(rows))
	p("")
	note := "Accounts, profiles and pages outside GitHub that are tied to this account, strongest tie first. Every row says what its tie rests on."
	if leads > 0 {
		note += fmt.Sprintf(" The rows marked **lead** (%d) are tied to it by nothing that was checked, a shared name at most: such a row has to be checked before it is read as the same person.", leads)
	}
	p("%s", note)
	p("")
	for i, v := range rows {
		if i == listed {
			more(p, len(rows))
			break
		}
		// A row always has a handle or an address when a collector wrote it.
		// A report from a file may have neither.
		who := escape(v.Handle)
		switch {
		case v.Handle == "" && v.URL == "":
			who = "(no name recorded)"
		case v.Handle == "":
			who = codeSpan(v.URL)
		}
		line := "- "
		if IsLead(v) {
			line += "**lead** "
		}
		line += escape(orElse(v.Platform, "service not recorded")) + ": " + mdLink(who, v.URL)
		if v.Name != "" {
			line += " (" + escape(v.Name) + ")"
		}
		line += ". Tie: " + escape(BasisWords(v.Basis)) + "."
		if v.Via != "" {
			line += " Read from: " + escape(v.Via) + "."
		}
		if v.Detail != "" {
			line += " " + escape(v.Detail)
		}
		// A lead already says it is unconfirmed, in stronger words.
		if !IsLead(v) && v.Prov.Confidence == model.Inferred {
			line += " _(inferred)_"
		}
		p("%s", line)
	}
	p("")
}

func mdPackages(p printer, in []model.Package) {
	if len(in) == 0 {
		return
	}
	rows := PackagesByRegistry(in)
	p("## Packages (%d)", len(rows))
	p("")
	p("Published to a package registry from one of this account's repositories, by registry. A publisher and a maintainer are account names on that registry, which are not GitHub accounts.")
	p("")
	for start := 0; start < len(rows); {
		end := start
		for end < len(rows) && rows[end].Registry == rows[start].Registry {
			end++
		}
		group := rows[start:end]
		start = end
		p("### %s (%d)", escape(orElse(group[0].Registry, "Registry not recorded")), len(group))
		p("")
		for i, v := range group {
			if i == listed {
				more(p, len(group))
				break
			}
			line := "- " + mdLink(escape(orElse(v.Name, "(no name recorded)")), v.URL)
			if v.Version != "" {
				line += " " + escape(v.Version)
			}
			if v.Repo != "" {
				line += ", built from " + escape(v.Repo)
			} else {
				line += ", tied by its publisher and not by a repository"
			}
			if v.Publisher != "" {
				line += ", published by " + escape(v.Publisher)
			}
			if len(v.Maintainers) > 0 {
				line += ", maintainers: " + escape(strings.Join(v.Maintainers, ", "))
			}
			if v.Downloads > 0 {
				line += ", " + plural(v.Downloads, "download", "downloads")
			}
			if !v.UpdatedAt.IsZero() {
				line += ", updated " + d(v.UpdatedAt)
			}
			if v.Prov.Confidence == model.Inferred {
				line += " _(inferred)_"
			}
			p("%s", line)
			if v.Description != "" {
				p("  - %s", escape(v.Description))
			}
		}
		p("")
	}
}

func mdSnapshots(p printer, in []model.Snapshot) {
	if len(in) == 0 {
		return
	}
	rows := NewestFirst(in, func(v model.Snapshot) time.Time { return v.At })
	p("## Archived profile (%s)", plural(len(rows), "copy", "copies"))
	p("")
	p("Copies of this account's profile page kept by a web archive, newest first, with the name the page showed at the time where that was read.")
	p("")
	for i, v := range rows {
		if i == listed {
			more(p, len(rows))
			break
		}
		line := "- " + mdLink(orElse(d(v.At), "undated copy"), v.URL)
		if v.Name != "" {
			line += ": the page showed the name " + escape(v.Name)
		} else {
			line += ": the name on the page was not read"
		}
		// The provenance is how the collector says the copy is older than the
		// account. Without these words the name beside it reads as a name
		// this account once used.
		if v.Prov.Confidence == model.Inferred {
			line += " _(from before this account existed, so the page may be an earlier holder of the name)_"
		}
		p("%s", line)
	}
	p("")
}

func mdWebMentions(p printer, in []model.WebMention) {
	if len(in) == 0 {
		return
	}
	rows := NewestFirst(in, func(v model.WebMention) time.Time { return v.CreatedAt })
	p("## On the web (%s)", plural(len(rows), "page", "pages"))
	p("")
	p("Pages outside GitHub that link to this account or to one of its repositories, newest first. Points and comments are what the site showed when the scan read it.")
	p("")
	for i, v := range rows {
		if i == listed {
			more(p, len(rows))
			break
		}
		title := escape(v.Title)
		switch {
		case v.Title == "" && v.URL == "":
			title = "(untitled)"
		case v.Title == "":
			title = codeSpan(v.URL)
		}
		line := "- " + escape(orElse(v.Site, "site not recorded"))
		if !v.CreatedAt.IsZero() {
			line += ", " + d(v.CreatedAt)
		}
		line += ": " + mdLink(title, v.URL)
		if v.Link != "" {
			line += ", links to " + escape(trimRepo(v.Link))
		}
		if v.Points > 0 {
			line += ", " + plural(v.Points, "point", "points")
		}
		if v.Comments > 0 {
			line += ", " + plural(v.Comments, "comment", "comments")
		}
		if v.Author != "" {
			line += ", posted by " + escape(v.Author)
		}
		p("%s", line)
	}
	p("")
}

func mdIssues(p printer, in []model.Issue) {
	if len(in) == 0 {
		return
	}
	groups := IssuesByRole(in)
	counts := make([]string, 0, len(groups))
	for _, g := range groups {
		counts = append(counts, fmt.Sprintf("%d %s", len(g.Issues), strings.ToLower(g.Title)))
	}
	p("## Issues (%s)", strings.Join(counts, ", "))
	p("")
	p("Issues this account opened, and ones somebody else opened that it commented in. Each is listed under the day of its last activity, newest first: for an issue the account commented in, that is not the day it commented.")
	p("")
	for _, g := range groups {
		p("### %s (%d)", g.Title, len(g.Issues))
		p("")
		for i, v := range g.Issues {
			if i == listed {
				more(p, len(g.Issues))
				break
			}
			line := "- " + mdLink(fmt.Sprintf("%s#%d", escape(v.Repo), v.Number), v.URL)
			// Who opened an issue the account opened is the account.
			if v.Role != "opened" && v.Author != "" {
				line += ", opened by " + escape(v.Author)
			}
			if v.State != "" {
				line += ", " + escape(v.State)
			}
			// GitHub's mark for the standing of whoever opened the thread.
			// On an issue the account only commented in, that is somebody
			// else's standing, so it is shown only where it is the account's.
			if v.Role == "opened" {
				if short := AssociationShort(v.Association); short != "" {
					line += ", " + short
				}
			}
			if v.Comments > 0 {
				line += ", " + plural(v.Comments, "comment", "comments")
			}
			if at := IssueMoment(v); !at.IsZero() {
				line += ", " + d(at)
			}
			p("%s: %s", line, escape(v.Title))
		}
		p("")
	}
}

func mdRemoved(p printer, in []model.RemovedCommit) {
	if len(in) == 0 {
		return
	}
	rows := NewestFirst(in, func(v model.RemovedCommit) time.Time { return v.RemovedAt })
	p("## Removed commits (%d)", len(rows))
	p("")
	p("%s", RemovedNote)
	p("")
	for i, v := range rows {
		if i == listed {
			more(p, len(rows))
			break
		}
		line := "- " + escape(v.Repo)
		if v.Ref != "" {
			line += " " + codeSpan(v.Ref)
		}
		line += " " + mdLink(codeSpan(ShortID(v.SHA)), v.URL) + ": " + escape(subject(v.Message))
		// Put together here and not with RemovedAuthor, so the brackets
		// around the account are the report's own and are not escaped.
		switch {
		case v.AuthorName != "" && v.AuthorLogin != "" && v.AuthorName != v.AuthorLogin:
			line += ", by " + escape(v.AuthorName) + " (" + escape(v.AuthorLogin) + ")"
		case v.AuthorName != "" || v.AuthorLogin != "":
			line += ", by " + escape(RemovedAuthor(v))
		}
		if v.AuthorEmail != "" {
			line += " " + codeSpan(v.AuthorEmail)
		}
		if !v.AuthoredAt.IsZero() {
			line += ", written " + d(v.AuthoredAt)
		}
		if !v.RemovedAt.IsZero() {
			line += ", removed " + d(v.RemovedAt)
		}
		p("%s", line)
	}
	p("")
}

// ShortID is the first eight characters of a commit id, which is what GitHub
// itself shows and enough to find the commit in its repository.
func ShortID(sha string) string {
	if r := []rune(sha); len(r) > 8 {
		return string(r[:8])
	}
	return sha
}

// RemovedAuthor names who wrote a removed commit: the name typed into the
// commit, with the account GitHub linked it to beside it when both are known.
func RemovedAuthor(v model.RemovedCommit) string {
	switch {
	case v.AuthorName != "" && v.AuthorLogin != "" && v.AuthorName != v.AuthorLogin:
		return v.AuthorName + " (" + v.AuthorLogin + ")"
	case v.AuthorName != "":
		return v.AuthorName
	}
	return v.AuthorLogin
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func orElse(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// mdLink writes a Markdown link to an address read out of the report. label
// is Markdown already: escaped text or a code span. When the address is not
// one a reader should be handed, the label is written alone.
func mdLink(label, raw string) string {
	target, ok := linkTarget(raw)
	if !ok {
		return label
	}
	return "[" + label + "](" + target + ")"
}

// mdURL encodes the characters that would end a Markdown link's address
// early or start markup of their own. All of them have a percent form that
// means the same to the server on the other end.
var mdURL = strings.NewReplacer(
	"(", "%28", ")", "%29", "<", "%3C", ">", "%3E", "[", "%5B", "]", "%5D",
	"\"", "%22", "'", "%27", "`", "%60", "\\", "%5C", "|", "%7C", "*", "%2A",
)

// linkTarget decides whether an address from the report may become a link,
// and returns it ready to sit inside one.
//
// These addresses are chosen by the account being scanned, or by a page that
// names it: a link in a README, a package's home page, a funding link. Until
// these sections existed the report linked to nothing but GitHub's advisory
// pages. The rule is the one the web page applies in safeUrl (format.ts), for
// the same reasons: only http and https, since "javascript:" needs no escaping
// to survive and runs when clicked in a previewer that allows it; no
// credentials, which is how "github.com@evil.example" dresses one host as
// another; and a public host name, so the account cannot choose where a click
// lands on the reader's own machine or network.
func linkTarget(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 2000 {
		return "", false
	}
	for _, c := range s {
		if unicode.IsSpace(c) || unicode.IsControl(c) {
			return "", false
		}
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || !publicHost(u.Hostname()) {
		return "", false
	}
	return mdURL.Replace(s), true
}

// localSuffixes are the endings set aside for names that only mean something
// on a local network.
var localSuffixes = []string{"localhost", "local", "internal", "lan", "home", "corp", "arpa"}

// publicHost reports whether a host name can be a public one: at least two
// labels, the last of them letters (or punycode for letters) and not reserved
// for local use. An IP address never passes, in any spelling: every form of
// an IPv4 address ends in a number, a bare number is one label, and an IPv6
// address has no dot before its end or ends in a number too.
func publicHost(hostname string) bool {
	labels := strings.Split(strings.ToLower(strings.TrimSuffix(hostname, ".")), ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if label == "" {
			return false
		}
	}
	last := labels[len(labels)-1]
	if !strings.HasPrefix(last, "xn--") {
		if len(last) < 2 {
			return false
		}
		for _, c := range last {
			if c < 'a' || c > 'z' {
				return false
			}
		}
	}
	return !slices.Contains(localSuffixes, last)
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

// codeSpanIf is codeSpan for a value that may not have been read. An empty
// code span is two backticks in a cell, which reads as a value that was read
// and found blank: a different thing, and one of them is the whole point of
// these sections.
func codeSpanIf(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return codeSpan(s)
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
