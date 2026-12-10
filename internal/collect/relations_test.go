package collect

import (
	"testing"

	"github.com/sondt99/git-o-sint/internal/model"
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
