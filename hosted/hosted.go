// Package hosted holds the logic shared by the serverless entrypoints.
//
// A hosted deployment is deliberately not the same thing as the CLI. A
// serverless function has a hard wall clock limit (300 seconds on Vercel's
// Hobby plan), a read only filesystem and no cache between invocations, while
// a full scan of a heavy account takes minutes and leans on a local SQLite
// cache. So the hosted path runs a BOUNDED scan and says so in the response,
// rather than pretending it did the same work the CLI does.
//
// The entrypoints under api/ are one line each, for two reasons measured on a
// real deployment:
//
//  1. Vercel's Go runtime wants exactly one exported handler per file, so two
//     exported handlers in one package is ambiguous. Each route gets its own
//     directory.
//  2. That runtime compiles the handler inside a SYNTHETIC module (the build
//     log shows "imports handler/api/meta"), not inside this one. Go's
//     internal rule is evaluated against the importing path, so an entrypoint
//     cannot import anything under internal/. That is why this package sits at
//     the module root rather than in internal/, while everything it depends on
//     may stay internal: the edge from here into internal/ is still inside
//     this module and remains legal.
package hosted

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sondt99/gosint/internal/collect"
	"github.com/sondt99/gosint/internal/export"
	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/limiter"
	"github.com/sondt99/gosint/internal/model"
	"github.com/sondt99/gosint/internal/reqbody"
	"github.com/sondt99/gosint/internal/scan"
)

// PlatformLimit is the wall clock the platform allows one invocation.
func PlatformLimit() time.Duration {
	limit := 300 * time.Second
	if v := os.Getenv("GOSINT_MAX_DURATION"); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs > 10 {
			limit = time.Duration(secs) * time.Second
		}
	}
	return limit
}

// Budget leaves headroom under the platform timeout so a scan that runs long
// returns the partial report it already has, instead of being killed mid
// flight and returning nothing at all.
func Budget() time.Duration {
	b := PlatformLimit() - 25*time.Second
	if b < 15*time.Second {
		b = 15 * time.Second
	}
	return b
}

// Options caps a scan so it can finish inside one function invocation.
//
// Deep collection is off: per repo commit walks and pull request date
// bisection both spend the 30 per minute search bucket and routinely take
// longer than the entire function budget.
func Options() scan.Options {
	o := scan.DefaultOptions()
	o.Persist = false

	// Start from the defaults and turn things down, rather than listing
	// every field. A struct literal here once left two new collectors
	// switched off on the hosted path, because fields it did not mention
	// were zero, and zero means off.
	c := collect.DefaultOptions()
	c.MaxRepos = 150
	c.Deep = false
	c.Pivot = false
	c.FetchLanguages = false
	c.CommitRepos = 8
	c.CommitsPerRepo = 100
	c.ContributorRepos = 10
	c.StargazerRepos = 5
	c.StargazerPages = 2
	c.RelationTop = 100
	c.StarPages = 2
	c.ActivityPages = 1
	c.MentionPages = 1
	c.DiscussionPages = 1
	c.ReviewYears = 2
	c.CommentPages = 1
	c.CoAuthorLookups = 4
	// The new collectors, turned down for a function's budget. Each lookup
	// past the first few buys little and the clock is the scarce thing
	// here, not the quota.
	c.IssuePages = 1
	c.RemovedLookups = 10
	c.PackageRepos = 10
	c.ArchiveSnapshots = 3
	o.Collect = c
	return o
}

// AnonymousOptions is the plan for a hosted scan with no credential. The
// clamping itself lives in collect.Options.Anonymous, shared with the CLI.
func AnonymousOptions() scan.Options {
	o := Options()
	o.Collect = o.Collect.Anonymous()
	return o
}

// Token resolves the GitHub credential for one request.
//
// A viewer supplied header is preferred, so a public deployment does not have
// to hold a shared secret and the quota spent is the viewer's own. The token
// is never logged and never stored.
func Token(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("X-GitHub-Token")); v != "" {
		return v
	}
	if v := strings.TrimSpace(r.Header.Get("Authorization")); v != "" {
		return strings.TrimSpace(strings.TrimPrefix(v, "Bearer "))
	}
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "GOSINT_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// ValidTarget applies GitHub's own username rules. Rejecting a malformed
// target here keeps the function from spending quota on a request that cannot
// succeed, and keeps arbitrary strings out of the URLs we build.
func ValidTarget(s string) bool {
	if s == "" || len(s) > 39 {
		return false
	}
	if s[0] == '-' || s[len(s)-1] == '-' || strings.Contains(s, "--") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func setHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
}

