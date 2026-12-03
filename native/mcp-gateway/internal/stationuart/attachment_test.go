package stationuart

import (
	"reflect"
	"testing"
)

func TestReconcileAttachmentsSeparatesEndpointChurnFromSamePortRestart(t *testing.T) {
	fingerprint := [3]uint64{1, 2, 3}
	changed := [3]uint64{1, 4, 3}
	old := &AttachmentEndpoint{Device: "COM3", Identity: &fingerprint}
	ports := []AttachmentObservation{
		{Key: "removed", Existing: old},
		{Key: "unchanged", Existing: old, Found: old},
		{Key: "stopped", Existing: old, Found: old, Stopped: true},
		{Key: "renumbered", Existing: old, Found: &AttachmentEndpoint{Device: "COM9", Identity: &fingerprint}},
		{Key: "different device", Existing: old, Found: &AttachmentEndpoint{Device: "COM3", Identity: &changed}},
		{Key: "new", Found: old},
	}
	want := []AttachmentDecision{{"removed", true, "none"}, {"unchanged", false, "reuse"},
		{"stopped", false, "replace"}, {"renumbered", true, "replace"}, {"different device", true, "replace"},
		{"new", false, "create"}}
	if got := reconcileAttachments(ports); !reflect.DeepEqual(got, want) {
		t.Fatalf("reconciliation = %v; want %v", got, want)
	}
}

func TestChooseAttachmentArchiveHonorsExplicitSwapAndClosedReaders(t *testing.T) {
	for _, test := range []struct {
		name    string
		records ArchiveEvidence
		want    string
	}{
		{"established", ArchiveEvidence{PreviousRecord: true, HandoffMatches: true, RegistryAvailable: true}, "previous"},
		{"conflict", ArchiveEvidence{PreviousRecord: true, PreviousConflict: true}, "unidentified"},
		{"different online connection", ArchiveEvidence{PreviousRecord: true, PreviousBusy: true}, "unidentified"},
		{"same runtime handoff", ArchiveEvidence{HandoffMatches: true, RegistryAvailable: true}, "handoff"},
		{"unknown handoff", ArchiveEvidence{HandoffMatches: false, RegistryAvailable: true}, "unidentified"},
		{"explicit swap", ArchiveEvidence{Armed: true, PreviousRecord: true, HandoffMatches: true, RegistryAvailable: true}, "unidentified"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := chooseAttachmentArchive(test.records); got != test.want {
				t.Fatalf("archive = %q; want %q", got, test.want)
			}
		})
	}
}
