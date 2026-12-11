package collect

import (
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sondt99/gosint/internal/model"
)

// relFixture is one entry of GET /repos/{full}/releases. author is "" for a
// release with no author at all, which is what a deleted account leaves.
type relFixture struct {
	Tag       string
	Author    string
	Published string
	Draft     bool
	Body      string
}

func releaseList(t testing.TB, repo string, rels ...relFixture) string {
	items := make([]any, 0, len(rels))
	for _, r := range rels {
		var author any
		if r.Author != "" {
			author = map[string]any{"login": r.Author}
		}
		published := r.Published
		if published == "" {
			published = "2026-06-01T10:00:00Z"
		}
		items = append(items, map[string]any{
			"tag_name":         r.Tag,
			"name":             "Release " + r.Tag,
			"draft":            r.Draft,
			"prerelease":       false,
			"created_at":       published,
			"published_at":     published,
			"html_url":         "https://github.com/" + repo + "/releases/tag/" + r.Tag,
			"target_commitish": "main",
			"body":             r.Body,
			"author":           author,
		})
	}
	return toJSON(t, items)
}

func releaseTags(report model.Report) []string {
	out := make([]string, 0, len(report.Releases))
	for _, r := range report.Releases {
		out = append(out, r.Repo+"@"+r.TagName)
	}
	return out
}

