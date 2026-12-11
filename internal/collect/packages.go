package collect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/outside"
)

// Packages finds what is published to package registries from the account's
// repositories: npm, PyPI and crates.io.
//
// No registry can be asked "what is built from this GitHub account", so each
// is read the way it allows, and the three ways are not worth the same:
//
//   - crates.io signs its users in with GitHub. The crates of the account it
//     reports for this name are the account's, stated by the registry.
//   - npm has no search by repository. It is searched for the account's name
//     and for the packages a registry account of that name maintains, and a
//     package is kept only when its own repository link is one of the
//     account's repositories. That link is the publisher's word.
//   - PyPI has no search at all that helps. The account's Python
//     repositories are looked up by name, and a package of that name is kept
//     only when its own links point back at the account.
//
// Measured on 2026-12-11:
//
//   - npm searched for the name alone found 20 of one account's packages in
//     the 250 results it returns at most, and the maintainer: qualifier found
//     108 in its first 250. The qualifier compares case and registry names
//     are lower case. A name of several words matched 24906 packages, so the
//     total of the name search says little.
//   - Three of those 20 were copies published by somebody else that still
//     named the account's repository as their source. That is why an npm row
//     is inferred and never verified.
//   - A package published through a trusted workflow has "GitHub Actions" as
//     its publisher, which is not an account on the registry.
//   - npm sends one field as a number in one result and as text in the next,
//     and a monthly download count above four thousand million. crates.io
//     refuses a page of more than 100. PyPI answers a name in any spelling.
//   - PyPI names the accounts that own a project. Its author is free text
//     and is as often empty, with the name inside the address field instead.
type Packages struct{}

// Name implements Collector.
func (Packages) Name() string { return "packages" }

const (
	npmSource        = "GET https://registry.npmjs.org/-/v1/search?text={name} and text=maintainer:{registry account}"
	pypiSource       = "GET https://pypi.org/pypi/{repository name}/json"
	cratesListSource = "GET https://crates.io/api/v1/crates?user_id={id of the account on crates.io}"

	// npmPageSize is the most the search returns at once: asked for 251, it
	// sent 250.
	npmPageSize = 250
	// npmAccountPages is how deep one registry account's packages are read.
	// A thousand covers every person's account looked at. The accounts with
	// more are the shared ones of large projects, where the shortfall is
	// recorded.
	npmAccountPages = 4
	// cratesPageSize is the most crates.io allows: a page of 250 was
	// refused with a 400.
	cratesPageSize = 100
	cratesPages    = 5
	// pypiGiveUpAfter ends the lookups after this many failures in a row. A
	// registry that is down fails each one the same way, after its timeout.
	pypiGiveUpAfter = 3
	// What a registry sends as a description or an author is somebody's free
	// text, and is cut to a length that is still a description.
	packageTextMax   = 300
	packageAuthorMax = 120

	npmCopyCaveat     = "the package names this repository as its source. That is the publisher's own statement and the registry does not check it: a copy published by somebody else keeps the same link"
	pypiCaveat        = "found by the repository's name: PyPI has a package of that name whose own links point at this repository. The links and the publisher are what the package says about itself. The publisher is free text typed by whoever uploaded it, and PyPI checks neither"
	cratesOwnedNote   = "listed by crates.io among the crates of the account that signs in with this GitHub account, whose GitHub id is the account's own"
	cratesUncheckedID = "listed by crates.io among the crates of the account it reports for this name. The GitHub id behind that account could not be compared in this scan, so it may be an earlier holder of the name"
)

// packageRepos is what the report knows about the account's own repositories.
type packageRepos struct {
	// gathered is false when the repository list was never read, which is
	// not the same as an account that has none.
	gathered bool
	// known maps "owner/name" in lower case to the name as GitHub writes it.
	known map[string]string
	// python holds the account's own Python repositories that are not
	// forks, most starred first.
	python []model.Repo
}

