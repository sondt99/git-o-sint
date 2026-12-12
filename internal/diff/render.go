package diff

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sondt99/gosint/internal/model"
)

// listCap bounds every list in the Markdown output. An account that joins a
// large organization brings thousands of repositories into view at once, and
// a report that long is a report nobody reads. The JSON output is never cut.
const listCap = 40

// JSON writes the result as indented JSON.
func JSON(w io.Writer, r Result) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// Markdown writes the result for a person to read.
//
// The order is the point. The caveats come before any change, because a list
// of addresses that went away means something else once the reader knows the
// newer scan never collected addresses. A section with no change is not
// mentioned at all, and the last line names every section that was compared
// and found identical, so that silence is never ambiguous.
func Markdown(w io.Writer, r Result) error {
	m := &md{}
	m.line("# Changes for %s: %s to %s", escape(r.Target), runLabel(r.From, "older scan"), runLabel(r.To, "newer scan"))
	m.line("")
	m.caveats(r)
	if !r.Changed() {
		m.line("Nothing that could be compared differs between the two scans.")
		m.line("")
	}
	m.repos(r.Repos)
	m.orgs(r.Orgs)
	// Access sits with the organizations, ahead of everything else that can
	// carry a finding. Both answer where the account works, and an
	// organization's repositories the account has been let into with no
	// public membership is the strongest thing two scans can show, so it is
	// not left for a reader to reach after the lists of addresses and keys.
	m.access(r.Access)
	m.advisories(r.Advisories)
	m.emails(r.Emails)
	m.identities(r.Identities)
	m.keys(r.Keys)
	// Beside the keys the profile lists: a key the account signs with and
	// has stopped listing is read against that list.
	m.signing(r.Signing)
	// Three more sections that can carry a finding of their own come next: an
	// account elsewhere that is now proven, a branch somebody rewrote, a
	// rename. The lists that are only lists follow the measured sections.
	m.elsewhere(r.Presence)
	m.removedCommits(r.Removed)
	m.snapshots(r.Snapshots)
	m.relations(r.Relations)
	m.contributions(r.Contribs)
	m.packages(r.Packages)
	m.issues(r.Issues)
	m.mentions(r.Mentions)
	m.discussions(r.Discussions)
	m.extras(r.Extras)
	m.counters(r.Counters)
	m.footer(r)
	_, err := io.WriteString(w, m.b.String())
	return err
}

// md collects the document, so a failed write surfaces once at the end and
// not after half a report has gone out.
type md struct{ b strings.Builder }

func (m *md) line(format string, args ...any) { fmt.Fprintf(&m.b, format+"\n", args...) }

func (m *md) bullets(items []string) {
	for i, item := range items {
		if i == listCap {
			m.line("- and %d more, all of them in the JSON output (--format json)", len(items)-listCap)
			break
		}
		m.line("- %s", item)
	}
	m.line("")
}

func lines[T any](refs []T, line func(T) string) []string {
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, line(r))
	}
	return out
}

func (m *md) caveats(r Result) {
	if len(r.Caveats) == 0 {
		return
	}
	m.line("## Read this first")
	m.line("")
	for _, c := range r.Caveats {
		// Text is this package's own wording and goes out as written. The
		// evidence quotes the scans, so it is escaped like any other text the
		// scanned account had a hand in.
		m.line("- %s", c.Text)
		for _, e := range c.Evidence {
			m.line("  - %s", escape(e))
		}
	}
	m.line("")
	if r.From.ID != 0 && r.To.ID != 0 {
		m.line("Each scan lists its own warnings in full: `gosint show %d` and `gosint show %d`.", r.From.ID, r.To.ID)
		m.line("")
	}
}

func (m *md) repos(c RepoChanges) {
	if len(c.Added)+len(c.Removed)+len(c.Renamed) == 0 {
		return
	}
	m.line("## Repositories")
	m.line("")
	if len(c.Renamed) > 0 {
		m.line("**Renamed or transferred: %d.** The same repository under another name. "+
			"GitHub's own number for it did not change, which is how it is known to be one repository and not two.", len(c.Renamed))
		m.line("")
		m.bullets(lines(c.Renamed, func(r RepoRename) string {
			return escape(r.From.FullName) + " is now " + repoLine(r.To)
		}))
	}
	if len(c.Added) > 0 {
		m.line("**Newly visible: %d.** A repository comes into view when it is created, made public, renamed or transferred in. "+
			"Its creation date tells a new one from an old one that surfaced.%s", len(c.Added),
			repoNotes(c.Added,
				" An organization repository also appears when a membership becomes public.",
				" A repository known only from commits also appears when the commit sample reaches it."))
		m.line("")
		m.bullets(lines(c.Added, repoLine))
	}
	if len(c.Removed) > 0 {
		m.line("**No longer visible: %d.** That can mean deleted, renamed, transferred or made private. "+
			"The scans cannot tell which, so none of them is claimed.%s", len(c.Removed),
			repoNotes(c.Removed,
				" An organization repository also drops out when a membership stops being public.",
				" A repository known only from commits also drops out when the commit sample moves on."))
		m.line("")
		m.bullets(lines(c.Removed, repoLine))
	}
}

// repoNotes adds the sentence for each kind of repository that is actually in
// the list, so an account with only its own repositories is not told about
// organizations.
func repoNotes(refs []RepoRef, org, seen string) string {
	var hasOrg, hasSeen bool
	for _, r := range refs {
		switch strings.ToLower(r.Relation) {
		case "org":
			hasOrg = true
		case "contributed":
			hasSeen = true
		}
	}
	out := ""
	if hasOrg {
		out += org
	}
	if hasSeen {
		out += seen
	}
	return out
}