func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// Envelope wraps a hosted report so the front end can tell the two modes
// apart without guessing.
type Envelope struct {
	Mode   string       `json:"mode"`
	Report model.Report `json:"report"`
}

// boundedNotice is the one line every hosted report carries, so a hosted
// report can never be read as a full one.
const boundedNotice = "this is a hosted scan, bounded by the server's time limit: commit and pull request " +
	"history come from a search sample of the newest records, not a full walk of every repository. " +
	"Run the command line tool for a complete scan"

// session resolves who is asking and what plan they get.
//
// No token is a supported way to run, not an error. It is a much smaller
// scan, and the report says so, but refusing outright would make the tool
// useless to anyone who has not set a credential up yet.
func session(r *http.Request) (client *ghclient.Client, opts scan.Options, anonymous bool) {
	tok := Token(r)
	if tok == "" {
		return ghclient.New(ghclient.WithAnonymous(true)), AnonymousOptions(), true
	}
	return ghclient.New(ghclient.WithToken(tok)), Options(), false
}

// explain turns a scan failure into a status and a sentence that says what
// happened and what to do about it, in the interface's voice.
func explain(err error, target string, anonymous bool) (int, string) {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "not found on GitHub"):
		return http.StatusNotFound, "GitHub has no account named " + target + ". Check the spelling."
	case errors.Is(err, limiter.ErrExhausted),
		strings.Contains(msg, "budget exhausted"),
		strings.Contains(msg, "rate limit exceeded"):
		if anonymous {
			return http.StatusTooManyRequests, "GitHub's anonymous allowance for this server is used up. Anonymous requests share " +
				"60 per hour across everyone leaving through the same address, and that has run out " +
				"for now. Add your own token to scan with your own allowance of 5000 per hour."
		}
		return http.StatusTooManyRequests, "This token has used up its GitHub allowance for the hour. Wait for it to reset, or use another token."
	case strings.Contains(msg, "Bad credentials"):
		return http.StatusUnauthorized, "GitHub rejected that token. It may be mistyped, expired or revoked. Remove it to scan anonymously, or paste a working one."
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "The scan ran out of time before it could read the profile. Try again in a moment."
	}
	return http.StatusBadGateway, msg
}

func addBoundedNotice(report *model.Report) {
	for _, w := range report.Warnings {
		if w.Collector == "hosted" && w.Message == boundedNotice {
			return
		}
	}
	report.AddWarning("hosted", boundedNotice)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// Scan serves GET or POST /api/scan: the whole scan in one request.
//
// The page no longer uses this. It runs the scan a step at a time through
// Step, which can show progress and gives every collector its own time
// limit. This stays for callers who want one request and one answer.
func Scan(w http.ResponseWriter, r *http.Request) {
	setHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, "use GET or POST")
		return
	}
	target := strings.TrimSpace(strings.TrimPrefix(r.URL.Query().Get("target"), "@"))
	if !ValidTarget(target) {
		fail(w, http.StatusBadRequest, "target must be a valid GitHub username")
		return
	}
	// One request here runs every collector.
	if !admit(w, r, len(scan.Names())) {
		return
	}

	deadline := Budget()
	ctx, cancel := context.WithTimeout(r.Context(), deadline)
	defer cancel()

	client, opts, anonymous := session(r)
	started := time.Now()
	report, err := (&scan.Runner{Client: client}).Run(ctx, target, opts)
	if err != nil {
		code, msg := explain(err, target, anonymous)
		fail(w, code, msg)
		return
	}

	addBoundedNotice(&report)
	if time.Since(started) > deadline-5*time.Second {
		report.AddWarning("hosted", "the scan used its entire time budget, so later collectors may be incomplete")
	}
	// The scan is finished here, so this is where a deployment that keeps
	// scans keeps this one. It cannot fail the scan: see keepScan. The request's
	// context and not the scan's, which may have just spent its whole budget;
	// Budget leaves headroom under the platform's own limit for this.
	keepScan(r.Context(), &report)
	writeJSON(w, Envelope{Mode: "hosted", Report: report})
}

