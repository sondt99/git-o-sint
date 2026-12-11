package collect

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

const (
	ewKeybaseHost  = "keybase.io"
	ewKeybasePath  = "/_/api/1.0/user/lookup.json"
	ewCratesHost   = "crates.io"
	ewCratesPath   = "/api/v1/users/target"
	ewGitLabHost   = "gitlab.com"
	ewGitLabPath   = "/api/v4/users"
	ewDockerHost   = "hub.docker.com"
	ewDockerPath   = "/v2/users/target"
	ewHNHost       = "hn.algolia.com"
	ewHNUserPath   = "/api/v1/users/target"
	ewHNSearchPath = "/api/v1/search"
	ewGravatarHost = "gravatar.com"

	ewTargetID = 4242
	// ewHTMLError is the page Hacker News sends with its 500.
	ewHTMLError = "<!doctype html>\n<html lang=en>\n<title>500 Internal Server Error</title>\n<h1>Internal Server Error</h1>"
	ewNobodyKB  = `{"status":{"code":0,"name":"OK"},"them":[]}`
)

// ewNobody lays down, for every service, the answer it gives for a name it
// does not have. A test then overrides the services it is about.
func ewNobody(out *fakeOutside) {
	out.on(ewKeybaseHost, ewKeybasePath).reply(http.StatusOK, ewNobodyKB)
	out.on(ewCratesHost, "/api/v1/users/").reply(http.StatusNotFound, `{"errors":[{"detail":"Not Found"}]}`)
	out.on(ewGitLabHost, ewGitLabPath).reply(http.StatusOK, `[]`)
	out.on(ewDockerHost, "/v2/users/").reply(http.StatusNotFound, `{"message":"User not found"}`)
	out.on(ewHNHost, "/api/v1/users/").reply(http.StatusInternalServerError, ewHTMLError)
	out.on(ewHNHost, ewHNSearchPath).reply(http.StatusOK, `{"nbHits":0,"hits":[]}`)
	out.on(ewGravatarHost, "/").reply(http.StatusNotFound, `"User not found"`)
}

// ewTask is a scan of "target" whose profile and addresses were gathered.
func ewTask(out *fakeOutside, emails ...model.Email) *Task {
	task := NewTask(nil, "target", DefaultOptions())
	task.SetProfile(model.Profile{Login: "target", ID: ewTargetID})
	task.Ran(Profile{}.Name())
	task.SetEmails(emails)
	task.Ran(Emails{}.Name())
	out.attach(task)
	return task
}

// ewOwnAddress is an address the account publishes itself.
func ewOwnAddress(address string) model.Email {
	return model.Email{Address: address, Count: 1, Prov: model.Provenance{Confidence: model.Verified}}
}

func ewHash(address string) string {
	sum := sha256.Sum256([]byte(address))
	return hex.EncodeToString(sum[:])
}

// ewProof is one proof as Keybase lists it. State 1 is verified.
func ewProof(kind, nametag string, state int) map[string]any {
	service, group := "https://"+kind+".example/"+nametag, kind
	switch kind {
	case "dns":
		service, group = "http://"+nametag, "web:"+nametag
	case "generic_web_site":
		service, group = "https://"+nametag, "web:"+nametag
	case "github":
		service = "https://github.com/" + nametag
	}
	return map[string]any{
		"proof_type": kind, "nametag": nametag, "state": state,
		"service_url": service, "proof_url": service + "/proof", "human_url": service + "/proof",
		"presentation_group": group, "presentation_tag": "post",
	}
}

func ewKeybaseUser(name string, proofs ...map[string]any) map[string]any {
	return map[string]any{
		"id":      "0123456789abcdef",
		"basics":  map[string]any{"username": name, "status": 0},
		"profile": map[string]any{"mtime": nil, "full_name": "A Name", "location": "Somewhere", "bio": "writes  code\nand tests"},
		"proofs_summary": map[string]any{
			"all":     proofs,
			"has_web": true,
		},
	}
}

func ewKeybaseAnswer(t *testing.T, users ...any) string {
	return toJSON(t, map[string]any{"status": map[string]any{"code": 0, "name": "OK"}, "them": users})
}

func ewCratesUser(t *testing.T, login, githubURL string, githubID int) string {
	return toJSON(t, map[string]any{"user": map[string]any{
		"id": 77, "login": login, "name": "A Name",
		"avatar":                  fmt.Sprintf("https://avatars.githubusercontent.com/u/%d?v=4", githubID),
		"url":                     githubURL,
		"github_username_matches": true,
		"created_at":              "2019-07-09T03:55:40Z",
	}})
}

// ewGravatarAccount is one account on a Gravatar profile.
func ewGravatarAccount(shortname, username string, verified, hidden bool) map[string]any {
	return map[string]any{
		"domain": shortname + ".example", "display": "@" + username, "url": "https://" + shortname + ".example/" + username,
		"username": username, "verified": verified, "is_hidden": hidden, "name": shortname, "shortname": shortname,
	}
}

// ewGravatarProfile is a profile as Gravatar serves it, with the two things
// in it that must never be read: an address the profile shows, and the hash
// of its main address.
func ewGravatarProfile(t *testing.T, username string, accounts ...map[string]any) string {
	return toJSON(t, map[string]any{"entry": []any{map[string]any{
		"hash": ewHash("shown-by-gravatar@example.org"), "requestHash": "ffff",
		"profileUrl": "https://gravatar.com/" + username, "preferredUsername": username,
		"displayName": "A Name", "currentLocation": "Somewhere",
		"emails":   []any{map[string]any{"primary": "true", "value": "shown-by-gravatar@example.org"}},
		"accounts": accounts,
	}}})
}

// ewEverybody makes every service answer that it has the account, each in
// its own way.
func ewEverybody(t *testing.T, out *fakeOutside) {
	ewNobody(out)
	out.on(ewKeybaseHost, ewKeybasePath).reply(http.StatusOK, ewKeybaseAnswer(t, ewKeybaseUser("targetkb",
		ewProof("twitter", "target_tw", 1),
		ewProof("github", "target", 1),
		ewProof("hackernews", "target", 1),
		ewProof("dns", "target.example", 1),
		ewProof("generic_web_site", "target.example", 1),
	)))
	out.on(ewCratesHost, ewCratesPath).reply(http.StatusOK, ewCratesUser(t, "target", "https://github.com/target", ewTargetID))
	out.on(ewGitLabHost, ewGitLabPath).reply(http.StatusOK, toJSON(t, []any{map[string]any{
		"id": 9, "username": "Target", "public_email": "gitlab-side@example.org", "name": "A Name",
		"state": "active", "locked": false, "web_url": "https://gitlab.com/Target",
	}}))
	out.on(ewDockerHost, ewDockerPath).reply(http.StatusOK, toJSON(t, map[string]any{
		"id": "abc", "username": "target", "full_name": "A Name", "location": "Somewhere", "company": "",
		"profile_url": "", "date_joined": "2013-04-04T07:59:17Z", "gravatar_email": "docker-side@example.org", "type": "User",
	}))
	out.on(ewHNHost, ewHNUserPath).reply(http.StatusOK, `{"about":"Bug fixer.","karma":12,"username":"target"}`)
	out.on(ewGravatarHost, "/"+ewHash("user@example.com")+".json").reply(http.StatusOK, ewGravatarProfile(t, "target-grav",
		ewGravatarAccount("mastodon", "target_m", true, false),
	))
}