func repoLine(r RepoRef) string {
	var facts []string
	switch strings.ToLower(r.Relation) {
	case "":
	case "owned":
		facts = append(facts, "owned")
	case "org":
		facts = append(facts, "organization repository")
	case "contributed":
		facts = append(facts, "known only from commits")
	case "collaborator":
		facts = append(facts, "another account's, as a collaborator")
	default:
		facts = append(facts, escape(r.Relation))
	}
	if r.Fork {
		facts = append(facts, "fork")
	}
	if !r.CreatedAt.IsZero() {
		facts = append(facts, "created "+day(r.CreatedAt))
	}
	return escape(r.FullName) + paren(facts)
}

func (m *md) orgs(c OrgChanges) {
	if len(c.NewlyInferred)+len(c.Added)+len(c.Removed)+len(c.MembershipChanged) == 0 {
		return
	}
	m.line("## Organizations")
	m.line("")
	if len(c.NewlyInferred) > 0 {
		m.line("**Newly inferred: %d.** The newer scan found commits into these organizations, which the account does not list publicly "+
			"and the older scan did not tie to it. Each one is a lead, not a confirmed membership.", len(c.NewlyInferred))
		m.line("")
		m.bullets(lines(c.NewlyInferred, func(o OrgRef) string {
			facts := named(o.Name)
			if o.RepoCount > 0 {
				facts = append(facts, "commits into "+plural(o.RepoCount, "repository", "repositories")+" there")
			}
			return escape(o.Login) + paren(facts)
		}))
	}
	if len(c.Added) > 0 {
		m.line("**Newly listed: %d.** The account now shows these memberships publicly.", len(c.Added))
		m.line("")
		m.bullets(lines(c.Added, func(o OrgRef) string { return escape(o.Login) + paren(named(o.Name)) }))
	}
	if len(c.Removed) > 0 {
		m.line("**No longer listed or inferred: %d.** A public membership that disappears may have ended, or may only have been made private.", len(c.Removed))
		m.line("")
		m.bullets(lines(c.Removed, func(o OrgRef) string {
			return escape(o.Login) + paren(append(named(o.Name), "was "+escape(o.Membership)))
		}))
	}
	if len(c.MembershipChanged) > 0 {
		m.line("**Membership changed: %d**", len(c.MembershipChanged))
		m.line("")
		m.bullets(lines(c.MembershipChanged, func(ch MembershipChange) string {
			return escape(ch.Login) + paren(named(ch.Name)) + ": " + escape(ch.From) + " to " + escape(ch.To)
		}))
	}
}

// access writes the repositories where GitHub marks the account as standing
// above a contributor.
//
// One rule binds every line of it. The collaborator mark means the account
// has been given access, which is true of an outside collaborator and of a
// member who does not show the membership, and GitHub does not say which. So
// no line here calls a collaborator a member, and no line calls a row that
// left the list access that ended.
func (m *md) access(c AccessChanges) {
	if len(c.NewUnlisted)+len(c.Added)+len(c.StandingChanged)+len(c.Unmarked)+len(c.Gone) == 0 {
		return
	}
	m.line("## Access to repositories")
	m.line("")
	m.line("GitHub marks every thread and comment with the standing its author has in the repository, and anyone can read the mark. " +
		"A scan reads it off the threads and comments it holds. The collaborator mark means the account has been given access: " +
		"that is true of an outside collaborator and of a member of the owning organization who does not show the membership, and GitHub does not say which.")
	m.line("")
	if len(c.NewUnlisted) > 0 {
		m.line("**Given access to an organization's repositories, with no public membership: %d.** This is the strongest finding a comparison of two scans can carry. "+
			"The newer scan found the account marked as a collaborator in these repositories and the older scan did not, "+
			"and the organization that owns them does not list the account among its public members. "+
			"Where a row says the older scan read a thread there with no such mark, the standing is known to have risen between the two scans. "+
			"Where it does not, the older scan held nothing in that repository to read the mark from, so the access may be older than that scan.", len(c.NewUnlisted))
		m.line("")
		m.bullets(lines(c.NewUnlisted, accessLine))
	}

	// The two directions between member and collaborator mean opposite
	// things, so each gets its own list and its own sentence.
	var unshown, shown, other []AccessStandingChange
	for _, ch := range c.StandingChanged {
		switch {
		// A collaborator row whose owner still lists the account as a public
		// member would contradict the sentence above the first list, so that
		// one is left to the plain list.
		case isMember(ch.From) && isCollaborator(ch.To) && (ch.ToOrgPublic == nil || !*ch.ToOrgPublic):
			unshown = append(unshown, ch)
		case isCollaborator(ch.From) && isMember(ch.To):
			shown = append(shown, ch)
		default:
			other = append(other, ch)
		}
	}
	if len(unshown) > 0 {
		m.line("**No longer shown as a public member, still marked as having access: %d.** The older scan found the account marked as a public member of the organization that owns these repositories, "+
			"and the newer scan finds it marked as a collaborator there. A membership made private reads this way, and so does a member who left and was kept on with access: GitHub does not say which.", len(unshown))
		m.line("")
		m.bullets(lines(unshown, standingChangeLine))
	}
	if len(shown) > 0 {
		m.line("**Now shown as a public member: %d.** The older scan found the account marked as a collaborator in these repositories, "+
			"and the newer scan finds it marked as a public member of the organization that owns them. "+
			"A membership that was there all along and has now been made public reads this way, and so does a new one: GitHub does not say which.", len(shown))
		m.line("")
		m.bullets(lines(shown, standingChangeLine))
	}
	if len(other) > 0 {
		label := "Standing changed"
		if len(unshown)+len(shown) > 0 {
			label = "Standing changed in another way"
		}
		m.line("**%s: %d**", label, len(other))
		m.line("")
		m.bullets(lines(other, standingChangeLine))
	}
	if len(c.Unmarked) > 0 {
		m.line("**No longer marked above a contributor: %d.** The older scan listed these repositories. The newer scan read a thread the account opened in each of them, "+
			"and it carries no mark above a contributor. The mark on a thread is its author's standing when the scan reads it, not when the thread was written, "+
			"so this is the standing that changed and not the sample.", len(c.Unmarked))
		m.line("")
		m.bullets(lines(c.Unmarked, accessWasLine))
	}
	if len(c.Added) > 0 {
		m.line("**Newly listed: %d.** Repositories where the newer scan found the account standing above a contributor and the older scan did not. "+
			"A row arrives when the standing rises, and also when the newer scan reads a thread the older one did not reach: "+
			"a row that says the older scan read a thread there with no such mark is the first case, and the others cannot be told apart.", len(c.Added))
		m.line("")
		m.bullets(lines(c.Added, accessLine))
	}
	if len(c.Gone) > 0 {
		m.line("**No longer listed: %d.** The mark is read off the threads and comments a scan holds, and those are capped lists, "+
			"so a repository drops out when the threads that carried the mark fall outside what the newer scan read. "+
			"The newer scan read no standing of the account's in these repositories at all, so this is most likely the sample moving, and it says nothing about the access itself.", len(c.Gone))
		m.line("")
		m.bullets(lines(c.Gone, accessWasLine))
	}
}

