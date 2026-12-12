package collect

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"github.com/sondt99/gosint/internal/model"
)

// What a commit's signature says about where it was made.
//
// GitHub returns the signature itself on every commit of a full walk, and
// the key it was made with can be read straight out of it with no library.
// That gives two things nothing else in this tool gives:
//
//   - Which keys an account actually signs with, against which keys its
//     profile lists now. A key it signed with and no longer shows is the
//     interesting one.
//   - How much of its work was committed in a browser rather than on a
//     machine of its own. GitHub signs what is committed through the web
//     editor, a merge button or a suggestion with its own key, so those
//     commits carry a key the account has nothing to do with.
//
// Only the full walk carries signatures. The commit search, which is what a
// scan with no token or without Deep uses, returns neither the signature nor
// GitHub's verdict, so there a report has to say it read none rather than
// show an empty section.

const (
	signingSource = "commit.verification, from GET /repos/{repo}/commits"
	// signingKeyListSource is where a key is checked against what the
	// profile shows now.
	signingKeyListSource = "GET /users/{login}/gpg_keys and /ssh_signing_keys"
)

// Signature kinds, as recorded on a commit and on a key.
const (
	sigPGP  = "pgp"
	sigSSH  = "ssh"
	sigX509 = "x509"
	// sigWeb is not a format: it is a pgp key of GitHub's own, kept apart
	// because what it marks is a commit made in the browser.
	sigWeb = "web"
)

// githubWebKeys are GitHub's own signing keys, which sign what is committed
// through the web interface rather than from somebody's machine.
//
// Verified on 2026-12-12 by reading the signatures of live commits:
// B5690EEEBB952194 was the commonest key across one well known repository's
// recent history, on commits whose author varied and whose message was a
// merge or a web edit. 4AEE18F83AFDEB23 is the key GitHub used before it and
// is still on old commits. Both are published by GitHub as its web flow key.
//
// A key is added here only after the same check: it signs commits across
// unrelated accounts, which no person's key does.
var githubWebKeys = map[string]string{
	"B5690EEEBB952194":                         "GitHub web flow",
	"4AEE18F83AFDEB23":                         "GitHub web flow (earlier key)",
	"968479A1AFF927E37D1A566BB5690EEEBB952194": "GitHub web flow",
}

// signatureKey reads the key a signature was made with, and what kind of
// signature it is. An empty kind means the armor was not one this knows.
//
// Nothing here trusts its input: a signature is bytes from a commit message
// in somebody else's repository, and this must not panic on any of them.
func signatureKey(sig string) (kind, key string) {
	s := strings.TrimSpace(sig)
	switch {
	case strings.HasPrefix(s, "-----BEGIN PGP SIGNATURE-----"):
		return sigPGP, pgpIssuer(s)
	case strings.HasPrefix(s, "-----BEGIN SSH SIGNATURE-----"):
		return sigSSH, sshSigner(s)
	case strings.HasPrefix(s, "-----BEGIN SIGNED MESSAGE-----"):
		// S/MIME. The certificate is in there, but reading a name out of
		// it is a different job and nothing in this tool needs one.
		return sigX509, ""
	}
	return "", ""
}

// unarmor strips an armored block down to its bytes: the lines between the
// header and the footer, minus the armor headers and the checksum line.
func unarmor(s string) []byte {
	var b strings.Builder
	body := false
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "-----BEGIN"):
			body = true
			continue
		case strings.HasPrefix(line, "-----END"):
			body = false
			continue
		case !body:
			continue
		}
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			// The blank line after the armor headers. Everything before it
			// was a header, so anything gathered so far is dropped.
			b.Reset()
		case strings.HasPrefix(trimmed, "="):
			// The checksum, which ends the data.
			continue
		case strings.Contains(trimmed, ": "):
			// An armor header such as "Comment: ".
			continue
		default:
			b.WriteString(trimmed)
		}
	}
	raw, err := base64.StdEncoding.DecodeString(b.String())
	if err != nil {
		// Some producers leave the padding off.
		raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(b.String(), "="))
		if err != nil {
			return nil
		}
	}
	return raw
}