// The report a client posts back between steps is bounded twice.
//
// maxStepWire is what may arrive on the connection. The platform itself
// refuses a request body over 4.5 MB, so there is nothing to gain by
// accepting more. maxStepReport is the report once inflated, which is what
// the function has to hold in memory. The page gzips the report, about four
// times smaller on a real one, so the second limit is the first times that
// with room to spare, and it is what stops a small body inflating into a
// large one.
const (
	maxStepWire   = 4 << 20
	maxStepReport = 32 << 20
)

// StepResult is the answer to one step.
type StepResult struct {
	Mode      string `json:"mode"`
	Collector string `json:"collector"`
	// Next is the collector to run after this one, empty when the scan is done.
	Next   string       `json:"next"`
	TookMS int64        `json:"took_ms"`
	Report model.Report `json:"report"`
	// Limits is what this step learned about the rate limits. The page
	// sends it back with the next step, which has no other way to know.
	Limits []limiter.Snapshot `json:"limits,omitempty"`
}

// Step serves POST /api/step: one collector, continuing from the report the
// client holds.
//
// A serverless function cannot stream, and it forgets everything between
// invocations, so a single request scan could show the visitor nothing but a
// clock until it returned. Here the page drives the scan instead: it asks for
// one collector, gets the report so far back, and posts that report with its
// next request. The visitor sees each collector finish, and every collector
// gets the platform's full time limit to itself rather than a share of one.
//
// The server keeps no state, which means it is handed a report by the client
// and continues from it. That report is untrusted input: collectors build
// request paths out of repository names and logins found in it, and if the
// deployment has its own token those requests carry it. So the report is
// cleaned first, and anything that is not shaped like a real repository name
// or login is dropped before a collector can turn it into a request.
func Step(w http.ResponseWriter, r *http.Request) {
	setHeaders(w)
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, "use POST")
		return
	}
	target := strings.TrimSpace(strings.TrimPrefix(r.URL.Query().Get("target"), "@"))
	if !ValidTarget(target) {
		fail(w, http.StatusBadRequest, "target must be a valid GitHub username")
		return
	}
	names := scan.Names()
	name := r.URL.Query().Get("collector")
	at := -1
	for i, n := range names {
		if n == name {
			at = i
		}
	}
	if at < 0 {
		fail(w, http.StatusBadRequest, "collector must be one of: "+strings.Join(names, ", "))
		return
	}

	var body struct {
		Report *model.Report      `json:"report"`
		Limits []limiter.Snapshot `json:"limits"`
	}
	posted, err := reqbody.Open(w, r, maxStepWire, maxStepReport)
	if err != nil {
		fail(w, http.StatusBadRequest, "the report sent with this step could not be read: "+err.Error())
		return
	}
	defer posted.Close()
	if err := json.NewDecoder(posted).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		if reqbody.TooLarge(err) {
			// Said plainly, because the way out is not to retry: this
			// account has outgrown what a hosted scan can carry between
			// steps, and the command line has no such limit.
			fail(w, http.StatusRequestEntityTooLarge,
				"the report for this account has grown too large to carry between the steps of a hosted scan; run gosint from the command line for this account")
			return
		}
		fail(w, http.StatusBadRequest, "the report sent with this step could not be read: "+err.Error())
		return
	}

	client, opts, anonymous := session(r)
	// Advisory, and only ever towards caution: see limiter.Adopt.
	client.Lim.Adopt(body.Limits)
	opts.Only = []string{name}
	opts.Step = true
	if body.Report != nil {
		if !strings.EqualFold(body.Report.Target, target) {
			fail(w, http.StatusBadRequest, "the report sent with this step belongs to a different account")
			return
		}
		dropped := Clean(body.Report)
		if dropped > 0 {
			body.Report.AddWarning("hosted", fmt.Sprintf(
				"%d record(s) in the report sent back with this step were not shaped like records a scan writes and were dropped", dropped))
		}
		opts.Seed = body.Report
	} else if at > 0 {
		// Every collector after the first reads what earlier ones found.
		fail(w, http.StatusBadRequest, "this step needs the report from the steps before it")
		return
	}

	// Counted only now, once the request is known to be one that will run a
	// collector: a malformed request costs the visitor nothing.
	if !admit(w, r, 1) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), Budget())
	defer cancel()

	started := time.Now()
	report, err := (&scan.Runner{Client: client}).Run(ctx, target, opts)
	if err != nil {
		code, msg := explain(err, target, anonymous)
		fail(w, code, msg)
		return
	}

	next := ""
	if at+1 < len(names) {
		next = names[at+1]
	} else {
		// The last collector has run, so the report the page holds is the
		// finished one. There is no later request to keep it in: the page
		// posts a report back only to continue a scan, and this scan is over.
		addBoundedNotice(&report)
		keepScan(r.Context(), &report)
	}
	writeJSON(w, StepResult{
		Mode: "hosted", Collector: name, Next: next,
		TookMS: time.Since(started).Milliseconds(), Report: report,
		Limits: client.RateSnapshot(),
	})
}

