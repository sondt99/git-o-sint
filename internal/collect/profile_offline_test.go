package collect

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

// The profile collector reads five endpoints. Only the first, the user
// record, is allowed to fail the collector: the scan runner stops a scan
// whose target cannot be read at all.
const (
	userPath     = "/users/target"
	socialPath   = "/users/target/social_accounts"
	sshKeysPath  = "/users/target/keys"
	gpgKeysPath  = "/users/target/gpg_keys"
	gistsPath    = "/users/target/gists"
	freeKeysPath = "/target.keys"
)

const userRecord = `{
  "login": "target",
  "id": 1001,
  "node_id": "MDQ6VXNlcjEwMDE=",
  "name": "Target Person",
  "company": "Acme Corporation",
  "blog": "https://target.example.com",
  "location": "Springfield",
  "email": null,
  "bio": "Builds things",
  "twitter_username": "target_example",
  "avatar_url": "https://avatars.example.com/u/1001",
  "type": "User",
  "site_admin": false,
  "hireable": null,
  "public_repos": 12,
  "public_gists": 2,
  "followers": 34,
  "following": 5,
  "created_at": "2015-04-01T10:00:00Z",
  "updated_at": "2026-11-01T10:00:00Z"
}`

const gpgKeyList = `[{
  "id": 3,
  "key_id": "3262EFF25BA0D270",
  "primary_key_id": null,
  "raw_key": "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nmQENBF...\n-----END PGP PUBLIC KEY BLOCK-----\n",
  "can_sign": true,
  "created_at": "2020-01-01T10:00:00Z",
  "emails": [
    {"email": "signing@example.com", "verified": true},
    {"email": "claimed-by-uploader@example.com", "verified": false}
  ]
}]`

const gistList = `[{
  "id": "aa5a315d61ae9438b18d",
  "description": "shell notes",
  "public": true,
  "html_url": "https://gist.github.com/target/aa5a315d61ae9438b18d",
  "created_at": "2022-01-01T10:00:00Z",
  "updated_at": "2022-02-01T10:00:00Z",
  "files": {"notes.md": {"size": 120}, "aliases.sh": {"size": 40}}
}]`

// profileRoutes serves a complete, ordinary account. A test replaces one
// route by registering a more specific one, or builds its own set.
func profileRoutes(gh *fakeGitHub) {
	gh.rest(userPath).reply(http.StatusOK, userRecord)
	gh.rest(socialPath).reply(http.StatusOK, `[{"provider":"mastodon","url":"https://social.example.com/@target"}]`)
	gh.rest(sshKeysPath).reply(http.StatusOK, `[{"id":1,"key":"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample"},{"id":2,"key":"ssh-rsa AAAAB3NzaC1yc2Eexample"}]`)
	gh.rest(gpgKeysPath).reply(http.StatusOK, gpgKeyList)
	gh.rest(gistsPath).reply(http.StatusOK, gistList)
}

func TestProfileReadsTheAccount(t *testing.T) {
	gh := newFakeGitHub(t)
	profileRoutes(gh)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Profile{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	p := report.Profile
	if p == nil {
		t.Fatal("no profile in the report")
	}
	if p.Login != "target" || p.ID != 1001 || p.Name != "Target Person" || p.Company != "Acme Corporation" ||
		p.Location != "Springfield" || p.Twitter != "target_example" || p.Followers != 34 || p.PublicRepos != 12 {
		t.Errorf("profile = %+v", *p)
	}
	if p.CreatedAt.Year() != 2015 {
		t.Errorf("created_at = %s: every later collector takes its start date from it", p.CreatedAt)
	}
	// null is "not stated". false would be "stated: not for hire".
	if p.Hireable != nil {
		t.Errorf("hireable was null in the API and is %v in the report", *p.Hireable)
	}
	if p.Email != "" {
		t.Errorf("email was null in the API and is %q in the report", p.Email)
	}
	for label, want := range map[string]int{"Followers": 34, "Following": 5, "Public repos": 12, "Public gists": 2} {
		if s, ok := statOf(report, label); !ok || s.Value != want {
			t.Errorf("%s = %d (present %v), want %d", label, s.Value, ok, want)
		}
	}

	if len(report.Social) != 1 || report.Social[0].Provider != "mastodon" {
		t.Errorf("social accounts = %+v", report.Social)
	}

	keys := map[string]model.Key{}
	for _, k := range report.Keys {
		keys[k.Kind+":"+k.Algorithm] = k
	}
	if k := keys["ssh:ssh-ed25519"]; k.BitLength != 256 || k.ID != 1 || !strings.HasPrefix(k.Material, "ssh-ed25519 ") {
		t.Errorf("ed25519 key = %+v", k)
	}
	// The size of an RSA key is inside the blob. A guess from the encoded
	// length would be confident nonsense, so it stays unknown.
	if k := keys["ssh:ssh-rsa"]; k.BitLength != 0 {
		t.Errorf("rsa key bit length = %d, want 0 for unknown", k.BitLength)
	}
	gpg := keys["gpg:"]
	if gpg.Fingerprint != "3262EFF25BA0D270" || !reflect.DeepEqual(gpg.Emails, []string{"signing@example.com"}) {
		t.Errorf("gpg key = %+v, want only the verified address", gpg)
	}
	if strings.Contains(reportText(t, report), "claimed-by-uploader@example.com") {
		t.Error("an unverified address from a GPG user id, which the uploader can set to anything, appears in the report")
	}
	if !hasWithheld(report, "profile", "dropped 1 unverified address") {
		t.Errorf("an address left out must be counted, got %v", report.Warnings)
	}

	if len(report.Gists) != 1 {
		t.Fatalf("gists = %+v", report.Gists)
	}
	if g := report.Gists[0]; g.ID != "aa5a315d61ae9438b18d" || !g.Public || !reflect.DeepEqual(g.Files, []string{"aliases.sh", "notes.md"}) {
		t.Errorf("gist = %+v, want its file names sorted", g)
	}
}

func TestProfileUnknownAccount(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(userPath).reply(http.StatusNotFound, `{"message":"Not Found"}`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	err := runCollector(task, Profile{})
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err = %v, want it to say the account does not exist", err)
	}
	if task.Report().Profile != nil {
		t.Error("a profile was recorded for an account that does not exist")
	}
	// Nothing else is worth asking about an account that is not there.
	if n := len(gh.requests()); n != 1 {
		t.Errorf("%d requests were made, want 1", n)
	}
}

func TestProfileFailedLookup(t *testing.T) {
	cases := map[string]struct {
		status int
		header http.Header
	}{
		"server error": {status: http.StatusInternalServerError},
		"forbidden":    {status: http.StatusForbidden, header: spentAllowance()},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			gh := newFakeGitHub(t)
			gh.rest(userPath).replyWith(tc.status, tc.header, `{"message":"no"}`)

			task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
			err := runCollector(task, Profile{})
			report := task.Report()

			if err == nil {
				t.Fatal("the user record could not be read and the collector reported success")
			}
			// "Does not exist" is a claim about the account. A failed request
			// supports no such claim.
			if strings.Contains(err.Error(), "does not exist") {
				t.Errorf("a failed lookup was reported as a missing account: %v", err)
			}
			if report.Profile != nil {
				t.Error("a profile was recorded although the lookup failed")
			}
			if _, ok := statOf(report, "Followers"); ok {
				t.Error("a follower count was published although the lookup failed")
			}
		})
	}
}

func TestProfileSubFetchFailuresAreRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(userPath).reply(http.StatusOK, userRecord)
	for _, path := range []string{socialPath, sshKeysPath, gpgKeysPath, gistsPath} {
		gh.rest(path).reply(http.StatusInternalServerError, `{"message":"Server Error"}`)
	}

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Profile{}); err != nil {
		t.Fatalf("Collect: %v: only the user record may fail the collector", err)
	}
	report := task.Report()
	if report.Profile == nil {
		t.Fatal("the user record was read and must survive the other failures")
	}
	for _, needle := range []string{"social accounts unavailable", "ssh keys unavailable", "gpg keys unavailable", "gist listing incomplete"} {
		if !hasGap(report, "profile", needle) {
			t.Errorf("no warning containing %q: an empty section would read as an account with none, got %v", needle, warningsOf(report, "profile"))
		}
	}
}

// TestProfileAnonymousReadsKeysWithoutTheAPI pins a saving that matters on 60
// requests an hour: the keys page on github.com costs none of them.
func TestProfileAnonymousReadsKeysWithoutTheAPI(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest(userPath).reply(http.StatusOK, userRecord)
	gh.rest(socialPath).reply(http.StatusOK, `[]`)
	gh.web(freeKeysPath).reply(http.StatusOK, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample\nssh-rsa AAAAB3NzaC1yc2Eexample\n")
	gh.rest(gpgKeysPath).reply(http.StatusOK, `[]`)
	gh.rest(gistsPath).reply(http.StatusOK, `[]`)
	// No route for /users/target/keys: asking the API fails the test.

	task := NewTask(anonymousClient(t, gh), "target", DefaultOptions().Anonymous())
	if err := runCollector(task, Profile{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	if len(report.Keys) != 2 || report.Keys[0].Algorithm != "ssh-ed25519" || report.Keys[0].BitLength != 256 {
		t.Errorf("keys = %+v, want the two from the keys page", report.Keys)
	}
	for _, r := range gh.requests() {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("an anonymous request to %s carried an Authorization header", r.URL)
		}
	}
}

// TestProfileSecretGistIsNotPublished feeds the gist listing a gist flagged
// as not public, the way the repository listings are fed a private
// repository: whatever the endpoint returns, it must not be published.
func TestProfileSecretGistIsNotPublished(t *testing.T) {
	gh := newFakeGitHub(t)
	profileRoutes(gh)
	gh.rest(gistsPath).where("per_page", "100").reply(http.StatusOK, `[{
	  "id": "5ec2e75ec2e75ec2e7",
	  "description": "production credentials",
	  "public": false,
	  "html_url": "https://gist.github.com/target/5ec2e75ec2e75ec2e7",
	  "created_at": "2022-01-01T10:00:00Z",
	  "updated_at": "2022-02-01T10:00:00Z",
	  "files": {"env.production": {"size": 300}}
	}]`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Profile{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	text := reportText(t, task.Report())
	for _, secret := range []string{"5ec2e75ec2e75ec2e7", "production credentials", "env.production"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q, from a gist that is not public, appears in the report", secret)
		}
	}
}
