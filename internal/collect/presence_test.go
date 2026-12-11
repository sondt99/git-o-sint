package collect

import (
	"reflect"
	"testing"

	"github.com/sondt99/gosint/internal/model"
)

func TestMergePresenceKeepsOneAccountOnItsStrongestBasis(t *testing.T) {
	task := NewTask(nil, "target", DefaultOptions())
	// Found first by name alone, then confirmed by a proof.
	task.AddPresence(model.Presence{Platform: "gitlab", Handle: "Target", URL: "https://gitlab.com/Target", Name: "A Name", Basis: model.BasisSameName})
	task.AddPresence(model.Presence{Platform: "gitlab", Handle: "target", Basis: model.BasisProof, Via: "keybase"})
	got := task.SnapshotPresence()
	if len(got) != 1 {
		t.Fatalf("%d rows for one account: %+v", len(got), got)
	}
	p := got[0]
	if p.Basis != model.BasisProof || p.Via != "keybase" {
		t.Errorf("kept on %q via %q, want the proof", p.Basis, p.Via)
	}
	// What only the weaker entry knew is carried over.
	if p.URL != "https://gitlab.com/Target" || p.Name != "A Name" {
		t.Errorf("the address and name of the weaker entry were lost: %+v", p)
	}

	// The stronger one first: a later weaker sighting must not demote it.
	task.AddPresence(model.Presence{Platform: "GitLab", Handle: "TARGET", Basis: model.BasisSameName, Detail: "seen again"})
	got = task.SnapshotPresence()
	if len(got) != 1 || got[0].Basis != model.BasisProof || got[0].Detail != "seen again" {
		t.Errorf("after a weaker sighting: %+v", got)
	}
}

func TestMergePresenceOrdersByStrengthAndDropsEmptyRows(t *testing.T) {
	task := NewTask(nil, "target", DefaultOptions())
	task.AddPresence(
		model.Presence{Platform: "docker", Handle: "target", Basis: model.BasisSameName},
		model.Presence{Platform: "website", URL: "https://example.com/", Basis: model.BasisDeclared},
		model.Presence{Platform: "website", URL: "https://example.com", Basis: model.BasisDeclared}, // the same page
		model.Presence{Platform: "", Handle: "nobody", Basis: model.BasisProof},
		model.Presence{Platform: "npm", Basis: model.BasisPackages}, // neither handle nor address
		model.Presence{Platform: "npm", Handle: "target", Basis: model.BasisPackages},
		model.Presence{Platform: "crates.io", Handle: "target", Basis: model.BasisLogin},
		model.Presence{Platform: "keybase", Handle: "target", Basis: model.BasisProof},
		model.Presence{Platform: "somewhere", Handle: "target", Basis: "a basis nobody defined"},
	)
	var order []string
	for _, p := range task.SnapshotPresence() {
		order = append(order, p.Platform)
	}
	want := []string{"keybase", "crates.io", "website", "npm", "docker", "somewhere"}
	if !reflect.DeepEqual(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
}

func TestOutsideOffRecordsWhatWasLeftUndone(t *testing.T) {
	opts := DefaultOptions()
	if !opts.External {
		t.Fatal("a default scan does not ask outside services")
	}
	task := NewTask(nil, "target", opts)
	if task.outsideOff("packages", "what the account publishes") {
		t.Fatal("outside services are refused in a default scan")
	}
	opts.External = false
	task = NewTask(nil, "target", opts)
	if !task.outsideOff("packages", "what the account publishes") {
		t.Fatal("outside services are asked in a scan told not to")
	}
	if !hasWithheld(task.Report(), "packages", "what the account publishes was not looked up") {
		t.Errorf("leaving it out is not recorded: %+v", task.Report().Warnings)
	}
	// Turning it off is the caller's choice and survives the anonymous plan.
	if opts.Anonymous().External {
		t.Error("the anonymous plan turned outside services back on")
	}
	if !DefaultOptions().Anonymous().External {
		t.Error("the anonymous plan turned outside services off")
	}
}
