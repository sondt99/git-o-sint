package collect

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/limiter"
	"github.com/sondt99/gosint/internal/model"
)

// Footprint reads where the account's repositories are served from, out of
// two records GitHub keeps about a repository: its Pages site and its
// deployments.
//
// A custom domain on a Pages site is a name the account pointed at its own
// work. A deployment says which service, or which account, put a repository
// online and at which host. Neither is looked for anywhere else in a scan.
//
// Nothing found here is ever opened. An address in these records is one the
// account, or an app it installed, wrote there, and a tool that opens what it
// is pointed at can be pointed anywhere. Of a deployment's address only the
// host is kept: the rest is a path, a branch name or a hash.
//
// Measured on 2026-12-12:
//   - GET /repos/{owner}/{repo}/pages answers a token with {status, cname,
//     html_url, build_type, source, public, protected_domain_state,
//     https_certificate{state, domains}, https_enforced}, and 404 for a
//     repository with no site. With no token it answers 404 for a repository
//     that has one too, so such a caller cannot tell the two apart.
//   - cname is null on a project site of an account whose own site has a
//     custom domain, while html_url is under that domain and not github.io.
//   - protected_domain_state was "verified" on one well known site and null
//     on the others. The certificate was "approved" on one, and "dns_changed"
//     on one whose name had been pointed elsewhere.
//   - GET /repos/{owner}/{repo}/deployments answers 200 with no token, newest
//     first, and [] for a repository with none. A row has its environment,
//     creator{login, type} and created_at. production_environment and
//     transient_environment were false on every row read, the production
//     ones of a hosting app included, so they are not used.
//   - GET .../deployments/{id}/statuses?per_page=1 answers the latest status.
//     environment_url is where the environment is served: the site for a
//     hosting app, the custom domain or the github.io address for Pages, and
//     empty for a workflow that names none. target_url is that same address
//     for a hosting app, and a build log on github.com for Pages and for
//     workflows.
//   - The list of the account's repositories says which of them have a site
//     (has_pages). The report does not keep that, so the Pages record is
//     asked of every repository within the cap.
type Footprint struct{}

// Name implements Collector.
func (Footprint) Name() string { return "footprint" }

const (
	footprintPagesSource  = "GET /repos/%s/pages"
	footprintDeploySource = "GET /repos/%s/deployments"

	// footprintControl is the Pages record of a repository known to have a
	// site: GitHub's own demonstration account's. It is asked when not one of
	// the account's repositories answered with a record, to tell an account
	// with no site from a token that is not shown Pages records. GitHub
	// answers 404 for both.
	footprintControl     = "/repos/octocat/octocat.github.io/pages"
	footprintControlName = "octocat/octocat.github.io"

	// footprintNamed is how many repositories one message names before it
	// counts the rest.
	footprintNamed = 5
)

// pagesRecord is the part of a repository's Pages record this reads.
type pagesRecord struct {
	CNAME   *string `json:"cname"`
	HTMLURL string  `json:"html_url"`
	// Public is a pointer so that a record which does not say is not taken
	// for one that says yes.
	Public      *bool   `json:"public"`
	Protected   *string `json:"protected_domain_state"`
	Certificate *struct {
		State   string   `json:"state"`
		Domains []string `json:"domains"`
	} `json:"https_certificate"`
}

