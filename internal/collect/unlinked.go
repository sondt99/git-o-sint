package collect

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/limiter"
	"github.com/sondt99/gosint/internal/model"
)

// Unlinked reads, out of the account's own repositories, the commit authors
// that GitHub ties to no account at all.
//
// Every other source in a scan goes through accounts: a commit is found
// because GitHub linked it to the target. A commit made on a machine whose
// git carried an address the account never registered is linked to nobody,
// so none of those sources can see it. The contributor list can, when it is
// asked for anonymous contributors too: such authors come back as rows of
// their own, with the name and the address the commits carry.
//
// In a person's own repository such a row is very often the person, on a
// work laptop or under an old address. It is as often a passer-by who sent
// one patch. So a row is taken for the account only when something ties it:
// an address the report already holds as the account's, or a name the
// account goes by. Everybody else is listed by name and count, and their
// address is never recorded.
//
// Measured on 2026-12-12, with a token and without one:
//   - GET /repos/{owner}/{repo}/contributors?anon=1 answers 200 to a caller
//     with no token. Accounts and anonymous authors come in one list, most
//     commits first. An anonymous row is {type:"Anonymous", name, email,
//     contributions} and nothing else. 7 of the first 100 rows of a large
//     well known repository were anonymous, 17 of the 61 of a personal one.
//   - A row is a pair: one address stood in two rows under two names, and
//     one name in two rows under two addresses.
//   - A repository with no commits answers 204 with no body, one with a very
//     large history 403 ("too large to list contributors"), a missing one 404.
type Unlinked struct{}

// Name implements Collector.
func (Unlinked) Name() string { return "unlinked" }

const (
	unlinkedSource = "GET /repos/%s/contributors?anon=1"

	// The two reasons a row is taken for the account. They are written into
	// the report: see model.UnlinkedAuthor.Match.
	unlinkedByAddress = "address"
	unlinkedByName    = "name"

	// unlinkedNameMax bounds a name, which is free text typed into git.
	unlinkedNameMax = 120
	// How long a name of one word has to be before it ties a row to the
	// account: see unlinkedNameCounts.
	unlinkedNameLetters  = 5
	unlinkedNameUnspaced = 3
	// unlinkedNamed is how many repositories one warning names before it
	// counts the rest.
	unlinkedNamed = 5
)

// unlinkedRow is one entry of the contributor list. An account has a login;
// an anonymous author has a name and an address in its place.
type unlinkedRow struct {
	Type          string `json:"type"`
	Login         string `json:"login"`
	Name          string `json:"name"`
	Email         string `json:"email"`
	Contributions int    `json:"contributions"`
}

// ownRepo is one repository the account itself owns, with the address its
// records are asked under.
type ownRepo struct {
	model.Repo
	// name is the repository's name as its full name writes it. The record's
	// own Name field is empty on a repository known only by its full name.
	name string
	// path is "/repos/{owner}/{name}", each part escaped.
	path string
}

// ownRepoSet is what the report holds of the account's own repositories. The
// unlinked authors and the footprint are both read from it.
type ownRepoSet struct {
	repos []ownRepo
	// private counts repositories marked private. The report refuses them at
	// its door, so one can only be here out of a report saved by an older
	// version. It is never asked about.
	private int
	// listed is false when the repository list was never read, which is not
	// the same as an account that has no repository.
	listed bool
}

// ownRepoName is what a repository's name may look like. It goes into the
// path of a request, so anything else is not asked about.
var ownRepoName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// readOwnRepos takes the account's own repositories out of the report.
//
// The owner is read from the full name, because that is what the request is
// built from, and it has to be the account itself. The inventory also holds
// repositories of organizations the account belongs to and repositories it
// was only added to: their unlinked authors and their sites are somebody
// else's. A name that merely resembles the account's (a prefix, a suffix,
// another owner with a repository named after it) is not the account.
func readOwnRepos(t *Task) ownRepoSet {
	var out ownRepoSet
	seen := make(map[string]bool)
	for _, r := range t.SnapshotRepos() {
		owner, name, ok := splitRepo(r.FullName)
		if !ok || r.Relation != "owned" || !strings.EqualFold(owner, t.Target) {
			continue
		}
		if !ownRepoName.MatchString(name) || name == "." || name == ".." {
			continue
		}
		key := strings.ToLower(r.FullName)
		if seen[key] {
			continue
		}
		seen[key] = true
		out.listed = true
		if r.Private {
			out.private++
			continue
		}
		out.repos = append(out.repos, ownRepo{Repo: r, name: name, path: "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)})
	}
	if !out.listed {
		out.listed = planHasCollector(t, Repos{}.Name())
	}
	return out
}

// namedRepos joins repository names for a warning: the first few by name,
// the rest as a count.
func namedRepos(names []string, shown int) string {
	if len(names) <= shown {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:shown], ", "), len(names)-shown)
}

