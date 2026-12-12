package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// armor wraps bytes the way GitHub sends a signature.
func armor(label string, raw []byte, headers ...string) string {
	var b strings.Builder
	b.WriteString("-----BEGIN " + label + "-----\n")
	for _, h := range headers {
		b.WriteString(h + "\n")
	}
	if len(headers) > 0 {
		b.WriteString("\n")
	}
	enc := base64.StdEncoding.EncodeToString(raw)
	for i := 0; i < len(enc); i += 64 {
		end := i + 64
		if end > len(enc) {
			end = len(enc)
		}
		b.WriteString(enc[i:end] + "\n")
	}
	b.WriteString("=abcd\n")
	b.WriteString("-----END " + label + "-----")
	return b.String()
}

// subpacket builds one OpenPGP subpacket: a one byte length, the type, then
// the body.
func subpacket(kind byte, body []byte) []byte {
	out := []byte{byte(len(body) + 1), kind}
	return append(out, body...)
}

// pgpSig builds a v4 signature packet carrying the given subpacket areas,
// in the new header format, so the expected key is known by construction.
func pgpSig(t *testing.T, hashed, unhashed []byte) []byte {
	t.Helper()
	var body bytes.Buffer
	body.WriteByte(4) // version
	body.WriteByte(0) // signature type
	body.WriteByte(1) // public key algorithm
	body.WriteByte(8) // hash algorithm
	_ = binary.Write(&body, binary.BigEndian, uint16(len(hashed)))
	body.Write(hashed)
	_ = binary.Write(&body, binary.BigEndian, uint16(len(unhashed)))
	body.Write(unhashed)
	// Two bytes of hash prefix and whatever the algorithm left; neither is
	// read, but a real packet has them.
	body.Write([]byte{0xab, 0xcd})

	out := []byte{0xc0 | 2} // new format, tag 2
	n := body.Len()
	switch {
	case n < 192:
		out = append(out, byte(n))
	default:
		out = append(out, 255, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	return append(out, body.Bytes()...)
}

// pgpSigOldFormat builds the same packet with the older header.
func pgpSigOldFormat(t *testing.T, hashed, unhashed []byte) []byte {
	t.Helper()
	whole := pgpSig(t, hashed, unhashed)
	// Take the body back off the new format packet and re-wrap it.
	body, tag := pgpPacket(whole)
	if tag != 2 {
		t.Fatalf("the fixture itself is wrong: tag %d", tag)
	}
	out := []byte{0x80 | (2 << 2) | 1, byte(len(body) >> 8), byte(len(body))}
	return append(out, body...)
}

func TestPGPIssuerIsReadFromTheSignature(t *testing.T) {
	keyID, _ := hex.DecodeString("B5690EEEBB952194")
	fprint, _ := hex.DecodeString("968479A1AFF927E37D1A566BB5690EEEBB952194")

	// The key id alone, in the hashed area.
	sig := armor("PGP SIGNATURE", pgpSig(t, subpacket(16, keyID), nil))
	kind, key := signatureKey(sig)
	if kind != sigPGP || key != "B5690EEEBB952194" {
		t.Errorf("key id = %q (%q), want B5690EEEBB952194", key, kind)
	}

	// A fingerprint is preferred over a key id: it names the key whole.
	both := append(subpacket(16, keyID), subpacket(33, append([]byte{4}, fprint...))...)
	if _, key := signatureKey(armor("PGP SIGNATURE", pgpSig(t, both, nil))); key != "968479A1AFF927E37D1A566BB5690EEEBB952194" {
		t.Errorf("with both present, key = %q, want the fingerprint", key)
	}

	// The unhashed area counts too: that is where many producers put it.
	if _, key := signatureKey(armor("PGP SIGNATURE", pgpSig(t, nil, subpacket(16, keyID)))); key != "B5690EEEBB952194" {
		t.Errorf("unhashed issuer = %q", key)
	}

	// The old header format, armor headers, and CRLF all still read.
	if _, key := signatureKey(armor("PGP SIGNATURE", pgpSigOldFormat(t, subpacket(16, keyID), nil))); key != "B5690EEEBB952194" {
		t.Errorf("old header format = %q", key)
	}
	withHeaders := armor("PGP SIGNATURE", pgpSig(t, subpacket(16, keyID), nil), "Version: GnuPG v2", "Comment: a comment")
	if _, key := signatureKey(withHeaders); key != "B5690EEEBB952194" {
		t.Errorf("with armor headers = %q", key)
	}
	if _, key := signatureKey(strings.ReplaceAll(withHeaders, "\n", "\r\n")); key != "B5690EEEBB952194" {
		t.Errorf("with CRLF = %q", key)
	}
}

func TestPGPIssuerGivesUpRatherThanGuessing(t *testing.T) {
	// A signature with neither subpacket: the kind is known, the key is not.
	if kind, key := signatureKey(armor("PGP SIGNATURE", pgpSig(t, nil, nil))); kind != sigPGP || key != "" {
		t.Errorf("no issuer subpacket = %q (%q), want the kind and no key", key, kind)
	}
	// A key id of the wrong length is not a key id.
	short := subpacket(16, []byte{1, 2, 3})
	if _, key := signatureKey(armor("PGP SIGNATURE", pgpSig(t, short, nil))); key != "" {
		t.Errorf("a short issuer = %q", key)
	}
}

// TestSignatureParsersNeverPanic: a signature is bytes out of somebody
// else's repository, and this runs on every commit of a scan.
func TestSignatureParsersNeverPanic(t *testing.T) {
	keyID, _ := hex.DecodeString("B5690EEEBB952194")
	good := armor("PGP SIGNATURE", pgpSig(t, subpacket(16, keyID), nil))
	cases := []string{
		"", " ", "\n\n", "not a signature at all",
		"-----BEGIN PGP SIGNATURE-----",
		"-----BEGIN PGP SIGNATURE-----\n\n-----END PGP SIGNATURE-----",
		"-----BEGIN PGP SIGNATURE-----\nnot base64 at all !!!\n-----END PGP SIGNATURE-----",
		"-----BEGIN SSH SIGNATURE-----\nAAAA\n-----END SSH SIGNATURE-----",
		"-----BEGIN SIGNED MESSAGE-----\nAAAA\n-----END SIGNED MESSAGE-----",
		// A packet that claims far more than it brought.
		armor("PGP SIGNATURE", []byte{0xc2, 0xff, 0xff, 0xff, 0xff, 0xff}),
		armor("PGP SIGNATURE", []byte{0x88, 0xff}),
		armor("PGP SIGNATURE", []byte{0xc2, 10, 4, 0, 1, 8, 0xff, 0xff}),
		// Every truncation of a good one.
	}
	for i := 1; i < len(good); i += 7 {
		cases = append(cases, good[:i])
	}
	for _, c := range cases {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("panicked on %q: %v", c[:min(len(c), 60)], r)
				}
			}()
			signatureKey(c)
		}()
	}
}

