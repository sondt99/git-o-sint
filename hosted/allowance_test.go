package hosted

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// answerAs stands in for GitHub's rate limit route, and clears every token
// variable so a credential in the environment of whoever runs the suite
// cannot turn a test into a live request. It returns a counter of how many
// times GitHub was asked.
func answerAs(t *testing.T, answer func() (rateLimitPayload, error)) *int {
	t.Helper()
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "GOSINT_TOKEN"} {
		t.Setenv(k, "")
	}
	asked := 0
	old := askRateLimit
	askRateLimit = func(context.Context, *http.Request) (rateLimitPayload, error) {
		asked++
		return answer()
	}
	t.Cleanup(func() { askRateLimit = old })
	forgetAllowance()
	t.Cleanup(forgetAllowance)
	return &asked
}

// core builds GitHub's answer for the one bucket this reads.
func core(remaining, limit int, reset time.Time) rateLimitPayload {
	var p rateLimitPayload
	p.Resources.Core.Remaining, p.Resources.Core.Limit = remaining, limit
	if !reset.IsZero() {
		p.Resources.Core.Reset = reset.Unix()
	}
	return p
}

func meta() *http.Request { return httptest.NewRequest(http.MethodGet, "/api/meta", nil) }

func TestTheAllowanceIsToldInScansAndNotInRequests(t *testing.T) {
	reset := time.Now().Add(42 * time.Minute).Truncate(time.Second)
	asked := answerAs(t, func() (rateLimitPayload, error) { return core(60, 60, reset), nil })

	got, ok := readAllowance(context.Background(), meta())
	if !ok {
		t.Fatal("the allowance was not read at all")
	}
	// The measurement this rests on: a full scan is about thirty requests,
	// so a full anonymous allowance is two scans and not sixty of anything.
	if got.Scans != 2 {
		t.Errorf("scans = %d, want 2 from a full anonymous allowance", got.Scans)
	}
	if got.Requests != 60 || got.Limit != 60 {
		t.Errorf("requests = %d of %d", got.Requests, got.Limit)
	}
	if !got.Shared {
		t.Error("the allowance does not say it is shared, which is the whole point of telling a visitor about it")
	}
	if !got.ResetAt.Equal(reset.UTC()) {
		t.Errorf("reset = %v, want %v", got.ResetAt, reset.UTC())
	}

	// Asked again straight away, GitHub is not asked again.
	if _, ok := readAllowance(context.Background(), meta()); !ok {
		t.Fatal("the second read failed")
	}
	if *asked != 1 {
		t.Errorf("GitHub was asked %d times for a number that moves slowly", *asked)
	}
}

func TestTheAllowanceRoundsDownToWholeScans(t *testing.T) {
	for _, tc := range []struct{ remaining, want int }{
		{60, 2}, {59, 1}, {30, 1}, {29, 0}, {1, 0}, {0, 0},
	} {
		answerAs(t, func() (rateLimitPayload, error) { return core(tc.remaining, 60, time.Now().Add(time.Hour)), nil })
		got, ok := readAllowance(context.Background(), meta())
		if !ok {
			t.Fatalf("%d remaining: not read", tc.remaining)
		}
		// Rounded down on purpose: a number told to a reader is one they can
		// rely on, and being wrong the other way is a scan that stops part way.
		if got.Scans != tc.want {
			t.Errorf("%d requests left = %d scans, want %d", tc.remaining, got.Scans, tc.want)
		}
	}
}

// TestAnAllowanceThatCannotBeReadIsNotInvented: a page that says nothing
// about the allowance is honest. One that says "two scans left" because the
// question failed is not.
func TestAnAllowanceThatCannotBeReadIsNotInvented(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func() (rateLimitPayload, error)
	}{
		{"github refuses or is down", func() (rateLimitPayload, error) { return rateLimitPayload{}, errors.New("403") }},
		{"an answer without the bucket", func() (rateLimitPayload, error) { return rateLimitPayload{}, nil }},
		{"a limit of zero", func() (rateLimitPayload, error) { return core(0, 0, time.Time{}), nil }},
		{"a negative limit", func() (rateLimitPayload, error) { return core(5, -1, time.Time{}), nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answerAs(t, tc.answer)
			if got, ok := readAllowance(context.Background(), meta()); ok {
				t.Errorf("an allowance was reported from a question that failed: %+v", got)
			}
		})
	}
}