// accessLine is one repository as the newer scan found it.
func accessLine(r AccessRef) string {
	facts := accessFacts(r)
	if r.WasLower {
		facts = append(facts, "the older scan read a thread there with no such mark")
	}
	return escape(r.Repo) + paren(facts)
}

// accessWasLine is one repository as the older scan found it. The words say
// whose finding it is, so that nothing on the line reads as true today.
func accessWasLine(r AccessRef) string {
	facts := accessFacts(r)
	facts[0] = "in the older scan: " + facts[0]
	return escape(r.Repo) + paren(facts)
}

func accessFacts(r AccessRef) []string {
	facts := []string{standingWords(r.Standing)}
	// The owner's member list is what a collaborator row is read against. For
	// any other standing it adds nothing: a member row is a public membership
	// already, and the owner of a repository is not on a list.
	if isCollaborator(r.Standing) {
		facts = append(facts, listingWords(r.OrgPublic, r.Owner))
	}
	if r.Threads > 0 {
		facts = append(facts, "marked on "+plural(r.Threads, "thread or comment", "threads or comments"))
	}
	return append(facts, firstLast(r.FirstSeen, r.LastSeen, "seen")...)
}

// firstLast writes when something was first and last observed. It is one
// fact when only one day is known or both fall on the same day: the same date
// printed twice would suggest a span that nobody measured.
func firstLast(first, last time.Time, verb string) []string {
	switch {
	case first.IsZero() && last.IsZero():
		return nil
	case first.IsZero():
		return []string{verb + " " + day(last)}
	case last.IsZero() || day(first) == day(last):
		return []string{verb + " " + day(first)}
	}
	return []string{"first " + verb + " " + day(first), "last " + verb + " " + day(last)}
}

func standingChangeLine(ch AccessStandingChange) string {
	return escape(ch.Repo) + ": was " + standingThen(ch.From, ch.FromOrgPublic, ch.Owner) +
		", now " + standingThen(ch.To, ch.ToOrgPublic, ch.Owner)
}

func isMember(standing string) bool {
	return strings.EqualFold(strings.TrimSpace(standing), model.StandingMember)
}

// standingWords says what a standing is, in the words the report of a scan
// uses for it. The words for a collaborator stop at "has been given access"
// because that is where GitHub's mark stops. A standing this version does not
// know is quoted and not passed off as one it does.
func standingWords(standing string) string {
	switch strings.ToLower(strings.TrimSpace(standing)) {
	case model.StandingCollaborator:
		return "has been given access"
	case model.StandingMember:
		return "public member of the organization that owns it"
	case model.StandingOwner:
		return "owns the repository"
	case "":
		return "no standing recorded"
	}
	return "marked " + quoted(standing)
}

// standingThen is the same thing as one side of "was this, now that". The
// answer of the owner's member list goes with a collaborator mark when a scan
// has it, because that answer is half of what such a row says.
func standingThen(standing string, orgPublic *bool, owner string) string {
	switch strings.ToLower(strings.TrimSpace(standing)) {
	case model.StandingCollaborator:
		if orgPublic == nil {
			return "given access"
		}
		return "given access and " + listingWords(orgPublic, owner)
	case model.StandingMember:
		return "a public member of the owning organization"
	case model.StandingOwner:
		return "the owner of the repository"
	case "":
		return "of no recorded standing"
	}
	return "marked " + quoted(standing)
}

// listingWords keeps the three answers about the owner's public member list
// apart. Not checked is not the same as not listed, and only the second makes
// a collaborator row access with no public membership.
func listingWords(orgPublic *bool, owner string) string {
	list := "the owner's public member list"
	if o := strings.TrimSpace(owner); o != "" {
		list = "the public member list of " + escape(o)
	}
	switch {
	case orgPublic == nil:
		// One phrase for both things nil can mean: an owner that is not an
		// organization has no list, and an organization's may not have been
		// asked for.
		return "no public member list was checked for its owner"
	case *orgPublic:
		return "in " + list
	}
	return "not in " + list
}

func (m *md) advisories(c AdvisoryChanges) {
	if len(c.Added)+len(c.Removed) == 0 {
		return
	}
	m.line("## Advisories")
	m.line("")
	if len(c.Added) > 0 {
		m.line("**Newly credited: %d**", len(c.Added))
		m.line("")
		m.bullets(lines(c.Added, advisoryLine))
	}
	if len(c.Removed) > 0 {
		m.line("**No longer credited: %d.** An advisory leaves the list when it is withdrawn, when the credit is taken off it, "+
			"or when the credit search stops returning it.", len(c.Removed))
		m.line("")
		m.bullets(lines(c.Removed, advisoryLine))
	}
}

