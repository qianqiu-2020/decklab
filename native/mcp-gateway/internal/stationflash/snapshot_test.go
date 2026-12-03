package stationflash

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAttachmentLifecycle(t *testing.T) {
	hash := strings.Repeat("a", 64)
	differentHash := strings.Repeat("b", 64)
	priorID := strings.Repeat("1", 24)
	priorGeneration := strings.Repeat("2", 24)
	seen := Observation{Endpoint: "1.4", Fingerprint: hash}
	for _, example := range []struct {
		name  string
		prior []StoredTarget
		reuse bool
		oldID bool
	}{
		{"new", []StoredTarget{}, false, false},
		{"unchanged", []StoredTarget{{seen, priorID, priorGeneration, true}}, true, true},
		{"reattached", []StoredTarget{{seen, priorID, priorGeneration, false}}, false, true},
		{"replacement", []StoredTarget{{Observation{"1.4", differentHash}, priorID, priorGeneration, true}}, false, true},
	} {
		t.Run(example.name, func(t *testing.T) {
			raw, err := json.Marshal(Snapshot{Observed: []Observation{seen}, Stored: example.prior})
			if err != nil {
				t.Fatal(err)
			}
			response, err := Evaluate(raw)
			if err != nil {
				t.Fatal(err)
			}
			var plan struct{ Attachments []Attachment }
			if err := json.Unmarshal(response, &plan); err != nil || len(plan.Attachments) != 1 {
				t.Fatalf("invalid Snapshot plan: %s (%v)", response, err)
			}
			entry := plan.Attachments[0]
			if entry.Reuse != example.reuse || (entry.ID == priorID) != example.oldID ||
				(entry.Generation == priorGeneration) != example.reuse {
				t.Fatalf("unexpected decision: %+v", entry)
			}
			if !targetID.MatchString(entry.ID) || !targetID.MatchString(entry.Generation) {
				t.Fatalf("invalid Attachment identity: %+v", entry)
			}
		})
	}
}

func TestDuplicateSelectorReturnsNoPartialPlan(t *testing.T) {
	observed := Observation{Endpoint: "2.3.4", Fingerprint: strings.Repeat("3", 64)}
	input, err := json.Marshal(Snapshot{Observed: []Observation{observed, observed}, Stored: []StoredTarget{}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := Evaluate(input)
	if err != nil || string(plan) != `{"error":"duplicate-selector"}` {
		t.Fatalf("unexpected Snapshot reply: %s (%v)", plan, err)
	}
}