// TestAFailedQuestionIsNotRemembered: a failure must not be kept as an
// answer, or one bad second would hide the allowance for the next thirty.
func TestAFailedQuestionIsNotRemembered(t *testing.T) {
	fail := true
	asked := answerAs(t, func() (rateLimitPayload, error) {
		if fail {
			return rateLimitPayload{}, errors.New("timeout")
		}
		return core(60, 60, time.Now().Add(time.Hour)), nil
	})
	if _, ok := readAllowance(context.Background(), meta()); ok {
		t.Fatal("a failed question reported an allowance")
	}
	fail = false
	if got, ok := readAllowance(context.Background(), meta()); !ok || got.Scans != 2 {
		t.Errorf("after the failure, the next question gave %+v, %v", got, ok)
	}
	if *asked != 2 {
		t.Errorf("asked %d times, want 2: the failure must not have been kept", *asked)
	}
}

// TestAVisitorsOwnTokenIsNotThisAllowance: their scan spends their five
// thousand an hour, so the deployment's sixty is not the number they need,
// and showing it would be telling them about a queue they are not in.
func TestAVisitorsOwnTokenIsNotThisAllowance(t *testing.T) {
	asked := answerAs(t, func() (rateLimitPayload, error) { return core(60, 60, time.Now()), nil })
	for _, header := range []string{"X-GitHub-Token", "Authorization"} {
		r := meta()
		r.Header.Set(header, "a-token-of-their-own")
		if _, ok := readAllowance(context.Background(), r); ok {
			t.Errorf("%s: the deployment's allowance was reported to a visitor with their own", header)
		}
	}
	if *asked != 0 {
		t.Errorf("GitHub was asked %d times about an allowance the visitor is not spending", *asked)
	}
}

// TestTheDeploymentsOwnTokenIsStillASharedAllowance: a token on the
// deployment makes the bucket larger, not less shared. Every visitor without
// one of their own still spends the same bucket. Token falls back to the
// environment, so this is the case that is easy to get wrong: a deployment
// with a token must not look to every visitor like a visitor who brought one.
func TestTheDeploymentsOwnTokenIsStillASharedAllowance(t *testing.T) {
	answerAs(t, func() (rateLimitPayload, error) { return core(5000, 5000, time.Now().Add(time.Hour)), nil })
	t.Setenv("GOSINT_TOKEN", "the-deployments-own")
	got, ok := readAllowance(context.Background(), meta())
	if !ok {
		t.Fatal("no allowance was reported although the deployment has a token")
	}
	if !got.Shared {
		t.Error("a deployment with a token reported its allowance as not shared")
	}
	if got.Scans != 166 {
		t.Errorf("scans = %d, want 166 from five thousand requests", got.Scans)
	}
}

func TestMetaCarriesTheAllowanceAndNeverTheToken(t *testing.T) {
	answerAs(t, func() (rateLimitPayload, error) { return core(45, 60, time.Now().Add(time.Hour)), nil })
	t.Setenv("GOSINT_TOKEN", "a-secret-that-must-not-travel")

	rec := httptest.NewRecorder()
	Meta(rec, meta())
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("the answer is not JSON: %s", rec.Body.String())
	}
	a, _ := body["allowance"].(map[string]any)
	if a == nil {
		t.Fatalf("no allowance in the answer: %s", rec.Body.String())
	}
	if a["scans"] != float64(1) {
		t.Errorf("scans = %v, want 1 from forty five requests", a["scans"])
	}
	if body["server_token"] != true {
		t.Errorf("server_token = %v, want true", body["server_token"])
	}
	// Only the fact that there is a token travels, never the token.
	if strings.Contains(rec.Body.String(), "a-secret-that-must-not-travel") {
		t.Errorf("the deployment's token reached the answer: %s", rec.Body.String())
	}
}

// TestMetaStillAnswersWhenTheAllowanceCannotBeRead: the page needs the rest
// of this to start at all, so a question GitHub did not answer costs the
// allowance line and nothing else.
func TestMetaStillAnswersWhenTheAllowanceCannotBeRead(t *testing.T) {
	answerAs(t, func() (rateLimitPayload, error) { return rateLimitPayload{}, errors.New("down") })
	rec := httptest.NewRecorder()
	Meta(rec, meta())
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("not JSON: %s", rec.Body.String())
	}
	if _, has := body["allowance"]; has {
		t.Errorf("an allowance was reported though none was read: %v", body["allowance"])
	}
	if body["mode"] != "hosted" || body["collectors"] == nil {
		t.Errorf("the rest of the answer is missing: %s", rec.Body.String())
	}
}