func advisoryLine(a AdvisoryRef) string {
	var facts []string
	for _, f := range []string{a.CVEID, a.Severity, a.TargetRole} {
		if f != "" {
			facts = append(facts, escape(f))
		}
	}
	if !a.PublishedAt.IsZero() {
		facts = append(facts, "published "+day(a.PublishedAt))
	}
	if a.Inferred {
		facts = append(facts, "listed by id only")
	}
	out := escape(a.GHSAID) + paren(facts)
	repo := strings.TrimPrefix(strings.TrimPrefix(a.Repository, "https://github.com/"), "http://github.com/")
	if repo != "" {
		out += " in " + escape(repo)
	}
	if a.Summary != "" {
		out += ": " + escape(a.Summary)
	}
	return out
}

func (m *md) emails(c EmailChanges) {
	if len(c.Added)+len(c.Removed) == 0 {
		return
	}
	m.line("## Email addresses")
	m.line("")
	if len(c.Added) > 0 {
		m.line("**New: %d**", len(c.Added))
		m.line("")
		m.bullets(lines(c.Added, emailLine))
	}
	if len(c.Removed) > 0 {
		m.line("**No longer seen: %d.** An address drops out when nothing the newer scan read carries it any more. "+
			"That includes older commits falling outside what a scan reads, so it is no proof the address was given up.", len(c.Removed))
		m.line("")
		m.bullets(lines(c.Removed, emailLine))
	}
}

func emailLine(e EmailRef) string {
	var facts []string
	if len(e.Sources) > 0 {
		facts = append(facts, "seen in "+escape(strings.Join(e.Sources, ", ")))
	}
	return escape(e.Address) + paren(inferred(facts, e.Inferred))
}

func (m *md) identities(c IdentityChanges) {
	if len(c.Added)+len(c.Removed) == 0 {
		return
	}
	m.line("## Other accounts")
	m.line("")
	if len(c.Added) > 0 {
		m.line("**New candidates: %d.** A candidate is another account a pivot reached. "+
			"One marked inferred shares a name or an id trail with the account, which is a lead and not an identification.", len(c.Added))
		m.line("")
		m.bullets(lines(c.Added, identityLine))
	}
	if len(c.Removed) > 0 {
		m.line("**No longer found: %d**", len(c.Removed))
		m.line("")
		m.bullets(lines(c.Removed, identityLine))
	}
}

func identityLine(i IdentityRef) string {
	who := escape(i.Login)
	var facts []string
	switch {
	case i.Login != "" && i.UserID != 0:
		facts = append(facts, "account id "+strconv.FormatInt(i.UserID, 10))
	case i.Login != "":
	case i.UserID != 0:
		who = "account id " + strconv.FormatInt(i.UserID, 10) + ", login not resolved"
	default:
		who = "an account with no login recorded"
	}
	if i.Pivot != "" {
		facts = append(facts, escape(i.Pivot)+" pivot")
	}
	if i.Via != "" {
		facts = append(facts, "via "+escape(i.Via))
	}
	return who + paren(inferred(facts, i.Inferred))
}

func (m *md) keys(c KeyChanges) {
	if len(c.Added)+len(c.Removed) == 0 {
		return
	}
	m.line("## Published keys")
	m.line("")
	if len(c.Added) > 0 {
		m.line("**Newly published: %d**", len(c.Added))
		m.line("")
		m.bullets(lines(c.Added, keyLine))
	}
	if len(c.Removed) > 0 {
		m.line("**No longer published: %d**", len(c.Removed))
		m.line("")
		m.bullets(lines(c.Removed, keyLine))
	}
}

func keyLine(k KeyRef) string {
	parts := []string{escape(k.Kind)}
	if k.Algorithm != "" {
		parts = append(parts, escape(k.Algorithm))
	}
	if k.Fingerprint != "" {
		parts = append(parts, escape(k.Fingerprint))
	} else {
		parts = append(parts, "with no fingerprint on record")
	}
	var facts []string
	if k.BitLength > 0 {
		facts = append(facts, strconv.Itoa(k.BitLength)+" bit")
	}
	if !k.CreatedAt.IsZero() {
		facts = append(facts, "created "+day(k.CreatedAt))
	}
	return strings.Join(parts, " ") + paren(facts)
}

// signing writes the keys read out of the signatures on the account's
// commits. What the profile says about a key both scans read leads, because
// it is the one change here that does not depend on which commits a scan
// happened to read.
func (m *md) signing(c SigningChanges) {
	if len(c.Unlisted)+len(c.Listed)+len(c.Added)+len(c.Web)+c.Gone == 0 {
		return
	}
	m.line("## Signing keys")
	m.line("")
	m.line("Keys read out of the signatures on the account's commits. They follow the commits a scan read, which is a sample of them, " +
		"so a key can come or go between two scans without the account having changed how it signs.")
	m.line("")
	if len(c.Unlisted) > 0 {
		m.line("**No longer listed on the profile: %d.** Both scans read commits signed with these keys. The account's profile listed them in the older scan and does not in the newer one: "+
			"the account has stopped listing a key its commits are signed with. A key leaves a profile when it is rotated or removed, and the scans cannot say which.", len(c.Unlisted))
		m.line("")
		m.bullets(lines(c.Unlisted, func(k SigningKeyRef) string { return signingLine(k, false) }))
	}
	if len(c.Listed) > 0 {
		m.line("**Now listed on the profile: %d.** Both scans read commits signed with these keys. The account's profile did not list them in the older scan and does in the newer one: "+
			"a key the account already signed with has been put on its profile.", len(c.Listed))
		m.line("")
		m.bullets(lines(c.Listed, func(k SigningKeyRef) string { return signingLine(k, false) }))
	}
	if len(c.Added) > 0 {
		m.line("**New: %d.** Keys the newer scan read out of signatures and the older scan did not. "+
			"A first use dated before the older scan is a key that was already in use then, in commits that scan did not read.", len(c.Added))
		m.line("")
		m.bullets(lines(c.Added, func(k SigningKeyRef) string { return signingLine(k, true) }))
	}
	if len(c.Web) > 0 {
		// Measured: the commits that carry this key include pull requests
		// merged in the browser by squashing, which keep the author of the
		// pull request and not the person who pressed the button. So the key
		// arriving is not announced as anything the account did.
		m.line("**Signed with GitHub's own key: %d.** New to the newer scan, and no key of the account's. GitHub signs with its own key what is committed in the browser on its website. "+
			"That includes a pull request of the account's that somebody else merged there by squashing it, so it does not show the account itself at the browser.", len(c.Web))
		m.line("")
		m.bullets(lines(c.Web, func(k SigningKeyRef) string { return signingLine(k, false) }))
	}
	if c.Gone > 0 {
		m.line("%s the older scan read out of signatures %s not in the newer one. A key leaves the list when the commits signed with it fall outside what the newer scan read, "+
			"which is the sample moving and not a key given up.", plural(c.Gone, "key", "keys"), isAre(c.Gone))
		m.line("")
	}
}