// readPackageRepos takes the account's own repositories out of the report.
// One it was only added to, or that belongs to an organization, is somebody
// else's to publish from.
func readPackageRepos(t *Task) packageRepos {
	out := packageRepos{known: make(map[string]string)}
	for _, r := range t.SnapshotRepos() {
		if r.Relation != "owned" || !strings.EqualFold(r.Owner, t.Target) {
			continue
		}
		out.gathered = true
		out.known[strings.ToLower(r.FullName)] = r.FullName
		// A fork is somebody else's project: a package of its name on PyPI
		// is theirs to have published.
		if !r.Fork && strings.EqualFold(r.Language, "Python") {
			out.python = append(out.python, r)
		}
	}
	if !out.gathered {
		out.gathered = planHasCollector(t, Repos{}.Name())
	}
	sort.SliceStable(out.python, func(i, j int) bool {
		if out.python[i].Stars != out.python[j].Stars {
			return out.python[i].Stars > out.python[j].Stars
		}
		return strings.ToLower(out.python[i].Name) < strings.ToLower(out.python[j].Name)
	})
	return out
}

// name returns "owner/name" the way GitHub writes it when the repository is
// one the report holds, and the way the link wrote it otherwise.
func (r packageRepos) name(owner, repo string) (full string, held bool) {
	full = owner + "/" + repo
	if canonical, ok := r.known[strings.ToLower(full)]; ok {
		return canonical, true
	}
	return full, false
}

// Collect implements Collector.
func (p Packages) Collect(ctx context.Context, t *Task) error {
	if t.outsideOff(p.Name(), "what the account publishes to package registries") {
		return nil
	}
	repos := readPackageRepos(t)

	registries := []struct {
		label string
		read  func(context.Context, *Task, packageRepos) ([]model.Package, bool)
	}{
		{"npm", p.npm},
		{"PyPI", p.pypi},
		{"crates.io", p.crates},
	}
	var all []model.Package
	answered := false
	for _, reg := range registries {
		if err := ctx.Err(); err != nil {
			return err
		}
		t.Say(p.Name(), "reading %s", reg.label)
		found, ok := reg.read(ctx, t, repos)
		if err := ctx.Err(); err != nil {
			return err
		}
		all = append(all, found...)
		answered = answered || ok
	}
	if !answered {
		// Nothing was learned, so whatever an earlier scan stored stays.
		return nil
	}

	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Registry != all[j].Registry {
			return all[i].Registry < all[j].Registry
		}
		if a, b := strings.ToLower(all[i].Name), strings.ToLower(all[j].Name); a != b {
			return a < b
		}
		return all[i].Name < all[j].Name
	})
	t.SetPackages(all)
	t.Note(p.Name(), "how the registries were read: npm by the account's name and by the registry accounts that maintain what was found (it has no search by repository), PyPI by the names of the account's own Python repositories, crates.io by the account that signs in with this GitHub account. A package published under another name by an account of another name is not found this way")
	return nil
}

// npmSearch is one page of the registry's search. The total is a pointer
// because an answer without one is not a search result, and reading it as
// "0 found" would turn an error page into an empty registry.
type npmSearch struct {
	Objects []json.RawMessage `json:"objects"`
	Total   *int              `json:"total"`
}

// npmAccount is a registry account as a search result carries it. The result
// puts an address beside every name. There is no field for it here, so it is
// never decoded and cannot reach the report.
type npmAccount struct {
	Username string `json:"username"`
	// Trusted is present when the package was published by a workflow and
	// not by a person signed in to the registry.
	Trusted json.RawMessage `json:"trustedPublisher"`
}

type npmObject struct {
	Package struct {
		Name        string `json:"name"`
		Version     string `json:"version"`
		Description string `json:"description"`
		Date        string `json:"date"`
		Links       struct {
			Repository string `json:"repository"`
		} `json:"links"`
		Publisher   *npmAccount  `json:"publisher"`
		Maintainers []npmAccount `json:"maintainers"`
	} `json:"package"`
	Downloads struct {
		Monthly serviceCount `json:"monthly"`
	} `json:"downloads"`
}

