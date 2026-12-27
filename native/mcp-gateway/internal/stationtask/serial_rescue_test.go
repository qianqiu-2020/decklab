//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestSerialRescueMacCallout(t *testing.T) {
	binding := serialRescueAttachment{
		uartIdentifyAttachment: uartIdentifyAttachment{Path: "cu.usbserial-A", Device: "/dev/cu.usbserial-A"},
		USBPort:                "3-4.2", TTYIdentity: "1:2:bc:0", USBIdentity: "3:4:12",
	}
	if !binding.valid() {
		t.Fatal("valid USB serial callout was rejected")
	}
	for _, invalid := range []string{"/dev/tty.usbserial-A", "/dev/cu.debug-console", "/dev/cu.Bluetooth-Incoming-Port", "/dev/cu.foo/bar", "/dev/cu.wlan-debug"} {
		binding.Device = invalid
		if binding.valid() {
			t.Errorf("accepted %q as a USB serial callout", invalid)
		}
	}
}

func TestSerialRescuePersistedScopeAndRecovery(t *testing.T) {
	for _, test := range []struct {
		name, status, wantState, wantOutcome  string
		pending, issue, interrupted, unlocked bool
	}{
		{"known acknowledged", "rebound", "completed", "acknowledged", false, true, false, false},
		{"pending refused after intent", "not-issued", "failed", "not-issued", true, true, false, false},
		{"known ambiguous", "unknown", "failed", "unknown", false, true, false, false},
		{"pending interrupted after issue", "", "interrupted", "unknown", true, true, true, false},
		{"pending interrupted before issue", "", "interrupted", "not-issued", true, false, true, false},
		{"known setup refusal before issue", "not-issued", "failed", "not-issued", false, false, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			conn, admission := boardJournalFixture(t)
			admission.Kind, admission.USBPort = serialRescueKind, ""
			admission.ConnectionID = strings.Repeat("a", 24)
			if test.pending {
				admission.Serial, admission.Proof = "", nil
			} else if _, err := conn.ExecContext(ctx, "UPDATE connection_identities SET connection_id=?", admission.ConnectionID); err != nil {
				t.Fatal(err)
			}
			admission.SerialRescue = &serialRescueAttachment{
				uartIdentifyAttachment: uartIdentifyAttachment{Path: "pci-usb-fixture", Device: "/dev/ttyUSB0"},
				USBPort:                "3-4.2", TTYIdentity: "1:2:bc:0", USBIdentity: "3:4:12",
			}
			invalid := admission
			invalid.Actor = "shared-agent/fixture"
			_, err := acceptBoard(ctx, conn, invalid)
			checkDesktopFailure(t, err, 403)
			invalid = admission
			invalid.Identify = &admission.SerialRescue.uartIdentifyAttachment
			_, err = acceptBoard(ctx, conn, invalid)
			checkDesktopFailure(t, err, 400)
			if !test.pending {
				invalid = admission
				invalid.Proof = nil
				_, err = acceptBoard(ctx, conn, invalid)
				checkDesktopFailure(t, err, 423)
			}
			if test.unlocked {
				if _, err := conn.ExecContext(ctx, "DELETE FROM board_input_owners"); err != nil {
					t.Fatal(err)
				}
				admission.Proof = nil
			}
			taskID := claimBoardJournalTask(t, conn, admission)
			paths, err := readBoardDirectory(ctx, conn, boardDirectoryRequest{Action: "serial-rescue-blocked"})
			if err != nil || paths.Paths == nil || !slices.Equal(*paths.Paths, []string{admission.SerialRescue.Path}) {
				t.Fatalf("blocked paths: %+v, %v", paths, err)
			}

			retry := admission
			copyTarget := *retry.SerialRescue
			copyTarget.USBIdentity = "3:5:12"
			retry.SerialRescue = &copyTarget
			_, err = acceptBoard(ctx, conn, retry)
			checkDesktopFailure(t, err, 409)
			retry.SerialRescue, retry.ConnectionID = admission.SerialRescue, strings.Repeat("b", 24)
			_, err = acceptBoard(ctx, conn, retry)
			checkDesktopFailure(t, err, 409)
			check, err := acceptBoard(ctx, conn, admission)
			if err != nil || !check.Replayed || check.TaskID != taskID {
				t.Fatalf("expected original rescue request: %+v %v", check, err)
			}
			match := boardRequestMatch{Actor: admission.Actor, RequestID: admission.RequestID, InputDigest: admission.InputDigest, Kind: serialRescueKind}
			if prior, err := matchBoardRequest(ctx, conn, match); err != nil || prior == nil || *prior != taskID {
				t.Fatalf("typed request match: %+v %v", prior, err)
			}
			match.Kind = ""
			_, err = matchBoardRequest(ctx, conn, match)
			checkDesktopFailure(t, err, 409)

			access := boardLeaseRequest{Action: "serial-access", Actor: "service", Serial: admission.Serial,
				ConnectionID: admission.ConnectionID, UARTPath: admission.SerialRescue.Path}
			_, err = mutateBoardLease(ctx, conn, access)
			checkDesktopFailure(t, err, 423)
			access.TaskID = taskID
			if _, err := mutateBoardLease(ctx, conn, access); err != nil {
				t.Fatalf("rescue task cannot use its UART hold: %v", err)
			}
			access.UARTPath = "another-uart"
			_, err = mutateBoardLease(ctx, conn, access)
			checkDesktopFailure(t, err, 423)
			access.UARTPath = admission.SerialRescue.Path
			access.ConnectionID = strings.Repeat("b", 24)
			_, err = mutateBoardLease(ctx, conn, access)
			checkDesktopFailure(t, err, 423)

			transition := boardTransition{desktopTransition: desktopTransition{TaskID: taskID, Event: "issue"},
				SerialRescue: true, Proof: admission.Proof}
			if test.issue {
				mixed := transition
				mixed.Identify = true
				_, err = changeBoard(ctx, conn, mixed)
				checkDesktopFailure(t, err, 400)
				if changed, err := changeBoard(ctx, conn, transition); err != nil || !changed {
					t.Fatalf("issue: changed=%v err=%v", changed, err)
				}
				_, err = changeBoard(ctx, conn, transition)
				checkDesktopFailure(t, err, 409)
				if admission.Serial != "" {
					var count int
					err := conn.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE serial=? AND action='rescue' AND detail=?",
						admission.Serial, taskID).Scan(&count)
					if err != nil || count != 1 {
						t.Fatalf("expected one original rescue audit: %d %v", count, err)
					}
				}
			}
			if test.interrupted {
				if count, err := RecoverBoard(ctx, conn); err != nil || count != 1 {
					t.Fatalf("recover after restart: %v %v", count, err)
				}
			} else {
				transition.Event, transition.Proof = "complete", nil
				var report = struct {
					OK        bool   `json:"ok"`
					Recovered bool   `json:"recovered"`
					Mode      string `json:"mode"`
					Status    string `json:"status"`
				}{test.status == "rebound", false, "rebind", test.status}
				transition.Result, err = json.Marshal(report)
				if err != nil {
					t.Fatal(err)
				}
				if changed, err := changeBoard(ctx, conn, transition); err != nil || !changed {
					t.Fatalf("complete: changed=%v err=%v", changed, err)
				}
			}
			var state, outcome, status string
			var updated float64
			var clean bool
			err = conn.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),
				json_extract(result,'$.status'),json_extract(result,'$.cleanup_confirmed'),updated FROM tasks WHERE id=?`, taskID).
				Scan(&state, &outcome, &status, &clean, &updated)
			wantStatus := test.status
			if test.interrupted {
				wantStatus = test.wantOutcome
			}
			if err != nil || state != test.wantState || outcome != test.wantOutcome || status != wantStatus || clean != (outcome != "unknown") {
				t.Fatalf("stored state=%s outcome=%s status=%s clean=%v %v", state, outcome, status, clean, err)
			}
			if outcome == "unknown" {
				validateSerialRescueRecovery(t, conn, taskID, admission, access, updated)
			}
			paths, err = readBoardDirectory(ctx, conn, boardDirectoryRequest{Action: "serial-rescue-blocked"})
			if err != nil || paths.Paths == nil || len(*paths.Paths) != 0 {
				t.Fatalf("still blocked after stop proof: %+v, %v", paths, err)
			}
		})
	}
}

func validateSerialRescueRecovery(t *testing.T, conn *sql.Conn, id string, req boardAdmission,
	access boardLeaseRequest, updated float64) {
	t.Helper()
	ctx := t.Context()
	_, err := mutateBoardLease(ctx, conn, access)
	checkDesktopFailure(t, err, 423)
	// The durable hold is still authoritative at the physical path when
	// an older rescue task loses its dispatch details.
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM flash_details WHERE task_id=?", id); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	err = checkPendingSlotUART(ctx, tx, strings.Repeat("c", 24), "", req.SerialRescue.Path)
	if rollbackErr := tx.Rollback(); rollbackErr != nil {
		t.Fatal(rollbackErr)
	}
	checkDesktopFailure(t, err, 423)
	paths, err := readBoardDirectory(ctx, conn, boardDirectoryRequest{Action: "serial-rescue-blocked"})
	if err != nil || paths.Paths == nil || !slices.Equal(*paths.Paths, []string{req.SerialRescue.Path}) {
		t.Fatalf("retained blocked paths: %+v, %v", paths, err)
	}
	manual := manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &updated, Stopped: true, Reason: "原操作已停止"}
	changed, err := recoverSupportedOperation(ctx, conn, manual, false, true)
	if err != nil || !changed {
		t.Fatalf("manual recovery: changed=%v err=%v", changed, err)
	}
	changed, err = recoverSupportedOperation(ctx, conn, manual, false, true)
	if err != nil || changed {
		t.Fatalf("manual recovery replay: changed=%v err=%v", changed, err)
	}
	var audit string
	if err := conn.QueryRowContext(ctx, "SELECT json_extract(result,'$.recovery_confirmation.reason') FROM tasks WHERE id=?",
		id).Scan(&audit); err != nil || audit != manual.Reason {
		t.Fatalf("original recovery audit missing: %q %v", audit, err)
	}
}