// signingLine is one key. listing adds what the profile says about it, for
// the lists whose heading does not say so already. The three answers are kept
// apart: a listing that could not be checked is neither of the other two.
func signingLine(k SigningKeyRef, listing bool) string {
	var facts []string
	if k.Commits > 0 {
		facts = append(facts, plural(k.Commits, "commit", "commits"))
	}
	facts = append(facts, firstLast(k.FirstUsed, k.LastUsed, "used")...)
	if listing {
		switch {
		case k.Listed == nil:
			facts = append(facts, "whether the profile lists it could not be checked")
		case *k.Listed:
			facts = append(facts, "listed on the profile")
		default:
			facts = append(facts, "not listed on the profile")
		}
	}
	return signingKind(k.Kind) + " " + escape(k.Key) + paren(facts)
}

// signingKind names a kind of key for a reader. One this version does not
// know is printed as the record has it.
func signingKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "pgp":
		return "PGP"
	case "ssh":
		return "SSH"
	case "x509":
		return "X.509"
	case "web":
		return "GitHub's own key"
	case "":
		return "key of no recorded kind"
	}
	return escape(kind)
}

func (m *md) elsewhere(c PresenceChanges) {
	if len(c.Added)+len(c.Removed)+len(c.BasisChanged) == 0 {
		return
	}
	m.line("## Accounts elsewhere")
	m.line("")
	var stronger, weaker []PresenceBasisChange
	for _, ch := range c.BasisChanged {
		if ch.Stronger {
			stronger = append(stronger, ch)
		} else {
			weaker = append(weaker, ch)
		}
	}
	if len(stronger) > 0 {
		// "About an account elsewhere", because the comparison as a whole has
		// a stronger one since the access section arrived, and two sections
		// cannot each claim to be the strongest thing in the document.
		m.line("**Tied to the account more strongly than before: %d.** This is the strongest finding a comparison of two scans can carry about an account elsewhere. "+
			"An account that was only a shared name and now carries a proof is a lead that has become a fact: the two accounts answer for each other.", len(stronger))
		m.line("")
		m.bullets(lines(stronger, basisLine))
	}
	if len(weaker) > 0 {
		m.line("**Tied less strongly than before: %d.** What used to tie the two no longer does. A proof that has stopped verifying is the case to read closely: "+
			"the proof may have been taken down, the account there may have changed hands, or it may never have been the same person.", len(weaker))
		m.line("")
		m.bullets(lines(weaker, basisLine))
	}
	if len(c.Added) > 0 {
		m.line("**New: %d.** Each one says what ties it to the account. A shared name is a lead to check; a proof is a finding.", len(c.Added))
		m.line("")
		m.bullets(lines(c.Added, presenceLine))
	}
	if len(c.Removed) > 0 {
		m.line("**No longer found: %d.** An account elsewhere drops out when the service stops answering, when it is renamed or taken down, "+
			"or when the link that pointed at it was edited away. Which of those it was is not something two scans can say.", len(c.Removed))
		m.line("")
		m.bullets(lines(c.Removed, presenceLine))
	}
}

func basisLine(ch PresenceBasisChange) string {
	return presenceName(ch.Platform, ch.Handle, ch.URL) + ": was " + basisWords(ch.From) + ", now " + basisWords(ch.To)
}

func presenceLine(p PresenceRef) string {
	facts := []string{basisWords(p.Basis)}
	if p.Via != "" {
		facts = append(facts, "read from "+escape(p.Via))
	}
	out := presenceName(p.Platform, p.Handle, p.URL) + paren(inferred(facts, p.Inferred))
	if n := strings.TrimSpace(p.Name); n != "" && !strings.EqualFold(n, p.Handle) {
		out += ", named " + escape(n)
	}
	return out
}

// presenceName names one account on one service the way the report keys it:
// by its handle, or by its address when it has no handle.
func presenceName(platform, handle, url string) string {
	who := escape(strings.TrimSpace(handle))
	if who == "" {
		who = escape(strings.TrimSpace(url))
	}
	if who == "" {
		return escape(platform)
	}
	return escape(platform) + " " + who
}

// basisWords says in a sentence what a basis is. The constants are short
// enough to print, and printing them would leave the reader to work out which
// of two rows is the stronger claim.
func basisWords(basis string) string {
	switch strings.ToLower(strings.TrimSpace(basis)) {
	case model.BasisProof:
		return "a proof both sides can be checked against"
	case model.BasisLogin:
		return "a sign-in with this GitHub account"
	case model.BasisDeclared:
		return "a link the account published itself"
	case model.BasisPackages:
		return "packages built from the account's repositories"
	case model.BasisAddress:
		return "an address the account commits under"
	case model.BasisSameName:
		return "the same name and nothing else"
	case "":
		return "no stated reason"
	}
	return escape(basis)
}

