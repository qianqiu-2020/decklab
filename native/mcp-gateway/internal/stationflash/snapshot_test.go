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
	seen := observation{Endpoint: "1.4", Fingerprint: hash}
	for _, example := range []struct {
		name  string
		prior []storedTarget
		reuse bool
		oldID bool
	}{
		{"new", []storedTarget{}, false, false},
		{"unchanged", []storedTarget{{seen, priorID, priorGeneration, true}}, true, true},
		{"reattached", []storedTarget{{seen, priorID, priorGeneration, false}}, false, true},
		{"replacement", []storedTarget{{observation{"1.4", differentHash}, priorID, priorGeneration, true}}, false, true},
	} {
		t.Run(example.name, func(t *testing.T) {
			raw, err := json.Marshal(snapshot{Observed: []observation{seen}, Stored: example.prior})
			if err != nil {
				t.Fatal(err)
			}
			response, err := Evaluate(raw)
			if err != nil {
				t.Fatal(err)
			}
			var plan struct{ Attachments []attachment }
			if err := json.Unmarshal(response, &plan); err != nil || len(plan.Attachments) != 1 {
				t.Fatalf("invalid snapshot plan: %s (%v)", response, err)
			}
			entry := plan.Attachments[0]
			if entry.Reuse != example.reuse || (entry.ID == priorID) != example.oldID ||
				(entry.Generation == priorGeneration) != example.reuse {
				t.Fatalf("unexpected decision: %+v", entry)
			}
			if !targetID.MatchString(entry.ID) || !targetID.MatchString(entry.Generation) {
				t.Fatalf("invalid attachment identity: %+v", entry)
			}
		})
	}
}

func TestDuplicateSelectorReturnsNoPartialPlan(t *testing.T) {
	observed := observation{Endpoint: "2.3.4", Fingerprint: strings.Repeat("3", 64)}
	input, err := json.Marshal(snapshot{Observed: []observation{observed, observed}, Stored: []storedTarget{}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := Evaluate(input)
	if err != nil || string(plan) != `{"error":"duplicate-selector"}` {
		t.Fatalf("unexpected snapshot reply: %s (%v)", plan, err)
	}
}