// ewEverything is every row ewEverybody leads to, by the service that
// states it.
var ewEverything = map[string][]string{
	"Keybase":     {"keybase/targetkb", "twitter/target_tw", "website/target.example"},
	"crates.io":   {"crates.io/target"},
	"GitLab":      {"gitlab/target"},
	"Docker Hub":  {"docker/target"},
	"Hacker News": nil, // the same account Keybase proved, so it stays when either fails
	"Gravatar":    {"gravatar/target-grav", "mastodon/target_m"},
}

// ewSaidNothing returns the services the closing note lists as having
// nothing by the name, as one string. A service that failed, or that has
// something which was set aside, must never be in it.
func ewSaidNothing(report model.Report) string {
	const lead = "Nothing by this name on: "
	for _, w := range report.Warnings {
		if _, after, found := strings.Cut(w.Message, lead); found && w.Collector == "elsewhere" && w.Kind == model.KindNote {
			list, _, _ := strings.Cut(after, ". ")
			return list
		}
	}
	return ""
}

func ewRows(report model.Report) map[string]model.Presence {
	out := make(map[string]model.Presence, len(report.Presence))
	for _, p := range report.Presence {
		out[p.Platform+"/"+strings.ToLower(p.Handle)] = p
	}
	return out
}

func ewKeys(rows map[string]model.Presence) []string {
	keys := make([]string, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	sortStrings(keys)
	return keys
}

// TestElsewhereGivesEveryRowItsReason is the whole picture: six services
// that all know the account, and a report in which each row says how much
// that is worth.
func TestElsewhereGivesEveryRowItsReason(t *testing.T) {
	out := newFakeOutside(t)
	ewEverybody(t, out)
	task := ewTask(out, ewOwnAddress("user@example.com"))
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	rows := ewRows(report)

	want := map[string]struct {
		basis string
		conf  model.Confidence
		via   string
	}{
		"keybase/targetkb":       {model.BasisProof, model.Verified, "keybase"},
		"twitter/target_tw":      {model.BasisProof, model.Verified, "keybase"},
		"website/target.example": {model.BasisProof, model.Verified, "keybase"},
		// Hacker News has the name, which alone is a lead. Keybase proved
		// the same account, and the row is kept on the proof.
		"hackernews/target":    {model.BasisProof, model.Verified, "keybase"},
		"crates.io/target":     {model.BasisLogin, model.Verified, ""},
		"gravatar/target-grav": {model.BasisAddress, model.Verified, ""},
		"mastodon/target_m":    {model.BasisAddress, model.Verified, "gravatar"},
		"gitlab/target":        {model.BasisSameName, model.Inferred, ""},
		"docker/target":        {model.BasisSameName, model.Inferred, ""},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %v, want %d of them", ewKeys(rows), len(want))
	}
	for key, w := range want {
		p, ok := rows[key]
		if !ok {
			t.Errorf("%s is missing from %v", key, ewKeys(rows))
			continue
		}
		if p.Basis != w.basis || p.Prov.Confidence != w.conf || p.Via != w.via {
			t.Errorf("%s is recorded on %q, %q, via %q: want %q, %q, via %q", key, p.Basis, p.Prov.Confidence, p.Via, w.basis, w.conf, w.via)
		}
		if p.Prov.Source == "" || p.Prov.Note == "" {
			t.Errorf("%s carries no provenance: %+v", key, p.Prov)
		}
	}
	// The account's own GitHub proof is what ties the Keybase user to it.
	// It is not a second account found.
	if _, ok := rows["github/target"]; ok {
		t.Error("the proof of the GitHub account itself was listed as an account elsewhere")
	}

	kb := rows["keybase/targetkb"]
	if kb.URL != "https://keybase.io/targetkb" || kb.Name != "A Name" || kb.Detail != "location: Somewhere; bio: writes code and tests" {
		t.Errorf("the Keybase account is recorded as %+v", kb)
	}
	// One site proved by a file and by a DNS record is one site, at the
	// address that is not plain http.
	site := rows["website/target.example"]
	if site.URL != "https://target.example" || !strings.Contains(site.Detail, "a DNS record") || !strings.Contains(site.Detail, "a file on the site") {
		t.Errorf("the site is recorded as %+v", site)
	}
	if got := rows["crates.io/target"]; got.URL != "https://crates.io/users/target" || got.Name != "A Name" {
		t.Errorf("the crates.io account is recorded as %+v", got)
	}
	if got := rows["gitlab/target"]; got.Handle != "Target" || got.URL != "https://gitlab.com/Target" || got.Detail != "account state: active" {
		t.Errorf("the GitLab account is recorded as %+v", got)
	}
	if got := rows["docker/target"]; got.URL != "https://hub.docker.com/u/target" || got.Detail != "location: Somewhere; joined: 2013-04-04" {
		t.Errorf("the Docker Hub account is recorded as %+v", got)
	}
	if got := rows["gravatar/target-grav"]; got.URL != "https://gravatar.com/target-grav" || !strings.Contains(got.Detail, "registered to user@example.com") {
		t.Errorf("the Gravatar profile is recorded as %+v", got)
	}

	if got := out.requestsTo(ewKeybaseHost)[0]; got.param("github") != "target" || !strings.Contains(got.param("fields"), "proofs_summary") {
		t.Errorf("Keybase was asked %q", got.Query)
	}
	if got := out.requestsTo(ewGitLabHost)[0].param("username"); got != "target" {
		t.Errorf("GitLab was asked about %q", got)
	}

	if s, ok := statOf(report, "Accounts elsewhere"); !ok || s.Value != len(want) {
		t.Errorf("accounts elsewhere = %+v (found %v), want %d", s, ok, len(want))
	}
	if s, ok := statOf(report, "Accounts elsewhere by name only"); !ok || s.Value != 2 {
		t.Errorf("by name only = %+v (found %v), want GitLab and Docker Hub", s, ok)
	}
	if gaps := gapsOf(report, "elsewhere"); len(gaps) != 0 {
		t.Errorf("every service answered, but gaps were recorded: %v", gaps)
	}
	for _, label := range []string{"Keybase", "crates.io", "GitLab", "Docker Hub", "Hacker News", "Gravatar (1 address(es), by hash)"} {
		if !hasNote(report, "elsewhere", label) {
			t.Errorf("the closing note does not say %s was asked: %v", label, warningsOf(report, "elsewhere"))
		}
	}
	if said := ewSaidNothing(report); said != "" {
		t.Errorf("services that have the account are listed as having nothing: %s", said)
	}

	// What the services send beside the account must stay there: the
	// address a Gravatar profile shows, and the ones GitLab and Docker Hub
	// have fields for.
	text := reportText(t, report)
	for _, leak := range []string{"shown-by-gravatar", "gitlab-side", "docker-side", ewHash("shown-by-gravatar@example.org")} {
		if strings.Contains(text, leak) {
			t.Errorf("%q reached the report", leak)
		}
	}
}

// TestElsewhereNothingAnywhereIsAnAnswer pins the difference the whole tool
// rests on: six services saying "nobody by that name" is a result, with no
// gap, and the report says which services said it.
func TestElsewhereNothingAnywhereIsAnAnswer(t *testing.T) {
	out := newFakeOutside(t)
	ewNobody(out)
	// Gravatar was seen to answer 200 with nothing at all for a hash it
	// does not have, as well as 404.
	out.on(ewGravatarHost, "/").reply(http.StatusOK, "")
	task := ewTask(out, ewOwnAddress("user@example.com"))
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Presence) != 0 {
		t.Errorf("rows from services that have nothing: %+v", report.Presence)
	}
	if gaps := gapsOf(report, "elsewhere"); len(gaps) != 0 {
		t.Errorf("\"nothing by that name\" was recorded as a gap: %v", gaps)
	}
	if said, want := ewSaidNothing(report), "Keybase, crates.io, GitLab, Docker Hub, Hacker News, Gravatar"; said != want {
		t.Errorf("listed as having nothing: %q, want %q (%v)", said, want, warningsOf(report, "elsewhere"))
	}
	if s, ok := statOf(report, "Accounts elsewhere"); !ok || s.Value != 0 {
		t.Errorf("accounts elsewhere = %+v (found %v), want a measured 0", s, ok)
	}
}