// pgpIssuer reads the issuer of an OpenPGP signature: the full fingerprint
// when the signature carries one, otherwise the eight byte key id, upper
// case hex. Empty when neither is there or the packet cannot be read.
func pgpIssuer(armored string) string {
	raw := unarmor(armored)
	body, tag := pgpPacket(raw)
	// Tag 2 is a signature packet. Anything else is not what GitHub sends.
	if tag != 2 || len(body) < 6 {
		return ""
	}
	version := body[0]
	var hashed, unhashed []byte
	switch version {
	case 4, 5:
		// version, type, pubkey algo, hash algo, then two counted areas.
		hashed, unhashed = pgpSubpacketAreas(body, 4, 2)
	case 6:
		// Version 6 counts both areas with four bytes.
		hashed, unhashed = pgpSubpacketAreas(body, 4, 4)
	default:
		return ""
	}
	// The fingerprint is better than the key id: it names the key whole.
	// The hashed area is the one the signer committed to, so it is read
	// first in each pass.
	for _, area := range [][]byte{hashed, unhashed} {
		for _, sp := range pgpSubpackets(area) {
			if sp.kind == 33 && len(sp.body) >= 21 {
				return strings.ToUpper(hex.EncodeToString(sp.body[1:]))
			}
		}
	}
	for _, area := range [][]byte{hashed, unhashed} {
		for _, sp := range pgpSubpackets(area) {
			if sp.kind == 16 && len(sp.body) == 8 {
				return strings.ToUpper(hex.EncodeToString(sp.body))
			}
		}
	}
	return ""
}

// pgpPacket reads the first packet out of a stream and returns its body and
// its tag. It handles both the old and the new header format.
func pgpPacket(raw []byte) (body []byte, tag int) {
	if len(raw) < 2 || raw[0]&0x80 == 0 {
		return nil, 0
	}
	first := raw[0]
	if first&0x40 != 0 {
		// New format: the tag is six bits and the length is counted in one,
		// two or five bytes, or is partial.
		tag = int(first & 0x3f)
		n := int(raw[1])
		switch {
		case n < 192:
			return clamp(raw, 2, n), tag
		case n < 224:
			if len(raw) < 3 {
				return nil, 0
			}
			return clamp(raw, 3, ((n-192)<<8)+int(raw[2])+192), tag
		case n == 255:
			if len(raw) < 6 {
				return nil, 0
			}
			return clamp(raw, 6, int(binary.BigEndian.Uint32(raw[2:6]))), tag
		default:
			// A partial length body, which a signature packet never has.
			return nil, 0
		}
	}
	// Old format: four bits of tag and two bits saying how the length is
	// counted.
	tag = int(first>>2) & 0x0f
	switch first & 0x03 {
	case 0:
		return clamp(raw, 2, int(raw[1])), tag
	case 1:
		if len(raw) < 3 {
			return nil, 0
		}
		return clamp(raw, 3, int(binary.BigEndian.Uint16(raw[1:3]))), tag
	case 2:
		if len(raw) < 5 {
			return nil, 0
		}
		return clamp(raw, 5, int(binary.BigEndian.Uint32(raw[1:5]))), tag
	default:
		// Indeterminate length: the rest of the stream.
		return raw[1:], tag
	}
}

// clamp returns n bytes from off, or everything that is there when the
// packet claims more than it brought.
func clamp(raw []byte, off, n int) []byte {
	if off > len(raw) || n < 0 {
		return nil
	}
	if off+n > len(raw) {
		return raw[off:]
	}
	return raw[off : off+n]
}