func (m *md) removedCommits(c RemovedChanges) {
	if len(c.Added)+c.Gone == 0 {
		return
	}
	m.line("## Commits a push removed")
	m.line("")
	if len(c.Added) > 0 {
		m.line("**Newly listed: %d.** A commit is listed here when a later push took it out of a branch: a force push, an amend or a reset. "+
			"One the older scan did not list means somebody rewrote a branch between the two scans, which is usually meant to unsay something. "+
			"GitHub serves such a commit by its id for as long as it keeps it, so what was taken out can still be read.", len(c.Added))
		m.line("")
		m.bullets(lines(c.Added, removedCommitLine))
	}
	if c.Gone > 0 {
		m.line("%s the older scan listed %s not in the newer one. These are read from the public events feed, which holds about 300 events "+
			"and reaches back about 90 days, so a row leaves it by ageing out of that window. That is the window moving on, not a commit coming back.",
			plural(c.Gone, "commit", "commits"), isAre(c.Gone))
		m.line("")
	}
}

func removedCommitLine(rc RemovedCommitRef) string {
	var facts []string
	if rc.Ref != "" {
		facts = append(facts, escape(rc.Ref))
	}
	if !rc.RemovedAt.IsZero() {
		facts = append(facts, "removed "+day(rc.RemovedAt))
	}
	if !rc.AuthoredAt.IsZero() {
		facts = append(facts, "authored "+day(rc.AuthoredAt))
	}
	if rc.AuthorLogin != "" {
		facts = append(facts, "by "+escape(rc.AuthorLogin))
	}
	return escape(rc.Repo) + " " + escape(rc.SHA) + paren(facts)
}

func (m *md) snapshots(c SnapshotChanges) {
	if c.NameChange == nil && c.Added+c.Gone == 0 {
		return
	}
	m.line("## Archived copies of the profile page")
	m.line("")
	if ch := c.NameChange; ch != nil {
		m.line("**The display name changed.** The newest archived copy each scan read shows a different name. " +
			"A rename is how an account stops being findable under the name people knew it by, and the archive is where the older name survives.")
		m.line("")
		m.bullets([]string{
			escape(ch.From) + paren(takenOn(ch.FromAt)) + ", in the older scan",
			escape(ch.To) + paren(takenOn(ch.ToAt)) + ", in the newer scan",
		})
	}
	if c.Added+c.Gone > 0 {
		var parts []string
		if c.Added > 0 {
			parts = append(parts, plural(c.Added, "copy", "copies")+" only the newer scan read")
		}
		if c.Gone > 0 {
			parts = append(parts, plural(c.Gone, "copy", "copies")+" only the older scan read")
		}
		m.line("%s. The archive crawls pages on its own and answers with what it has at the time, so copies coming and going is the archive working, not the account changing.",
			capitalise(strings.Join(parts, ", and ")))
		m.line("")
	}
}

func takenOn(at time.Time) []string {
	if at.IsZero() {
		return nil
	}
	return []string{"copy taken " + day(at)}
}

func (m *md) packages(c PackageChanges) {
	if len(c.Added)+len(c.Removed)+len(c.VersionChanged) == 0 {
		return
	}
	m.line("## Published packages")
	m.line("")
	if len(c.Added) > 0 {
		m.line("**New: %d**", len(c.Added))
		m.line("")
		m.bullets(lines(c.Added, packageLine))
	}
	if len(c.Removed) > 0 {
		m.line("**No longer listed: %d.** A package leaves the list when it is unpublished or yanked, and also when the repository it was tied to "+
			"is no longer in the scan, so this is not by itself a package taken down.", len(c.Removed))
		m.line("")
		m.bullets(lines(c.Removed, packageLine))
	}
	if len(c.VersionChanged) > 0 {
		m.line("**New version: %d.** The account published again between the two scans.", len(c.VersionChanged))
		m.line("")
		m.bullets(lines(c.VersionChanged, func(v PackageVersionChange) string {
			return escape(v.Registry) + " " + escape(v.Name) + ": " + escape(v.From) + " to " + escape(v.To)
		}))
	}
}

func packageLine(p PackageRef) string {
	var facts []string
	if p.Version != "" {
		facts = append(facts, "version "+escape(p.Version))
	}
	if p.Repo != "" {
		facts = append(facts, "built from "+escape(p.Repo))
	}
	return escape(p.Registry) + " " + escape(p.Name) + paren(inferred(facts, p.Inferred))
}

func (m *md) issues(c IssueChanges) {
	if len(c.Added)+len(c.Removed)+len(c.StateChanged) == 0 {
		return
	}
	m.line("## Issues")
	m.line("")
	if len(c.StateChanged) > 0 {
		m.line("**State changed: %d**", len(c.StateChanged))
		m.line("")
		m.bullets(lines(c.StateChanged, func(ch IssueStateChange) string {
			return threadName(ch.Repo, ch.Number) + paren([]string{escape(ch.From) + " to " + escape(ch.To)}) + titleSuffix(ch.Title)
		}))
	}
	if len(c.Added) > 0 {
		m.line("**New: %d**", len(c.Added))
		m.line("")
		m.bullets(lines(c.Added, issueLine))
	}
	if len(c.Removed) > 0 {
		m.line("**No longer listed: %d.** The list comes from a capped search, so a thread can leave it without being deleted or made private.", len(c.Removed))
		m.line("")
		m.bullets(lines(c.Removed, issueLine))
	}
}

func issueLine(i IssueRef) string {
	var facts []string
	if i.Role != "" {
		facts = append(facts, escape(i.Role))
	}
	if i.State != "" {
		facts = append(facts, escape(i.State))
	}
	return threadName(i.Repo, i.Number) + paren(facts) + titleSuffix(i.Title)
}