// TestElsewhereAsksNobodyWhenToldNotTo: with External off, not one request
// leaves for any service, and the report says the section was left undone.
func TestElsewhereAsksNobodyWhenToldNotTo(t *testing.T) {
	out := newFakeOutside(t)
	opts := DefaultOptions()
	opts.External = false
	task := NewTask(nil, "target", opts)
	task.SetEmails([]model.Email{ewOwnAddress("user@example.com")})
	out.attach(task)
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if out.total() != 0 {
		t.Errorf("%d request(s) left for outside services in a scan told not to ask them", out.total())
	}
	report := task.Report()
	if !hasWithheld(report, "elsewhere", "whether the account exists on other services was not looked up") {
		t.Errorf("leaving the section undone is not recorded: %v", report.Warnings)
	}
	if len(report.Presence) != 0 || len(report.Stats) != 0 {
		t.Errorf("a scan that asked nobody reports rows %v and counters %v", report.Presence, report.Stats)
	}
}

// TestElsewhereOneServiceFailingDoesNotLoseTheOthers fails each service in
// turn. The failure is one gap that names the service, never "nothing by that
// name", and every row the other five state is still there.
func TestElsewhereOneServiceFailingDoesNotLoseTheOthers(t *testing.T) {
	failures := []struct{ label, host, path string }{
		{"Keybase", ewKeybaseHost, ewKeybasePath},
		{"crates.io", ewCratesHost, ewCratesPath},
		{"GitLab", ewGitLabHost, ewGitLabPath},
		{"Docker Hub", ewDockerHost, ewDockerPath},
		{"Hacker News", ewHNHost, "/api/v1/"},
		{"Gravatar", ewGravatarHost, "/"},
	}
	for _, f := range failures {
		t.Run(f.label, func(t *testing.T) {
			out := newFakeOutside(t)
			ewEverybody(t, out)
			out.on(f.host, f.path).reply(http.StatusInternalServerError, "<html>down for maintenance</html>")
			task := ewTask(out, ewOwnAddress("user@example.com"))
			if err := runCollector(task, Elsewhere{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			rows := ewRows(report)

			gaps := gapsOf(report, "elsewhere")
			if len(gaps) != 1 || !strings.HasPrefix(gaps[0], f.label+" could not be read") {
				t.Fatalf("gaps = %v, want one that names %s", gaps, f.label)
			}
			if !hasNote(report, "elsewhere", "Gave no usable answer: "+f.label) {
				t.Errorf("the closing note does not say %s failed: %v", f.label, warningsOf(report, "elsewhere"))
			}
			if said := ewSaidNothing(report); said != "" {
				t.Errorf("with %s down, listed as having nothing: %s", f.label, said)
			}
			for label, keys := range ewEverything {
				for _, key := range keys {
					if _, ok := rows[key]; ok == (label == f.label) {
						t.Errorf("with %s down, %s present = %v (rows %v)", f.label, key, ok, ewKeys(rows))
					}
				}
			}
			// Proved by Keybase and named by Hacker News: it survives
			// either one failing, on whatever the other knows.
			hn, ok := rows["hackernews/target"]
			wantBasis := model.BasisProof
			if f.label == "Keybase" {
				wantBasis = model.BasisSameName
			}
			if !ok || hn.Basis != wantBasis {
				t.Errorf("with %s down, the Hacker News account is %+v (found %v), want it on %q", f.label, hn, ok, wantBasis)
			}
		})
	}
}

// TestElsewhereKeybaseProofMustBeVerifiedAndNameTheAccount covers the answers
// that look like a match and are not. Keybase matched them to the name, but
// without a verified proof that names this account the Keybase user, and
// every other account it proved, is somebody's claim.
func TestElsewhereKeybaseProofMustBeVerifiedAndNameTheAccount(t *testing.T) {
	cases := map[string]map[string]any{
		"the proof is no longer verified":  ewProof("github", "target", 2),
		"the proof was never checked":      ewProof("github", "target", 0),
		"the proof names a longer name":    ewProof("github", "target-other", 1),
		"the proof names a prefix":         ewProof("github", "targe", 1),
		"the proof names someone else":     ewProof("github", "a-friend", 1),
		"the name is proved elsewhere":     ewProof("gitlab", "target", 1),
		"the state is not the verified 1":  ewProof("github", "target", 11),
		"the proof names nobody":           ewProof("github", "", 1),
		"the proof is of another's github": ewProof("github", "octocat", 1),
	}
	for name, githubProof := range cases {
		t.Run(name, func(t *testing.T) {
			out := newFakeOutside(t)
			ewNobody(out)
			out.on(ewKeybaseHost, ewKeybasePath).reply(http.StatusOK, ewKeybaseAnswer(t,
				ewKeybaseUser("lookalike", ewProof("twitter", "someone_else", 1), githubProof, ewProof("dns", "someone.example", 1))))
			task := ewTask(out)
			if err := runCollector(task, Elsewhere{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if len(report.Presence) != 0 {
				t.Errorf("an unproved Keybase user was reported: %v", ewKeys(ewRows(report)))
			}
			if !hasWithheld(report, "elsewhere", "Keybase lists 1 user(s)") {
				t.Errorf("leaving the user out is not recorded: %v", report.Warnings)
			}
			if strings.Contains(reportText(t, report), "lookalike") || strings.Contains(reportText(t, report), "someone_else") {
				t.Error("the unproved user is named in the report")
			}
			// Somebody is there, so "nothing by this name" would be wrong
			// too.
			if said := ewSaidNothing(report); strings.Contains(said, "Keybase") || !strings.Contains(said, "GitLab") {
				t.Errorf("listed as having nothing: %q, want the others and not Keybase", said)
			}
		})
	}
}

// TestElsewhereKeybaseKeepsOnlyWhatWasProved: the name is matched without
// case, two Keybase users can have proved one GitHub account (measured), a
// null entry is skipped, and of a proved user's other proofs only the
// verified ones become rows.
func TestElsewhereKeybaseKeepsOnlyWhatWasProved(t *testing.T) {
	out := newFakeOutside(t)
	ewNobody(out)
	out.on(ewKeybaseHost, ewKeybasePath).reply(http.StatusOK, ewKeybaseAnswer(t,
		ewKeybaseUser("first_kb",
			ewProof("github", "TARGET", 1),
			ewProof("twitter", "target_tw", 1),
			ewProof("reddit", "gone_target", 2),
			ewProof("generic_social", "target_social", 1),
			ewProof("dns", "only-dns.example", 1),
		),
		nil,
		ewKeybaseUser("second_kb", ewProof("github", "target", 1)),
		ewKeybaseUser("unproved_kb", ewProof("github", "target", 0), ewProof("twitter", "not_mine", 1)),
	))
	task := ewTask(out)
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	rows := ewRows(report)
	want := []string{"generic_social/target_social", "keybase/first_kb", "keybase/second_kb", "twitter/target_tw", "website/only-dns.example"}
	if got := ewKeys(rows); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("rows = %v, want %v", got, want)
	}
	for key, p := range rows {
		if p.Basis != model.BasisProof || p.Via != "keybase" || p.Prov.Confidence != model.Verified {
			t.Errorf("%s is recorded as %+v, want a proof read from Keybase", key, p)
		}
	}
	if site := rows["website/only-dns.example"]; site.URL != "http://only-dns.example" || site.Detail != "checked by Keybase through a DNS record" {
		t.Errorf("a site proved by DNS alone is recorded as %+v", site)
	}
	if tw := rows["twitter/target_tw"]; tw.URL != "https://twitter.example/target_tw" || tw.Detail != "proof: https://twitter.example/target_tw/proof" {
		t.Errorf("a proved account is recorded as %+v", tw)
	}
	if !hasWithheld(report, "elsewhere", "Keybase lists 1 user(s)") {
		t.Errorf("the unproved third user is not accounted for: %v", report.Warnings)
	}
	if len(gapsOf(report, "elsewhere")) != 0 {
		t.Errorf("gaps = %v", gapsOf(report, "elsewhere"))
	}
}

// TestElsewhereKeybaseOwnErrorIsNotAnEmptyAnswer: Keybase reports its own
// failures inside a 200. Read without the status, that answer has no users
// in it and looks exactly like "nobody proved this name".
func TestElsewhereKeybaseOwnErrorIsNotAnEmptyAnswer(t *testing.T) {
	answers := map[string]string{
		"its own error":       `{"status":{"code":100,"desc":"bad list value","name":"INPUT_ERROR"}}`,
		"no status at all":    `{}`,
		"a page, not JSON":    `<html><body>Just a moment...</body></html>`,
		"them of wrong type":  `{"status":{"code":0,"name":"OK"},"them":"nobody"}`,
		"users of wrong type": `{"status":{"code":0,"name":"OK"},"them":[42,"x",{"basics":{"username":""}}]}`,
		"a state as text":     `{"status":{"code":0,"name":"OK"},"them":[{"basics":{"username":"kb"},"proofs_summary":{"all":[{"proof_type":"github","nametag":"target","state":"1"}]}}]}`,
	}
	for name, body := range answers {
		t.Run(name, func(t *testing.T) {
			out := newFakeOutside(t)
			ewNobody(out)
			out.on(ewKeybaseHost, ewKeybasePath).reply(http.StatusOK, body)
			task := ewTask(out)
			if err := runCollector(task, Elsewhere{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if !hasGap(report, "elsewhere", "Keybase could not be read") {
				t.Errorf("no gap for Keybase: %v", report.Warnings)
			}
			if said := ewSaidNothing(report); strings.Contains(said, "Keybase") || !strings.Contains(said, "GitLab") {
				t.Errorf("listed as having nothing: %q, want the others and not Keybase", said)
			}
			if len(report.Presence) != 0 {
				t.Errorf("rows from a broken answer: %+v", report.Presence)
			}
		})
	}
}

// TestElsewhereCratesAccountMustBeThisGitHubAccount: crates.io keeps the
// record of whoever first signed in under a name. When the name has changed
// hands on GitHub since, that record is the earlier holder, and the GitHub
// id in it says so.
func TestElsewhereCratesAccountMustBeThisGitHubAccount(t *testing.T) {
	cases := []struct {
		name      string
		url       string
		githubID  int
		noProfile bool
		wantRow   bool
		wantConf  model.Confidence
		wantNote  string
	}{
		{name: "the same account", url: "https://github.com/target", githubID: ewTargetID, wantRow: true, wantConf: model.Verified},
		{name: "the same account, written in capitals", url: "https://github.com/TARGET", githubID: ewTargetID, wantRow: true, wantConf: model.Verified},
		{name: "an earlier holder of the name", url: "https://github.com/target", githubID: 99, wantNote: "an earlier holder of the name"},
		{name: "a longer name", url: "https://github.com/target-other", githubID: ewTargetID, wantNote: "not this account's"},
		{name: "a repository of that name", url: "https://github.com/a-friend/target", githubID: ewTargetID, wantNote: "not this account's"},
		// crates.io gives the account's page. Anything under it is not what
		// crates.io sends, so the answer is not taken for one.
		{name: "a repository of the account", url: "https://github.com/target/some-repo", githubID: ewTargetID, wantNote: "not this account's"},
		{name: "another host", url: "https://github.com.example.org/target", githubID: ewTargetID, wantNote: "not this account's"},
		{name: "no address at all", url: "", githubID: ewTargetID, wantNote: "not this account's"},
		// With no profile there is no id to compare with, and the row says
		// that this is not known rather than passing as checked.
		{name: "the id cannot be compared", url: "https://github.com/target", githubID: 99, noProfile: true, wantRow: true, wantConf: model.Inferred},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := newFakeOutside(t)
			ewNobody(out)
			out.on(ewCratesHost, ewCratesPath).reply(http.StatusOK, ewCratesUser(t, "target", c.url, c.githubID))
			task := ewTask(out)
			if c.noProfile {
				task = NewTask(nil, "target", DefaultOptions())
				task.Ran(Emails{}.Name())
				out.attach(task)
			}
			if err := runCollector(task, Elsewhere{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			row, ok := ewRows(report)["crates.io/target"]
			if ok != c.wantRow {
				t.Fatalf("row present = %v, want %v (%+v)", ok, c.wantRow, report.Presence)
			}
			if c.wantRow && (row.Basis != model.BasisLogin || row.Prov.Confidence != c.wantConf) {
				t.Errorf("recorded on %q as %q, want github_login as %q", row.Basis, row.Prov.Confidence, c.wantConf)
			}
			if c.wantNote != "" && !hasNote(report, "elsewhere", c.wantNote) {
				t.Errorf("setting the account aside is not explained with %q: %v", c.wantNote, warningsOf(report, "elsewhere"))
			}
			// Found or set aside, an account exists under the name.
			if said := ewSaidNothing(report); strings.Contains(said, "crates.io") || !strings.Contains(said, "GitLab") {
				t.Errorf("listed as having nothing: %q, want the others and not crates.io", said)
			}
			if len(gapsOf(report, "elsewhere")) != 0 {
				t.Errorf("gaps = %v", gapsOf(report, "elsewhere"))
			}
		})
	}
}

// TestElsewhereNameOnlyRowsReadAsLeads: a shared name is recorded as a lead
// in so many words. A profile that links the GitHub account changes what the
// row says about itself, not what it is: only that side says so.
func TestElsewhereNameOnlyRowsReadAsLeads(t *testing.T) {
	docker := func(profileURL string) string {
		return toJSON(t, map[string]any{"username": "target", "full_name": "A Name", "profile_url": profileURL, "date_joined": "not a date"})
	}
	hn := func(about string) string {
		return toJSON(t, map[string]any{"username": "target", "about": about, "karma": -3})
	}
	cases := []struct {
		name       string
		profileURL string
		about      string
		linked     bool
	}{
		{name: "nothing links back", profileURL: "https://target.example", about: "Bug fixer."},
		{name: "both link the account", profileURL: "https://github.com/target", about: "code at https:&#x2F;&#x2F;github.com&#x2F;target<p>and elsewhere", linked: true},
		{name: "a repository of the account", profileURL: "https://github.com/Target/some-repo", about: "see github.com/TARGET/some-repo.", linked: true},
		{name: "a longer name", profileURL: "https://github.com/target-other", about: "https://github.com/target-other"},
		{name: "a name it starts", profileURL: "https://github.com/targetx", about: "https://github.com/targetx and github.com/targe"},
		{name: "another owner's repository", profileURL: "https://github.com/a-friend/target", about: "https://github.com/a-friend/target"},
		{name: "another host", profileURL: "https://notgithub.com/target", about: "https://notgithub.com/target https://github.com.example.org/target https://example.org/github.com/target"},
		{name: "a gist, not the account", profileURL: "https://gist.github.com/target", about: "https://gist.github.com/target"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := newFakeOutside(t)
			ewNobody(out)
			out.on(ewDockerHost, ewDockerPath).reply(http.StatusOK, docker(c.profileURL))
			out.on(ewHNHost, ewHNUserPath).reply(http.StatusOK, hn(c.about))
			task := ewTask(out)
			if err := runCollector(task, Elsewhere{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			rows := ewRows(task.Report())
			for _, key := range []string{"docker/target", "hackernews/target"} {
				p, ok := rows[key]
				if !ok {
					t.Fatalf("%s is missing: %v", key, ewKeys(rows))
				}
				if p.Basis != model.BasisSameName || p.Prov.Confidence != model.Inferred {
					t.Errorf("%s is recorded on %q as %q, want a shared name, inferred", key, p.Basis, p.Prov.Confidence)
				}
				if !strings.Contains(p.Prov.Note, "a lead to check and not a finding") {
					t.Errorf("%s does not read as a lead: %q", key, p.Prov.Note)
				}
				saysLinked := strings.Contains(p.Detail, "links github.com/target")
				if saysLinked != c.linked {
					t.Errorf("%s detail = %q, says it links the account = %v, want %v", key, p.Detail, saysLinked, c.linked)
				}
				nameOnly := strings.Contains(p.Prov.Note, "Nothing ties the two but the name")
				if nameOnly == c.linked {
					t.Errorf("%s note = %q, for a row that links back = %v", key, p.Prov.Note, c.linked)
				}
			}
			if got := rows["hackernews/target"]; got.URL != "https://news.ycombinator.com/user?id=target" || !strings.Contains(got.Detail, "karma -3") {
				t.Errorf("the Hacker News account is recorded as %+v", got)
			}
		})
	}
}

// TestElsewhereDockerHubNames covers what was measured about Docker Hub: it
// compares names by case and keeps them in lower case, and an organization
// answers with its name in another field.
func TestElsewhereDockerHubNames(t *testing.T) {
	out := newFakeOutside(t)
	ewNobody(out)
	out.on(ewDockerHost, ewDockerPath).reply(http.StatusOK, `{"orgname":"target","full_name":"A Team","type":"Organization","date_joined":"2015-03-26T23:00:44.207518Z"}`)
	task := NewTask(nil, "Target", DefaultOptions())
	task.Ran(Emails{}.Name())
	out.attach(task)
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if asked := out.requestsTo(ewDockerHost); len(asked) != 1 || asked[0].Path != ewDockerPath {
		t.Fatalf("Docker Hub was asked %+v, want the name in lower case", asked)
	}
	row, ok := ewRows(task.Report())["docker/target"]
	if !ok || row.Detail != "an organization on Docker Hub; joined: 2015-03-26" || row.Name != "A Team" {
		t.Errorf("the organization is recorded as %+v (found %v)", row, ok)
	}

	// An answer about some other name is not an answer about this one.
	out = newFakeOutside(t)
	ewNobody(out)
	out.on(ewDockerHost, ewDockerPath).reply(http.StatusOK, `{"username":"target-other","full_name":"Someone"}`)
	task = ewTask(out)
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Presence) != 0 || !hasGap(report, "elsewhere", "Docker Hub could not be read") {
		t.Errorf("an answer about another name gave rows %v and warnings %v", report.Presence, report.Warnings)
	}
}

// TestElsewhereHackerNewsAnswers500ForNobody pins the oddest thing measured:
// the index answers 500 for a name it does not have. The search of the same
// index decides what a 500 meant.
func TestElsewhereHackerNewsAnswers500ForNobody(t *testing.T) {
	cases := []struct {
		name        string
		searchCode  int
		searchBody  string
		wantGap     bool
		wantNothing bool
	}{
		{name: "the index is up and holds nothing by the name", searchCode: 200, searchBody: `{"nbHits":0,"hits":[]}`, wantNothing: true},
		{name: "the index holds posts by the name, so the 500 was a failure", searchCode: 200, searchBody: `{"nbHits":7,"hits":[]}`, wantGap: true},
		{name: "the index is down", searchCode: 500, searchBody: ewHTMLError, wantGap: true},
		{name: "the search answers without a count", searchCode: 200, searchBody: `{"hits":[]}`, wantGap: true},
		{name: "the search answers a page", searchCode: 200, searchBody: `<html></html>`, wantGap: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := newFakeOutside(t)
			ewNobody(out)
			out.on(ewHNHost, ewHNSearchPath).reply(c.searchCode, c.searchBody)
			task := ewTask(out)
			if err := runCollector(task, Elsewhere{}); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			report := task.Report()
			if got := hasGap(report, "elsewhere", "Hacker News could not be read"); got != c.wantGap {
				t.Errorf("gap for Hacker News = %v, want %v: %v", got, c.wantGap, report.Warnings)
			}
			if got := strings.Contains(ewSaidNothing(report), "Hacker News"); got != c.wantNothing {
				t.Errorf("listed among those with nothing = %v, want %v: %v", got, c.wantNothing, warningsOf(report, "elsewhere"))
			}
			if search := out.requestsTo(ewHNHost)[1]; search.Path != ewHNSearchPath || search.param("tags") != "author_target" {
				t.Errorf("the 500 was checked with %+v", search)
			}
		})
	}

	// Names are compared by case there, so the name is asked as the account
	// writes it and then in lower case.
	out := newFakeOutside(t)
	ewNobody(out)
	out.on(ewHNHost, ewHNUserPath).reply(http.StatusOK, `{"username":"target","about":null,"karma":"many"}`)
	task := NewTask(nil, "target", DefaultOptions())
	task.SetProfile(model.Profile{Login: "TarGet", ID: ewTargetID})
	task.Ran(Emails{}.Name())
	out.attach(task)
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	var paths []string
	for _, r := range out.requestsTo(ewHNHost) {
		paths = append(paths, r.Path)
	}
	if want := "/api/v1/users/TarGet /api/v1/search /api/v1/users/target"; strings.Join(paths, " ") != want {
		t.Errorf("Hacker News was asked %v, want %s", paths, want)
	}
	row, ok := ewRows(task.Report())["hackernews/target"]
	if !ok || row.Detail != "karma 0" {
		t.Errorf("the account found in lower case is recorded as %+v (found %v)", row, ok)
	}
}

// TestElsewhereGravatarIsAskedByHashAboutOwnAddressesOnly: nothing but a hash
// leaves the tool, a privacy address is never hashed, the cap is said out
// loud, and what the profile holds beyond verified accounts stays out.
func TestElsewhereGravatarIsAskedByHashAboutOwnAddressesOnly(t *testing.T) {
	out := newFakeOutside(t)
	ewNobody(out)
	out.on(ewGravatarHost, "/"+ewHash("published@example.com")+".json").reply(http.StatusOK, ewGravatarProfile(t, "target-grav",
		ewGravatarAccount("mastodon", "target_m", true, false),
		ewGravatarAccount("github", "Target", true, false),
		ewGravatarAccount("github", "second-account", true, false),
		ewGravatarAccount("linkedin", "unverified-one", false, false),
		ewGravatarAccount("instagram", "hidden-one", true, true),
	))
	// The same profile, reached again through a second address.
	out.on(ewGravatarHost, "/"+ewHash("most-used@example.com")+".json").reply(http.StatusOK, ewGravatarProfile(t, "target-grav"))

	commit := func(address string, count int) model.Email {
		return model.Email{Address: address, Count: count, Prov: model.Provenance{Confidence: model.Inferred}}
	}
	task := ewTask(out,
		model.Email{Address: "4242+target@users.noreply.github.com", Count: 900, NoReply: true, UserID: ewTargetID},
		commit("Most-Used@Example.com ", 500),
		commit("noreply@example.com", 400),
		commit("root@buildbox.local", 300),
		commit("third@example.com", 50),
		commit("fourth@example.com", 40),
		commit("fifth@example.com", 30),
		commit("sixth@example.com", 20),
		ewOwnAddress("published@example.com"),
		commit("not an address", 10),
	)
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	var asked []string
	for _, r := range out.requestsTo(ewGravatarHost) {
		asked = append(asked, r.Path)
		if r.Query != "" {
			t.Errorf("Gravatar was sent a query: %q", r.Query)
		}
	}
	// The address the account publishes first, then the most used, five in
	// all. Each is hashed in lower case with the spaces off.
	var want []string
	for _, address := range []string{"published@example.com", "most-used@example.com", "third@example.com", "fourth@example.com", "fifth@example.com"} {
		want = append(want, "/"+ewHash(address)+".json")
	}
	if strings.Join(asked, " ") != strings.Join(want, " ") {
		t.Errorf("Gravatar was asked\n %v\nwant\n %v", asked, want)
	}
	// No address, and no part of one, in anything sent anywhere.
	for _, host := range []string{ewKeybaseHost, ewCratesHost, ewGitLabHost, ewDockerHost, ewHNHost, ewGravatarHost} {
		for _, r := range out.requestsTo(host) {
			sent := strings.ToLower(r.Path + "?" + r.Query)
			for _, part := range []string{"@", "%40", "example.com", "published", "most-used", "noreply", "buildbox"} {
				if strings.Contains(sent, part) {
					t.Errorf("%q was sent to %s in %s", part, host, sent)
				}
			}
		}
	}
	if !hasGap(report, "elsewhere", "Gravatar was asked about 5 of the account's 6 addresses") {
		t.Errorf("the cap is not recorded: %v", report.Warnings)
	}

	rows := ewRows(report)
	if got, want := ewKeys(rows), "github/second-account gravatar/target-grav mastodon/target_m"; strings.Join(got, " ") != want {
		t.Fatalf("rows = %v, want %s", got, want)
	}
	profile := rows["gravatar/target-grav"]
	if profile.Basis != model.BasisAddress || profile.Prov.Confidence != model.Verified ||
		!strings.Contains(profile.Detail, "registered to published@example.com") ||
		!strings.Contains(profile.Detail, "lists this GitHub account among its verified accounts") {
		t.Errorf("the profile is recorded as %+v", profile)
	}
	if other := rows["github/second-account"]; other.Basis != model.BasisAddress || other.Via != "gravatar" || other.URL != "https://github.example/second-account" {
		t.Errorf("a second GitHub account the profile verifies is recorded as %+v", other)
	}
	if !hasWithheld(report, "elsewhere", "1 account(s) a Gravatar profile marks as hidden") {
		t.Errorf("the hidden account is not accounted for: %v", report.Warnings)
	}
	text := reportText(t, report)
	for _, leak := range []string{"shown-by-gravatar", "unverified-one", "hidden-one", ewHash("shown-by-gravatar@example.org")} {
		if strings.Contains(text, leak) {
			t.Errorf("%q reached the report", leak)
		}
	}
}

// TestElsewhereGravatarWithNoAddressToAsk tells "the account has no address
// to look up" from "its addresses were never gathered". The first is how the
// scan went. The second is a gap.
func TestElsewhereGravatarWithNoAddressToAsk(t *testing.T) {
	out := newFakeOutside(t)
	ewNobody(out)
	task := ewTask(out, model.Email{Address: "4242+target@users.noreply.github.com", NoReply: true})
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(out.requestsTo(ewGravatarHost)) != 0 {
		t.Error("Gravatar was asked about a privacy address")
	}
	if !hasNote(report, "elsewhere", "Not asked: Gravatar (the scan holds no address of the account's own to look up)") {
		t.Errorf("the report does not say Gravatar was not asked: %v", warningsOf(report, "elsewhere"))
	}
	if hasNote(report, "elsewhere", "Hacker News, Gravatar") || len(gapsOf(report, "elsewhere")) != 0 {
		t.Errorf("Gravatar is listed as asked, or a gap was recorded: %v", report.Warnings)
	}

	out = newFakeOutside(t)
	ewNobody(out)
	task = NewTask(nil, "target", DefaultOptions())
	out.attach(task)
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !hasGap(task.Report(), "elsewhere", "Gravatar was not asked: the account's addresses were not gathered in this scan") {
		t.Errorf("addresses never gathered is not a gap: %v", task.Report().Warnings)
	}
}

// TestElsewhereGravatarStopsAtTheFirstRefusal: a profile found before the
// failure is kept, the failure is a gap, and the remaining hashes are not
// sent to a service that is refusing them.
func TestElsewhereGravatarStopsAtTheFirstRefusal(t *testing.T) {
	out := newFakeOutside(t)
	ewNobody(out)
	out.on(ewGravatarHost, "/"+ewHash("first@example.com")+".json").reply(http.StatusOK, ewGravatarProfile(t, "target-grav"))
	out.on(ewGravatarHost, "/"+ewHash("second@example.com")+".json").reply(http.StatusTooManyRequests, `{"error":"slow down"}`)
	task := ewTask(out, ewOwnAddress("first@example.com"), ewOwnAddress("second@example.com"), ewOwnAddress("third@example.com"))
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if n := len(out.requestsTo(ewGravatarHost)); n != 2 {
		t.Errorf("Gravatar was asked %d times, want it left alone after the refusal", n)
	}
	if _, ok := ewRows(report)["gravatar/target-grav"]; !ok {
		t.Errorf("the profile found before the refusal was lost: %+v", report.Presence)
	}
	if !hasGap(report, "elsewhere", "Gravatar could not be read") || !hasGap(report, "elsewhere", "on address 2 of 3") {
		t.Errorf("the refusal is not a gap that says how far it got: %v", report.Warnings)
	}
}

// TestElsewhereSurvivesAnswersOfTheWrongShape: a page where JSON was
// expected, and JSON of the wrong types. Each is a gap under the service's
// name. None is a row, and none is "nothing by that name".
func TestElsewhereSurvivesAnswersOfTheWrongShape(t *testing.T) {
	const page = `<html><body>Checking your browser</body></html>`
	shapes := []struct {
		label, host, path string
		bodies            []string
	}{
		{"crates.io", ewCratesHost, ewCratesPath, []string{page, `{"user":"target"}`, `{"user":null}`, `{}`, `{"user":{"login":"","url":"https://github.com/target"}}`,
			`{"user":{"login":"a-friend","url":"https://github.com/target"}}`, `[]`}},
		{"GitLab", ewGitLabHost, ewGitLabPath, []string{page, `{"message":"403 Forbidden"}`, `[{"username":7}]`, `["target"]`}},
		{"Docker Hub", ewDockerHost, ewDockerPath, []string{page, `{"username":["target"]}`, `{}`, `"target"`}},
		{"Hacker News", ewHNHost, ewHNUserPath, []string{page, `{"username":7}`, `{}`, `null`, `{"username":"TARGET"}`}},
		{"Gravatar", ewGravatarHost, "/", []string{page, `{"entry":"none"}`, `{"entry":[{"preferredUsername":5}]}`, `{"entry":[{"preferredUsername":""}]}`}},
	}
	for _, s := range shapes {
		for i, body := range s.bodies {
			t.Run(fmt.Sprintf("%s %d", s.label, i), func(t *testing.T) {
				out := newFakeOutside(t)
				ewNobody(out)
				out.on(s.host, s.path).reply(http.StatusOK, body)
				task := ewTask(out, ewOwnAddress("user@example.com"))
				if err := runCollector(task, Elsewhere{}); err != nil {
					t.Fatalf("Collect: %v", err)
				}
				report := task.Report()
				if len(report.Presence) != 0 {
					t.Errorf("rows from %s: %+v", body, report.Presence)
				}
				if gaps := gapsOf(report, "elsewhere"); len(gaps) != 1 || !strings.HasPrefix(gaps[0], s.label+" could not be read") {
					t.Errorf("gaps for %s = %v, want one naming %s", body, gaps, s.label)
				}
				if said := ewSaidNothing(report); strings.Contains(said, s.label) || !strings.Contains(said, "Keybase") {
					t.Errorf("listed as having nothing: %q, want the others and not %s", said, s.label)
				}
			})
		}
	}
}

// TestElsewhereHostileTextIsCutAndNeverFollowed: free text from a service is
// folded and cut, an address that is not a web address is dropped, and no
// address read out of an answer is ever fetched (an unrouted request fails
// the test).
func TestElsewhereHostileTextIsCutAndNeverFollowed(t *testing.T) {
	out := newFakeOutside(t)
	ewNobody(out)
	user := ewKeybaseUser("targetkb", ewProof("github", "target", 1), ewProof("twitter", "target_tw", 1))
	user["profile"] = map[string]any{"full_name": "  A Name ", "location": "", "bio": strings.Repeat("long ", 200)}
	proofs := user["proofs_summary"].(map[string]any)["all"].([]map[string]any)
	proofs[1]["service_url"] = "javascript:alert(1)"
	proofs[1]["human_url"] = "file:///etc/passwd"
	out.on(ewKeybaseHost, ewKeybasePath).reply(http.StatusOK, ewKeybaseAnswer(t, user))
	task := ewTask(out)
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	rows := ewRows(task.Report())
	kb := rows["keybase/targetkb"]
	if kb.Name != "A Name" || len(kb.Detail) > elsewhereBioMax+20 || !strings.HasSuffix(kb.Detail, "...") {
		t.Errorf("the profile text is recorded as %q (%d characters)", kb.Detail, len(kb.Detail))
	}
	if tw := rows["twitter/target_tw"]; tw.URL != "" || tw.Detail != "" || tw.Basis != model.BasisProof {
		t.Errorf("an address that is not a web address was kept: %+v", tw)
	}
}

// TestElsewhereCancelledPartWay: what was read before the scan was stopped
// is kept, nothing further is asked, the service that was cut off is not
// blamed for it, and no closing note claims the services were all asked. The
// last service matters as much as one in the middle: stopped there, the
// collector must still not sum itself up.
func TestElsewhereCancelledPartWay(t *testing.T) {
	stops := []struct {
		name, host, path string
		notAsked         []string
	}{
		{"in the middle", ewGitLabHost, ewGitLabPath, []string{ewDockerHost, ewHNHost, ewGravatarHost}},
		{"at the last service", ewGravatarHost, "/", nil},
	}
	for _, s := range stops {
		t.Run(s.name, func(t *testing.T) {
			out := newFakeOutside(t)
			ewEverybody(t, out)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			// An answer cut short by the cancellation looks like a failure
			// of the service. It is not one.
			out.on(s.host, s.path).replyFunc(func(outsideRequest) (int, string) {
				cancel()
				return http.StatusInternalServerError, ""
			})
			task := ewTask(out, ewOwnAddress("user@example.com"))
			task.Begin(Elsewhere{}.Name())
			err := Elsewhere{}.Collect(ctx, task)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Collect returned %v, want the cancellation", err)
			}
			report := task.Report()
			rows := ewRows(report)
			for _, key := range []string{"keybase/targetkb", "crates.io/target"} {
				if _, ok := rows[key]; !ok {
					t.Errorf("%s, read before the cancellation, was lost: %v", key, ewKeys(rows))
				}
			}
			for _, host := range s.notAsked {
				if n := len(out.requestsTo(host)); n != 0 {
					t.Errorf("%s was asked %d time(s) after the cancellation", host, n)
				}
			}
			if len(report.Warnings) != 0 || len(report.Stats) != 0 {
				t.Errorf("a cancelled collector blamed a service or summed itself up: %v %v", report.Warnings, report.Stats)
			}
		})
	}
}

func TestTextLinksGitHubAccount(t *testing.T) {
	cases := map[string]bool{
		"https://github.com/target":                    true,
		"code: http://www.github.com/Target/repo":      true,
		"github.com/target":                            true,
		"see (github.com/target).":                     true,
		"<a href=\"https://github.com/target\">me</a>": true,
		"https://GitHub.com/TARGET?tab=repositories":   true,

		"":                                      false,
		"target":                                false,
		"https://github.com/":                   false,
		"https://github.com/target-other":       false,
		"https://github.com/targetx":            false,
		"https://github.com/targe":              false,
		"https://github.com/a-friend/target":    false,
		"https://gist.github.com/target":        false,
		"https://notgithub.com/target":          false,
		"https://github.com.example.org/target": false,
		"https://example.org/github.com/target": false,
		"mailto:target@github.com/target":       false,
	}
	for text, want := range cases {
		if got := textLinksGitHubAccount(text, "target"); got != want {
			t.Errorf("textLinksGitHubAccount(%q) = %v, want %v", text, got, want)
		}
	}
	if textLinksGitHubAccount("https://github.com/", "") {
		t.Error("an empty name matched")
	}
}

func TestGitHubAvatarID(t *testing.T) {
	cases := map[string]int64{
		"https://avatars.githubusercontent.com/u/4242?v=4":       4242,
		"https://avatars.githubusercontent.com/u/4242":           4242,
		"http://avatars.githubusercontent.com/u/4242?v=4":        0,
		"https://avatars.example.org/u/4242?v=4":                 0,
		"https://avatars.githubusercontent.com.example.org/u/42": 0,
		"https://avatars.githubusercontent.com/u/-5":             0,
		"https://avatars.githubusercontent.com/u/4242/extra":     0,
		"https://avatars.githubusercontent.com/in/4242":          0,
		"https://secure.gravatar.com/avatar/abcdef":              0,
		"": 0,
	}
	for raw, want := range cases {
		if got := githubAvatarAccountID(raw); got != want {
			t.Errorf("githubAvatarAccountID(%q) = %d, want %d", raw, got, want)
		}
	}
}

func TestGravatarAddresses(t *testing.T) {
	published := func(a string) model.Email {
		return model.Email{Address: a, Prov: model.Provenance{Confidence: model.Verified}}
	}
	got := gravatarAddresses([]model.Email{
		{Address: "used@example.com"},
		{Address: "1+target@users.noreply.github.com", NoReply: true},
		{Address: "ci-noreply@example.com"},
		{Address: "bot@no-reply.example.com"},
		{Address: "root@localhost"},
		{Address: "dev@machine.localdomain"},
		{Address: "USED@example.com"},
		{Address: ""},
		{Address: "@example.com"},
		published("Mine@Example.com"),
	})
	if want := "mine@example.com used@example.com"; strings.Join(got, " ") != want {
		t.Errorf("addresses = %v, want %s", got, want)
	}
}

// TestCratesIsAskedOnceForTheWholeScan: both collectors that need the
// account's crates.io record share one lookup. Asking twice costs one
// request and tells crates.io twice which account is being looked up, which
// is the disclosure --no-external exists to control.
func TestCratesIsAskedOnceForTheWholeScan(t *testing.T) {
	out := newFakeOutside(t)
	out.lenient = true
	out.on("crates.io", "/api/v1/users/target").reply(http.StatusOK,
		`{"user":{"id":9,"login":"target","name":"A Name","avatar":"https://avatars.githubusercontent.com/u/1?v=4","url":"https://github.com/target"}}`)
	out.on("crates.io", "/api/v1/crates").reply(http.StatusOK, `{"crates":[],"meta":{"total":0}}`)

	task := NewTask(anonymousClient(t, newFakeGitHub(t)), "target", DefaultOptions())
	task.SetProfile(model.Profile{Login: "target", ID: 1})
	out.attach(task)

	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Elsewhere: %v", err)
	}
	first := len(out.requestsTo("crates.io"))
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Packages: %v", err)
	}
	// Packages still lists the crates; what it must not do is look the
	// account up a second time.
	users := 0
	for _, r := range out.requestsTo("crates.io") {
		if strings.HasPrefix(r.Path, "/api/v1/users/") {
			users++
		}
	}
	if users != 1 {
		t.Errorf("crates.io was asked about the account %d times, want once for the whole scan", users)
	}
	if len(out.requestsTo("crates.io")) <= first {
		t.Error("the second collector made no request at all, so this test proves nothing")
	}

	// The answer is shared through the task, not through a package level
	// cache that would leak between scans.
	other := NewTask(anonymousClient(t, newFakeGitHub(t)), "target", DefaultOptions())
	if _, ok := other.Asked(cratesAnswerKey); ok {
		t.Error("a fresh scan already holds the previous scan's answer")
	}
}

// TestASharedAnswerIsKeptEvenWhenItFailed: a service that failed is not
// asked again by the next collector. It would most likely fail again, and
// would disclose the name a second time.
func TestASharedAnswerIsKeptEvenWhenItFailed(t *testing.T) {
	out := newFakeOutside(t)
	out.lenient = true
	out.on("crates.io", "/api/v1/users/target").reply(http.StatusInternalServerError, `{"errors":[]}`)

	task := NewTask(anonymousClient(t, newFakeGitHub(t)), "target", DefaultOptions())
	out.attach(task)
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Elsewhere: %v", err)
	}
	if err := runCollector(task, Packages{}); err != nil {
		t.Fatalf("Packages: %v", err)
	}
	users := 0
	for _, r := range out.requestsTo("crates.io") {
		if strings.HasPrefix(r.Path, "/api/v1/users/") {
			users++
		}
	}
	if users != 1 {
		t.Errorf("a failed lookup was repeated: crates.io was asked %d times", users)
	}
	// Both collectors must still say the registry could not be read.
	if !hasGap(task.Report(), "packages", "crates.io") {
		t.Errorf("the second collector reports nothing about the failure: %v", gapsOf(task.Report(), "packages"))
	}
}

