package stationtask

import "testing"

func TestTaskCancellationTiming(t *testing.T) {
	at := 102.0
	for _, tc := range []struct {
		state              string
		elapsed            int64
		pending, effective bool
	}{
		{"queued", 10, true, false},
		{"running", 10, true, false},
		{"cancelled", 4, false, true},
		{"failed", 4, false, false},
		{"completed", 4, false, false},
	} {
		t.Run(tc.state, func(t *testing.T) {
			receipt := TaskReceipt{State: tc.state, Created: 100, Updated: 104, CancelRequested: true, CancelRequestedAt: &at}
			receipt.setTiming(110)
			if receipt.ElapsedSeconds != tc.elapsed || receipt.CancelEffective != tc.effective || (receipt.CancelHint != "") != tc.pending ||
				(receipt.CancelWaitSeconds != nil) != tc.pending || tc.pending && *receipt.CancelWaitSeconds != 8 {
				t.Fatalf("unexpected timing: %+v", receipt)
			}
		})
	}
	legacy := TaskReceipt{State: "running", Created: 100, Updated: 104, CancelRequested: true}
	legacy.setTiming(110)
	if legacy.CancelRequestedAt != nil || legacy.CancelWaitSeconds != nil || legacy.CancelHint == "" {
		t.Fatalf("legacy request: %+v", legacy)
	}
}
