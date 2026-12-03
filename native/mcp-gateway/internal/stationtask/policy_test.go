package stationtask

import (
	"encoding/json"
	"testing"
)

func TestTaskTransitionsAndResourceHolds(t *testing.T) {
	confirmed, unconfirmed := true, false
	tests := []struct {
		name string
		in   request
		want decision
	}{
		{"generic adapter begins issued", request{Event: "begin", State: "queued", Outcome: "not-issued"},
			decision{State: "running", Outcome: "issued", Hold: "keep"}},
		{"physical adapter records its own issuance", request{Event: "begin", State: "queued", Outcome: "not-issued", TracksOutcome: true},
			decision{State: "running", Outcome: "not-issued", Hold: "keep"}},
		{"completed is not verified", request{Event: "complete", State: "running", Outcome: "issued"},
			decision{State: "completed", Outcome: "acknowledged", Hold: "keep"}},
		{"completed keeps its stronger outcome", request{Event: "complete", State: "running", Outcome: "observed"},
			decision{State: "completed", Outcome: "observed", Hold: "keep"}},
		{"cancel before adapter", request{Event: "fail", State: "running", Outcome: "issued", Cancelled: true},
			decision{State: "cancelled", Outcome: "not-issued", Hold: "keep"}},
		{"failure after adapter may be partial", request{Event: "fail", State: "running", Outcome: "issued", Entered: true},
			decision{State: "failed", Outcome: "unknown", Hold: "keep"}},
		{"restart retains old confirmed ADB result", request{Event: "restart", Kind: "adb-command", State: "running", Outcome: "observed", CleanupConfirmed: &confirmed},
			decision{State: "interrupted", Outcome: "observed", Hold: "release"}},
		{"restart retains original unissued SSH", request{Event: "restart", Kind: "ssh-command", State: "queued", Outcome: "not-issued"},
			decision{State: "interrupted", Outcome: "not-issued", Hold: "release"}},
		{"restart restores uncertain serial hold", request{Event: "restart", Kind: "serial-command", State: "running", Outcome: "issued", CleanupConfirmed: &unconfirmed},
			decision{State: "interrupted", Outcome: "unknown", Hold: "restore"}},
		{"restart retains a flash hold", request{Event: "restart", Kind: "flash", State: "running", Outcome: "issued", CleanupConfirmed: &confirmed},
			decision{State: "interrupted", Outcome: "unknown", Hold: "keep"}},
		{"never entered releases only its own hold", request{Event: "cleanup", Kind: "flash", State: "cancelled", Outcome: "not-issued"},
			decision{Outcome: "not-issued", Hold: "release"}},
		{"unknown adapter outcome leaves recovery to its adapter", request{Event: "cleanup", Kind: "adb-command", State: "failed", Outcome: "unknown", Entered: true},
			decision{Outcome: "unknown", Hold: "keep"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload, err := json.Marshal(test.in)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := Evaluate(payload)
			if err != nil {
				t.Fatal(err)
			}
			var got decision
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestTaskDecisionRejectsTerminalAndUnknownUpdates(t *testing.T) {
	for _, payload := range []string{`{"event":"complete","state":"interrupted"}`, `{"event":"replay"}`} {
		if _, err := Evaluate(json.RawMessage(payload)); err == nil {
			t.Fatalf("accepted %s", payload)
		}
	}
}