func FuzzSignatureKey(f *testing.F) {
	keyID, _ := hex.DecodeString("B5690EEEBB952194")
	f.Add("-----BEGIN PGP SIGNATURE-----\nAAAA\n-----END PGP SIGNATURE-----")
	f.Add(armor("PGP SIGNATURE", pgpSig(&testing.T{}, subpacket(16, keyID), nil)))
	f.Add("-----BEGIN SSH SIGNATURE-----\nU1NIU0lH\n-----END SSH SIGNATURE-----")
	f.Fuzz(func(t *testing.T, s string) {
		kind, key := signatureKey(s)
		if kind == "" && key != "" {
			t.Errorf("a key with no kind: %q", key)
		}
	})
}

// sshSignature builds an SSHSIG blob around a public key, so the expected
// fingerprint is known by construction.
func sshSignature(keyBlob []byte) []byte {
	var b bytes.Buffer
	b.WriteString("SSHSIG")
	_ = binary.Write(&b, binary.BigEndian, uint32(1))
	_ = binary.Write(&b, binary.BigEndian, uint32(len(keyBlob)))
	b.Write(keyBlob)
	return b.Bytes()
}

func TestSSHSignerMatchesTheFingerprintOfTheListedKey(t *testing.T) {
	// An ed25519 public key blob: the algorithm name, then the key.
	var blob bytes.Buffer
	name := "ssh-ed25519"
	_ = binary.Write(&blob, binary.BigEndian, uint32(len(name)))
	blob.WriteString(name)
	key := bytes.Repeat([]byte{7}, 32)
	_ = binary.Write(&blob, binary.BigEndian, uint32(len(key)))
	blob.Write(key)

	sum := sha256.Sum256(blob.Bytes())
	want := "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])

	kind, got := signatureKey(armor("SSH SIGNATURE", sshSignature(blob.Bytes())))
	if kind != sigSSH || got != want {
		t.Errorf("signature fingerprint = %q (%q), want %q", got, kind, want)
	}
	// The same key as a profile lists it must give the same fingerprint, or
	// a listed key would read as unlisted.
	listed := "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob.Bytes()) + " a comment"
	if got := sshFingerprint(listed); got != want {
		t.Errorf("listed key fingerprint = %q, want %q", got, want)
	}
	// And the forms that are not a key.
	for _, bad := range []string{"", "ssh-ed25519", "ssh-ed25519 not-base64!!", "   "} {
		if got := sshFingerprint(bad); got != "" {
			t.Errorf("sshFingerprint(%q) = %q", bad, got)
		}
	}
}