// pgpSubpacketAreas splits the two counted subpacket areas out of a
// signature packet body, given where the first count starts and how many
// bytes each count takes.
func pgpSubpacketAreas(body []byte, at, width int) (hashed, unhashed []byte) {
	read := func(off int) (int, int, bool) {
		if off+width > len(body) {
			return 0, 0, false
		}
		switch width {
		case 2:
			return int(binary.BigEndian.Uint16(body[off : off+2])), off + 2, true
		case 4:
			return int(binary.BigEndian.Uint32(body[off : off+4])), off + 4, true
		}
		return 0, 0, false
	}
	n, off, ok := read(at)
	if !ok || n < 0 || off+n > len(body) {
		return nil, nil
	}
	hashed = body[off : off+n]
	n2, off2, ok := read(off + n)
	if !ok || n2 < 0 || off2+n2 > len(body) {
		return hashed, nil
	}
	return hashed, body[off2 : off2+n2]
}

type pgpSubpacket struct {
	kind int
	body []byte
}

// pgpSubpackets walks a subpacket area. A length that runs past the end
// stops the walk rather than reading somebody else's memory.
func pgpSubpackets(area []byte) []pgpSubpacket {
	var out []pgpSubpacket
	for i := 0; i < len(area); {
		n := int(area[i])
		i++
		switch {
		case n < 192:
		case n < 255:
			if i >= len(area) {
				return out
			}
			n = ((n - 192) << 8) + int(area[i]) + 192
			i++
		default:
			if i+4 > len(area) {
				return out
			}
			n = int(binary.BigEndian.Uint32(area[i : i+4]))
			i += 4
		}
		if n <= 0 || i+n > len(area) {
			return out
		}
		// The first byte of the subpacket is its type, with the top bit
		// meaning "critical", which says nothing about which type it is.
		out = append(out, pgpSubpacket{kind: int(area[i] & 0x7f), body: area[i+1 : i+n]})
		i += n
	}
	return out
}