// deploymentJSON is one entry of a repository's deployment list.
type deploymentJSON struct {
	ID          int64     `json:"id"`
	Environment string    `json:"environment"`
	CreatedAt   time.Time `json:"created_at"`
	Creator     *struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"creator"`
}

// deploymentStatusJSON is one status of a deployment.
type deploymentStatusJSON struct {
	State          string `json:"state"`
	EnvironmentURL string `json:"environment_url"`
	TargetURL      string `json:"target_url"`
}

// footprintEnv is the deployments of one repository to one environment.
type footprintEnv struct {
	name  string
	count int
	last  time.Time
	// newest is the id of the most recent deployment, whose latest status
	// says where the environment is served now.
	newest int64
	// makers counts the deployments each account or app made, and order is
	// the order they were first seen in, which is newest first.
	makers map[string]int
	order  []string
	apps   map[string]bool

	// What the status lookup found. looked is false when it was never asked
	// or did not answer.
	looked bool
	// answered is false when the deployment carries no status at all.
	answered bool
	state    string
	host     string
	// fromLog is set when the host is that of the address the status sends a
	// reader to, and not of one it names as the environment's.
	fromLog bool
	// unusable is set when the status names, as the environment's address,
	// something that is not a web address.
	unusable bool
}

// footprintSite is the deployments of one repository, by environment.
type footprintSite struct {
	repo ownRepo
	envs []*footprintEnv
}

// footprintDomain is one name a Pages site is served at that is not GitHub's.
type footprintDomain struct {
	handle string
	url    string
	// repo is the repository the row is filed under: the one that names the
	// domain as its own when there is one, the first seen otherwise.
	repo string
	// custom is set when a repository names it as its custom domain. Without
	// it the name was only seen in the address of a project site.
	custom    bool
	verified  bool
	certified bool
	// repos counts the repositories served under it.
	repos int
}

// footprintRun is what one scan of the repositories added up to.
type footprintRun struct {
	// noSite counts repositories whose Pages record answered 404.
	noSite   int
	withSite []string
	// hidden counts sites GitHub does not mark as public.
	hidden   int
	domains  []*footprintDomain
	byHandle map[string]*footprintDomain
	// unusable names the repositories whose record carries a name that is
	// not taken for a site of the account's.
	unusable     []string
	pagesFailed  int
	pagesFailure error

	// deployRead counts the repositories whose deployment list answered.
	deployRead    int
	sites         []*footprintSite
	cut, gone     []string
	deployFailed  int
	deployFailure error
}

// Collect implements Collector.
func (f Footprint) Collect(ctx context.Context, t *Task) error {
	limit := t.Opts.FootprintRepos
	if limit <= 0 {
		t.Warn(f.Name(), "where the account's repositories are served from, their Pages sites and their deployments, was not read in this scan")
		return nil
	}

	own := readOwnRepos(t)
	if own.private > 0 {
		t.Withheld(f.Name(), "%d private repository/repositories were not asked for a Pages site or for deployments: only the scanning token can see them", own.private)
	}
	// Forks are kept: a personal site is very often a fork of a template, and
	// a site or a deployment is never inherited from the repository forked.
	todo := own.repos
	if len(todo) == 0 {
		if !own.listed {
			t.Warn(f.Name(), "the account's repositories were not listed in this scan, so there was none to ask for a Pages site or for deployments")
			return nil
		}
		t.Note(f.Name(), "the account owns no public repository, so there is no Pages site and no deployment to read")
		return nil
	}

	// The repository GitHub serves the account's own site from goes first:
	// it is the likeliest to have a site and the one whose custom domain is
	// the account's. It may not have been pushed to in years. Then the most
	// recently pushed, which is where a deployment that is live now would be.
	sort.SliceStable(todo, func(i, j int) bool {
		a, b := todo[i], todo[j]
		if x, y := footprintSiteRepo(a.name, t.Target), footprintSiteRepo(b.name, t.Target); x != y {
			return x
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

	readPages := !t.Anonymous()
	if !readPages {
		t.Warn(f.Name(), "Pages records were not read: GitHub answers a caller with no token as if no repository had a site, so the answer would mean nothing. Deployments were still read")
	}

	run := &footprintRun{byHandle: make(map[string]*footprintDomain)}
	// stopped is how many repositories were left when the allowance ran out.
	stopped := 0
repos:
	for i, r := range todo {
		if ctx.Err() != nil {
			break
		}
		t.Say(f.Name(), "reading the Pages record and the deployments of %s (%d of %d)", r.FullName, i+1, len(todo))
		if readPages {
			if err := run.pages(ctx, t, r); err != nil {
				if errors.Is(err, limiter.ErrExhausted) {
					stopped = len(todo) - i
				}
				break repos
			}
		}
		if err := run.deployments(ctx, t, f.Name(), r); err != nil {
			if errors.Is(err, limiter.ErrExhausted) {
				stopped = len(todo) - i
			}
			break repos
		}
	}

	looked := f.statuses(ctx, t, run, limit)

	// Kept on a cancelled scan too: what was read is true.
	if len(run.domains) > 0 {
		rows := make([]model.Presence, 0, len(run.domains))
		for _, d := range run.domains {
			rows = append(rows, d.presence())
		}
		t.AddPresence(rows...)
	}
	var deployments []model.Deployment
	for _, site := range run.sites {
		sort.SliceStable(site.envs, func(i, j int) bool {
			if !site.envs[i].last.Equal(site.envs[j].last) {
				return site.envs[i].last.After(site.envs[j].last)
			}
			return site.envs[i].name < site.envs[j].name
		})
		for _, env := range site.envs {
			deployments = append(deployments, env.row(site.repo.FullName))
		}
	}
	// When no list answered, whatever an earlier scan stored is left alone.
	if run.deployRead > 0 {
		t.SetDeployments(deployments)
	}

	if candidates > len(todo) {
		t.Warn(f.Name(), "the Pages record and the deployments were read for %d of the account's %d repositories, the one its own site is served from first and then the most recently pushed: a site or a deployment of the other %d is missing", len(todo), candidates, candidates-len(todo))
	}
	if run.hidden > 0 {
		t.Withheld(f.Name(), "the Pages site of %d repository/repositories was left out: GitHub does not mark it as public, and a site only those with access to the repository can open is not public exposure", run.hidden)
	}
	if len(run.unusable) > 0 {
		t.Warn(f.Name(), "the Pages record of %s names a custom domain that could not be taken for a site of the account's: it is not a host name, or it is a name that belongs to GitHub or to a well known service. It was not recorded", namedRepos(run.unusable, footprintNamed))
	}
	if run.pagesFailed > 0 {
		t.Warn(f.Name(), "the Pages record of %d repository/repositories could not be read (the first failure: %v), so a site there is missing", run.pagesFailed, run.pagesFailure)
	}
	if len(run.gone) > 0 {
		t.Warn(f.Name(), "GitHub answered 404 for the deployments of %s: gone or private since the repository list was read, so nothing was read there", namedRepos(run.gone, footprintNamed))
	}
	if run.deployFailed > 0 {
		t.Warn(f.Name(), "the deployments of %d repository/repositories could not be read (the first failure: %v), so they are missing", run.deployFailed, run.deployFailure)
	}
	if len(run.cut) > 0 {
		t.Warn(f.Name(), "only the newest 100 deployments were read from %s, so the counts there are a floor and an environment not deployed to since then is missing", namedRepos(run.cut, footprintNamed))
	}
	if looked.over > 0 {
		t.Warn(f.Name(), "where %d deployment environment(s) are served was not looked up: each costs one request, and this scan spends at most %d on them", looked.over, limit)
	}
	if looked.failed > 0 {
		t.Warn(f.Name(), "the latest status of %d deployment environment(s) could not be read (the first failure: %v), so where they are served is missing", looked.failed, looked.failure)
	}
	if looked.badAddress > 0 {
		t.Warn(f.Name(), "the latest status of %d deployment environment(s) names something that is not a web address as where it is served, so no host is recorded for them", looked.badAddress)
	}
	if stopped > 0 {
		t.Warn(f.Name(), "the request allowance ran out with %d repository/repositories still to ask, so their Pages sites and deployments are missing", stopped)
	}
	if looked.stopped > 0 {
		t.Warn(f.Name(), "the request allowance ran out with %d deployment environment(s) still to look up, so where they are served is missing", looked.stopped)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if asked := run.noSite + len(run.withSite) + run.hidden; readPages && asked > 0 {
		trusted, checked := true, ""
		if len(run.withSite) == 0 && run.hidden == 0 {
			// Not one record came back. A zero that is the token's and not
			// the account's must not be counted, so it is checked first.
			trusted = f.control(ctx, t, asked)
			checked = ". The same token reads the Pages record of a repository known to have a site, so this zero is an answer"
		}
		if trusted {
			note := fmt.Sprintf("of the %d repositories asked%s", asked, checked)
			if len(run.withSite) > 0 {
				note += ": " + namedRepos(run.withSite, footprintNamed)
			}
			t.AddStats(
				model.Stat{Label: "Repositories with a Pages site", Value: len(run.withSite), Note: note},
				model.Stat{Label: "Custom domains served by GitHub Pages", Value: len(run.domains),
					Note: "names other than github.io that GitHub's Pages records say the account's sites are served at. None was opened"},
			)
		}
	}
	if run.deployRead > 0 {
		t.AddStats(model.Stat{Label: "Deployment environments", Value: len(deployments),
			Note: fmt.Sprintf("across the %d repositories whose deployments were read, counted from the newest 100 deployments of each", run.deployRead)})
	}
	return ctx.Err()
}

// footprintSiteRepo reports whether a repository is the one GitHub serves
// the account's own site from: the one named after it, under github.io or,
// on an old account, github.com.
func footprintSiteRepo(name, login string) bool {
	return strings.EqualFold(name, login+".github.io") || strings.EqualFold(name, login+".github.com")
}

// pages reads one repository's Pages record. An error comes back only when
// the walk has to stop: the scan was cancelled or the allowance ran out.
func (run *footprintRun) pages(ctx context.Context, t *Task, r ownRepo) error {
	var rec pagesRecord
	err := t.Client.GetJSON(ctx, r.path+"/pages", &rec)
	switch {
	case err != nil && ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, limiter.ErrExhausted):
		return err
	case errors.Is(err, ghclient.ErrNotFound):
		// The answer for a repository with no site.
		run.noSite++
		return nil
	case err != nil:
		run.pagesFailed++
		if run.pagesFailure == nil {
			run.pagesFailure = err
		}
		return nil
	}
	// GitHub can serve a site to those with access to the repository alone.
	// A token that has that access is shown its record like any other. A
	// record that does not say which it is goes the same way: the flag
	// missing is no proof that the site is public.
	if rec.Public == nil || !*rec.Public {
		run.hidden++
		return nil
	}
	run.withSite = append(run.withSite, r.FullName)

	// The name the site is served at: the custom domain the repository names,
	// or the host of its address when that is not under github.io, which is
	// how a project site reads when the account's own site has a domain.
	raw, custom := "", false
	if rec.CNAME != nil && strings.TrimSpace(*rec.CNAME) != "" {
		raw, custom = *rec.CNAME, true
	} else if host, ok := footprintHost(rec.HTMLURL); ok && !hostIs(host, "github.io") {
		raw = host
	}
	if raw == "" {
		return nil
	}
	handle, ok := footprintDomainName(raw)
	if !ok {
		run.unusable = append(run.unusable, r.FullName)
		return nil
	}

	// GitHub's own address for the site, when it is at this name. Otherwise
	// the name itself, as it was written.
	address := "https://" + strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if host, ok := footprintHost(rec.HTMLURL); ok && len(rec.HTMLURL) <= 500 {
		if at, ok := footprintDomainName(host); ok && at == handle {
			address = strings.TrimSpace(rec.HTMLURL)
		}
	}
	verified := custom && rec.Protected != nil && strings.EqualFold(*rec.Protected, "verified")
	certified := false
	if custom && rec.Certificate != nil && strings.EqualFold(rec.Certificate.State, "approved") {
		for _, name := range rec.Certificate.Domains {
			if at, ok := footprintDomainName(name); ok && at == handle {
				certified = true
			}
		}
	}

	d := run.byHandle[handle]
	if d == nil {
		d = &footprintDomain{handle: handle, url: address, repo: r.FullName, custom: custom}
		run.byHandle[handle] = d
		run.domains = append(run.domains, d)
	} else if custom && !d.custom {
		d.url, d.repo, d.custom = address, r.FullName, true
	}
	d.repos++
	d.verified = d.verified || verified
	d.certified = d.certified || certified
	return nil
}

// presence is the row for one domain. It is filed as a website under the
// host with any leading "www." taken off, which is how the declared
// collector files a link to the same site, so the two become one row.
func (d *footprintDomain) presence() model.Presence {
	basis := model.BasisDeclared
	detail := "the GitHub Pages site of " + d.repo + " is served under this name"
	note := "GitHub's Pages record says the repository's site is served at this name and not under github.io, which is how a project site reads when the account's own site has a custom domain. The site was not opened"
	if d.custom {
		detail = "custom domain of the GitHub Pages site of " + d.repo
		note = "GitHub's Pages record for the repository names this as the site's custom domain: GitHub serves the site at that name for as long as the name is pointed at it. The setting is the account's own, and the site was not opened"
		if d.certified {
			note += ". GitHub's record shows an approved certificate for the name"
		}
		if d.verified {
			// The same kind of tie as a DNS proof held by Keybase: a record
			// in the domain's own DNS, checked by the service that says so.
			basis = model.BasisProof
			detail += ", verified with GitHub by the account"
			note += ". GitHub marks the domain as verified, its word for a domain the owning account has proved to GitHub that it controls. GitHub made that check, this tool did not"
		}
	}
	if d.repos > 1 {
		detail += fmt.Sprintf("; %d of the account's repositories are served under it", d.repos)
	}
	return model.Presence{
		Platform: "website", Handle: d.handle, URL: d.url, Detail: detail,
		Basis: basis, Via: "pages of " + d.repo,
		Prov: Prov(fmt.Sprintf(footprintPagesSource, d.repo), model.Verified, note),
	}
}

// deployments reads one repository's newest deployments and groups them by
// environment. An error comes back only when the walk has to stop.
func (run *footprintRun) deployments(ctx context.Context, t *Task, collector string, r ownRepo) error {
	list, more, err := readList[deploymentJSON](ctx, t, collector, "the deployments of "+r.FullName, r.path+"/deployments?per_page=100", 1)
	switch {
	case err != nil && ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, limiter.ErrExhausted):
		return err
	case errors.Is(err, ghclient.ErrNotFound):
		run.gone = append(run.gone, r.FullName)
		return nil
	case err != nil:
		run.deployFailed++
		if run.deployFailure == nil {
			run.deployFailure = err
		}
		return nil
	}
	run.deployRead++
	if more {
		run.cut = append(run.cut, r.FullName)
	}
	if len(list) == 0 {
		return nil
	}
	site := &footprintSite{repo: r}
	byName := make(map[string]*footprintEnv)
	for _, d := range list {
		name := strings.TrimSpace(d.Environment)
		env := byName[name]
		if env == nil {
			env = &footprintEnv{name: name, makers: make(map[string]int), apps: make(map[string]bool)}
			byName[name] = env
			site.envs = append(site.envs, env)
		}
		env.count++
		// The list comes newest first. That is not relied on.
		if env.count == 1 || d.CreatedAt.After(env.last) || (d.CreatedAt.Equal(env.last) && d.ID > env.newest) {
			env.last, env.newest = d.CreatedAt, d.ID
		}
		if d.Creator == nil || d.Creator.Login == "" {
			continue
		}
		if env.makers[d.Creator.Login] == 0 {
			env.order = append(env.order, d.Creator.Login)
		}
		env.makers[d.Creator.Login]++
		if strings.EqualFold(d.Creator.Type, "Bot") {
			env.apps[d.Creator.Login] = true
		}
	}
	run.sites = append(run.sites, site)
	return nil
}

// footprintLive reports whether an environment's name says it is the one
// the public is served from. Measured: a hosting app names its environments
// "Production" and "Preview", with the project after when a repository
// holds several, and Pages names its own "github-pages". The flag GitHub
// has for this was false on every row.
func footprintLive(name string) bool {
	n := strings.ToLower(name)
	return strings.HasPrefix(n, "prod") || n == "github-pages"
}

// footprintLookups is how the status lookups went.
type footprintLookups struct {
	// over counts the environments past the budget, which were not asked.
	over int
	// failed counts the lookups that did not answer.
	failed  int
	failure error
	// badAddress counts statuses whose address is not a web address.
	badAddress int
	// stopped is how many lookups were left when the allowance ran out.
	stopped int
}

// statuses asks, for one environment at a time, the latest status of its
// newest deployment, which is the only place an address is written.
//
// It costs a request each, so the number is bounded by the same cap as the
// repositories. A repository that makes an environment for every pull
// request has a hundred of them, and would otherwise spend the lot. Every
// repository gets one lookup before any gets a second, and within a
// repository the environment the public is served from goes before the
// rest: its host is the one that lasts, where a preview's is made of a hash
// or a branch name.
func (f Footprint) statuses(ctx context.Context, t *Task, run *footprintRun, budget int) (out footprintLookups) {
	type lookup struct {
		site *footprintSite
		env  *footprintEnv
	}
	ordered := make([][]*footprintEnv, len(run.sites))
	for i, site := range run.sites {
		envs := append([]*footprintEnv(nil), site.envs...)
		sort.SliceStable(envs, func(a, b int) bool {
			if x, y := footprintLive(envs[a].name), footprintLive(envs[b].name); x != y {
				return x
			}
			if !envs[a].last.Equal(envs[b].last) {
				return envs[a].last.After(envs[b].last)
			}
			return envs[a].name < envs[b].name
		})
		ordered[i] = envs
	}
	var queue []lookup
	for rank := 0; ; rank++ {
		added := false
		for i, envs := range ordered {
			if rank < len(envs) {
				queue = append(queue, lookup{run.sites[i], envs[rank]})
				added = true
			}
		}
		if !added {
			break
		}
	}

	// What lies past the budget is not asked, and is said not to have been.
	if len(queue) > budget {
		out.over = len(queue) - budget
		queue = queue[:budget]
	}
	fail := func(err error) {
		out.failed++
		if out.failure == nil {
			out.failure = err
		}
	}
	for i, q := range queue {
		if ctx.Err() != nil {
			break
		}
		// A deployment with no id cannot be asked about.
		if q.env.newest == 0 {
			fail(errors.New("a deployment came back without an id"))
			continue
		}
		t.Say(f.Name(), "reading where %s serves %q (%d of %d)", q.site.repo.FullName, q.env.name, i+1, len(queue))
		var list []deploymentStatusJSON
		err := t.Client.GetJSON(ctx, fmt.Sprintf("%s/deployments/%d/statuses?per_page=1", q.site.repo.path, q.env.newest), &list)
		switch {
		case err != nil && ctx.Err() != nil:
			// Not a failure of the request: the scan was stopped under it.
			return out
		case errors.Is(err, limiter.ErrExhausted):
			// Every later request would be refused the same way.
			out.stopped = len(queue) - i
			return out
		case err != nil:
			fail(err)
			continue
		}
		q.env.looked = true
		if len(list) == 0 {
			continue
		}
		q.env.answered = true
		q.env.state = footprintState(list[0].State)
		named := strings.TrimSpace(list[0].EnvironmentURL)
		if host, ok := footprintHost(named); ok {
			q.env.host = host
			continue
		}
		if named != "" {
			q.env.unusable = true
			out.badAddress++
			continue
		}
		// No address for the environment. The status still sends a reader
		// somewhere for details, and when that is not GitHub itself it says
		// which service the deployment went through.
		if host, ok := footprintHost(list[0].TargetURL); ok && !footprintGitHub(host) {
			q.env.host, q.env.fromLog = host, true
		}
	}
	return out
}

// row is the report row for one environment of one repository.
func (e *footprintEnv) row(repo string) model.Deployment {
	by, made := "", 0
	for _, maker := range e.order {
		if e.makers[maker] > made {
			by, made = maker, e.makers[maker]
		}
	}

	conf := model.Verified
	note := "counted from the newest deployments GitHub records for the repository"
	switch {
	case by == "":
	case e.apps[by]:
		note += ". They were made by an app, which says what puts the repository online"
	default:
		note += ". They were made by an account and not by an app"
	}
	if len(e.order) > 1 {
		note += fmt.Sprintf(". %d accounts or apps made them, and the one named made %d of the %d", len(e.order), made, e.count)
	}
	switch {
	case !e.looked:
		note += ". Where it is served was not read"
	case !e.answered:
		note += ". The newest deployment carries no status, so nothing says where it was served"
	case e.fromLog:
		conf = model.Inferred
		note += ". The latest status of the newest deployment names no address for the environment. The host is that of the address it sends a reader to for details, which may be a build log and not the site, so it is a lead to the service used and not where the site is"
	case e.unusable:
		note += ". What the latest status of the newest deployment names as the environment's address is not a web address, so no host is recorded"
	case e.host == "":
		note += ". The latest status of the newest deployment names no address for the environment"
	default:
		note += fmt.Sprintf(". The host is that of the address the latest status of the newest deployment names for the environment (GitHub's word for that status: %s). Only the host is kept, and the address was not opened", e.state)
		if e.state != "success" && e.state != "inactive" {
			note += ". That deployment is not one GitHub records as having succeeded, so the address may never have served anything"
		}
	}
	return model.Deployment{
		Repo: repo, Environment: e.name, Host: e.host, By: by, Count: e.count, LastAt: e.last,
		Prov: Prov(fmt.Sprintf(footprintDeploySource, repo), conf, note),
	}
}

// footprintStateWord is what a status's state may look like: one of GitHub's
// own words. Anything else is not repeated in a note.
var footprintStateWord = regexp.MustCompile(`^[a-z_]{1,20}$`)

func footprintState(raw string) string {
	state := strings.ToLower(strings.TrimSpace(raw))
	if !footprintStateWord.MatchString(state) {
		return "not stated"
	}
	return state
}

// footprintHostChars is what the host of a web address may be made of. The
// host of an address written with a bare IPv6 number comes with its colons.
var footprintHostChars = regexp.MustCompile(`^[\p{L}\p{N}._:-]{1,253}$`)

// footprintHost returns the host of a web address, in lower case and without
// its port. ok is false for anything that is not an http or https address:
// only such an address says where something is served. The address is read
// and never requested.
func footprintHost(raw string) (host string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2000 {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	host = strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if !footprintHostChars.MatchString(host) {
		return "", false
	}
	return host, true
}

// footprintGitHub reports whether a host is GitHub's own, github.io aside:
// that one is where a site is served, the rest are GitHub's pages about it.
func footprintGitHub(host string) bool {
	for _, own := range linkGitHubHosts {
		if hostIs(host, own) {
			return true
		}
	}
	return false
}

// footprintName is the shape of a host name: labels of letters, digits and
// hyphens joined by dots, two labels at the least.
var footprintName = regexp.MustCompile(`^[\p{L}\p{N}]([\p{L}\p{N}-]*[\p{L}\p{N}])?(\.[\p{L}\p{N}]([\p{L}\p{N}-]*[\p{L}\p{N}])?)+$`)

// footprintDomainName turns the name a Pages record carries into the handle
// its row is filed under: lower case, no dot at the end, no leading "www.",
// which is the rule classifyLink files a website by.
//
// A Pages record holds whatever the account typed as its custom domain. ok
// is false for what cannot be a site of the account's own: something that is
// not a host name, a bare number, a name of GitHub's, or the name of a
// service the link table knows, which is that service's and nobody else's.
func footprintDomainName(raw string) (handle string, ok bool) {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if len(host) > 253 || !footprintName.MatchString(host) {
		return "", false
	}
	// A last label of digits is the end of a number, not of a name. That is
	// every address written in numbers and dots, valid or not; one written
	// with colons is not of the shape above.
	if last := host[strings.LastIndexByte(host, '.')+1:]; strings.Trim(last, "0123456789") == "" {
		return "", false
	}
	handle = strings.TrimPrefix(host, "www.")
	if !strings.Contains(handle, ".") || hostIs(handle, "github.io") || footprintGitHub(handle) {
		return "", false
	}
	if _, _, service := linkRuleFor(handle); service {
		return "", false
	}
	return handle, true
}

// control asks for the Pages record of a repository known to have a site,
// and reports whether this token is shown such records at all.
//
// Not one of the account's repositories answered with a record. That has two
// causes that must never look alike: the account has no site, or the token
// may not read Pages records, for which GitHub also answers 404 (measured
// with no token at all). One request tells them apart.
func (f Footprint) control(ctx context.Context, t *Task, asked int) bool {
	err := t.Client.GetJSON(ctx, footprintControl, nil)
	switch {
	case err == nil:
		return true
	case ctx.Err() != nil:
		return false
	case errors.Is(err, ghclient.ErrNotFound):
		t.Warn(f.Name(), "GitHub answered 404 for the Pages record of all %d repositories asked, and also for that of a repository known to have a site (%s). So this token is not shown Pages records, and whether the account's repositories have a site is unknown", asked, footprintControlName)
	default:
		t.Warn(f.Name(), "GitHub answered 404 for the Pages record of all %d repositories asked, and whether this token is shown such records at all could not be checked (%v). So whether the account's repositories have a site is unknown", asked, err)
	}
	return false
}
