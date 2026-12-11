package model

import (
	"encoding/json"
	"testing"
)

// TestUpgradeClassifiesStoredWarnings uses the exact text older versions
// wrote. These strings are a record of what is in people's stores: they are
// not to be updated when a collector's wording changes.
func TestUpgradeClassifiesStoredWarnings(t *testing.T) {
	cases := []struct {
		collector, message string
		want               WarningKind
	}{
		{"advisories", "no advisory credits found for octocat (parser verified against the unfiltered advisory index, which returned 25 ids)", KindNote},
		{"orgs", "no public organization memberships: GitHub hides private memberships by default, so this is a floor and not a count", KindNote},
		{"orgs", "2 organization(s) were inferred from the commit trail rather than listed by GitHub: treat them as leads, not as confirmed memberships", KindNote},
		{"orgs", "dropped 27 private repository/repositories from acme-corp: they are visible only because the scanning token is a member of that organization, and they are not the target's public exposure", KindWithheld},
		{"runner", "256 private repository/repositories were kept out of this report. The token running the scan could see them, an outside observer cannot, and a report on public exposure must read the same whoever runs it", KindWithheld},
		{"runner", "resumed a scan started at 2026-12-10T10:00:00Z: 3 of 12 collectors were reused from it", KindNote},
		{"contribs", "4 private repository/repositories were left out of the contribution list: they are visible only because of the token running this scan, and they are not public exposure", KindWithheld},
		{"repos", "left out 12 fork(s) of other people's repositories, since a fork with no work of the account's own says little about it. The --forks flag keeps them", KindWithheld},
		{"emails", "3 distinct third party co-author address(es) were seen on the target's commits and deliberately not recorded, because they belong to other people", KindWithheld},
		{"activity", "recent activity is a window, not a history: 51 events covering 5 day(s), from 2026-12-06 to 2026-12-11. GitHub keeps no more than about 300 events in this feed", KindNote},

		// Shortfalls, which is what a warning nearly always was.
		{"commits", "the search allowance ran out after 1 page(s), so the commit sample is shorter than planned", KindGap},
		{"contribs", "skipped entirely: the contributions calendar is GraphQL only", KindGap},
		{"runner", "scanned with no GitHub token, on a reduced plan.", KindGap},
		{"hosted", "this was a bounded hosted scan", KindGap},
		// The same phrase under another collector is not that collector's note.
		{"repos", "no advisory credits found", KindGap},
		// Text nobody has seen before is read the cautious way.
		{"repos", "something a future version might say", KindGap},
		{"a-collector-that-does-not-exist", "anything", KindGap},
	}
	for _, c := range cases {
		rep := Report{Warnings: []Warning{{Collector: c.collector, Message: c.message}}}
		rep.Upgrade()
		if got := rep.Warnings[0].Kind; got != c.want {
			t.Errorf("%s: %q\n  classified %q, want %q", c.collector, c.message, got, c.want)
		}
	}
}

func TestUpgradeLeavesACurrentReportAlone(t *testing.T) {
	rep := Report{
		Schema: SchemaVersion,
		// A wording that the legacy table would call a note, stated by its
		// collector to be a gap. What the collector says wins.
		Warnings: []Warning{{Collector: "advisories", Kind: KindGap, Message: "no advisory credits found"}},
	}
	rep.Upgrade()
	if rep.Warnings[0].Kind != KindGap {
		t.Errorf("a kind the collector set was overwritten with %q", rep.Warnings[0].Kind)
	}
}

func TestUpgradeIsRepeatableAndStampsTheSchema(t *testing.T) {
	rep := Report{Warnings: []Warning{
		{Collector: "advisories", Message: "no advisory credits found"},
		// A kind already present in an old report is kept, whatever the wording.
		{Collector: "advisories", Kind: KindWithheld, Message: "no advisory credits found"},
	}}
	rep.Upgrade()
	first, _ := json.Marshal(rep)
	rep.Upgrade()
	second, _ := json.Marshal(rep)
	if string(first) != string(second) {
		t.Errorf("a second upgrade changed the report:\n%s\n%s", first, second)
	}
	if rep.Schema != SchemaVersion {
		t.Errorf("schema is %d after upgrading, want %d", rep.Schema, SchemaVersion)
	}
	if rep.Warnings[1].Kind != KindWithheld {
		t.Errorf("an existing kind was replaced with %q", rep.Warnings[1].Kind)
	}
	if rep.Plan != nil {
		t.Error("an upgrade invented a plan for a scan that never recorded one")
	}
}

func TestIsGapReadsAnUnknownKindAsAGap(t *testing.T) {
	for kind, want := range map[WarningKind]bool{
		KindGap: true, "": true, "something-newer": true,
		KindNote: false, KindWithheld: false,
	} {
		if got := (Warning{Kind: kind}).IsGap(); got != want {
			t.Errorf("kind %q: IsGap is %v, want %v", kind, got, want)
		}
	}
	rep := Report{}
	rep.AddWarning("repos", "capped")
	rep.AddNotice(KindNote, "orgs", "a floor")
	rep.AddNotice(KindWithheld, "runner", "kept out")
	if rep.Gaps() != 1 || len(rep.Warnings) != 3 {
		t.Errorf("Gaps is %d of %d warnings, want 1 of 3", rep.Gaps(), len(rep.Warnings))
	}
	if rep.Warnings[0].Kind != KindGap {
		t.Errorf("AddWarning wrote kind %q, want a gap stated outright", rep.Warnings[0].Kind)
	}
}

func TestFromNewerVersion(t *testing.T) {
	if (&Report{Schema: SchemaVersion}).FromNewerVersion() || (&Report{}).FromNewerVersion() {
		t.Error("a current or older report was called newer")
	}
	if !(&Report{Schema: SchemaVersion + 1}).FromNewerVersion() {
		t.Error("a report from a later schema was not recognised")
	}
}

func TestGroupedWarningsPutsGapsFirstAndDropsEmptyGroups(t *testing.T) {
	rep := Report{}
	rep.AddNotice(KindNote, "orgs", "a floor")
	rep.AddWarning("repos", "capped")
	rep.AddNotice(KindWithheld, "runner", "kept out")
	rep.AddWarning("commits", "sampled")
	// A report from before kinds existed, and a kind from after this version.
	rep.Warnings = append(rep.Warnings,
		Warning{Collector: "advisories", Message: "no advisory credits found for octocat"},
		Warning{Collector: "stars", Kind: "something-newer", Message: "unknown kind"},
	)

	groups := rep.GroupedWarnings()
	var got []string
	for _, g := range groups {
		for _, w := range g.Warnings {
			got = append(got, string(g.Kind)+":"+w.Collector)
		}
		if g.Title == "" || g.Meaning == "" {
			t.Errorf("group %q has no words to explain it", g.Kind)
		}
	}
	want := []string{"gap:repos", "gap:commits", "gap:stars", "withheld:runner", "note:orgs", "note:advisories"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}

	only := Report{}
	only.AddNotice(KindNote, "orgs", "a floor")
	if groups := only.GroupedWarnings(); len(groups) != 1 || groups[0].Kind != KindNote {
		t.Errorf("empty groups were not dropped: %+v", groups)
	}
	if groups := (&Report{}).GroupedWarnings(); len(groups) != 0 {
		t.Errorf("a report with no warnings has groups: %+v", groups)
	}
}
