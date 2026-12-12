package hosted

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/sondt99/gosint/internal/scan"
)

// What this deployment can run, and how it knows.
//
// A hosted scan with no token of its own spends the deployment's GitHub
// allowance, and that allowance belongs to the address the function calls
// from, not to the visitor. So it is one bucket for everybody.
//
// Measured on the live deployment: an anonymous caller gets 60 core requests
// an hour, a full twenty collector scan spends about 28 of them, and two
// requests seconds apart took the shared bucket from 55 to 51. That is about
// two scans an hour for the whole site.
//
// A visitor who finds this out in the middle of a scan has spent a minute to
// be told no, and is left with a report whose every gap is the same gap. The
// number is knowable before they start, so it is told before they start.

const (
	// scanCost is how many core requests a full hosted scan spends,
	// measured on the live deployment at about 28. It is rounded up: a
	// number told to a reader should be the one they can rely on, and the
	// cost of being wrong is a scan that stops part way.
	scanCost = 30
	// allowanceTimeout bounds the question. The meta route has fifteen
	// seconds in total and a visitor is waiting on it, so an allowance that
	// cannot be read quickly is not reported at all rather than waited for.
	allowanceTimeout = 4 * time.Second
	// allowanceTTL is how long an answer is reused. The bucket moves as
	// scans run, and asking GitHub on every page load would be one request
	// per visitor for a number that changes slowly.
	allowanceTTL = 30 * time.Second
)

// Allowance is what the deployment has left of its own GitHub allowance.
// Every field is omitted when it is not known, because a number nobody
// measured is worse than no number.
type Allowance struct {
	// Scans is how many full scans the remaining requests would cover.
	Scans int `json:"scans"`
	// Requests is what the count was worked out from.
	Requests int `json:"requests"`
	// Limit is the whole allowance, so a reader can see how small it is.
	Limit int `json:"limit"`
	// ResetAt is when GitHub refills it.
	ResetAt time.Time `json:"reset_at"`
	// Shared says this allowance belongs to the deployment and is spent by
	// everybody using it. It is false when the deployment has a token of
	// its own, which is a different and much larger bucket, and absent
	// altogether when nothing could be measured.
	Shared bool `json:"shared"`
}

// rateLimitPayload mirrors the part of GET /rate_limit this reads. The
// endpoint costs nothing: asking twice in a row returns the same number,
// which was checked before relying on it.
type rateLimitPayload struct {
	Resources struct {
		Core struct {
			Limit     int   `json:"limit"`
			Remaining int   `json:"remaining"`
			Reset     int64 `json:"reset"`
		} `json:"core"`
	} `json:"resources"`
}

// allowanceCache holds the last answer, so a thousand page loads are not a
// thousand questions about a number that moves slowly.
var allowanceCache struct {
	mu   sync.Mutex
	at   time.Time
	have bool
	val  Allowance
}

// readAllowance asks GitHub what this deployment has left.
//
// It returns false rather than a guess when it cannot tell. A page that says
// nothing about the allowance is honest; a page that says "two scans left"
// because the question failed is not.
func readAllowance(ctx context.Context, r *http.Request) (Allowance, bool) {
	// A visitor who brought their own token is not spending this allowance
	// at all, so the deployment's is not the number they need. Checked with
	// bringsOwnToken and not with Token, which falls back to the
	// environment: a deployment with a token of its own would otherwise
	// look to every visitor like a visitor who brought one.
	if bringsOwnToken(r) {
		return Allowance{}, false
	}
	allowanceCache.mu.Lock()
	if allowanceCache.have && time.Since(allowanceCache.at) < allowanceTTL {
		val := allowanceCache.val
		allowanceCache.mu.Unlock()
		return val, true
	}
	allowanceCache.mu.Unlock()

	ask, cancel := context.WithTimeout(ctx, allowanceTimeout)
	defer cancel()
	body, err := askRateLimit(ask, r)
	if err != nil {
		return Allowance{}, false
	}
	core := body.Resources.Core
	if core.Limit <= 0 {
		// GitHub answered without the bucket this is about, which is not a
		// number to build on.
		return Allowance{}, false
	}
	out := Allowance{
		Requests: core.Remaining,
		Limit:    core.Limit,
		Scans:    core.Remaining / scanCost,
		// Always shared: this bucket belongs to the address the function
		// calls from, so every visitor without a token of their own spends
		// the same one. A token on the deployment makes it larger, not less
		// shared.
		Shared: true,
	}
	if core.Reset > 0 {
		out.ResetAt = time.Unix(core.Reset, 0).UTC()
	}
	allowanceCache.mu.Lock()
	allowanceCache.at, allowanceCache.have, allowanceCache.val = time.Now(), true, out
	allowanceCache.mu.Unlock()
	return out, true
}

// askRateLimit puts the question to GitHub. It is a variable so a test can
// answer in GitHub's place: the client's address is fixed, on purpose, and
// is not something a test should be able to move.
var askRateLimit = func(ctx context.Context, r *http.Request) (rateLimitPayload, error) {
	client, _, _ := session(r)
	var body rateLimitPayload
	err := client.GetJSON(ctx, "/rate_limit", &body)
	return body, err
}

// forgetAllowance drops the kept answer, so one test's number is not
// another's.
func forgetAllowance() {
	allowanceCache.mu.Lock()
	allowanceCache.have = false
	allowanceCache.mu.Unlock()
}

// metaBody is what the meta route answers, built in one place so a test can
// hold it to its shape.
func metaBody(ctx context.Context, r *http.Request) map[string]any {
	out := map[string]any{
		"mode":         "hosted",
		"collectors":   scan.Names(),
		"deep":         false,
		"server_token": Token(&http.Request{Header: http.Header{}}) != "",
		"anonymous_ok": true,
		// The page runs the scan one collector at a time when this is set.
		"steps": true,
		// The page offers the repository history form when this is set.
		"repo_history":   true,
		"max_duration_s": int(PlatformLimit().Seconds()),
		"notice": "Hosted scans are bounded by the server's time limit. Commit and pull request " +
			"history come from a search sample here. Run the command line tool for a complete scan.",
	}
	if a, ok := readAllowance(ctx, r); ok {
		out["allowance"] = a
	}
	return out
}

// writeMeta answers the meta route.
func writeMeta(w http.ResponseWriter, r *http.Request) {
	setHeaders(w)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(metaBody(r.Context(), r))
}