var (
	npmPackageName = regexp.MustCompile(`^(?:@[A-Za-z0-9~._-]+/)?[A-Za-z0-9~._-]{1,214}$`)
	// npmAccountName keeps out what is not an account, "GitHub Actions"
	// for one, before a name is shown as one or searched for.
	npmAccountName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~-]{0,99}$`)
)

// npm reads the packages on npm that name one of the account's repositories
// as their source, and from them works out which registry account is most
// likely the account's own.
func (p Packages) npm(ctx context.Context, t *Task, repos packageRepos) ([]model.Package, bool) {
	kept := make(map[string]model.Package)
	answered, unreadable := false, 0

	keep := func(raw json.RawMessage) {
		var o npmObject
		if err := json.Unmarshal(raw, &o); err != nil {
			unreadable++
			return
		}
		owner, repo, ok := npmLinkRepo(o.Package.Links.Repository)
		if !ok || !strings.EqualFold(owner, t.Target) {
			return
		}
		name := strings.TrimSpace(o.Package.Name)
		if !npmPackageName.MatchString(name) {
			unreadable++
			return
		}
		full, held := repos.name(owner, repo)
		note := npmCopyCaveat
		publisher := ""
		if pub := o.Package.Publisher; pub != nil {
			switch {
			case len(pub.Trusted) > 0 && string(pub.Trusted) != "null":
				note += ". Published by an automated workflow, not from a registry account"
			case npmAccountName.MatchString(pub.Username):
				publisher = pub.Username
			}
		}
		if repos.gathered && !held {
			note += ". The repository is not among those read in this scan"
		}
		var maintainers []string
		for _, m := range o.Package.Maintainers {
			if npmAccountName.MatchString(m.Username) && !listHasFold(maintainers, m.Username) {
				maintainers = append(maintainers, m.Username)
			}
		}
		kept[name] = model.Package{
			Registry: "npm", Name: name, Version: elsewhereClip(o.Package.Version, 60),
			Description: elsewhereClip(o.Package.Description, packageTextMax),
			URL:         "https://www.npmjs.com/package/" + name, Repo: full,
			Publisher: publisher, Maintainers: maintainers,
			Downloads: o.Downloads.Monthly.count(), UpdatedAt: serviceTime(o.Package.Date),
			Prov: Prov(npmSource, model.Inferred, note+". Downloads are for the last month"),
		}
	}

	// search runs one query. The caller words what a shortfall means, since
	// only it knows what the query was for. A query that fails is the last
	// one sent: the registry is one service, and its failing is said once.
	down := false
	search := func(text string, pages int, what string, short func(total, read int) string) {
		if down || ctx.Err() != nil {
			return
		}
		read, total, err := p.npmQuery(ctx, t, text, pages, keep)
		if ctx.Err() != nil {
			return
		}
		switch {
		case err != nil && read == 0:
			down = true
			t.Warn(p.Name(), "npm: %s could not be read (%v). The registry was not asked again in this scan, so packages it would have listed are missing", what, err)
			return
		case err != nil:
			down = true
			t.Warn(p.Name(), "npm: %s stopped after %d of %d results (%v). The registry was not asked again in this scan, so packages it would have listed are missing", what, read, total, err)
		case total > read:
			t.Warn(p.Name(), "npm: %s", short(total, read))
		}
		answered = true
	}

	search(t.Target, 1, "the search for the account's name", func(total, read int) string {
		return fmt.Sprintf("the search for the account's name matched %d packages and the best %d were read. npm cannot be searched by repository, so a package built from one of the account's repositories may be among the rest", total, read)
	})

	// The qualifier compares case, and registry names are lower case.
	asked := make(map[string]bool)
	account := func(name string) {
		asked[strings.ToLower(name)] = true
		search("maintainer:"+name, npmAccountPages, "the list of packages the registry account "+name+" maintains", func(total, read int) string {
			return fmt.Sprintf("the registry account %s maintains %d packages and %d were read, so a package it publishes from one of the account's repositories may be missing", name, total, read)
		})
	}
	account(strings.ToLower(t.Target))
	// The account often goes by another name on the registry. The packages
	// found by the name search say which, and that account is then asked
	// for the rest: measured, this took one account from 9 packages to 45.
	if likely, _ := npmLikelyOwn(kept, t.Target); likely != "" && !asked[strings.ToLower(likely)] {
		account(likely)
	}
	if ctx.Err() != nil {
		return nil, false
	}
	if unreadable > 0 {
		t.Warn(p.Name(), "npm: %d search result(s) could not be read and were skipped", unreadable)
	}
	if !answered {
		return nil, false
	}

	out := make([]model.Package, 0, len(kept))
	for _, pkg := range kept {
		out = append(out, pkg)
	}
	if likely, n := npmLikelyOwn(kept, t.Target); likely != "" {
		t.AddPresence(model.Presence{
			Platform: "npm", Handle: likely, URL: "https://www.npmjs.com/~" + likely,
			Detail: fmt.Sprintf("maintains %d of the %d packages on npm that name one of the account's repositories as their source", n, len(out)),
			Basis:  model.BasisPackages, Via: "npm registry",
			Prov: Prov(npmSource, model.Inferred,
				"worked out, not stated by anyone: this registry account publishes or maintains most of the packages that point at the account's repositories. A registry account is not tied to a GitHub account, and a copy published by somebody else points at the same repository"),
		})
	}
	t.AddStats(model.Stat{Label: "Packages on npm", Value: len(out),
		Note: "packages whose own repository link is one of the account's repositories. The link is the publisher's word"})
	return out, true
}

// npmQuery reads one search, page by page. read is how many results were
// looked at and total how many the registry says there are.
func (p Packages) npmQuery(ctx context.Context, t *Task, text string, pages int, keep func(json.RawMessage)) (read, total int, err error) {
	for page := 0; page < pages; page++ {
		v := url.Values{}
		v.Set("text", text)
		v.Set("size", strconv.Itoa(npmPageSize))
		if page > 0 {
			v.Set("from", strconv.Itoa(page*npmPageSize))
		}
		var res npmSearch
		if err := t.Outside.GetJSON(ctx, "https://registry.npmjs.org/-/v1/search?"+v.Encode(), &res); err != nil {
			return read, total, err
		}
		if res.Total == nil {
			return read, total, errors.New("registry.npmjs.org answered without a total, which is not a search result")
		}
		total = max(*res.Total, 0)
		for _, raw := range res.Objects {
			keep(raw)
		}
		read += len(res.Objects)
		if len(res.Objects) == 0 || read >= total {
			break
		}
	}
	return read, total, nil
}

// npmLikelyOwn picks the registry account that publishes or maintains most of
// the packages found, and says how many. It answers nothing when no account
// has more than half of them, or when several are level and none carries the
// account's name: naming one of them then would be a coin toss.
func npmLikelyOwn(pkgs map[string]model.Package, target string) (string, int) {
	count := make(map[string]int)
	spelled := make(map[string]string)
	for _, pkg := range pkgs {
		names := append([]string{pkg.Publisher}, pkg.Maintainers...)
		seen := make(map[string]bool)
		for _, name := range names {
			key := strings.ToLower(name)
			if name == "" || seen[key] {
				continue
			}
			seen[key] = true
			count[key]++
			if _, ok := spelled[key]; !ok || name < spelled[key] {
				spelled[key] = name
			}
		}
	}
	best, level := 0, 0
	for _, n := range count {
		switch {
		case n > best:
			best, level = n, 1
		case n == best:
			level++
		}
	}
	if best == 0 || best*2 <= len(pkgs) {
		return "", 0
	}
	if level > 1 {
		if key := strings.ToLower(target); count[key] == best {
			return spelled[key], best
		}
		return "", 0
	}
	for key, n := range count {
		if n == best {
			return spelled[key], best
		}
	}
	return "", 0
}

// pypiProject is the part of a PyPI project that is read. Its author_email
// is decoded only for the display name packages put there, and what is kept
// of it goes through pypiAuthor, which takes every address out.
type pypiProject struct {
	Info *struct {
		Name        string         `json:"name"`
		Version     string         `json:"version"`
		Summary     string         `json:"summary"`
		Author      string         `json:"author"`
		AuthorEmail string         `json:"author_email"`
		HomePage    string         `json:"home_page"`
		ProjectURLs map[string]any `json:"project_urls"`
	} `json:"info"`
	Ownership struct {
		Roles []struct {
			User string `json:"user"`
		} `json:"roles"`
	} `json:"ownership"`
	URLs []struct {
		Uploaded string `json:"upload_time_iso_8601"`
	} `json:"urls"`
}

var (
	pypiName        = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)
	pypiSeparators  = regexp.MustCompile(`[-_.]+`)
	pypiAccountName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
)

// pypiNormalise spells a name the way PyPI compares names: lower case, with
// any run of hyphens, underscores and dots as one hyphen. It answers nothing
// for a name PyPI could not hold, which is then not asked about.
func pypiNormalise(name string) string {
	name = pypiSeparators.ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "-")
	if !pypiName.MatchString(name) {
		return ""
	}
	return name
}

// pypi looks up the account's own Python repositories on PyPI by name.
func (p Packages) pypi(ctx context.Context, t *Task, repos packageRepos) ([]model.Package, bool) {
	if !repos.gathered {
		t.Warn(p.Name(), "PyPI was not checked: the account's repositories were not read in this scan, and PyPI can only be asked about a repository by its name")
		return nil, false
	}
	type lookup struct{ name, repo string }
	var lookups []lookup
	seen := make(map[string]bool)
	for _, r := range repos.python {
		if name := pypiNormalise(r.Name); name != "" && !seen[name] {
			seen[name] = true
			lookups = append(lookups, lookup{name, r.Name})
		}
	}
	if len(lookups) == 0 {
		t.AddStats(model.Stat{Label: "Packages on PyPI", Value: 0,
			Note: "the account has no Python repository of its own to look up by name"})
		return nil, true
	}
	limit := t.Opts.PackageRepos
	if limit <= 0 {
		t.Warn(p.Name(), "PyPI was not checked: this scan was set to look up none of the account's %d Python repositories by name", len(lookups))
		return nil, false
	}
	if len(lookups) > limit {
		t.Warn(p.Name(), "PyPI: %d of the account's %d Python repositories were looked up by name, the most starred first. The other %d were not, so a package published from one of them is missing",
			limit, len(lookups), len(lookups)-limit)
		lookups = lookups[:limit]
	}

	var out []model.Package
	asked, failed, inARow := 0, 0, 0
	var firstErr error
	for _, l := range lookups {
		var res pypiProject
		err := t.Outside.GetJSON(ctx, "https://pypi.org/pypi/"+l.name+"/json", &res)
		if ctx.Err() != nil {
			return nil, false
		}
		asked++
		if errors.Is(err, outside.ErrNotFound) {
			inARow = 0
			continue
		}
		if err == nil && res.Info == nil {
			err = errors.New("pypi.org answered without the project's record, which is not its answer")
		}
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			// A registry that is down fails every lookup the same way,
			// each after its full timeout.
			if inARow++; inARow >= pypiGiveUpAfter {
				break
			}
			continue
		}
		inARow = 0
		full, ok := pypiRepoOf(res, t.Target, l.repo, repos)
		if !ok {
			// A package of the same name that points elsewhere is
			// somebody else's package.
			continue
		}
		name := strings.TrimSpace(res.Info.Name)
		if pypiNormalise(name) != l.name {
			name = l.name
		}
		var maintainers []string
		for _, role := range res.Ownership.Roles {
			if pypiAccountName.MatchString(role.User) && !listHasFold(maintainers, role.User) {
				maintainers = append(maintainers, role.User)
			}
		}
		var updated time.Time
		for _, file := range res.URLs {
			if at := serviceTime(file.Uploaded); at.After(updated) {
				updated = at
			}
		}
		out = append(out, model.Package{
			Registry: "pypi", Name: name, Version: elsewhereClip(res.Info.Version, 60),
			Description: elsewhereClip(res.Info.Summary, packageTextMax),
			URL:         "https://pypi.org/project/" + l.name + "/", Repo: full,
			Publisher: pypiAuthor(res.Info.Author, res.Info.AuthorEmail), Maintainers: maintainers,
			UpdatedAt: updated, Prov: Prov(pypiSource, model.Inferred, pypiCaveat),
		})
	}
	if failed > 0 {
		left := ""
		if n := len(lookups) - asked; n > 0 {
			left = fmt.Sprintf(" The lookups stopped there, with %d repositories not asked about.", n)
		}
		t.Warn(p.Name(), "PyPI: %d of %d lookups failed (%v).%s A package published from one of those repositories is missing", failed, asked, firstErr, left)
	}
	if failed == asked {
		return out, false
	}
	t.AddStats(model.Stat{Label: "Packages on PyPI", Value: len(out),
		Note: fmt.Sprintf("of %d Python repositories looked up by name, the ones with a package of that name whose links point back at the repository", asked-failed)})
	return out, true
}

// pypiRepoOf finds the account's repository among a project's own links. The
// one the lookup started from is preferred when the project links several.
func pypiRepoOf(res pypiProject, target, wanted string, repos packageRepos) (string, bool) {
	links := []string{res.Info.HomePage}
	labels := make([]string, 0, len(res.Info.ProjectURLs))
	for label := range res.Info.ProjectURLs {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	for _, label := range labels {
		if link, ok := res.Info.ProjectURLs[label].(string); ok {
			links = append(links, link)
		}
	}
	first := ""
	for _, link := range links {
		owner, repo, ok := githubLinkRepo(link)
		if !ok || !strings.EqualFold(owner, target) {
			continue
		}
		full, _ := repos.name(owner, repo)
		if strings.EqualFold(repo, wanted) {
			return full, true
		}
		if first == "" {
			first = full
		}
	}
	return first, first != ""
}

// pypiAuthor is the author as the package states it, with every address
// taken out. The author field is as often empty, and the name is then inside
// the address field as "Name <address>".
func pypiAuthor(author, authorEmail string) string {
	for _, raw := range []string{author, authorEmail} {
		if name := withoutAddresses(raw); name != "" {
			return elsewhereClip(name, packageAuthorMax)
		}
	}
	return ""
}

// withoutAddresses drops everything in angle brackets and every word with an
// @ in it. A bracket that never closes takes the rest of the text with it.
func withoutAddresses(s string) string {
	var b strings.Builder
	depth := 0
	for _, r := range s {
		switch {
		case r == '<':
			depth++
		case r == '>':
			if depth > 0 {
				depth--
			}
		case depth == 0:
			b.WriteRune(r)
		}
	}
	var kept []string
	for _, word := range strings.Fields(b.String()) {
		if !strings.Contains(word, "@") {
			kept = append(kept, word)
		}
	}
	out := strings.ReplaceAll(strings.Join(kept, " "), " ,", ",")
	return strings.Trim(out, " ,;")
}

type cratesList struct {
	Crates []json.RawMessage `json:"crates"`
	Meta   *struct {
		Total int `json:"total"`
	} `json:"meta"`
}

type crateJSON struct {
	Name        string       `json:"name"`
	Newest      string       `json:"newest_version"`
	Max         string       `json:"max_version"`
	Description string       `json:"description"`
	Repository  string       `json:"repository"`
	Downloads   serviceCount `json:"downloads"`
	UpdatedAt   string       `json:"updated_at"`
}

var crateName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// crates lists the crates of the crates.io account that is this GitHub
// account. Whether it is, is decided by lookupCratesAccount.
func (p Packages) crates(ctx context.Context, t *Task, repos packageRepos) ([]model.Package, bool) {
	acct, err := lookupCratesAccount(ctx, t)
	if ctx.Err() != nil {
		return nil, false
	}
	if err != nil {
		t.Warn(p.Name(), "crates.io: the account could not be looked up (%v), so its crates are missing", err)
		return nil, false
	}
	stat := func(n int, note string) {
		t.AddStats(model.Stat{Label: "Packages on crates.io", Value: n, Note: note})
	}
	switch acct.Verdict {
	case cratesNobody:
		stat(0, "crates.io has no account by this name")
		return nil, true
	case cratesSomeoneElse:
		t.Note(p.Name(), "crates.io has an account named %s, but %s. Its crates are not listed", acct.Login, acct.Why)
		stat(0, "the crates.io account of this name is not this GitHub account")
		return nil, true
	}
	if acct.ID <= 0 {
		t.Warn(p.Name(), "crates.io: the account was found but the answer carried no account number, which its crates are listed by, so they are missing")
		return nil, false
	}
	conf, note := model.Verified, cratesOwnedNote
	if !acct.IDChecked {
		conf, note = model.Inferred, cratesUncheckedID
	}

	var out []model.Package
	read, total, unreadable := 0, 0, 0
	for page := 1; page <= cratesPages; page++ {
		v := url.Values{}
		v.Set("user_id", strconv.FormatInt(acct.ID, 10))
		v.Set("per_page", strconv.Itoa(cratesPageSize))
		if page > 1 {
			v.Set("page", strconv.Itoa(page))
		}
		var res cratesList
		err := t.Outside.GetJSON(ctx, "https://crates.io/api/v1/crates?"+v.Encode(), &res)
		if ctx.Err() != nil {
			return nil, false
		}
		if err == nil && res.Meta == nil {
			err = errors.New("crates.io answered without a total, which is not a list of crates")
		}
		if err != nil {
			if read == 0 {
				t.Warn(p.Name(), "crates.io: the account's crates could not be read (%v), so they are missing", err)
				return nil, false
			}
			t.Warn(p.Name(), "crates.io: the account's crates stopped after %d of %d (%v), so the rest is missing", read, total, err)
			total = read
			break
		}
		total = max(res.Meta.Total, 0)
		for _, raw := range res.Crates {
			var c crateJSON
			if err := json.Unmarshal(raw, &c); err != nil || !crateName.MatchString(c.Name) {
				unreadable++
				continue
			}
			version := c.Newest
			if version == "" {
				version = c.Max
			}
			// The list is of crates the account owns. Who pushed the newest
			// version is not in it, so the account is recorded as what the
			// list says it is, an owner, and not as the publisher.
			pkg := model.Package{
				Registry: "crates.io", Name: c.Name, Version: elsewhereClip(version, 60),
				Description: elsewhereClip(c.Description, packageTextMax),
				URL:         "https://crates.io/crates/" + c.Name, Maintainers: []string{acct.Login},
				Downloads: c.Downloads.count(), UpdatedAt: serviceTime(c.UpdatedAt),
				Prov: Prov(cratesListSource, conf, note+". Downloads are for all time"),
			}
			// The tie is the account. The repository is recorded only when
			// the crate names one of the account's own.
			if owner, repo, ok := githubLinkRepo(c.Repository); ok && strings.EqualFold(owner, t.Target) {
				pkg.Repo, _ = repos.name(owner, repo)
			}
			out = append(out, pkg)
		}
		read += len(res.Crates)
		if len(res.Crates) == 0 || read >= total {
			break
		}
	}
	if total > read {
		t.Warn(p.Name(), "crates.io: the account has %d crates and %d were read, so the rest is missing", total, read)
	}
	if unreadable > 0 {
		t.Warn(p.Name(), "crates.io: %d crate(s) could not be read and were skipped", unreadable)
	}
	if acct.IDChecked {
		stat(len(out), "crates owned by the crates.io account that signs in with this GitHub account")
	} else {
		stat(len(out), "crates owned by the crates.io account of this name, whose GitHub id could not be compared in this scan")
	}
	return out, true
}

var (
	githubLinkOwner    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
	githubLinkRepoName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	npmBareOwnerRepo   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)
)

// githubLinkPath reads a link to github.com and returns the parts of its
// path: the account, then the repository when there is one, then whatever
// follows. It answers false for anything that is not plainly a link to GitHub
// itself.
//
// It exists because the question asked of a link is always "is this the
// account's", and looking for the account's name inside the text gets that
// wrong in every way that matters: github.com/target-other and
// github.com/other/target contain it, and so does a link to another host with
// github.com in its path. So the link is taken apart, the host has to be
// GitHub's, and the caller compares whole names.
//
// The forms are the ones registries were seen to carry on 2026-12-11:
// https and http, git+https, git://, git+ssh://git@github.com/..., the scp
// form git@github.com:owner/name.git, github:owner/name, and the bare
// github.com/owner/name.
func githubLinkPath(raw string) ([]string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 500 || strings.ContainsAny(s, " \t\r\n\\") {
		return nil, false
	}
	s = strings.TrimPrefix(s, "git+")
	path := ""
	switch {
	case strings.HasPrefix(strings.ToLower(s), "github:"):
		path = s[len("github:"):]
	case strings.Contains(s, "://"):
		u, err := url.Parse(s)
		if err != nil {
			return nil, false
		}
		switch strings.ToLower(u.Scheme) {
		case "https", "http", "git", "ssh":
		default:
			return nil, false
		}
		if !isGitHubLinkHost(u.Hostname()) || u.Port() != "" {
			return nil, false
		}
		path = u.EscapedPath()
	default:
		rest := s
		cut := strings.IndexAny(rest, ":/")
		if at := strings.Index(rest, "@"); at >= 0 && (cut < 0 || at < cut) {
			rest = rest[at+1:]
			cut = strings.IndexAny(rest, ":/")
		}
		if cut < 0 || !isGitHubLinkHost(rest[:cut]) {
			return nil, false
		}
		path = rest[cut+1:]
	}
	if i := strings.IndexAny(path, "#?"); i >= 0 {
		path = path[:i]
	}
	path = strings.TrimRight(strings.TrimPrefix(path, "/"), "/")
	if path == "" {
		return nil, false
	}
	parts := strings.Split(path, "/")
	for _, part := range parts {
		// A browser resolves "x/../../other/y" to other/y, spelled out or
		// escaped, so a link with a step in it is not a link to where it
		// seems to start.
		plain, err := url.PathUnescape(part)
		if err != nil || plain == "" || plain == "." || plain == ".." {
			return nil, false
		}
	}
	if !githubLinkOwner.MatchString(parts[0]) {
		return nil, false
	}
	if len(parts) > 1 {
		name := parts[1]
		if len(name) > 4 && strings.EqualFold(name[len(name)-4:], ".git") {
			name = name[:len(name)-4]
		}
		if !githubLinkRepoName.MatchString(name) || name == "." || name == ".." {
			return nil, false
		}
		parts[1] = name
	}
	return parts, true
}

func isGitHubLinkHost(host string) bool {
	host = strings.ToLower(host)
	return host == "github.com" || host == "www.github.com"
}

// githubLinkRepo reads a link to a repository on GitHub, or to something
// inside one.
func githubLinkRepo(raw string) (owner, repo string, ok bool) {
	parts, ok := githubLinkPath(raw)
	if !ok || len(parts) < 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// npmLinkRepo is githubLinkRepo for a package manifest on npm, where a bare
// "owner/name" also means a repository on GitHub. Nowhere else does it.
func npmLinkRepo(raw string) (owner, repo string, ok bool) {
	if owner, repo, ok = githubLinkRepo(raw); ok {
		return owner, repo, true
	}
	short, _, _ := strings.Cut(strings.TrimSpace(raw), "#")
	if !npmBareOwnerRepo.MatchString(short) {
		return "", "", false
	}
	owner, repo, _ = strings.Cut(short, "/")
	if repo == "." || repo == ".." {
		return "", "", false
	}
	return owner, repo, true
}

func listHasFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// serviceCount is a count read from a service that is not GitHub. Such a
// count is decoration on a record, and these services are loose with it: npm
// sends the same field as a number in one result and as text in the next.
// Whatever arrives, the record it sits on is still read. Something that is
// not a number at all counts as zero.
type serviceCount int64

// UnmarshalJSON implements json.Unmarshaler.
func (n *serviceCount) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	*n = 0
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		*n = serviceCount(v)
		return nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) {
		switch {
		case f >= math.MaxInt64:
			*n = math.MaxInt64
		case f <= math.MinInt64:
			*n = math.MinInt64
		default:
			*n = serviceCount(f)
		}
	}
	return nil
}

// count is the number as the report holds a count: never negative, and
// never more than an int carries on the machine the scan runs on.
func (n serviceCount) count() int {
	switch {
	case n < 0:
		return 0
	case int64(n) > math.MaxInt:
		return math.MaxInt
	}
	return int(n)
}

// serviceFlag is a yes or no from the same services, which send true in one
// field and "true" in the one beside it.
type serviceFlag bool

// UnmarshalJSON implements json.Unmarshaler.
func (v *serviceFlag) UnmarshalJSON(b []byte) error {
	s := strings.ToLower(strings.Trim(strings.TrimSpace(string(b)), `"`))
	*v = s == "true" || s == "1"
	return nil
}

// serviceTime reads a time a service sent as text. A time that cannot be
// read is the zero time, not a reason to lose the record it is on.
func serviceTime(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05"} {
		if at, err := time.Parse(layout, s); err == nil {
			return at.UTC()
		}
	}
	return time.Time{}
}