// Collect implements Collector.
func (u Unlinked) Collect(ctx context.Context, t *Task) error {
	limit := t.Opts.UnlinkedRepos
	if limit <= 0 {
		t.Warn(u.Name(), "commit authors that GitHub ties to no account were not read in this scan")
		return nil
	}

	own := readOwnRepos(t)
	if own.private > 0 {
		t.Withheld(u.Name(), "%d private repository/repositories were not asked for their authors: only the scanning token can see them", own.private)
	}
	// A fork carries the history of the project it was forked from, so the
	// unlinked authors in it are that project's people and say nothing about
	// the account.
	var todo []ownRepo
	for _, r := range own.repos {
		if !r.Fork {
			todo = append(todo, r)
		}
	}
	if len(todo) == 0 {
		if !own.listed {
			t.Warn(u.Name(), "the account's repositories were not listed in this scan, so there was none to read unlinked authors from")
			return nil
		}
		t.Note(u.Name(), "the account owns no public repository that is not a fork, so there is nowhere an unlinked author of its own could be")
		return nil
	}

	// Most recently pushed first: when the cap bites, the repositories the
	// account works in now are the ones read. An archived repository is kept,
	// it still lists its authors and an old repository is where an old
	// address would be. Size zero goes last. Measured: every repository with
	// no commits has that size, though not every repository of that size is
	// empty, and with no token the whole collector is one request.
	sort.SliceStable(todo, func(i, j int) bool {
		a, b := todo[i], todo[j]
		if (a.SizeKB == 0) != (b.SizeKB == 0) {
			return b.SizeKB == 0
		}
		if !a.PushedAt.Equal(b.PushedAt) {
			return a.PushedAt.After(b.PushedAt)
		}
		return strings.ToLower(a.FullName) < strings.ToLower(b.FullName)
	})
	candidates := len(todo)
	if len(todo) > limit {
		todo = todo[:limit]
	}

	known := readUnlinkedKnown(t)
	if !planHasCollector(t, Emails{}.Name()) {
		t.Warn(u.Name(), "the account's addresses and the names on its commits were not gathered in this scan, so an unlinked author could only be matched against the name on the profile and the login: fewer are taken for the account than would be")
	}

	var (
		rows []model.UnlinkedAuthor
		// read counts the repositories whose list answered, empty or not.
		read, matched int
		// printed and withheld are the addresses that went into the report
		// and those that did not. One address can stand in several rows.
		printed  = make(map[string]bool)
		withheld = make(map[string]bool)
		// cut names the repositories whose list ran past the page read.
		cut, gone, refused []string
		failed             int
		firstFailure       error
		// stopped is how many repositories were left when the allowance ran out.
		stopped int
	)

repos:
	for i, r := range todo {
		if ctx.Err() != nil {
			break
		}
		t.Say(u.Name(), "reading the authors of %s (%d of %d)", r.FullName, i+1, len(todo))
		// One page. The list is ordered by commits, so the page read is the
		// hundred most active authors, and a longer list is said to be longer.
		list, more, err := readList[unlinkedRow](ctx, t, u.Name(), "the contributors of "+r.FullName, r.path+"/contributors?anon=1&per_page=100", 1)
		switch {
		case err != nil && ctx.Err() != nil:
			// Not a failure of the request: the scan was stopped under it.
			break repos
		case errors.Is(err, limiter.ErrExhausted):
			// Every later request would be refused the same way.
			stopped = len(todo) - i
			break repos
		case errors.Is(err, ghclient.ErrNotFound):
			gone = append(gone, r.FullName)
			continue
		case errors.Is(err, ghclient.ErrForbidden):
			refused = append(refused, r.FullName)
			continue
		case err != nil:
			failed++
			if firstFailure == nil {
				firstFailure = err
			}
			continue
		}
		// A repository with no commits answers with no rows at all, which is
		// an answer: it has no authors of any kind.
		read++
		if more {
			cut = append(cut, r.FullName)
		}
		source := fmt.Sprintf(unlinkedSource, r.FullName)
		for _, row := range list {
			// An account is the business of every other collector.
			if !strings.EqualFold(row.Type, "Anonymous") || row.Login != "" {
				continue
			}
			rec, address := known.record(r.FullName, source, row)
			if rec.Match != "" {
				matched++
			}
			if rec.Email != "" {
				printed[rec.Email] = true
			} else if address != "" {
				withheld[address] = true
			}
			rows = append(rows, rec)
		}
	}

	// A row that was not matched can share its address with one that was.
	// That address is in the report, so it is not counted as left out.
	leftOut := 0
	for address := range withheld {
		if !printed[address] {
			leftOut++
		}
	}

	// Kept on a cancelled scan too: what was read is true. When no list
	// answered, whatever an earlier scan stored is left alone.
	if read > 0 {
		t.SetUnlinked(rows)
	}

	if candidates > len(todo) {
		t.Warn(u.Name(), "unlinked authors were read from %d of the account's %d repositories that are not forks, the most recently pushed of those that hold anything first: the other %d were not asked", len(todo), candidates, candidates-len(todo))
	}
	if len(cut) > 0 {
		t.Warn(u.Name(), "only the 100 most active contributors were read from %s, so an unlinked author with fewer commits there is missing", namedRepos(cut, unlinkedNamed))
	}
	if len(gone) > 0 {
		t.Warn(u.Name(), "GitHub answered 404 for the contributors of %s: gone or private since the repository list was read, so nothing was read there", namedRepos(gone, unlinkedNamed))
	}
	if len(refused) > 0 {
		t.Warn(u.Name(), "GitHub refused to list the contributors of %s, which is what it does when a history is too large to list, so the unlinked authors there are missing", namedRepos(refused, unlinkedNamed))
	}
	if failed > 0 {
		t.Warn(u.Name(), "the contributors of %d repository/repositories could not be read (the first failure: %v), so the unlinked authors there are missing", failed, firstFailure)
	}
	if stopped > 0 {
		t.Warn(u.Name(), "the request allowance ran out with %d repository/repositories still to read, so the unlinked authors there are missing", stopped)
	}
	if leftOut > 0 {
		t.Withheld(u.Name(), "%d address(es) of unlinked authors were left out: nothing ties those authors to this account, and other people's addresses are not collected", leftOut)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	// No counter for a read that never happened, or that was cut short: a
	// zero would say that the repositories hold no unlinked author.
	if read > 0 {
		t.AddStats(
			model.Stat{Label: "Repositories read for unlinked authors", Value: read,
				Note: fmt.Sprintf("of the account's %d own repositories that are not forks, the most recently pushed first, and of each its 100 most active contributors", candidates)},
			model.Stat{Label: "Unlinked authors", Value: len(rows),
				Note: "pairs of a name and an address that committed there and belong to no GitHub account. One person under two addresses is two of them"},
			model.Stat{Label: "Unlinked authors taken for the account", Value: matched,
				Note: "by an address the report already ties to the account, or by a name it goes by. Their addresses are leads to check: they are not added to the account's list of addresses"},
		)
	}
	return nil
}

// unlinkedKnown is what the report already holds that can tie an unlinked
// author to the account. Each entry carries the words that say where it was
// read, for the note on the row it matches.
type unlinkedKnown struct {
	// addresses are the account's own, as emailNormalise writes them.
	addresses map[string]string
	// names are the names the account goes by, folded by unlinkedNameKey.
	names map[string]string
}

// readUnlinkedKnown gathers the account's own addresses and names.
//
// The addresses are the report's list of them. That list holds only what is
// the account's own: what its profile and its keys publish and what the
// commits GitHub attributes to it carry. Other people's addresses, seen in
// co-author trailers, are counted there and never listed.
//
// The names are the ones those addresses were seen under, the name on the
// profile, and the login, which a good many people also use as their name in
// git. The list of candidate other accounts is not read: a name there is
// either the profile's name again or the display name of somebody the scan
// only suspects, and that is not a name this account was seen committing
// under.
func readUnlinkedKnown(t *Task) unlinkedKnown {
	k := unlinkedKnown{addresses: make(map[string]string), names: make(map[string]string)}
	name := func(raw, where string) {
		key := unlinkedNameKey(raw)
		if _, have := k.names[key]; key != "" && !have {
			k.names[key] = where
		}
	}
	if p := t.SnapshotProfile(); p != nil {
		name(p.Name, "the name on its profile")
		if address := emailNormalise(p.Email); address != "" {
			k.addresses[address] = "its profile publishes it"
		}
	}
	for _, em := range t.SnapshotEmails() {
		address := emailNormalise(em.Address)
		if address == "" {
			continue
		}
		if _, have := k.addresses[address]; !have {
			k.addresses[address] = unlinkedOrigin(em)
		}
		for _, n := range em.Names {
			name(n, "a name it commits under")
		}
	}
	name(t.Target, "its login")
	return k
}

// unlinkedOrigin says how the report came by one of the account's addresses,
// by the strongest of its sources.
func unlinkedOrigin(em model.Email) string {
	origin := "commits GitHub attributes to it carry it"
	for _, s := range em.Sources {
		switch s.Kind {
		case "profile":
			return "its profile publishes it"
		case "gpg":
			origin = "a key it published carries it"
		}
	}
	return origin
}

// unlinkedNameKey folds a name for comparison: its case, the space around it
// and runs of space inside it.
func unlinkedNameKey(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), " "))
}