func (m *md) mentions(c ThreadChanges) {
	m.threads(c, "Threads naming the account",
		"**New: %d.** Somebody else named the account in these threads. Who wrote the mention is not something a search result says.",
		"thread")
}

func (m *md) discussions(c ThreadChanges) {
	m.threads(c, "Discussions",
		"**New: %d.** Discussions the account opened or commented in.",
		"discussion")
}

// threads writes one of the two sections that are read out of search results.
// Only arrivals are listed: both searches are capped and ordered by date, so
// a thread the newer scan does not hold is as likely to be one it never
// reached as one that went away, and listing those as gone would be a claim
// the scans cannot support.
func (m *md) threads(c ThreadChanges, heading, added, noun string) {
	if len(c.Added)+c.Gone == 0 {
		return
	}
	m.line("## %s", heading)
	m.line("")
	if len(c.Added) > 0 {
		m.line(added, len(c.Added))
		m.line("")
		m.bullets(lines(c.Added, threadLine))
	}
	if c.Gone > 0 {
		m.line("%s the older scan listed %s not in the newer one. They are not listed: the search behind them is capped and ordered, "+
			"so a %s leaving it is not a %s that went away.", plural(c.Gone, noun, noun+"s"), isAre(c.Gone), noun, noun)
		m.line("")
	}
}

func threadLine(t ThreadRef) string {
	var facts []string
	if t.Kind != "" {
		facts = append(facts, threadKind(t.Kind))
	}
	if t.Author != "" {
		facts = append(facts, "opened by "+escape(t.Author))
	}
	return threadName(t.Repo, t.Number) + paren(facts) + titleSuffix(t.Title)
}

// threadKind writes the kind of thread, or the account's part in it, as
// words. The values a collector writes are known here, and the one that is
// two words with an underscore between them reads badly once escaped.
func threadKind(kind string) string {
	if strings.EqualFold(kind, "pull_request") {
		return "pull request"
	}
	return escape(kind)
}

func threadName(repo string, number int) string {
	return escape(repo) + " \\#" + strconv.Itoa(number)
}

func titleSuffix(title string) string {
	if strings.TrimSpace(title) == "" {
		return ""
	}
	return ": " + escape(title)
}

func (m *md) extras(c ExtrasChanges) {
	if len(c.Text)+len(c.Lists)+len(c.Counts) == 0 {
		return
	}
	m.line("## What the account says about itself")
	m.line("")
	m.line("These are the parts of a profile the account edits itself. The status line and the pinned list are changed often, " +
		"so what follows is a list of changes and not a list of findings.")
	m.line("")
	items := make([]string, 0, len(c.Text)+len(c.Lists)+len(c.Counts))
	for _, t := range c.Text {
		items = append(items, t.Field+": "+quoted(t.From)+" to "+quoted(t.To))
	}
	for _, l := range c.Lists {
		var parts []string
		if len(l.Added) > 0 {
			parts = append(parts, "added "+escapeAll(l.Added))
		}
		if len(l.Removed) > 0 {
			parts = append(parts, "no longer there: "+escapeAll(l.Removed))
		}
		items = append(items, l.Field+": "+strings.Join(parts, "; "))
	}
	for _, n := range c.Counts {
		items = append(items, fmt.Sprintf("%s: %d to %d (%+d)", n.Field, n.From, n.To, n.Change))
	}
	m.bullets(items)
}

// escapeAll prints a handful of values from a list field, capped, because a
// list of sponsored accounts can run to hundreds.
func escapeAll(values []string) string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		out = append(out, escape(v))
	}
	return strings.Join(capped(out, maxListed), ", ")
}

func quoted(s string) string {
	if strings.TrimSpace(s) == "" {
		return "nothing"
	}
	return "\"" + escape(s) + "\""
}

func (m *md) relations(c RelationChanges) {
	if len(c.Entered)+len(c.Dropped)+len(c.Moves) == 0 {
		return
	}
	m.line("## Relationships")
	m.line("")
	m.line("A score is a weighted sum of measured interactions, not a measurement of a real relationship.")
	m.line("")
	if len(c.Entered) > 0 {
		m.line("**New in the ranking: %d**", len(c.Entered))
		m.line("")
		m.bullets(lines(c.Entered, relationLine))
	}
	if len(c.Dropped) > 0 {
		m.line("**No longer in the ranking: %d.** The ranking keeps only the highest scores and is built from capped lists, "+
			"so an account can leave it without anything between the two accounts having changed.", len(c.Dropped))
		m.line("")
		m.bullets(lines(c.Dropped, relationLine))
	}
	if len(c.Moves) > 0 {
		m.line("**Largest score changes: %d**", len(c.Moves))
		m.line("")
		m.line("| Account | Score | Change | Strength |")
		m.line("|---|---|---:|---|")
		for _, v := range c.Moves {
			strength := escape(v.ToBand)
			if v.FromBand != v.ToBand {
				strength = escape(v.FromBand) + " to " + escape(v.ToBand)
			}
			m.line("| %s | %s to %s | %s | %s |", escape(v.Login), num(v.FromScore), num(v.ToScore), signed(v.Change), strength)
		}
		m.line("")
		if c.MoreMoves > 0 {
			m.line("%s moved by less and %s not listed.", plural(c.MoreMoves, "more account", "more accounts"), isAre(c.MoreMoves))
			m.line("")
		}
	}
}

func relationLine(r RelationRef) string {
	facts := []string{"score " + num(r.Score)}
	if r.Band != "" {
		facts = append(facts, escape(r.Band))
	}
	return escape(r.Login) + paren(named(r.Name)) + ": " + strings.Join(inferred(facts, r.Inferred), ", ")
}

