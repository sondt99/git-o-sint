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
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sondt99/git-o-sint/internal/collect"
	"github.com/sondt99/git-o-sint/internal/export"
	"github.com/sondt99/git-o-sint/internal/ghclient"
	"github.com/sondt99/git-o-sint/internal/limiter"
	"github.com/sondt99/git-o-sint/internal/model"
	"github.com/sondt99/git-o-sint/internal/scan"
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
	o.Collect = collect.Options{
		MaxRepos:       150,
		FetchLanguages: false,
		CommitRepos:    8,
		CommitsPerRepo: 100,
		IncludeForks:   false,
		OrgRepos:       true,
		Pivot:          false,
		Deep:           false,

		Relations:        true,
		ContributorRepos: 10,
		StargazerRepos:   5,
		StargazerPages:   2,
		RelationTop:      100,

		// The full commit walk does not fit the time limit, but a search
		// sample does, and without it a hosted report has no commits and so
		// no email addresses either, since commits are where addresses live.
		CommitSearchPages: 3,
		PRSearchPages:     2,
	}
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

// Scan serves GET or POST /api/scan.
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

	// No token is a supported way to run, not an error. It is a much smaller
	// scan, and the report says so, but refusing outright would make the tool
	// useless to anyone who has not set a credential up yet.
	tok := Token(r)
	anonymous := tok == ""

	deadline := Budget()
	ctx, cancel := context.WithTimeout(r.Context(), deadline)
	defer cancel()

	var client *ghclient.Client
	opts := Options()
	if anonymous {
		client = ghclient.New(ghclient.WithAnonymous(true))
		opts = AnonymousOptions()
	} else {
		client = ghclient.New(ghclient.WithToken(tok))
	}
	runner := &scan.Runner{Client: client}

	started := time.Now()
	report, err := runner.Run(ctx, target, opts)
	if err != nil {
		code, msg := http.StatusBadGateway, err.Error()
		switch {
		case strings.Contains(msg, "not found on GitHub"):
			code = http.StatusNotFound
			msg = "GitHub has no account named " + target + ". Check the spelling."
		case errors.Is(err, limiter.ErrExhausted),
			strings.Contains(msg, "budget exhausted"),
			strings.Contains(msg, "rate limit exceeded"):
			code = http.StatusTooManyRequests
			if anonymous {
				msg = "GitHub's anonymous allowance for this server is used up. Anonymous requests share " +
					"60 per hour across everyone leaving through the same address, and that has run out " +
					"for now. Add your own token to scan with your own allowance of 5000 per hour."
			} else {
				msg = "This token has used up its GitHub allowance for the hour. Wait for it to reset, or use another token."
			}
		case strings.Contains(msg, "Bad credentials"):
			code = http.StatusUnauthorized
			msg = "GitHub rejected that token. It may be mistyped, expired or revoked. Remove it to scan anonymously, or paste a working one."
		case errors.Is(err, context.DeadlineExceeded):
			code = http.StatusGatewayTimeout
			msg = "The scan ran out of time before it could read the profile. Try again in a moment."
		}
		fail(w, code, msg)
		return
	}

	// Say plainly that this was a bounded run. A hosted report that silently
	// omitted deep collection would read as an empty truth.
	report.AddWarning("hosted", fmt.Sprintf(
		"bounded hosted scan with a %s budget: per repo commit walks and pull request history are "+
			"disabled here. Run the CLI for a complete scan", deadline))
	if time.Since(started) > deadline-5*time.Second {
		report.AddWarning("hosted", "the scan used its entire time budget, so later collectors may be incomplete")
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(Envelope{Mode: "hosted", Report: report})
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
func Meta(w http.ResponseWriter, _ *http.Request) {
	setHeaders(w)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"mode":           "hosted",
		"collectors":     scan.Names(),
		"deep":           false,
		"server_token":   os.Getenv("GITHUB_TOKEN") != "",
		"anonymous_ok":   true,
		"max_duration_s": int(PlatformLimit().Seconds()),
		"notice": "Hosted scans are bounded by the function time limit. Per repo commit walks and " +
			"pull request history are disabled here. Run the CLI for a complete scan.",
	})
}
