package stationtask

import (
	"encoding/json"
	"testing"
)

func TestDurableQueuePlans(t *testing.T) {
	unchanged := queuePlan{"unchanged", "", "", "keep"}
	cancelled := queuePlan{"cancel", "cancelled", "not-issued", "release-active"}
	tests := []struct {
		name string
		row  queueSnapshot
		want queuePlan
	}{
		{"only queued work can be claimed", queueSnapshot{Operation: "claim", State: "queued", Outcome: "not-issued"},
			queuePlan{"start", "running", "issued", "keep"}},
		{"effect adapter proves its own issuance", queueSnapshot{Operation: "claim", State: "queued", Outcome: "not-issued", TracksOutcome: true},
			queuePlan{"start", "running", "not-issued", "keep"}},
		{"second claim is a no-op", queueSnapshot{Operation: "claim", State: "running", Outcome: "issued"}, unchanged},
		{"committed cancellation wins over a delayed runner", queueSnapshot{Operation: "claim", State: "queued", Outcome: "not-issued", CancelRequested: true}, cancelled},
		{"owner cancels queued task and releases only active hold", queueSnapshot{Operation: "cancel", State: "queued", Outcome: "not-issued", Actor: "agent-a", Requester: "agent-a"}, cancelled},
		{"running task gets a cooperative signal", queueSnapshot{Operation: "cancel", State: "running", Outcome: "not-issued", Requester: "web"},
			queuePlan{"signal", "", "", "keep"}},
		{"other actor cannot cancel", queueSnapshot{Operation: "cancel", State: "queued", Outcome: "not-issued", Actor: "agent-a", Requester: "agent-b"},
			queuePlan{"forbidden", "", "", "keep"}},
		{"terminal task remains unchanged", queueSnapshot{Operation: "cancel", State: "completed", Outcome: "observed", Requester: "web"}, unchanged},
		{"uncertain predecessor cannot release reservations", queueSnapshot{Operation: "claim", State: "queued", Outcome: "not-issued", CleanupUncertain: true, CancelRequested: true},
			queuePlan{"cancel", "cancelled", "unknown", "keep"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(request{Event: "queue", Queue: &tc.row})
			if err != nil {
				t.Fatal(err)
			}
			result, err := Evaluate(payload)
			if err != nil {
				t.Fatal(err)
			}
			var got queuePlan
			if err := json.Unmarshal(result, &got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestTaskDispatchRequiresAnUncancelledRunningRow(t *testing.T) {
	tests := []struct {
		row  issueSnapshot
		want string
	}{
		{issueSnapshot{State: "running"}, "issue"},
		{issueSnapshot{State: "running", CancelRequested: true}, "cancelled"},
		{issueSnapshot{State: "queued"}, "inactive"},
		{issueSnapshot{State: "interrupted"}, "inactive"},
		{issueSnapshot{State: "completed"}, "inactive"},
	}
	for _, test := range tests {
		if action := planIssue(test.row); action != test.want {
			t.Errorf("dispatch for %+v returned %q, want %q", test.row, action, test.want)
		}
	}
	if _, err := Evaluate(json.RawMessage(`{"event":"issue"}`)); err == nil {
		t.Fatal("missing dispatch snapshot was accepted")
	}
}

func TestDurableQueueRefusesUnresolvedDispatch(t *testing.T) {
	for _, outcome := range []string{"issued", "observed", "unknown"} {
		if _, err := planQueue(queueSnapshot{Operation: "claim", State: "queued", Outcome: outcome}); err == nil {
			t.Fatalf("claimed unresolved task with %s outcome", outcome)
		}
	}
}
