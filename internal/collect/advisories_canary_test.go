package collect

import (
	"context"
	"os"
	"regexp"
	"testing"

	"github.com/sondt99/git-o-sint/internal/ghclient"
)

// ghsaPattern mirrors the id shape the advisory collector extracts from the
// credit search page.
var ghsaPattern = regexp.MustCompile(`(?i)GHSA-[0-9a-z]{4}-[0-9a-z]{4}-[0-9a-z]{4}`)

// TestAdvisoryHTMLCanary is the tripwire for the only HTML surface in this
// tool.
//
// GitHub exposes no API for "which advisories credit this user": GraphQL
// SecurityAdvisory has no credits field, and REST /advisories?credit= is
// silently ignored and returns unrelated rows. So the collector parses the
// credit search page, and a layout change there would make every target look
// like it has no advisories.
//
// The control account is the project owner's own, which is credited on dozens
// of real advisories: it is stable, and using it involves nobody who did not
// agree to be a test fixture. GOSINT_CANARY_ACCOUNT overrides it. If this test
// fails, the parser needs updating; it does not mean the account lost its
// credits.
func TestAdvisoryHTMLCanary(t *testing.T) {
	if os.Getenv("GOSINT_CANARY") == "" {
		t.Skip("set GOSINT_CANARY=1 to run the advisory HTML parser canary")
	}
	control := os.Getenv("GOSINT_CANARY_ACCOUNT")
	if control == "" {
		control = "sondt99"
	}

	client := ghclient.New()
	ctx := context.Background()

	body, err := client.GetHTML(ctx, "/advisories", map[string][]string{
		"query": {"credit:" + control},
	})
	if err != nil {
		t.Fatalf("advisory credit search failed: %v", err)
	}
	ids := uniqueIDs(ghsaPattern.FindAllString(string(body), -1))
	if len(ids) == 0 {
		t.Fatalf("the advisory credit search returned no GHSA ids for %q.\n"+
			"Either the page layout changed or the query syntax changed.\n"+
			"The collector must be updated: until then every target will look like it has no advisories.", control)
	}
	t.Logf("credit search for %q yielded %d advisory ids", control, len(ids))

	// The ids must also resolve through the REST API and name the control
	// account in their credits, which proves the search filter is still being
	// applied rather than returning a generic list.
	var credited int
	for i, id := range ids {
		if i >= 3 {
			break
		}
		var adv struct {
			GHSAID  string `json:"ghsa_id"`
			Credits []struct {
				User struct {
					Login string `json:"login"`
				} `json:"user"`
			} `json:"credits"`
		}
		if err := client.GetJSON(ctx, "/advisories/"+id, &adv); err != nil {
			t.Fatalf("advisory %s did not resolve through REST: %v", id, err)
		}
		for _, c := range adv.Credits {
			if equalFold(c.User.Login, control) {
				credited++
				break
			}
		}
	}
	if credited == 0 {
		t.Fatalf("none of the sampled advisories credit %q.\n"+
			"The credit filter is no longer being applied, so results would be unrelated noise.", control)
	}
}

func uniqueIDs(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		k := lower(s)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	return out
}

func lower(s string) string {
	b := []byte(s)
	for i := range b {
		if 'A' <= b[i] && b[i] <= 'Z' {
			b[i] += 32
		}
	}
	return string(b)
}