func (m *md) contributions(c ContribChanges) {
	if len(c.Years)+len(c.NewYears) == 0 {
		return
	}
	m.line("## Contributions by year")
	m.line("")
	private := false
	if len(c.Years) > 0 {
		m.line("| Year | Commits | Pull requests | Reviews | Private (count only) |")
		m.line("|---:|---|---|---|---|")
		for _, y := range c.Years {
			m.line("| %d | %s | %s | %s | %s |", y.Year, deltaCell(y.Commits), deltaCell(y.PRs), deltaCell(y.Reviews), deltaCell(y.Private))
			private = private || y.Private.Change != 0
		}
		m.line("")
	}
	for _, y := range c.NewYears {
		m.line("%d began after the older scan: %s, %s, %s, %s.", y.Year,
			plural(y.Commits, "commit", "commits"), plural(y.PRs, "pull request", "pull requests"),
			plural(y.Reviews, "review", "reviews"), plural(y.Private, "private contribution", "private contributions"))
		m.line("")
		private = private || y.Private != 0
	}
	if private {
		m.line("Private contributions are a count GitHub publishes. What they were, and where, is never visible.")
		m.line("")
	}
}

func deltaCell(d Delta) string {
	if d.Change == 0 {
		return strconv.Itoa(d.To)
	}
	return fmt.Sprintf("%d to %d (%+d)", d.From, d.To, d.Change)
}

func (m *md) counters(changes []CounterChange) {
	if len(changes) == 0 {
		return
	}
	m.line("## Counters")
	m.line("")
	m.line("| Counter | Collector | Older | Newer | Change |")
	m.line("|---|---|---:|---:|---:|")
	for _, c := range changes {
		change := fmt.Sprintf("%+d", c.Change)
		if c.FromText != c.ToText {
			// The two numbers count different things, the repositories in
			// one language and then in another, so their difference is not
			// a quantity of anything.
			change = ""
		}
		m.line("| %s | %s | %s | %s | %s |", escape(c.Label), escape(c.Collector), counterCell(c.FromText, c.From), counterCell(c.ToText, c.To), change)
	}
	m.line("")
}

func counterCell(text string, value int) string {
	if text == "" {
		return strconv.Itoa(value)
	}
	return escape(text) + " (" + strconv.Itoa(value) + ")"
}

func (m *md) footer(r Result) {
	m.line("---")
	m.line("")
	// A reader who sees no profile section could take it that the profile
	// did not change. It was not looked at, which is a different statement.
	// Starred repositories and recent activity are left out on purpose: both
	// turn over by themselves and would bury everything above. So do the
	// daily calendar and the tallies of the accounts around this one. Each
	// reason is kept next to the list, so a reader looking for a section
	// finds here why it is not above.
	m.line("Not covered by this comparison: profile fields, commits, pull requests, releases, gists, social accounts and pages elsewhere that link to the account. " +
		"Neither are the commit authors GitHub ties to no account, deployments, star lists and the files in other people's repositories that name the account: " +
		"nothing was asked of those yet. " +
		"Starred repositories and recent activity are left out deliberately: an account stars things constantly and its events feed turns over in about 90 days, " +
		"so comparing either would list hundreds of arrivals and departures that mean nothing. " +
		"The daily contribution calendar and the tallies of what the accounts around this one say about themselves are left out for the same reason: " +
		"the calendar gains a day every day, and a tally moves whenever one of those accounts edits its own profile. All of these are in each scan in full.")
	m.line("")
	same := "nothing"
	if ids := r.Identical(); len(ids) > 0 {
		same = strings.Join(ids, ", ")
	}
	m.line("Compared and found identical: %s.", same)
}

func runLabel(r Run, fallback string) string {
	name := fallback
	if r.ID != 0 {
		name = "run " + strconv.FormatInt(r.ID, 10)
	}
	if r.StartedAt.IsZero() {
		return name
	}
	return name + " (" + r.StartedAt.UTC().Format("2006-01-02 15:04 UTC") + ")"
}

func day(t time.Time) string { return t.UTC().Format("2006-01-02") }

func named(name string) []string {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	return []string{escape(name)}
}

// inferred marks a record the scan deduced instead of being told. The two
// must never read alike.
func inferred(facts []string, yes bool) []string {
	if yes {
		return append(facts, "inferred")
	}
	return facts
}

func paren(facts []string) string {
	if len(facts) == 0 {
		return ""
	}
	return " (" + strings.Join(facts, ", ") + ")"
}

func isAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

// num prints a score. Scores are whole numbers today, and one decimal is
// enough if a weight ever stops being one.
func num(v float64) string {
	r := math.Round(v*10) / 10
	if r == 0 {
		return "0"
	}
	return strconv.FormatFloat(r, 'f', -1, 64)
}

func signed(v float64) string {
	s := num(v)
	if v > 0 && s != "0" {
		return "+" + s
	}
	return s
}

// escape makes text the scanned account chose safe to print.
//
// Almost every string in a report was picked by the account being scanned:
// repository names, organization names, display names. The output is usually
// opened in a Markdown previewer, where an image reference is fetched the
// moment the file is viewed, which tells whoever planted it that somebody is
// looking. Otherwise it is read in a terminal, where a control character can
// rewrite what is on screen. So Markdown syntax is backslash escaped, angle
// brackets become entities so that no HTML survives, and anything that is not
// printable text becomes a space.
func escape(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		switch {
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case strings.ContainsRune("\\`*_[]()!#|", r):
			b.WriteByte('\\')
			b.WriteRune(r)
		case unprintable(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// unprintable reports the characters that change how a line is laid out
// rather than what it says: control characters, which include the line
// breaks, the two Unicode line separators, and the bidirectional overrides
// that can make a name display as something other than what it is.
func unprintable(r rune) bool {
	switch {
	case unicode.IsControl(r):
		return true
	case r == 0x2028, r == 0x2029:
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}
