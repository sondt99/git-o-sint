package collect

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/ghclient"
	"github.com/sondt99/gosint/internal/model"
)

// Profile is the first collector in the pipeline. It establishes that the
// target exists and harvests every identity artefact the account publishes
// directly: the user record, social links, public SSH and GPG keys, and gists.
//
// Nothing else in the pipeline can run against a login that does not resolve,
// so this is the only collector whose failure is worth treating as fatal for
// the scan as a whole.
type Profile struct{}

// Name identifies this collector in warnings and progress output.
func (Profile) Name() string { return "profile" }

// userPayload mirrors GET /users/{login}. Hireable is a nullable boolean in
// the API (null for most accounts), so it must decode into a pointer: a plain
// bool would silently turn "not stated" into "not hireable".
type userPayload struct {
	Login       string    `json:"login"`
	ID          int64     `json:"id"`
	NodeID      string    `json:"node_id"`
	Name        string    `json:"name"`
	Company     string    `json:"company"`
	Blog        string    `json:"blog"`
	Location    string    `json:"location"`
	Email       string    `json:"email"`
	Bio         string    `json:"bio"`
	Twitter     string    `json:"twitter_username"`
	AvatarURL   string    `json:"avatar_url"`
	Type        string    `json:"type"`
	SiteAdmin   bool      `json:"site_admin"`
	Hireable    *bool     `json:"hireable"`
	PublicRepos int       `json:"public_repos"`
	PublicGists int       `json:"public_gists"`
	Followers   int       `json:"followers"`
	Following   int       `json:"following"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// socialPayload mirrors GET /users/{login}/social_accounts. Verified live:
// this endpoint returns a bare [] for most accounts, which is a real answer
// and not an error worth warning about.
type socialPayload struct {
	Provider string `json:"provider"`
	URL      string `json:"url"`
}

// sshKeyPayload mirrors GET /users/{login}/keys. The public endpoint returns
// only {id, key}: no title, no created_at, no fingerprint. Everything else we
// want has to be derived from the key blob itself.
type sshKeyPayload struct {
	ID  int64  `json:"id"`
	Key string `json:"key"`
}

// gpgKeyPayload mirrors GET /users/{login}/gpg_keys. PrimaryKeyID is null on
// primary keys and set on subkeys, so it must be a pointer.
type gpgKeyPayload struct {
	ID           int64      `json:"id"`
	KeyID        string     `json:"key_id"`
	PrimaryKeyID *int64     `json:"primary_key_id"`
	RawKey       string     `json:"raw_key"`
	CanSign      bool       `json:"can_sign"`
	CreatedAt    *time.Time `json:"created_at"`
	Emails       []struct {
		Email    string `json:"email"`
		Verified bool   `json:"verified"`
	} `json:"emails"`
}

// gistPayload mirrors GET /users/{login}/gists. The API hands back `files` as
// an object keyed by filename, so the filenames are the map keys.
type gistPayload struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	// A pointer, so a listing that does not state it is told apart from one
	// that states false.
	Public    *bool                  `json:"public"`
	HTMLURL   string                 `json:"html_url"`
	CreatedAt time.Time              `json:"created_at"`
	UpdatedAt time.Time              `json:"updated_at"`
	RawFiles  map[string]interface{} `json:"files"`
}

// Collect runs the probe. Each sub fetch is independent: a failure on keys or
// gists must not cost us the user record, so only the user lookup aborts.
func (p Profile) Collect(ctx context.Context, t *Task) error {
	login := url.PathEscape(t.Target)

	userPath := "/users/" + login
	t.Say(p.Name(), "fetching user record for %s", t.Target)
	var u userPayload
	if err := t.Client.GetJSON(ctx, userPath, &u); err != nil {
		if errors.Is(err, ghclient.ErrNotFound) {
			// Nothing downstream can run without a resolved account, so this
			// is the one place a hard error is the honest answer.
			return fmt.Errorf("profile: GitHub account %q does not exist (404 on %s)", t.Target, userPath)
		}
		return fmt.Errorf("profile: cannot read %s: %w", userPath, err)
	}

	prof := model.Profile{
		Login:       u.Login,
		ID:          u.ID,
		NodeID:      u.NodeID,
		Name:        u.Name,
		Company:     u.Company,
		Blog:        u.Blog,
		Location:    u.Location,
		Email:       u.Email,
		Bio:         u.Bio,
		Twitter:     u.Twitter,
		AvatarURL:   u.AvatarURL,
		Type:        u.Type,
		SiteAdmin:   u.SiteAdmin,
		Hireable:    u.Hireable,
		PublicRepos: u.PublicRepos,
		PublicGists: u.PublicGists,
		Followers:   u.Followers,
		Following:   u.Following,
		CreatedAt:   u.CreatedAt,
		UpdatedAt:   u.UpdatedAt,
		Prov:        Prov("GET "+userPath, model.Verified, profileNote(u)),
	}
	t.SetProfile(prof)

	// A null profile email is the normal case, not a miss. Say so once here so
	// the empty field is never read as "this person has no address".
	if u.Email == "" {
		t.Say(p.Name(), "profile email is null, which is the default: the emails collector recovers addresses from commits")
	}

	t.AddStats(
		model.Stat{Label: "Followers", Value: u.Followers, Note: "public follower count"},
		model.Stat{Label: "Following", Value: u.Following, Note: "accounts the target follows"},
		model.Stat{Label: "Public repos", Value: u.PublicRepos, Note: "as reported on the profile"},
		model.Stat{Label: "Public gists", Value: u.PublicGists, Note: "as reported on the profile"},
	)

	p.collectSocial(ctx, t, login)
	p.collectSSHKeys(ctx, t, login)
	p.collectGPGKeys(ctx, t, login)
	p.collectGists(ctx, t, login)
	return nil
}

// profileNote records the parts of the user record that do not survive the
// mapping into model.Profile, so the stamp stays auditable.
func profileNote(u userPayload) string {
	if u.Hireable == nil {
		return "hireable is not stated on this account"
	}
	return ""
}

func (p Profile) collectSocial(ctx context.Context, t *Task, login string) {
	path := "/users/" + login + "/social_accounts"
	var raw []socialPayload
	if err := t.Client.GetJSON(ctx, path, &raw); err != nil {
		t.Warn(p.Name(), "social accounts unavailable (%s): %v", path, err)
		return
	}
	if len(raw) == 0 {
		return
	}
	out := make([]model.SocialAccount, 0, len(raw))
	for _, s := range raw {
		out = append(out, model.SocialAccount{
			Provider: s.Provider,
			URL:      s.URL,
			Prov:     Prov("GET "+path, model.Verified, "self declared link on the public profile"),
		})
	}
	t.AddSocial(out...)
	t.Say(p.Name(), "%d social account(s)", len(out))
}

func (p Profile) collectSSHKeys(ctx context.Context, t *Task, login string) {
	// github.com/{login}.keys serves the same key material over plain HTTP and
	// costs no API quota at all. That is worth very little with a token and a
	// great deal without one, where the entire hourly budget is 60 calls.
	if t.Anonymous() {
		if p.collectSSHKeysFree(ctx, t, login) {
			return
		}
	}
	path := "/users/" + login + "/keys"
	var raw []sshKeyPayload
	if err := t.Client.GetJSON(ctx, path, &raw); err != nil {
		t.Warn(p.Name(), "ssh keys unavailable (%s): %v", path, err)
		return
	}
	out := make([]model.Key, 0, len(raw))
	for _, k := range raw {
		alg, bits := parseSSHKey(k.Key)
		out = append(out, model.Key{
			Kind:      "ssh",
			ID:        k.ID,
			Algorithm: alg,
			BitLength: bits,
			Material:  strings.TrimSpace(k.Key),
			Prov:      Prov("GET "+path, model.Verified, "public authorized key published by the account"),
		})
	}
	if len(out) == 0 {
		return
	}
	t.AddKeys(out...)
	t.Say(p.Name(), "%d ssh key(s)", len(out))
}

// collectSSHKeysFree reads the quota free github.com/{login}.keys endpoint.
// It reports whether it succeeded, so the caller can fall back to the API.
func (p Profile) collectSSHKeysFree(ctx context.Context, t *Task, login string) bool {
	const src = "https://github.com/{login}.keys"
	body, err := t.Client.GetRaw(ctx, "https://github.com/"+login+".keys")
	if err != nil {
		return false
	}
	var out []model.Key
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		alg, bits := parseSSHKey(line)
		out = append(out, model.Key{
			Kind:      "ssh",
			Algorithm: alg,
			BitLength: bits,
			Material:  line,
			Prov: Prov(src, model.Verified,
				"public authorized key, read from github.com rather than the API because it costs no rate limit quota"),
		})
	}
	if len(out) == 0 {
		return false
	}
	t.AddKeys(out...)
	t.Say(p.Name(), "%d ssh key(s) via the quota free endpoint", len(out))
	return true
}

// parseSSHKey splits an OpenSSH public key blob into its algorithm name and,
// where the algorithm itself fixes the size, its bit length.
//
// The public keys endpoint gives no metadata at all, so the algorithm has to
// come from the first whitespace separated field. Bit length is only reported
// for algorithms whose name pins it: RSA and DSA keys carry their modulus
// inside the base64 body, and guessing a size from the encoded length is how
// tools end up printing confident nonsense, so those stay at 0.
func parseSSHKey(blob string) (algorithm string, bits int) {
	fields := strings.Fields(blob)
	if len(fields) == 0 {
		return "", 0
	}
	algorithm = fields[0]
	switch algorithm {
	case "ssh-ed25519", "sk-ssh-ed25519@openssh.com":
		return algorithm, 256
	case "ecdsa-sha2-nistp256", "sk-ecdsa-sha2-nistp256@openssh.com":
		return algorithm, 256
	case "ecdsa-sha2-nistp384":
		return algorithm, 384
	case "ecdsa-sha2-nistp521":
		return algorithm, 521
	}
	return algorithm, 0
}

func (p Profile) collectGPGKeys(ctx context.Context, t *Task, login string) {
	path := "/users/" + login + "/gpg_keys"
	var raw []gpgKeyPayload
	if err := t.Client.GetJSON(ctx, path, &raw); err != nil {
		t.Warn(p.Name(), "gpg keys unavailable (%s): %v", path, err)
		return
	}
	out := make([]model.Key, 0, len(raw))
	unverified := 0
	for _, k := range raw {
		var emails []string
		for _, e := range k.Emails {
			// An unverified address on a GPG key is attacker controlled: it is
			// whatever the uploader typed into the UID. Only verified ones are
			// evidence, so the rest are counted and dropped.
			if !e.Verified {
				unverified++
				continue
			}
			if e.Email != "" {
				emails = append(emails, e.Email)
			}
		}
		out = append(out, model.Key{
			Kind:        "gpg",
			ID:          k.ID,
			Fingerprint: k.KeyID,
			Material:    strings.TrimSpace(k.RawKey),
			Emails:      emails,
			CreatedAt:   k.CreatedAt,
			Prov:        Prov("GET "+path, model.Verified, gpgNote(k)),
		})
	}
	if unverified > 0 {
		t.Withheld(p.Name(), "dropped %d unverified address(es) from gpg key UIDs: unverified UIDs are uploader supplied and prove nothing", unverified)
	}
	if len(out) == 0 {
		return
	}
	t.AddKeys(out...)
	t.Say(p.Name(), "%d gpg key(s)", len(out))
}

// gpgNote carries the GPG fields model.Key has no column for: the signing
// capability and the primary key a subkey hangs off.
func gpgNote(k gpgKeyPayload) string {
	parts := []string{"key_id recorded as fingerprint"}
	if k.CanSign {
		parts = append(parts, "can sign commits")
	} else {
		parts = append(parts, "cannot sign commits")
	}
	if k.PrimaryKeyID != nil {
		parts = append(parts, fmt.Sprintf("subkey of primary key %d", *k.PrimaryKeyID))
	} else {
		parts = append(parts, "primary key")
	}
	return strings.Join(parts, ", ")
}

func (p Profile) collectGists(ctx context.Context, t *Task, login string) {
	// per_page is spelled out rather than left to Paginate's default so the
	// cache key stays identical whichever caller builds this path.
	path := "/users/" + login + "/gists?per_page=100"
	raw, _, err := readList[gistPayload](ctx, t, p.Name(), "the gist list", path, 0)
	if err != nil {
		t.Warn(p.Name(), "gist listing incomplete (%s): %v", path, err)
	}
	if len(raw) == 0 {
		return
	}
	out := make([]model.Gist, 0, len(raw))
	secret := 0
	for _, g := range raw {
		// The public listing should hold only public gists. This is the
		// backstop for the day it does not: a gist that says it is secret
		// stays out, whatever handed it over.
		if g.Public != nil && !*g.Public {
			secret++
			continue
		}
		out = append(out, model.Gist{
			ID:          g.ID,
			Description: g.Description,
			Files:       gistFilenames(g.RawFiles),
			Public:      true,
			CreatedAt:   g.CreatedAt,
			UpdatedAt:   g.UpdatedAt,
			URL:         g.HTMLURL,
			Prov:        Prov("GET /users/"+login+"/gists", model.Verified, "public gist owned by the target"),
		})
	}
	if secret > 0 {
		t.Withheld(p.Name(), "%d secret gist(s) were left out: they are not public, and were only listed to the token running the scan", secret)
	}
	t.AddGists(out...)
	t.Say(p.Name(), "%d gist(s)", len(out))
}

// gistFilenames pulls the filenames out of the gist `files` object. The values
// carry size and raw_url, which the Gist record has no room for, so only the
// keys survive. Sorting keeps report diffs stable across runs, because Go map
// iteration order is deliberately random.
func gistFilenames(files map[string]interface{}) []string {
	if len(files) == 0 {
		return nil
	}
	out := make([]string, 0, len(files))
	for name := range files {
		out = append(out, name)
	}
	sortStrings(out)
	return out
}

// sortStrings is a tiny insertion sort kept local so this file does not pull
// in sort for one call on a list that is almost always under ten entries.
func sortStrings(xs []string) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j] < xs[j-1]; j-- {
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
}
