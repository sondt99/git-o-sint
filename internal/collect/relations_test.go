package collect

import (
	"strings"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

// TestRelLoginFromTrailer guards the one piece of parsing in the relationship
// collector that can invent an account that does not exist. The RE2 engine has
// no lookahead, so the login shape is enforced in code and must stay tested.
func TestRelLoginFromTrailer(t *testing.T) {
	cases := []struct {
		in    string
		want  string
		found bool
	}{
		{"Octo Cat <12345+octocat@users.noreply.github.com>", "octocat", true},
		{"octocat@users.noreply.github.com", "octocat", true},
		{"Some One <1+a-b-c@users.noreply.github.com>", "a-b-c", true},
		{"Real Person <person@example.com>", "", false},
		{"Bad <12345+-octocat@users.noreply.github.com>", "", false},
		{"Bad <12345+octocat-@users.noreply.github.com>", "", false},
		{"Bad <12345+octo--cat@users.noreply.github.com>", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := relLoginFromTrailer(c.in)
		if ok != c.found || (ok && !equalFold(got, c.want)) {
			t.Errorf("relLoginFromTrailer(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.found)
		}
	}
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 32
		}
		if 'A' <= y && y <= 'Z' {
			y += 32
		}
		if x != y {
			return false
		}
	}
	return true
}

// TestRankOrdersByScore checks that a stronger signal outranks a weaker one
// and that the target never relates to itself.
func TestRankOrdersByScore(t *testing.T) {
	b := newRelBuilder("target")
	b.add("coder", sigCoAuthor, 2, "org/repo")
	b.add("fan", sigStargazer, 5, "target/repo")
	b.add("target", sigCoAuthor, 99, "x/y")

	out := b.rank(0)
	if len(out) != 2 {
		t.Fatalf("expected 2 relations (self must be excluded), got %d", len(out))
	}
	if out[0].Login != "coder" {
		t.Errorf("expected co-author to outrank stargazer, got %q first", out[0].Login)
	}
	if out[0].Normalized != 100 {
		t.Errorf("top relation should normalise to 100, got %v", out[0].Normalized)
	}
	if out[0].Rank != 1 || out[1].Rank != 2 {
		t.Errorf("ranks not assigned: %v %v", out[0].Rank, out[1].Rank)
	}
	if out[1].Prov.Confidence != "inferred" {
		t.Errorf("a stars-only relation must be inferred, got %q", out[1].Prov.Confidence)
	}
}

// TestStrengthIsNotRelativeToTheTopScore guards the bug the first version
// had: bands were normalised against the strongest relation, so one outlier
// demoted everybody else. Two accounts that follow each other and share a
// repository must read the same whether or not some third account happens to
// have a very large score.
func TestStrengthIsNotRelativeToTheTopScore(t *testing.T) {
	build := func(withOutlier bool) string {
		b := newRelBuilder("target")
		b.follow("colleague", true, true)
		b.add("colleague", sigCoContributor, 2, "org/repo")
		if withOutlier {
			b.add("outlier", sigPRIntoTheirs, 40, "outlier/repo")
		}
		for _, rel := range b.rank(0) {
			if rel.Login == "colleague" {
				if rel.Band != rel.Strength() {
					t.Errorf("Band %q disagrees with Strength() %q", rel.Band, rel.Strength())
				}
				return rel.Band
			}
		}
		t.Fatal("colleague missing from the ranking")
		return ""
	}
	alone, crowded := build(false), build(true)
	if alone != crowded {
		t.Errorf("the same interactions were labelled %q alone and %q next to an outlier", alone, crowded)
	}
	if alone != "moderate" {
		t.Errorf("a mutual follow plus two shared repositories scores 20 and should be moderate, got %q", alone)
	}
}

// TestPersonalAccountsAreNotOrganizations guards a false statement the first
// version made: every owner of a repository the target committed into was
// listed as an organization it "quietly works inside", including friends'
// personal accounts.
func TestPersonalAccountsAreNotOrganizations(t *testing.T) {
	task := NewTask(nil, "target", DefaultOptions())
	task.AddRepoContribs(
		model.RepoContribution{Repo: "acme-corp/platform", Year: 2026, Commits: 9, OwnerType: "Organization"},
		model.RepoContribution{Repo: "a-friend/side-project", Year: 2026, Commits: 4, OwnerType: "User"},
		model.RepoContribution{Repo: "unknown-kind/thing", Year: 2026, Commits: 1},
	)
	MergeInferredOrgs(task)

	got := map[string]bool{}
	for _, o := range task.SnapshotOrgs() {
		got[o.Login] = true
		if o.Prov.Confidence != model.Inferred {
			t.Errorf("%s must be marked inferred, got %q", o.Login, o.Prov.Confidence)
		}
	}
	if !got["acme-corp"] {
		t.Error("an owner GitHub types as Organization should be inferred as one")
	}
	if got["a-friend"] {
		t.Error("an owner GitHub types as User is a person and must not be listed as an organization")
	}
	if !got["unknown-kind"] {
		t.Error("an owner of unreported type should stay a candidate, since older sources do not say")
	}
}

// TestCoAuthorAddressIsSafeToSearch guards the one place a string taken from
// a commit message is written into a search query. A trailer is free text
// chosen by whoever wrote the commit, so anything that could add a qualifier
// or split the query has to be refused.
func TestCoAuthorAddressIsSafeToSearch(t *testing.T) {
	cases := map[string]string{
		"Some One <person@example.com>":              "person@example.com",
		"Some One <Person.Name+tag@Sub.Example.com>": "person.name+tag@sub.example.com",
		"person@example.com":                         "person@example.com",
		"Evil <a@b.com is:private>":                  "",
		"Evil <a@b.com author:someone>":              "",
		"Evil <\"a@b.com\">":                         "",
		"Evil <a b@example.com>":                     "",
		"No address here":                            "",
		"Local <user@localhost>":                     "",
		"":                                           "",
	}
	for in, want := range cases {
		if got := relAddressFromTrailer(in); got != want {
			t.Errorf("relAddressFromTrailer(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestConversationCountsTowardTheRanking pins that reviewing code and taking
// part in a thread are scored, and that conversation alone is still a
// directly observed interaction rather than an inferred one.
func TestConversationCountsTowardTheRanking(t *testing.T) {
	b := newRelBuilder("target")
	b.add("reviewed", sigReviewed, 2, "org/repo")
	b.add("talked", sigCommented, 3, "org/repo")
	b.add("starred", sigTargetStarred, 4, "starred/repo")

	byLogin := map[string]model.Relation{}
	for _, rel := range b.rank(0) {
		byLogin[rel.Login] = rel
	}
	if got := byLogin["reviewed"].Score; got != 2*wReviewed {
		t.Errorf("two reviews scored %v, want %v", got, 2*wReviewed)
	}
	if got := byLogin["talked"].Score; got != 3*wCommented {
		t.Errorf("three threads scored %v, want %v", got, 3*wCommented)
	}
	if byLogin["reviewed"].Prov.Confidence != model.Verified || byLogin["talked"].Prov.Confidence != model.Verified {
		t.Error("a review or a comment is an observed interaction and must not be marked inferred")
	}
	if byLogin["starred"].Prov.Confidence != model.Inferred {
		t.Error("starring someone's repositories, with nothing else, is only a lead")
	}
}

func TestZoneName(t *testing.T) {
	cases := map[int]string{
		0:                "UTC+00:00",
		7 * 3600:         "UTC+07:00",
		-8 * 3600:        "UTC-08:00",
		5*3600 + 1800:    "UTC+05:30",
		-(3*3600 + 1800): "UTC-03:30",
	}
	for offset, want := range cases {
		if got := zoneName(offset); got != want {
			t.Errorf("zoneName(%d) = %q, want %q", offset, got, want)
		}
	}
}

// TestTrailerOnlyRelationshipIsALead pins what a real scan showed: the
// account ranked first, above every person, was a coding assistant that
// signs the commits it helped write. Nothing in GitHub's data says an
// account is a tool, so nothing is guessed. But an account named in commit
// trailers and connected in no other way is not presented as an observed
// collaboration either.
func TestTrailerOnlyRelationshipIsALead(t *testing.T) {
	b := newRelBuilder("target")
	for i := 0; i < 40; i++ {
		b.add("an-assistant", sigCoAuthor, 1, "target/app")
	}
	// A person: co-authored once, and also committed to the same repository.
	b.add("a-friend", sigCoAuthor, 1, "target/app")
	b.add("a-friend", sigCoContributor, 1, "target/app")

	by := make(map[string]model.Relation)
	for _, rel := range b.rank(0) {
		by[rel.Login] = rel
	}
	tool, person := by["an-assistant"], by["a-friend"]
	if tool.Prov.Confidence != model.Inferred || !strings.HasPrefix(tool.Prov.Note, relTrailerOnly) {
		t.Errorf("an account named only in trailers is recorded as %q: %q", tool.Prov.Confidence, tool.Prov.Note)
	}
	if person.Prov.Confidence != model.Verified || strings.Contains(person.Prov.Note, "named only in commit trailers") {
		t.Errorf("a co-author who also shares a repository is recorded as %q: %q", person.Prov.Confidence, person.Prov.Note)
	}
	// The score is what was counted and is not changed: 40 commits are 40
	// commits. What changes is how sure the record claims to be.
	if tool.Score != 40*wCoAuthor {
		t.Errorf("score = %v, want the trailers counted as they are", tool.Score)
	}
}