// What a hosted read of one repository's commit history may spend.
//
// The cap is a time limit turned into requests. The commits endpoint serves a
// hundred commits per request, so 2000 commits is twenty requests plus one for
// the repository record, which finishes well inside the function's budget even
// on a slow day. The command line has no such wall clock and reads 10,000.
//
// The cost is what the visitor throttle charges for one history, counted in
// collector runs, because that is the unit the limit is kept in. A collector
// on the hosted plan spends a handful of requests; this spends twenty one. So
// one history is about four collector runs, and five is that rounded against
// the visitor rather than in their favour. At the default allowance it leaves
// a visitor about two dozen histories an hour on the server's own credential.
const (
	repoHistoryCommits = 2000
	repoHistoryCost    = 5
)

// RepoEnvelope wraps a hosted repository history, so the page can tell it
// from a report without guessing.
type RepoEnvelope struct {
	Mode    string            `json:"mode"`
	History model.RepoHistory `json:"history"`
}

// hostedRepoNotice is the line every hosted history carries. A history read
// here is not the one the command line reads, and must never be mistaken for
// it: this says so even when the cap was not reached.
var hostedRepoNotice = fmt.Sprintf(
	"this is a hosted read, capped at %d commits by the server's time limit. Run the command line tool for a repository with more history than that",
	repoHistoryCommits)

// sessionFor builds the client one request runs on. It is a variable so that
// a test can point a handler at a GitHub that exists only in the test, which
// is the only way to exercise what the handler does with an answer.
var sessionFor = session

// RepoHistory serves GET or POST /api/repo: one repository's commit history.
//
// Named with an author it is that account's own commits there, with the names
// and addresses it committed under. Named without one it is who committed and
// how much, by account, with nobody's address: the same rule the command line
// follows, and the reason it is not a per account setting.
//
// Nothing is posted to this endpoint, so there is no client supplied report to
// clean: the two query parameters are the whole input, and both are checked
// against the shape GitHub allows before any request is built from them. The
// repository must be public, which ReadRepoHistory establishes against
// GitHub's own record. That check matters most here, because the server's own
// token may see repositories the visitor cannot.
func RepoHistory(w http.ResponseWriter, r *http.Request) {
	setHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, "use GET or POST")
		return
	}
	full := strings.TrimSpace(r.URL.Query().Get("repo"))
	if !collect.ValidRepoName(full) {
		fail(w, http.StatusBadRequest, "repo must be a repository, written as owner/name")
		return
	}
	author := strings.TrimSpace(strings.TrimPrefix(r.URL.Query().Get("author"), "@"))
	if author != "" && !ValidTarget(author) {
		fail(w, http.StatusBadRequest, "author must be a valid GitHub username")
		return
	}
	// Counted only once the request is known to be one that will read
	// something: a malformed request costs the visitor nothing.
	if !admit(w, r, repoHistoryCost) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), Budget())
	defer cancel()

	client, _, anonymous := sessionFor(r)
	history, err := collect.ReadRepoHistory(ctx, client, full,
		collect.RepoHistoryOptions{Author: author, MaxCommits: repoHistoryCommits}, nil)
	if err != nil {
		code, msg := explainRepo(err, full, anonymous)
		fail(w, code, msg)
		return
	}
	history.Warnings = append(history.Warnings, model.Warning{
		Collector: "hosted", Kind: model.KindNote, Message: hostedRepoNotice, At: time.Now().UTC(),
	})
	writeJSON(w, RepoEnvelope{Mode: "hosted", History: history})
}

