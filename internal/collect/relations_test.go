package collect

import "testing"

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