func TestSSHSignerRefusesWhatIsNotOne(t *testing.T) {
	// The magic is wrong.
	if _, key := signatureKey(armor("SSH SIGNATURE", []byte("NOTSIGabcdefgh"))); key != "" {
		t.Errorf("a blob with the wrong magic gave %q", key)
	}
	// A length past the end of the blob.
	bad := append([]byte("SSHSIG"), 0, 0, 0, 1, 0xff, 0xff, 0xff, 0xff)
	if _, key := signatureKey(armor("SSH SIGNATURE", bad)); key != "" {
		t.Errorf("a length past the end gave %q", key)
	}
}

func TestX509IsNamedAndNotRead(t *testing.T) {
	kind, key := signatureKey(armor("SIGNED MESSAGE", []byte("whatever")))
	if kind != sigX509 || key != "" {
		t.Errorf("x509 = %q (%q), want the kind and no key", key, kind)
	}
}

func TestGitHubsOwnKeysAreNamed(t *testing.T) {
	// Verified by reading live commits: these sign what is committed in
	// the browser, across unrelated accounts, which no person's key does.
	for _, id := range []string{"B5690EEEBB952194", "4AEE18F83AFDEB23", "968479A1AFF927E37D1A566BB5690EEEBB952194"} {
		if _, ok := githubWebKeys[id]; !ok {
			t.Errorf("%s is not in the table", id)
		}
	}
	// And a key that merely looks like one is not.
	for _, id := range []string{"b5690eeebb952194", "B5690EEEBB95219", "B5690EEEBB952194A", ""} {
		if _, ok := githubWebKeys[id]; ok {
			t.Errorf("%q was taken for GitHub's own key", id)
		}
	}
}

