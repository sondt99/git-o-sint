package main

import (
	"runtime/debug"
	"strings"
)

// baseVersion is the line of development this source belongs to. It is what a
// binary reports when nothing more precise is known about how it was built.
const baseVersion = "0.1.0-dev"

// buildVersion decides what the binary reports as its version.
//
// The version used to be a constant, so every binary anyone installed with
// `go install` answered "0.1.0-dev" whatever commit it came from, and a bug
// report could not say which code it was about. The Go toolchain already
// records where a binary came from, so that is read instead, most precise
// source first:
//
//  1. a version set at link time, which is how a release is built
//  2. the module version, which `go install module@version` records as the
//     tag or the pseudo version, commit included
//  3. the commit of the checkout it was built in, marked when the tree had
//     uncommitted changes
//  4. the bare line of development, when the build recorded nothing
//
// read is passed in so the cases can be tested without building binaries.
func buildVersion(linked string, read func() (*debug.BuildInfo, bool)) string {
	if linked != "" {
		return linked
	}
	info, ok := read()
	if !ok || info == nil {
		return baseVersion
	}
	// "(devel)" is what the toolchain writes when it knows no version, which
	// is every plain `go build` before Go 1.24 and any build outside a
	// repository.
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return strings.TrimPrefix(v, "v")
	}
	var revision string
	var modified bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if revision == "" {
		return baseVersion
	}
	if len(revision) > 12 {
		revision = revision[:12]
	}
	v := baseVersion + "+" + revision
	if modified {
		v += ".dirty"
	}
	return v
}
