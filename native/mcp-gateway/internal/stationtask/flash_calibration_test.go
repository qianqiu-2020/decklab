//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestFlashCalibrationRestartPreservesOriginalMeasurementEvidence(t *testing.T) {
	for _, scenario := range []struct {
		name, outcome, write         string
		issue, measure, writeEnabled bool
		wantHolds                    int
	}{
		{name: "reserved", outcome: "not-issued", write: "not-started"},
		{name: "write option before measurement", outcome: "unknown", write: "not-started", issue: true, writeEnabled: true, wantHolds: 3},
		{name: "read-only measurement", outcome: "unknown", write: "not-started", issue: true, measure: true, wantHolds: 3},
		{name: "write measurement", outcome: "unknown", write: "partial-or-unknown", issue: true, measure: true, writeEnabled: true, wantHolds: 3},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := t.Context()
			db, req := flashStreamFixture(t)
			req.RequestID = "restart-calibration-fixture"
			req.Details = json.RawMessage(fmt.Sprintf(`{"system_storage":"nvme:0","measure_write":%t,"forget":false}`, scenario.writeEnabled))
			call := func(action string) flashPrepareReply {
				t.Helper()
				req.Action = action
				reply, err := flashPrepareJournal(ctx, db, req)
				if err != nil {
					t.Fatalf("%s: %v", action, err)
				}
				return reply
			}
			call("calibrate-accept")
			if scenario.issue {
				call("calibrate-issue")
			}
			if scenario.measure {
				req.Observation = json.RawMessage(fmt.Sprintf(`{"device":%s,"supported":true,"mode":"loader","profile":{"id":"auto-spacemit-gpt-v1","chip_family":"k3"},"identity":{"serialno":%q,"eeprom-serial":%q}}`, req.Selector, req.Serial, req.Serial))
				call("calibrate-measure")
			}
			if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
				t.Fatalf("restart did not recover calibration: %d %v", count, err)
			}
			assertReceipt := func(wantHolds int) {
				t.Helper()
				var state, outcome, write string
				var holds int
				if err := db.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),json_extract(result,'$.write_result'),
					(SELECT count(*) FROM flash_resource_holds WHERE task_id=? AND state='recovery') FROM tasks WHERE id=?`, req.TaskID, req.TaskID).
					Scan(&state, &outcome, &write, &holds); err != nil || state != "interrupted" || outcome != scenario.outcome || write != scenario.write || holds != wantHolds {
					t.Fatalf("incorrect restarted calibration: %q %q %q %d %v", state, outcome, write, holds, err)
				}
			}
			assertReceipt(scenario.wantHolds)
			if reply := call("calibrate-match"); reply.TaskID == nil || *reply.TaskID != req.TaskID {
				t.Fatalf("original request lost after restart: %+v", reply)
			}
			if scenario.wantHolds == 0 {
				return
			}
			other := req
			other.Action, other.TaskID, other.RequestID = "calibrate-accept", strings.Repeat("f", 24), "other-calibration-fixture"
			_, err := flashPrepareJournal(ctx, db, other)
			checkDesktopFailure(t, err, 423)
			req.Attempt, req.Stopped, req.Reason = req.TaskID, true, "confirmed original USB helper stopped"
			call("calibrate-recover")
			assertReceipt(0)
		})
	}
}