func TestSigningReasonWordsPassesThroughWhatItDoesNotKnow(t *testing.T) {
	if got := signingReasonWords("unknown_key"); !strings.Contains(got, "not one the account lists") {
		t.Errorf("unknown_key = %q", got)
	}
	// A reason GitHub adds later is shown as GitHub wrote it, not guessed at.
	if got := signingReasonWords("some_new_reason"); got != "some_new_reason" {
		t.Errorf("an unknown reason = %q, want it passed through", got)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// signedCommit is one commit as the walk records it.
func signedCommit(sha, kind, key, reason string, at string) model.Commit {
	c := model.Commit{
		SHA: sha, Repo: "target/app", AuthorLogin: "target",
		SigKind: kind, SigKey: key, SigReason: reason,
		Verified: boolPtr(reason == "valid"),
	}
	if at != "" {
		c.AuthoredAt, _ = time.Parse(time.RFC3339, at)
	}
	return c
}

// signingTask runs the summary over a set of commits, with the two key
// lists answered by the fake.
func signingTask(t *testing.T, gh *fakeGitHub, commits ...model.Commit) *Task {
	t.Helper()
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.SetCommits(commits)
	task.Begin("commits")
	summariseSigning(context.Background(), task, "commits")
	return task
}

func keysOf(report model.Report) map[string]model.SigningKey {
	out := map[string]model.SigningKey{}
	for _, k := range report.Signing {
		out[k.Key] = k
	}
	return out
}

// TestSigningSeparatesBrowserCommitsFromTheAccountsOwn: GitHub's key marks
// what was committed in the browser, which is not a key of the account's.
func TestSigningSeparatesBrowserCommitsFromTheAccountsOwn(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/users/target/gpg_keys").reply(http.StatusOK, `[{"key_id":"AAAA111122223333","subkeys":[]}]`)

	task := signingTask(t, gh,
		signedCommit("a1", sigPGP, "B5690EEEBB952194", "valid", "2026-01-02T00:00:00Z"),
		signedCommit("a2", sigPGP, "B5690EEEBB952194", "valid", "2026-03-02T00:00:00Z"),
		signedCommit("a3", sigPGP, "AAAA111122223333", "valid", "2026-02-02T00:00:00Z"),
		signedCommit("a4", "", "", "unsigned", "2026-02-03T00:00:00Z"),
	)
	report := task.Report()
	keys := keysOf(report)

	web, ok := keys["B5690EEEBB952194"]
	if !ok || web.Kind != sigWeb || web.Commits != 2 {
		t.Fatalf("GitHub's key = %+v", web)
	}
	if web.Listed != nil {
		t.Errorf("GitHub's own key was checked against the profile, which it is not on and never would be")
	}
	if !strings.Contains(web.Prov.Note, "web interface") {
		t.Errorf("the note does not say what this key means: %q", web.Prov.Note)
	}
	// First and last use come from the commits, not from the order read.
	if web.FirstUsed.Month() != 1 || web.LastUsed.Month() != 3 {
		t.Errorf("used from %v to %v", web.FirstUsed, web.LastUsed)
	}
	own := keys["AAAA111122223333"]
	if own.Listed == nil || !*own.Listed {
		t.Errorf("a key the profile lists reads as %v", own.Listed)
	}
	if s, _ := statOf(report, "Commits made in the browser"); s.Value != 2 {
		t.Errorf("browser commits = %d, want 2", s.Value)
	}
	if s, _ := statOf(report, "Signed commits"); s.Value != 3 {
		t.Errorf("signed = %d, want 3", s.Value)
	}
	if s, _ := statOf(report, "Commits read for a signature"); s.Value != 4 {
		t.Errorf("read for a signature = %d, want all 4", s.Value)
	}
}

// TestSigningKeyTheProfileNoLongerListsLeads: the one finding here that is
// not a count.
func TestSigningKeyTheProfileNoLongerListsLeads(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/users/target/gpg_keys").reply(http.StatusOK, `[{"key_id":"LISTED0000000001","subkeys":[]}]`)

	task := signingTask(t, gh,
		signedCommit("a1", sigPGP, "LISTED0000000001", "valid", "2026-01-02T00:00:00Z"),
		signedCommit("a2", sigPGP, "LISTED0000000001", "valid", "2026-01-03T00:00:00Z"),
		signedCommit("a3", sigPGP, "GONE000000000002", "unknown_key", "2024-01-02T00:00:00Z"),
	)
	report := task.Report()
	if len(report.Signing) != 2 {
		t.Fatalf("%d keys", len(report.Signing))
	}
	// The one the profile no longer lists is first, although it has fewer
	// commits.
	if report.Signing[0].Key != "GONE000000000002" {
		t.Errorf("the list leads with %s, want the key that is no longer listed", report.Signing[0].Key)
	}
	gone := report.Signing[0]
	if gone.Listed == nil || *gone.Listed {
		t.Errorf("listed = %v, want a measured false", gone.Listed)
	}
	for _, want := range []string{"rotated", "removed", "never uploaded", "nothing here says which"} {
		if !strings.Contains(gone.Prov.Note, want) {
			t.Errorf("the note does not say %q: %s", want, gone.Prov.Note)
		}
	}
	if s, _ := statOf(report, "Signing keys the profile no longer lists"); s.Value != 1 {
		t.Errorf("counter = %d, want 1", s.Value)
	}
	// GitHub's own word for why it would not verify is kept.
	if s, ok := statOf(report, "Commits GitHub would not verify"); !ok || s.Text != "unknown_key" {
		t.Errorf("the reason is not counted: %+v", s)
	}
}

// TestSigningMatchesASubkey: a signature is very often made by a signing
// subkey, and comparing only primary ids would call a listed key unlisted.
func TestSigningMatchesASubkey(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/users/target/gpg_keys").reply(http.StatusOK,
		`[{"key_id":"PRIMARY000000001","subkeys":[{"key_id":"SUBKEY0000000002"}]}]`)

	task := signingTask(t, gh, signedCommit("a1", sigPGP, "SUBKEY0000000002", "valid", ""))
	k := keysOf(task.Report())["SUBKEY0000000002"]
	if k.Listed == nil || !*k.Listed {
		t.Errorf("a subkey of a listed key reads as %v", k.Listed)
	}
}

// TestSigningAsksForAListOnlyWhenThereIsOneToCompare.
func TestSigningAsksForAListOnlyWhenThereIsOneToCompare(t *testing.T) {
	t.Run("pgp only", func(t *testing.T) {
		gh := newFakeGitHub(t)
		gh.rest("/users/target/gpg_keys").reply(http.StatusOK, `[]`)
		signingTask(t, gh, signedCommit("a1", sigPGP, "AAAA111122223333", "valid", ""))
		if n := len(gh.requestsTo("/users/target/ssh_signing_keys")); n != 0 {
			t.Errorf("the ssh list was asked for with no ssh signature to compare")
		}
		if n := len(gh.requestsTo("/users/target/gpg_keys")); n != 1 {
			t.Errorf("the gpg list was asked for %d times, want once", n)
		}
	})
	t.Run("only GitHub's own key", func(t *testing.T) {
		gh := newFakeGitHub(t)
		signingTask(t, gh, signedCommit("a1", sigPGP, "B5690EEEBB952194", "valid", ""))
		if n := len(gh.requests()); n != 0 {
			t.Errorf("%d requests for a key that is GitHub's and not the account's", n)
		}
	})
	t.Run("nothing signed", func(t *testing.T) {
		gh := newFakeGitHub(t)
		signingTask(t, gh, signedCommit("a1", "", "", "unsigned", ""))
		if n := len(gh.requests()); n != 0 {
			t.Errorf("%d requests with nothing to compare", n)
		}
	})
}

// TestSigningSaysWhenItCouldNotCheckTheProfile: not listed and not checked
// are different things, and a nil says so.
func TestSigningSaysWhenItCouldNotCheckTheProfile(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/users/target/gpg_keys").reply(http.StatusInternalServerError, `{"message":"boom"}`)

	task := signingTask(t, gh, signedCommit("a1", sigPGP, "AAAA111122223333", "valid", ""))
	report := task.Report()
	k := keysOf(report)["AAAA111122223333"]
	if k.Listed != nil {
		t.Errorf("listed = %v, want nil when the list could not be read", k.Listed)
	}
	if !hasGap(report, "commits", "could not be read") {
		t.Errorf("the failure is not recorded: %v", gapsOf(report, "commits"))
	}
	if s, ok := statOf(report, "Signing keys the profile no longer lists"); ok {
		t.Errorf("a key that was never checked was counted as no longer listed: %+v", s)
	}
}

// TestSigningSaysNothingWasReadRatherThanShowingAnEmptySection: a scan with
// no token takes its commits from search, which returns no signature and no
// verdict.
func TestSigningSaysNothingWasReadRatherThanShowingAnEmptySection(t *testing.T) {
	gh := newFakeGitHub(t)
	fromSearch := model.Commit{SHA: "a1", Repo: "target/app", AuthorLogin: "target"}
	task := signingTask(t, gh, fromSearch)
	report := task.Report()
	if len(report.Signing) != 0 {
		t.Errorf("keys were recorded from commits that carry no signature: %+v", report.Signing)
	}
	if !hasNote(report, "commits", "no commit in this scan records a signature") {
		t.Errorf("the report does not say why: %v", report.Warnings)
	}
	if _, ok := statOf(report, "Signed commits"); ok {
		t.Errorf("a count of signed commits was published from commits that were never checked")
	}
	if n := len(gh.requests()); n != 0 {
		t.Errorf("%d requests were made with nothing measured", n)
	}
}

// TestSigningCountsASignatureItCouldNotRead: a signed commit whose key is
// unreadable must not make the keys below look like they cover everything.
func TestSigningCountsASignatureItCouldNotRead(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/users/target/gpg_keys").reply(http.StatusOK, `[]`)
	task := signingTask(t, gh,
		signedCommit("a1", sigPGP, "AAAA111122223333", "valid", ""),
		signedCommit("a2", sigX509, "", "valid", ""),
	)
	report := task.Report()
	if s, _ := statOf(report, "Signed commits"); s.Value != 2 {
		t.Errorf("signed = %d, want both", s.Value)
	}
	if !hasGap(report, "commits", "could not read a key out of") {
		t.Errorf("the unreadable signature is not recorded: %v", gapsOf(report, "commits"))
	}
}