// TestKeybaseProofTypesThatWereMeasured: the eight types this tool has
// measured are filed under a service name it chose, and nothing says the
// shape is a guess.
func TestKeybaseProofTypesThatWereMeasured(t *testing.T) {
	for kind, want := range map[string]string{
		"twitter": "twitter", "github": "github", "reddit": "reddit",
		"hackernews": "hackernews", "facebook": "facebook", "coinbase": "coinbase",
		"dns": "website", "generic_web_site": "website",
		// The type arrives in whatever case the answer used.
		"TWITTER": "twitter", " Reddit ": "reddit",
	} {
		got, measured := keybasePlatform(keybaseProof{Type: kind})
		if got != want || !measured {
			t.Errorf("keybasePlatform(%q) = %q, measured=%v, want %q, measured", kind, got, measured, want)
		}
	}
}

// TestKeybaseProofTypeNeverMeasured: a Mastodon proof is the case this is
// about. Keybase's web API does not accept "mastodon" as a proof field at
// all, so no account could be found carrying one and the shape is unknown.
// Such a proof is still a proof, because Keybase checked it; what the row is
// filed under is a reading, and the report has to say so rather than let it
// pass for a measured fact.
func TestKeybaseProofTypeNeverMeasured(t *testing.T) {
	for _, tc := range []struct {
		kind, group, want string
	}{
		{"generic_social", "mastodon", "mastodon"},
		{"generic_social", "pixelfed", "pixelfed"},
		// A generic site proof names the host in the group, and a host is
		// not a service name.
		{"generic_web_site", "web:example.com", "website"},
		{"generic_social", "web:example.com", "website"},
		{"generic_social", "", "generic_social"},
		{"something_new", "", "something_new"},
	} {
		got, measured := keybasePlatform(keybaseProof{Type: tc.kind, Group: tc.group})
		if got != tc.want {
			t.Errorf("keybasePlatform(%q, group %q) = %q, want %q", tc.kind, tc.group, got, tc.want)
		}
		// generic_web_site is measured; everything else here is not.
		if wantMeasured := tc.kind == "generic_web_site"; measured != wantMeasured {
			t.Errorf("keybasePlatform(%q) measured = %v, want %v", tc.kind, measured, wantMeasured)
		}
	}
}