func TestReleasesKeepsOnlyWhatTheTargetCut(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/repos/target/app/releases").reply(http.StatusOK, releaseList(t, "target/app",
		relFixture{Tag: "v1.1.0", Author: "Target", Published: "2026-09-01T10:00:00Z", Body: "  Thanks to a-friend for the report.  "},
		relFixture{Tag: "v1.0.0", Author: "target", Published: "2026-03-01T10:00:00Z"},
		relFixture{Tag: "v0.9.0", Author: "a-friend", Published: "2026-01-01T10:00:00Z"},
		relFixture{Tag: "v0.1.0", Published: "2025-01-01T10:00:00Z"},
	))
	gh.rest("/repos/acme-corp/platform/releases").reply(http.StatusOK, releaseList(t, "acme-corp/platform",
		relFixture{Tag: "2026.10", Author: "target", Published: "2026-10-01T10:00:00Z"}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
	task.AddRepoContribs(model.RepoContribution{Repo: "acme-corp/platform", Year: 2026, Commits: 9})
	if err := runCollector(task, Releases{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	// Newest first. A release somebody else published, and one with no
	// author, say nothing about the target.
	if got, want := releaseTags(report), []string{"acme-corp/platform@2026.10", "target/app@v1.1.0", "target/app@v1.0.0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("releases = %v, want %v", got, want)
	}
	rel := report.Releases[1]
	if rel.AuthorLogin != "Target" || rel.Name != "Release v1.1.0" || rel.TargetCommitish != "main" ||
		rel.URL != "https://github.com/target/app/releases/tag/v1.1.0" || rel.PublishedAt.IsZero() {
		t.Errorf("release = %+v", rel)
	}
	if rel.Body != "Thanks to a-friend for the report." {
		t.Errorf("notes = %q", rel.Body)
	}
	if rel.Prov.Confidence != model.Verified {
		t.Errorf("a release the API attributes to the account is verified, got %q", rel.Prov.Confidence)
	}
	if len(report.Warnings) != 0 {
		t.Errorf("every repository was checked, so nothing should be warned about: %v", report.Warnings)
	}
}

// TestReleasesDraftIsNotPublished lists a draft. GitHub only returns drafts
// to a caller with push access to the repository, so a draft in the answer
// is there because of the token and is not public.
func TestReleasesDraftIsNotPublished(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/repos/target/app/releases").reply(http.StatusOK, releaseList(t, "target/app",
		relFixture{Tag: "v2.0.0-unannounced", Author: "target", Draft: true, Body: "embargoed until the launch"},
		relFixture{Tag: "v1.0.0", Author: "target"},
	))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
	if err := runCollector(task, Releases{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()
	text := reportText(t, report)
	for _, secret := range []string{"v2.0.0-unannounced", "embargoed until the launch"} {
		if strings.Contains(text, secret) {
			t.Errorf("%q, from a draft release nobody outside can see, appears in the report", secret)
		}
	}
}

func TestReleasesRepositoryCapIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/repos/acme-corp/platform/releases").reply(http.StatusOK, `[]`)
	// No route for target/app: the cap must keep the sweep away from it.

	opts := DefaultOptions()
	opts.CommitRepos = 1
	task := NewTask(tokenClient(t, gh), "target", opts)
	task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned", Stars: 500})
	task.AddRepoContribs(model.RepoContribution{Repo: "acme-corp/platform", Year: 2026, Commits: 9})
	if err := runCollector(task, Releases{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !hasGap(task.Report(), "releases", "1 others were not checked") {
		t.Errorf("repositories left out by the cap must be counted, got %v", task.Report().Warnings)
	}
}

// TestReleasesPageCapIsRecorded serves a repository with more releases than
// the five pages the collector reads.
func TestReleasesPageCapIsRecorded(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/repos/acme-corp/robot/releases").replyFunc(func(r fakeRequest) fakeReply {
		page, _ := strconv.Atoi(r.param("page"))
		if page == 0 {
			page = 1
		}
		rels := make([]relFixture, 0, 100)
		for i := 0; i < 100; i++ {
			rels = append(rels, relFixture{Tag: fmt.Sprintf("build-%d-%03d", page, i), Author: "a-friend"})
		}
		return fakeReply{
			Status: http.StatusOK,
			Header: linkNext(fmt.Sprintf("https://api.github.com/repos/acme-corp/robot/releases?per_page=100&page=%d", page+1)),
			Body:   releaseList(t, "acme-corp/robot", rels...),
		}
	})

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(model.Repo{FullName: "acme-corp/robot", Relation: "org"})
	if err := runCollector(task, Releases{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if n := len(gh.requestsTo("/repos/acme-corp/robot/releases")); n != 5 {
		t.Errorf("%d pages were requested, want the cap of 5", n)
	}
	if !hasGap(task.Report(), "releases", "older releases were not examined") {
		t.Errorf("a capped release list must say so, got %v", task.Report().Warnings)
	}
}

func TestReleasesOneRepositoryFailing(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/repos/target/app/releases").reply(http.StatusOK, releaseList(t, "target/app", relFixture{Tag: "v1.0.0", Author: "target"}))
	gh.rest("/repos/target/renamed/releases").reply(http.StatusNotFound, `{"message":"Not Found"}`)
	gh.rest("/repos/target/broken/releases").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(
		model.Repo{FullName: "target/app", Relation: "owned"},
		model.Repo{FullName: "target/renamed", Relation: "owned"},
		model.Repo{FullName: "target/broken", Relation: "owned"},
	)
	task.AddReleases(model.Release{Repo: "acme-corp/platform", TagName: "kept"})
	if err := runCollector(task, Releases{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	report := task.Report()

	if got, want := releaseTags(report), []string{"acme-corp/platform@kept", "target/app@v1.0.0"}; !reflect.DeepEqual(got, want) {
		t.Errorf("releases = %v, want %v", got, want)
	}
	if !hasGap(report, "releases", "releases for target/renamed failed: repository is no longer reachable") {
		t.Errorf("a repository that vanished must be recorded, got %v", warningsOf(report, "releases"))
	}
	if !hasGap(report, "releases", "releases for target/broken failed") {
		t.Errorf("a repository that failed must be recorded, got %v", warningsOf(report, "releases"))
	}
}

func TestReleasesEveryRepositoryFailing(t *testing.T) {
	gh := newFakeGitHub(t)
	gh.rest("/repos/target/app/releases").reply(http.StatusInternalServerError, `{"message":"Server Error"}`)

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
	_ = runCollector(task, Releases{})
	report := task.Report()
	if len(report.Releases) != 0 {
		t.Fatalf("releases = %v", releaseTags(report))
	}
	if len(gapsOf(report, "releases")) == 0 {
		t.Error("no repository could be read and nothing in report.Warnings records it")
	}
	if len(report.Repos) != 1 {
		t.Error("the inventory was lost")
	}
}

func TestReleasesNothingToInspectIsSaid(t *testing.T) {
	gh := newFakeGitHub(t)
	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	if err := runCollector(task, Releases{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !hasGap(task.Report(), "releases", "not searched at all") {
		t.Errorf("an empty release section must be explained, got %v", task.Report().Warnings)
	}
}

// TestReleasesLongNotesAreCutOnACharacter puts a two byte character across
// the 2000 byte limit.
func TestReleasesLongNotesAreCutOnACharacter(t *testing.T) {
	notes := strings.Repeat("a", 1999) + "é" + strings.Repeat("b", 50)
	gh := newFakeGitHub(t)
	gh.rest("/repos/target/app/releases").reply(http.StatusOK, releaseList(t, "target/app", relFixture{Tag: "v1.0.0", Author: "target", Body: notes}))

	task := NewTask(tokenClient(t, gh), "target", DefaultOptions())
	task.AddRepos(model.Repo{FullName: "target/app", Relation: "owned"})
	if err := runCollector(task, Releases{}); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	body := task.Report().Releases[0].Body
	if !utf8.ValidString(body) {
		t.Error("the cut split a character and left invalid UTF-8 in the report")
	}
	if !strings.HasSuffix(body, "[truncated]") || len(body) > 2000+len(" [truncated]") {
		t.Errorf("notes of %d bytes were stored as %d bytes ending %q", len(notes), len(body), body[len(body)-12:])
	}
}