// explainRepo turns a failed read of a repository into a status and a
// sentence. The repository's own refusals are its own: the rest of the
// failures a hosted request can meet are the same ones a scan meets.
func explainRepo(err error, full string, anonymous bool) (int, string) {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "no public repository"):
		return http.StatusNotFound, "GitHub has no public repository " + full + ". Check the spelling, and note that a private repository is not read here even if the server could see it."
	case strings.Contains(msg, "is a private repository"):
		return http.StatusNotFound, full + " is a private repository, and gosint reads public data only."
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "The server's time limit was reached before any of this repository's history could be read. It is a large repository: run the command line tool for it."
	}
	return explain(err, full, anonymous)
}

// repoName matches owner/name as GitHub allows them. It is deliberately
// strict: this is the check that stops a posted report from steering a
// collector's request somewhere else.
var repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)

func validRepo(full string) bool {
	if !repoName.MatchString(full) {
		return false
	}
	_, name, _ := strings.Cut(full, "/")
	return name != "." && name != ".."
}

func validSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// registries is every package registry a Package may name. It is the list in
// the model's own description of the field: a registry the scan starts to
// read has to be added here as well, or its rows are dropped on the way back.
var registries = []string{"npm", "pypi", "crates.io"}

// plainName reports whether a name on a service other than GitHub is free of
// what could turn a lookup of it into a different request. There is no one
// rule for such names: a registry scopes them with "@" and "/", other services
// use dots, colons and tildes. So nothing is required of the name, and only
// what steers a request is refused: a query or a fragment, a percent escape,
// a backslash, a control character, and a path segment that climbs.
func plainName(s string) bool {
	if s == "" || len(s) > 200 {
		return false
	}
	for _, c := range s {
		if unicode.IsControl(c) || strings.ContainsRune(`?#%\`, c) {
			return false
		}
	}
	for _, part := range strings.Split(s, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

// webAddress reports whether s is an http or https address with a host. It is
// asked only of addresses a collector builds itself, to a registry's page for
// a package or to an archived copy, which are always that. One that is not
// was not written by a collector.
func webAddress(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil
}

// copied reports whether a piece of text taken down from what somebody typed
// can be carried as it is. An address out of a profile or a README comes in
// any shape, "example.com/me" with no scheme among them, and it is recorded
// and never followed, so nothing is asked of its shape. A control character
// is the one thing no such text holds honestly.
func copied(s string) bool {
	return !strings.ContainsFunc(s, unicode.IsControl)
}

func validPresence(v model.Presence) bool {
	// A known basis, because the basis is what says how far the row can be
	// trusted, and one nothing knows could be shown as anything. A platform
	// and a handle or an address, because that is what makes a row a row:
	// the scan's own merge of these rows drops one without them.
	if !export.KnownBasis(v.Basis) || strings.TrimSpace(v.Platform) == "" || !copied(v.Platform) {
		return false
	}
	if v.Handle == "" && strings.TrimSpace(v.URL) == "" {
		return false
	}
	return (v.Handle == "" || plainName(v.Handle)) && copied(v.URL)
}

func validPackage(v model.Package) bool {
	// The repository may be empty: a package tied by the account that
	// publishes it has none.
	return slices.Contains(registries, v.Registry) && plainName(v.Name) &&
		(v.Repo == "" || validRepo(v.Repo)) && webAddress(v.URL)
}

/* ------------------------------- what GitHub says in passing, on the way back --- */

// The sections below are read off records that are about something else, and
// they come back from the client like everything else. None of them is read
// again by a later collector, so none can steer a request; what they can do
// is be shown to a reader. So the rules here are about what a row claims: a
// standing the report format does not define, a key that is not a key, a day
// that is not a day, an address dressed up as a host name.
const (
	// maxCalendarDays bounds the contribution calendar. GitHub has existed
	// since 2008, so even a complete calendar is under seven thousand days.
	// This leaves room and still refuses an unbounded list.
	maxCalendarDays = 8000
	// maxCircleTallies bounds one of the four tallies. A scan writes the
	// fifteen most common values of each.
	maxCircleTallies = 50
	// maxCircleValue bounds one tallied value. A scan cuts these at eighty
	// characters, because they are free text somebody typed.
	maxCircleValue = 200
	// maxExcerpt bounds a passage of somebody else's file. A scan cuts them
	// at two hundred characters.
	maxExcerpt = 1000
	// maxFreeText bounds a piece of text carried only to be shown: a name on
	// a commit, an environment name, the description of a list.
	maxFreeText = 500
	// maxPath bounds a file path inside a repository.
	maxPath = 1000
)

var (
	// hostName is a host as a deployment record names one. It is deliberately
	// not a URL: only the host of a deployment's address is kept, and a value
	// that still carries a scheme, a path, a port or credentials is not one a
	// collector wrote. "github.com@evil.example" shows one name and leads to
	// another, and a reader shown it reads the wrong one.
	hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)
	// signingKeyHex is a PGP key as the signature carries it: the issuer key
	// id in upper case hex, or the fingerprint of a version 4, 5 or 6 key.
	signingKeyHex = regexp.MustCompile(`^(?:[0-9A-F]{16}|[0-9A-F]{40}|[0-9A-F]{64})$`)
	// signingKeySSH is the fingerprint of the public key inside an SSH
	// signature: a SHA-256 digest in unpadded base64.
	signingKeySSH = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}=?$`)
	// sigReasonWord is GitHub's own word for its verdict on a signature:
	// valid, unsigned, unknown_key, expired_key, unverified_email and more.
	// The list is open, so the shape is checked and not the word.
	sigReasonWord = regexp.MustCompile(`^[a-z_]{1,40}$`)
	// starListSlug is a list's name as it appears in its own address, in the
	// shape the collector reads it in.
	starListSlug = regexp.MustCompile(`^[A-Za-z0-9%][A-Za-z0-9%._~-]{0,199}$`)
	// addressLike is the shape of an address. It is asked only of an address
	// the report already holds for the account itself; nothing follows it.
	addressLike = regexp.MustCompile(`^[^\s<>@]{1,64}@[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
)

// onGitHub reports whether s is an address on GitHub's own site. The two
// sections that carry one build it themselves, out of a repository name or a
// login, so anything else was not written by a collector.
func onGitHub(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	return err == nil && u.Scheme == "https" && u.Host == "github.com" && u.User == nil
}

// shown reports whether a piece of text carried only to be read is one a
// collector could have written: bounded, and free of the control characters
// no such text holds honestly.
func shown(s string, limit int) bool {
	return len(s) <= limit && copied(s)
}

// repoOwner is the owner half of a repository name that validRepo accepted.
func repoOwner(full string) string {
	owner, _, _ := strings.Cut(full, "/")
	return owner
}

// validAccess keeps the owner and the repository saying the same thing. The
// rows are grouped and read by owner, and a row whose owner is not the
// owner of its repository would file an organization's access under another
// name.
func validAccess(v model.Access) bool {
	return validRepo(v.Repo) && export.KnownStanding(v.Standing) &&
		strings.EqualFold(v.Owner, repoOwner(v.Repo))
}

// validUnlinked holds a row to the rule the section is built on: an address
// is kept only where something ties the row to this account. On any other row
// it is a stranger's, and this tool does not carry other people's addresses,
// so a row that has one did not come from a collector.
func validUnlinked(v model.UnlinkedAuthor) bool {
	if !validRepo(v.Repo) || v.Commits < 0 || !shown(v.Name, maxFreeText) {
		return false
	}
	if v.Match == "" {
		return v.Email == ""
	}
	// A name match on a row whose address GitHub did not give leaves the
	// address empty, so empty is a shape a collector writes.
	return export.KnownMatch(v.Match) && (v.Email == "" || addressLike.MatchString(v.Email))
}

// validSigningKeyID is a key as a signature carries it. An x509 signature
// names no key the scan can read, so the empty value is one a collector
// writes, and GitHub's own key is a PGP key id like any other.
func validSigningKeyID(key string) bool {
	return key == "" || signingKeyHex.MatchString(key) || signingKeySSH.MatchString(key)
}

func validSigningKey(v model.SigningKey) bool {
	return export.KnownSigningKind(v.Kind) && v.Commits >= 0 && validSigningKeyID(v.Key)
}

// validCalendarDay refuses a day that is not one. time.Parse rolls a date
// that does not exist over into the next month, so the date has to come back
// out the way it went in.
func validCalendarDay(v model.CalendarDay) bool {
	if v.Count < 0 {
		return false
	}
	when, err := time.Parse("2006-01-02", v.Date)
	return err == nil && when.Format("2006-01-02") == v.Date
}

func validTally(v model.Tally) bool {
	return v.Count >= 0 && strings.TrimSpace(v.Value) != "" && shown(v.Value, maxCircleValue)
}

// cleanCircle bounds the four tallies and the values in them. The circle is
// one record and not a list, so what is inside it is checked rather than the
// record thrown away, except where the record contradicts itself.
func cleanCircle(c *model.Circle, dropped *int) *model.Circle {
	if c == nil {
		return nil
	}
	// A scan never writes a negative count here, and "read -1 of 5" is a
	// claim about the scan rather than about the account: there is nothing in
	// such a record worth keeping.
	if c.FollowingTotal < 0 || c.FollowingRead < 0 || c.FollowersTotal < 0 || c.FollowersRead < 0 {
		*dropped++
		return nil
	}
	for _, list := range []*[]model.Tally{&c.FollowingLocations, &c.FollowingCompanies, &c.FollowerLocations, &c.FollowerCompanies} {
		*list = keep(*list, dropped, validTally)
		if len(*list) > maxCircleTallies {
			*dropped += len(*list) - maxCircleTallies
			*list = (*list)[:maxCircleTallies]
		}
	}
	return c
}

func validDeployment(v model.Deployment) bool {
	return validRepo(v.Repo) && v.Count >= 0 &&
		shown(v.Environment, maxFreeText) && shown(v.By, maxFreeText) &&
		(v.Host == "" || (len(v.Host) <= 253 && hostName.MatchString(v.Host)))
}

func validStarList(v model.StarList) bool {
	return starListSlug.MatchString(v.Slug) && onGitHub(v.URL) &&
		strings.TrimSpace(v.Name) != "" && shown(v.Name, maxFreeText) &&
		shown(v.Description, maxFreeText) && v.Repos >= 0
}

func validCodeMention(v model.CodeMention) bool {
	return validRepo(v.Repo) && export.KnownCodeKind(v.Kind) && onGitHub(v.URL) &&
		(v.Owner == "" || strings.EqualFold(v.Owner, repoOwner(v.Repo))) &&
		shown(v.Path, maxPath) && shown(v.Excerpt, maxExcerpt)
}

// Clean removes from a client supplied report every record a collector could
// turn into a request and whose name is not shaped like a real one, and every
// repository flagged private. It returns how many records it dropped.
//
// What has to hold for a row to be kept depends on what a later step could do
// with it. A repository name or a login goes into a GitHub request made with
// the deployment's credential, so it has to be exactly a name GitHub allows.
// A name on another service can go into a request to that service, so it has
// to be free of what steers one. An address is never followed, so it is held
// only to what a collector would have written.
func Clean(rep *model.Report) int {
	dropped := 0
	if rep.Profile != nil && !strings.EqualFold(rep.Profile.Login, rep.Target) {
		rep.Profile = nil
		dropped++
	}
	rep.Repos = keep(rep.Repos, &dropped, func(v model.Repo) bool { return validRepo(v.FullName) && !v.Private })
	rep.RepoContribs = keep(rep.RepoContribs, &dropped, func(v model.RepoContribution) bool { return validRepo(v.Repo) })
	rep.Orgs = keep(rep.Orgs, &dropped, func(v model.Org) bool { return ValidTarget(v.Login) })
	rep.Commits = keep(rep.Commits, &dropped, func(v model.Commit) bool { return validRepo(v.Repo) && validSHA(v.SHA) })
	rep.PRs = keep(rep.PRs, &dropped, func(v model.PullRequest) bool { return validRepo(v.Repo) })
	rep.Releases = keep(rep.Releases, &dropped, func(v model.Release) bool { return validRepo(v.Repo) })
	rep.Starred = keep(rep.Starred, &dropped, func(v model.Star) bool { return validRepo(v.Repo) && ValidTarget(v.Owner) })
	rep.Mentions = keep(rep.Mentions, &dropped, func(v model.Mention) bool { return validRepo(v.Repo) })
	rep.Discussions = keep(rep.Discussions, &dropped, func(v model.Discussion) bool { return validRepo(v.Repo) })
	rep.Issues = keep(rep.Issues, &dropped, func(v model.Issue) bool { return validRepo(v.Repo) })
	rep.Removed = keep(rep.Removed, &dropped, func(v model.RemovedCommit) bool { return validRepo(v.Repo) && validSHA(v.SHA) })
	rep.Presence = keep(rep.Presence, &dropped, validPresence)
	rep.Packages = keep(rep.Packages, &dropped, validPackage)
	rep.Snapshots = keep(rep.Snapshots, &dropped, func(v model.Snapshot) bool { return webAddress(v.URL) })
	rep.WebMentions = keep(rep.WebMentions, &dropped, func(v model.WebMention) bool { return webAddress(v.URL) && copied(v.Link) })
	rep.Access = keep(rep.Access, &dropped, validAccess)
	rep.Unlinked = keep(rep.Unlinked, &dropped, validUnlinked)
	rep.Signing = keep(rep.Signing, &dropped, validSigningKey)
	rep.Calendar = keep(rep.Calendar, &dropped, validCalendarDay)
	if len(rep.Calendar) > maxCalendarDays {
		dropped += len(rep.Calendar) - maxCalendarDays
		rep.Calendar = rep.Calendar[:maxCalendarDays]
	}
	rep.Circle = cleanCircle(rep.Circle, &dropped)
	rep.Deployments = keep(rep.Deployments, &dropped, validDeployment)
	rep.StarLists = keep(rep.StarLists, &dropped, validStarList)
	rep.CodeMentions = keep(rep.CodeMentions, &dropped, validCodeMention)

	// What GitHub writes on a record that is about something else. These are
	// fields and not records: the commit or the thread is worth keeping
	// without them, and a scan reads the field again on the next step
	// anyway, so the field is cleared and the row stays. Cleared after the
	// lists above are filtered, so nothing is counted for a row that went.
	for i := range rep.Commits {
		c := &rep.Commits[i]
		scrub(&c.SigKind, &dropped, export.KnownSigningKind)
		scrub(&c.SigKey, &dropped, validSigningKeyID)
		scrub(&c.SigReason, &dropped, sigReasonWord.MatchString)
	}
	for i := range rep.PRs {
		scrub(&rep.PRs[i].Association, &dropped, export.KnownAssociation)
	}
	for i := range rep.Issues {
		scrub(&rep.Issues[i].Association, &dropped, export.KnownAssociation)
	}
	if e := rep.Extras; e != nil {
		// One record, not a list, so it is kept and what is inside it is
		// checked. An account it sponsors is a login. A pinned entry is a
		// repository when it has a slash in it and a gist's file name when
		// it has none, and only the first of those can become a request.
		e.Sponsoring = keep(e.Sponsoring, &dropped, ValidTarget)
		e.Pinned = keep(e.Pinned, &dropped, func(s string) bool { return !strings.Contains(s, "/") || validRepo(s) })
	}
	if rep.Plan != nil {
		// The plan is rewritten by every step from the server's own options.
		// The one part carried over is the list of collectors, and only real
		// collector names are carried.
		known := scan.Names()
		real := func(name string) bool { return slices.Contains(known, name) }
		rep.Plan.Collectors = keep(rep.Plan.Collectors, &dropped, real)
		rep.Plan.Skipped = keep(rep.Plan.Skipped, &dropped, real)
		rep.Plan.Options = nil
	}
	return dropped
}

// scrub empties a field whose value is not one a collector could have
// written, and counts it the way a dropped row is counted. It is for the
// fields a record is still worth having without: the alternative is throwing
// a commit or a thread away over a word printed beside it.
func scrub(s *string, dropped *int, ok func(string) bool) {
	if *s != "" && !ok(*s) {
		*s = ""
		*dropped++
	}
}

func keep[T any](in []T, dropped *int, ok func(T) bool) []T {
	out := in[:0]
	for _, v := range in {
		if ok(v) {
			out = append(out, v)
		} else {
			*dropped++
		}
	}
	return out
}

// Render turns a report the page already holds into a Markdown or CSV file,
// using the same renderer as the command line tool.
func Render(w http.ResponseWriter, r *http.Request) {
	setHeaders(w)
	export.ServeRendered(w, r)
}

// Meta tells the front end which mode it is talking to. The local server
// reports "local" and streams progress over server sent events; a hosted
// deployment reports "hosted", runs a bounded scan and returns one JSON body.
// Meta says what this deployment can do, and what it has left. The body is
// built in allowance.go, beside the measurement it rests on.
func Meta(w http.ResponseWriter, r *http.Request) {
	writeMeta(w, r)
}
