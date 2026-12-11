package main

import (
	"runtime/debug"
	"testing"
)

func TestBuildVersion(t *testing.T) {
	info := func(main string, settings ...debug.BuildSetting) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Main: debug.Module{Version: main}, Settings: settings}, true
		}
	}
	rev := debug.BuildSetting{Key: "vcs.revision", Value: "5da507c0a1b2c3d4e5f60718293a4b5c6d7e8f90"}
	dirty := debug.BuildSetting{Key: "vcs.modified", Value: "true"}
	clean := debug.BuildSetting{Key: "vcs.modified", Value: "false"}

	cases := []struct {
		name   string
		linked string
		read   func() (*debug.BuildInfo, bool)
		want   string
	}{
		{"a version set at link time wins over everything", "1.2.3", info("v9.9.9", rev), "1.2.3"},
		{"a tagged install reports the tag", "", info("v0.1.0"), "0.1.0"},
		{"an untagged install reports the pseudo version, commit included", "",
			info("v0.0.0-20261211015000-5da507c0a1b2"), "0.0.0-20261211015000-5da507c0a1b2"},
		{"a build in a checkout reports the commit", "", info("(devel)", rev, clean), baseVersion + "+5da507c0a1b2"},
		{"uncommitted changes are marked", "", info("(devel)", rev, dirty), baseVersion + "+5da507c0a1b2.dirty"},
		{"a short revision is kept whole", "",
			info("", debug.BuildSetting{Key: "vcs.revision", Value: "abc123"}), baseVersion + "+abc123"},
		{"no version and no commit falls back to the line of development", "", info("(devel)"), baseVersion},
		{"an empty module version is not a version", "", info(""), baseVersion},
		{"a binary with no build information", "", func() (*debug.BuildInfo, bool) { return nil, false }, baseVersion},
		{"build information reported present but missing", "", func() (*debug.BuildInfo, bool) { return nil, true }, baseVersion},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := buildVersion(c.linked, c.read); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// TestVersionIsNeverEmpty guards the one thing every caller relies on: the
// user agent, the usage text and the reports all print it.
func TestVersionIsNeverEmpty(t *testing.T) {
	if version == "" {
		t.Fatal("the binary has no version")
	}
}
