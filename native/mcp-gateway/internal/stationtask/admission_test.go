package stationtask

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func TestAdmissionChecksReplayBeforeCapacityAndShutdown(t *testing.T) {
	id := strings.Repeat("1", 24)
	digest := strings.Repeat("a", 64)
	candidate := admissionSnapshot{Active: 4, Limit: 4, Closing: true, ExistingID: id,
		ExistingDigest: digest, SubmittedDigest: digest}
	got, err := admit(candidate)
	if err != nil || got != (admission{Action: "replay", TaskID: id}) {
		t.Fatalf("known request at capacity = %+v, %v", got, err)
	}
	candidate.SubmittedDigest = strings.Repeat("b", 64)
	got, err = admit(candidate)
	if err != nil || got != (admission{Action: "conflict"}) {
		t.Fatalf("changed known request = %+v, %v", got, err)
	}
	candidate.ExistingID = ""
	got, err = admit(candidate)
	if err != nil || got != (admission{Action: "stopping"}) {
		t.Fatalf("new request while closing = %+v, %v", got, err)
	}
	candidate.Closing = false
	got, err = admit(candidate)
	if err != nil || got != (admission{Action: "busy"}) {
		t.Fatalf("new request at capacity = %+v, %v", got, err)
	}
}

func TestAdmissionAllocatesJournalCompatibleIDs(t *testing.T) {
	format := regexp.MustCompile(`^[0-9a-f]{24}$`)
	ids := make(map[string]bool)
	for range 8 {
		raw, err := Evaluate(json.RawMessage(`{"event":"admit","admission":{"active":0,"limit":4}}`))
		if err != nil {
			t.Fatal(err)
		}
		var accepted admission
		if err := json.Unmarshal(raw, &accepted); err != nil || accepted.Action != "create" || !format.MatchString(accepted.TaskID) {
			t.Fatalf("invalid accepted task = %+v, %v", accepted, err)
		}
		if ids[accepted.TaskID] {
			t.Fatalf("duplicate allocated task ID %s", accepted.TaskID)
		}
		ids[accepted.TaskID] = true
	}
}
