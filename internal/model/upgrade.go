package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Decode reads a stored report and brings it up to date. It is the way to
// load a report from the store: decoding one by hand skips the upgrade, and
// the code that then reads it sees a shape it was not written for.
//
// A report written by a later version is refused. It parses, because JSON
// ignores what it does not know, and that is the problem: whatever the newer
// format added or changed in meaning would be dropped or misread without a
// sign that anything was wrong.
func Decode(blob []byte) (Report, error) {
	var r Report
	if err := json.Unmarshal(blob, &r); err != nil {
		return Report{}, err
	}
	if r.FromNewerVersion() {
		return Report{}, fmt.Errorf("the report was written in format %d by a newer gosint, and this version reads up to format %d: upgrade gosint to open it", r.Schema, SchemaVersion)
	}
	r.Upgrade()
	return r, nil
}

// Upgrade brings a report written by an older version up to the shape this
// code works with. Everything that loads a report from somewhere it did not
// just build it (the store, a checkpoint, a request body) calls this first,
// so that the rest of the code reads one shape and never has to ask how old
// a report is.
//
// It is safe to call on any report, any number of times.
func (r *Report) Upgrade() {
	if r.Schema >= SchemaVersion {
		return
	}
	// Schema 1 to 2: a warning says what kind it is. Older reports only have
	// the wording, so the wording is read once, here.
	for i := range r.Warnings {
		if r.Warnings[i].Kind == "" {
			r.Warnings[i].Kind = legacyKind(r.Warnings[i])
		}
	}
	// Schema 1 to 2: a signature verdict can be absent. Commits found by
	// search never carried one, and were stored as unsigned.
	for i := range r.Commits {
		c := &r.Commits[i]
		if c.Verified != nil && !*c.Verified && strings.Contains(c.Prov.Source, "/search/commits") {
			c.Verified = nil
		}
	}
	// A plan cannot be reconstructed: which collectors an old scan ran was
	// never written down. It stays nil, and a reader takes nil to mean
	// "unknown", not "none".
	r.Schema = SchemaVersion
}

// FromNewerVersion reports whether the report was written by a version of
// the tool that knows a later shape than this one does. Such a report may
// hold things this code would silently misread.
func (r *Report) FromNewerVersion() bool {
	return r.Schema > SchemaVersion
}

// legacyKinds classifies the warnings of reports written before a warning
// carried its kind, by a phrase each one contains.
//
// This table is frozen. It describes text that is already stored and will
// never change, so it must not follow the collectors when their wording
// does: a collector that rewords a message today also states its kind, and
// never reaches this table. Add to it only on finding an old stored message
// it misses.
var legacyKinds = map[string]map[string]WarningKind{
	"runner": {
		"private repository/repositories were kept out": KindWithheld,
		"in this report was collected by this run":      KindNote,
		"resumed a scan started at":                     KindNote,
		"could not persist run":                         KindNote,
	},
	"orgs": {
		"no public organization memberships":   KindNote,
		"were inferred from the commit trail":  KindNote,
		"private repository/repositories from": KindWithheld,
	},
	"contribs": {
		"private repository/repositories were left out": KindWithheld,
		"bisecting to recover the overflow":             KindNote,
	},
	"advisories": {
		"no advisory credits found":             KindNote,
		"so the HTML search matched it loosely": KindNote,
	},
	"repos": {
		"fork(s) of other people's repositories": KindWithheld,
		"FetchLanguages is on":                   KindNote,
	},
	"commits": {
		"that GitHub attributes to a different account": KindNote,
	},
	"emails": {
		"third party co-author address(es)": KindWithheld,
	},
	"stars": {
		"starred private repository/repositories were left out": KindWithheld,
	},
	"profile": {
		"unverified address(es) from gpg key UIDs": KindWithheld,
	},
	"activity": {
		"recent activity is a window, not a history": KindNote,
	},
}

func legacyKind(w Warning) WarningKind {
	for phrase, kind := range legacyKinds[w.Collector] {
		if strings.Contains(w.Message, phrase) {
			return kind
		}
	}
	// Everything else an old collector warned about was a shortfall, and an
	// unrecognised message is read the cautious way.
	return KindGap
}