// sshSigner reads the fingerprint of the key an SSH signature was made with,
// in the form ssh-keygen prints: "SHA256:" and the unpadded base64 of the
// SHA-256 of the public key blob.
//
// The layout is OpenSSH's SSHSIG: the six bytes "SSHSIG", a four byte
// version, then the public key as a counted string.
func sshSigner(armored string) string {
	raw := unarmor(armored)
	if len(raw) < 10 || string(raw[:6]) != "SSHSIG" {
		return ""
	}
	blob, ok := sshString(raw[10:])
	if !ok || len(blob) == 0 {
		return ""
	}
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// sshString reads one length prefixed string.
func sshString(raw []byte) ([]byte, bool) {
	if len(raw) < 4 {
		return nil, false
	}
	n := binary.BigEndian.Uint32(raw[:4])
	// A key blob is a few hundred bytes. A length past what is there is a
	// malformed signature and not something to allocate for.
	if n > uint32(len(raw)-4) {
		return nil, false
	}
	return raw[4 : 4+n], true
}

// sshFingerprint is the same fingerprint, computed from a public key as a
// profile lists it ("ssh-ed25519 AAAA... comment").
func sshFingerprint(publicKey string) string {
	fields := strings.Fields(strings.TrimSpace(publicKey))
	if len(fields) < 2 {
		return ""
	}
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil || len(blob) == 0 {
		return ""
	}
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// signingUse is one key as it is being counted across the commits.
type signingUse struct {
	kind  string
	key   string
	count int
	first time.Time
	last  time.Time
}

// summariseSigning turns the signatures on the commits into key rows, and
// says what could not be read. It is called at the end of the Commits
// collector, so it costs no pipeline step of its own.
func summariseSigning(ctx context.Context, t *Task, collector string) {
	commits := t.SnapshotCommits()
	var (
		withVerdict int
		signed      int
		byKey       = map[string]*signingUse{}
		reasons     = map[string]int{}
		unreadable  int
		browser     int
	)
	for _, c := range commits {
		if c.Verified == nil && c.SigReason == "" {
			// Nothing was measured about this commit's signature: it came
			// from search. Counting it would make the share of signed
			// commits a fraction of the wrong number.
			continue
		}
		withVerdict++
		if c.SigReason != "" && c.SigReason != "valid" && c.SigReason != "unsigned" {
			reasons[c.SigReason]++
		}
		if c.SigKind == "" {
			continue
		}
		signed++
		if c.SigKey == "" {
			unreadable++
			continue
		}
		kind := c.SigKind
		if kind == sigPGP {
			if _, web := githubWebKeys[c.SigKey]; web {
				kind = sigWeb
				browser++
			}
		}
		id := kind + "\x00" + c.SigKey
		u := byKey[id]
		if u == nil {
			u = &signingUse{kind: kind, key: c.SigKey}
			byKey[id] = u
		}
		u.count++
		at := c.AuthoredAt
		if u.first.IsZero() || (!at.IsZero() && at.Before(u.first)) {
			u.first = at
		}
		if at.After(u.last) {
			u.last = at
		}
	}

	if withVerdict == 0 {
		t.Note(collector, "no commit in this scan records a signature or GitHub's verdict on one, so the keys this account signs with were not read. Only a full walk of the repositories returns them: the commit search this scan used instead returns neither")
		return
	}

	listed := signingListed(ctx, t, collector, byKey)
	out := make([]model.SigningKey, 0, len(byKey))
	for _, u := range byKey {
		row := model.SigningKey{
			Kind: u.kind, Key: u.key, Commits: u.count,
			FirstUsed: u.first, LastUsed: u.last,
		}
		switch u.kind {
		case sigWeb:
			row.Prov = Prov(signingSource, model.Verified,
				"GitHub's own key, which signs what is committed through the web interface: an edit in the browser, a merge button, an accepted suggestion. These commits were not made on a machine of this account's")
		default:
			if known, ok := listed[u.kind]; ok {
				_, has := known[u.key]
				row.Listed = boolPtr(has)
			}
			note := "read out of the signature on commits this account authored"
			if row.Listed != nil && !*row.Listed {
				note += ". The profile does not list this key now: it was rotated, removed, or never uploaded, and nothing here says which"
			}
			row.Prov = Prov(signingSource, model.Verified, note)
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		// A key the profile no longer lists leads: it is the one finding
		// here that is not simply a count.
		li := out[i].Listed != nil && !*out[i].Listed
		lj := out[j].Listed != nil && !*out[j].Listed
		if li != lj {
			return li
		}
		if out[i].Commits != out[j].Commits {
			return out[i].Commits > out[j].Commits
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Key < out[j].Key
	})
	if len(out) > 0 {
		t.SetSigning(out)
	}

	stats := []model.Stat{
		{Label: "Commits read for a signature", Value: withVerdict,
			Note: "commits GitHub gave a verdict on. A commit found by search carries none and is not counted here"},
		{Label: "Signed commits", Value: signed},
	}
	if browser > 0 {
		stats = append(stats, model.Stat{Label: "Commits made in the browser", Value: browser,
			Note: "signed with GitHub's own key, so made through the web interface and not on a machine of this account's"})
	}
	gone := 0
	for _, k := range out {
		if k.Listed != nil && !*k.Listed {
			gone++
		}
	}
	stats = append(stats, model.Stat{Label: "Signing keys", Value: len(out)})
	if gone > 0 {
		stats = append(stats, model.Stat{Label: "Signing keys the profile no longer lists", Value: gone,
			Note: "the account signed commits with these and does not show them now"})
	}
	reasonNames := make([]string, 0, len(reasons))
	for reason := range reasons {
		reasonNames = append(reasonNames, reason)
	}
	sort.Strings(reasonNames)
	for _, reason := range reasonNames {
		stats = append(stats, model.Stat{Label: "Commits GitHub would not verify", Text: reason, Value: reasons[reason],
			Note: "GitHub's own word for why: " + signingReasonWords(reason)})
	}
	t.AddStats(stats...)

	if unreadable > 0 {
		t.Warn(collector, "%d signed commit(s) carry a signature this tool could not read a key out of, so the keys below cover fewer commits than were signed", unreadable)
	}
}

// signingListed reads what the profile shows now, once per kind and only
// when there is a signature of that kind to compare against.
func signingListed(ctx context.Context, t *Task, collector string, byKey map[string]*signingUse) map[string]map[string]bool {
	want := map[string]bool{}
	for _, u := range byKey {
		if u.kind == sigPGP || u.kind == sigSSH {
			want[u.kind] = true
		}
	}
	out := map[string]map[string]bool{}
	if want[sigPGP] {
		if keys, ok := signingGPGKeys(ctx, t, collector); ok {
			out[sigPGP] = keys
		}
	}
	if want[sigSSH] {
		if keys, ok := signingSSHKeys(ctx, t, collector); ok {
			out[sigSSH] = keys
		}
	}
	return out
}

// gpgKeyListJSON is the part of the GPG key list this needs. Subkeys matter:
// a signature is very often made by a signing subkey, and comparing only
// primary key ids would call a listed key unlisted.
type gpgKeyListJSON struct {
	KeyID       string `json:"key_id"`
	Fingerprint string `json:"raw_key"`
	Subkeys     []struct {
		KeyID string `json:"key_id"`
	} `json:"subkeys"`
}

func signingGPGKeys(ctx context.Context, t *Task, collector string) (map[string]bool, bool) {
	var raw []gpgKeyListJSON
	if err := t.Client.GetJSON(ctx, "/users/"+t.Target+"/gpg_keys", &raw); err != nil {
		t.Warn(collector, "the GPG keys this account lists could not be read (%v), so whether it still shows the keys it signs with is not known", err)
		return nil, false
	}
	out := map[string]bool{}
	for _, k := range raw {
		if id := strings.ToUpper(strings.TrimSpace(k.KeyID)); id != "" {
			out[id] = true
		}
		for _, sub := range k.Subkeys {
			if id := strings.ToUpper(strings.TrimSpace(sub.KeyID)); id != "" {
				out[id] = true
			}
		}
	}
	return out, true
}

type sshSigningKeyJSON struct {
	Key string `json:"key"`
}

func signingSSHKeys(ctx context.Context, t *Task, collector string) (map[string]bool, bool) {
	var raw []sshSigningKeyJSON
	if err := t.Client.GetJSON(ctx, "/users/"+t.Target+"/ssh_signing_keys", &raw); err != nil {
		t.Warn(collector, "the SSH signing keys this account lists could not be read (%v), so whether it still shows the keys it signs with is not known", err)
		return nil, false
	}
	out := map[string]bool{}
	for _, k := range raw {
		if fp := sshFingerprint(k.Key); fp != "" {
			out[fp] = true
		}
	}
	return out, true
}

// signingReasonWords turns GitHub's own word into a sentence, for the few
// that say something about how an account works. An unknown reason is
// passed through rather than guessed at.
func signingReasonWords(reason string) string {
	switch reason {
	case "unknown_key":
		return "the key is not one the account lists, so GitHub cannot say whose it is"
	case "expired_key":
		return "the key had expired when the commit was made"
	case "not_signing_key":
		return "the key is listed but not marked for signing"
	case "unverified_email":
		return "the address on the commit is not one the account has verified"
	case "bad_email":
		return "the address on the commit is not on the key"
	case "no_user":
		return "no account has verified the address on the commit"
	case "malformed_signature", "invalid":
		return "the signature itself could not be read"
	case "unknown_signature_type":
		return "a signature format GitHub does not check"
	case "bad_cert", "ocsp_pending", "ocsp_error", "ocsp_revoked":
		return "a certificate GitHub could not accept"
	case "gpgverify_error", "gpgverify_unavailable":
		return "GitHub's own check did not run"
	}
	return reason
}