// unlinkedNameCounts reports whether a name says enough to tie a row to the
// account. Two words do, and so does one word of five letters or more. A
// shorter single word ("root", "user", "dev", a first name of four letters)
// is a name a great many people commit under, and matching on it would hand
// the account other people's commits.
//
// A name written in Han, kana or Hangul counts from three characters. Those
// scripts put no space between the parts of a name, a full name in them is
// two to four characters long, and five would never be reached.
func unlinkedNameCounts(key string) bool {
	words := strings.Fields(key)
	if len(words) != 1 {
		return len(words) > 1
	}
	letters, unspaced := 0, true
	for _, r := range words[0] {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			continue
		}
		letters++
		unspaced = unspaced && unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
	}
	if unspaced {
		return letters >= unlinkedNameUnspaced
	}
	return letters >= unlinkedNameLetters
}

// unlinkedAddressLike finds an address written where a name goes. Git takes
// anything for a name, and a good many people type their address into it.
var unlinkedAddressLike = regexp.MustCompile(`[^\s<>()\[\]"',;:@]+@[^\s<>()\[\]"',;:@]+`)

// record turns one anonymous row into a report row. address is the row's
// address when it was NOT written into the record, for the count of those
// left out.
//
// The address is kept only on a row taken for the account. On any other row
// it is somebody else's, and so is an address typed where the name goes: the
// name is then left out with it.
func (k unlinkedKnown) record(repo, source string, row unlinkedRow) (rec model.UnlinkedAuthor, address string) {
	name := strings.Join(strings.Fields(row.Name), " ")
	if r := []rune(name); len(r) > unlinkedNameMax {
		name = string(r[:unlinkedNameMax]) + "..."
	}
	address = emailNormalise(row.Email)
	rec = model.UnlinkedAuthor{Repo: repo, Name: name, Commits: max(row.Contributions, 0)}

	if origin, own := k.addresses[address]; own && address != "" {
		rec.Match, rec.Email = unlinkedByAddress, address
		rec.Prov = Prov(source, model.Inferred, fmt.Sprintf(
			"GitHub links these commits to no account, and yet the address on them is one the report already holds as this account's: %s. An address on a commit is whatever its author typed, so this is a lead that the commits are the account's own and not proof of it", origin))
		return rec, ""
	}
	key := unlinkedNameKey(row.Name)
	if where, goesBy := k.names[key]; goesBy && unlinkedNameCounts(key) {
		rec.Match, rec.Email = unlinkedByName, address
		rec.Prov = Prov(source, model.Inferred, fmt.Sprintf(
			"these commits are in the account's own repository under %s, and their address belongs to no GitHub account. That makes the address a lead to one more address of the account's own, and no more than a lead: a name is free text that anyone can write on a commit", where))
		return rec, ""
	}

	if found := unlinkedAddressLike.FindString(name); found != "" {
		rec.Name = ""
		if address == "" {
			address = emailNormalise(found)
		}
	}
	rec.Prov = Prov(source, model.Verified,
		"GitHub lists this author among the repository's contributors whose commit address belongs to no account. Nothing ties the name to the account, so it is somebody else or unknown, and the address was not recorded")
	return rec, address
}