// TestKeybaseUnmeasuredProofSaysSo: the caveat reaches the report, in the
// row's own provenance and once as a note, so a reader of either sees it.
func TestKeybaseUnmeasuredProofSaysSo(t *testing.T) {
	out := newFakeOutside(t)
	out.lenient = true
	out.on("keybase.io", "/_/api/1.0/user/lookup.json").reply(http.StatusOK, `{
	  "status":{"code":0,"name":"OK"},
	  "them":[{"basics":{"username":"target_kb"},"profile":{},"proofs_summary":{"all":[
	    {"proof_type":"github","nametag":"target","state":1,"service_url":"https://github.com/target"},
	    {"proof_type":"twitter","nametag":"target","state":1,"service_url":"https://twitter.com/target"},
	    {"proof_type":"generic_social","presentation_group":"mastodon","nametag":"target","state":1,"service_url":"https://social.example.org/@target"}
	  ]}}]}`)

	task := NewTask(anonymousClient(t, newFakeGitHub(t)), "target", DefaultOptions())
	out.attach(task)
	if err := runCollector(task, Elsewhere{}); err != nil {
		t.Fatalf("Elsewhere: %v", err)
	}
	report := task.Report()
	rows := map[string]model.Presence{}
	for _, p := range report.Presence {
		rows[p.Platform] = p
	}
	m, ok := rows["mastodon"]
	if !ok {
		t.Fatalf("the proof was dropped: %v", rows)
	}
	// Keybase checked it, so it is still a proof and still verified.
	if m.Basis != model.BasisProof || m.Prov.Confidence != model.Verified {
		t.Errorf("an unmeasured proof was demoted: basis=%q confidence=%q", m.Basis, m.Prov.Confidence)
	}
	if !strings.Contains(m.Prov.Note, "generic_social") || !strings.Contains(m.Prov.Note, "may be wrong") {
		t.Errorf("the row does not say its service name is a reading: %q", m.Prov.Note)
	}
	// The measured one carries no such caveat.
	if w, ok := rows["twitter"]; !ok || strings.Contains(w.Prov.Note, "may be wrong") {
		t.Errorf("a measured proof carries the caveat: %+v", w)
	}
	if !hasNote(report, "elsewhere", "1 Keybase proof(s) are of a type this tool has never measured") {
		t.Errorf("the report does not say so once: %v", report.Warnings)
	}
}
