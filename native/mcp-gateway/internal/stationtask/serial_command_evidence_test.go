//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestSerialWaitEvidenceIsOptionalAndNeverAnExit(t *testing.T) {
	const base = `{"command":"true","reservation_id":"0123456789abcdef0123456789abcdef","started_at":100,
		"serial_window":{"connection_id":"fixture","start_off":22},`
	for _, tc := range []struct {
		evidence string
		valid    bool
	}{
		{`"state":"unconfirmed","finished_at":101`, true},
		{`"state":"unconfirmed","finished_at":101,"wait_rx_bytes":0`, true},
		{`"state":"unconfirmed","finished_at":101,"wait_rx_bytes":12`, true},
		{`"state":"unconfirmed","finished_at":101,"wait_rx_bytes":-1`, false},
		{`"state":"unconfirmed","finished_at":101,"wait_rx_bytes":0,"exit_code":0`, false},
		{`"state":"running","wait_rx_bytes":0`, false},
		{`"state":"exited","finished_at":101,"end_off":30,"exit_code":0,"stdout_truncated_bytes":0,"wait_rx_bytes":0`, false},
	} {
		if _, _, ok := parseSerialBoardReceipt(json.RawMessage(base + tc.evidence + "}")); ok != tc.valid {
			t.Fatal(tc.evidence)
		}
	}
}

func TestSerialCommandFencesOtherWritersAndRecoversOriginalHold(t *testing.T) {
	for _, terminal := range []string{"completed", "failed", "interrupted"} {
		t.Run(terminal, func(t *testing.T) {
			conn, admission := boardJournalFixture(t)
			admission.Kind, admission.USBPort = serialBoardTask, ""
			id := claimBoardJournalTask(t, conn, admission)
			expectedScope := "board:" + admission.Serial
			receipt := func(state, evidence string) json.RawMessage {
				return json.RawMessage(fmt.Sprintf(`{"serial_receipt":{"state":%q,"command":"printf fixture",
					"reservation_id":%q,"stdout":"","exit_code":null,"started_at":100,
					"serial_window":{"connection_id":%q,"start_off":22}%s},"cleanup_confirmed":false}`, state,
					admission.Proof.ID, admission.ConnectionID, evidence))
			}
			call := func(event, outcome string, result json.RawMessage) {
				t.Helper()
				request := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: event,
					Outcome: outcome, Result: result, Entered: event == "fail"}}
				if event == "issue" {
					request.Proof = admission.Proof
				}
				if changed, err := changeBoard(t.Context(), conn, request); err != nil || !changed {
					t.Fatalf("%s on %s: changed=%v, error=%v", event, terminal, changed, err)
				}
			}
			access := boardLeaseRequest{Action: "serial-access", Actor: "service", Serial: admission.Serial}
			_, err := mutateBoardLease(t.Context(), conn, access)
			checkDesktopFailure(t, err, 423)
			access.TaskID = strings.Repeat("d", 24)
			_, err = mutateBoardLease(t.Context(), conn, access)
			checkDesktopFailure(t, err, 423)
			access.TaskID = id
			if _, err := mutateBoardLease(t.Context(), conn, access); err != nil {
				t.Fatalf("task lost its own active board: %v", err)
			}

			call("issue", "", receipt("running", ""))
			switch terminal {
			case "completed":
				exited := json.RawMessage(fmt.Sprintf(`{"serial_receipt":{"state":"exited","command":"printf fixture",
					"reservation_id":%q,"stdout":"fixture","exit_code":7,"started_at":100,"finished_at":101,
					"serial_window":{"connection_id":%q,"start_off":22},"end_off":93,"stdout_truncated_bytes":0},
					"cleanup_confirmed":true}`, admission.Proof.ID, admission.ConnectionID))
				call("update", "observed", exited)
				call("complete", "", exited)
			case "failed":
				call("retain", "", receipt("unconfirmed", `,"finished_at":101`))
				_, err := mutateBoardLease(t.Context(), conn, access)
				checkDesktopFailure(t, err, 423)
				call("fail", "", nil)
			case "interrupted":
				if count, err := RecoverBoard(t.Context(), conn); err != nil || count != 1 {
					t.Fatalf("restart: %d %v", count, err)
				}
			}

			var state, outcome string
			var updated float64
			if err := conn.QueryRowContext(t.Context(), `SELECT state,json_extract(result,'$._task_outcome'),updated
				FROM tasks WHERE id=?`, id).Scan(&state, &outcome, &updated); err != nil || state != terminal {
				t.Fatalf("state=%s wanted=%s, error=%v", state, terminal, err)
			}
			if terminal == "completed" {
				if outcome != "observed" {
					t.Fatalf("completion lost its outcome: %s", outcome)
				}
			} else {
				if outcome != "unknown" {
					t.Fatalf("unconfirmed task completed as %s", outcome)
				}
				var resource, state string
				if err := conn.QueryRowContext(t.Context(), "SELECT resource,state FROM flash_resource_holds WHERE task_id=?",
					id).Scan(&resource, &state); err != nil || resource != expectedScope || state != "recovery" {
					t.Fatalf("pending recovery of %s: %s %s %v", expectedScope, resource, state, err)
				}
				_, err := mutateBoardLease(t.Context(), conn, access)
				checkDesktopFailure(t, err, 423)
				req := manualRecoveryRequest{TaskID: id, Actor: "web", ExpectedUpdated: &updated,
					Stopped: true, Reason: "fixture physically confirmed stopped"}
				if changed, err := recoverSupportedOperation(t.Context(), conn, req, false, true); err != nil || !changed {
					t.Fatalf("operator could not confirm the exact task revision: %v %v", changed, err)
				}
			}
			access.TaskID = ""
			if _, err := mutateBoardLease(t.Context(), conn, access); err != nil {
				t.Fatalf("board remained blocked after cleanup: %v", err)
			}
		})
	}
}

func TestSerialStagedInputMustBelongToOriginalTask(t *testing.T) {
	conn, admission := boardJournalFixture(t)
	admission.Kind, admission.USBPort = serialBoardTask, ""
	id := claimBoardJournalTask(t, conn, admission)
	if _, err := conn.ExecContext(t.Context(), testArtifactSchema); err != nil {
		t.Fatal(err)
	}
	artifact := strings.Repeat("a", 24)
	digest := strings.Repeat("b", 64)
	if _, err := conn.ExecContext(t.Context(), `INSERT INTO transfer_artifacts
		(id,actor,serial,direction,name,size,received,sha256,state,created,updated)
		VALUES (?,?,?,'upload','fixture',1,1,?,'ready',100,100)`,
		artifact, admission.Actor, admission.Serial, digest); err != nil {
		t.Fatal(err)
	}
	receipt := func(state, sha, times string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"cleanup_confirmed":false,"serial_receipt":{"command":"cat",
			"state":%q,"stdout":"","exit_code":null,"reservation_id":%q,"stdin_size":1,
			"stdin_sha256":%q,"stdin_path":"/tmp/.decklab-stdin-123456789012345678901234",
			"serial_window":{"connection_id":%q,"start_off":1}%s}}`,
			state, admission.Proof.ID, sha, admission.ConnectionID, times))
	}
	stage := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "stage-input",
		Result: receipt("staging-input", strings.Repeat("d", 64), "")}, Proof: admission.Proof, ArtifactID: artifact}
	_, err := changeBoard(t.Context(), conn, stage)
	checkDesktopFailure(t, err, 409)
	stage.Result = receipt("staging-input", digest, "")
	if changed, err := changeBoard(t.Context(), conn, stage); err != nil || !changed {
		t.Fatalf("stage: %v %v", changed, err)
	}
	issue := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: "issue",
		Result: receipt("running", digest, `,"started_at":100`)}, Proof: admission.Proof}
	_, err = changeBoard(t.Context(), conn, issue)
	checkDesktopFailure(t, err, 409)
	if count, err := RecoverBoard(t.Context(), conn); err != nil || count != 1 {
		t.Fatalf("restart: %d %v", count, err)
	}
	var outcome, held, issued string
	err = conn.QueryRowContext(t.Context(), `SELECT json_extract(t.result,'$._task_outcome'), h.state,
		coalesce(json_extract(d.document,'$.board_dispatch_issued'),'false')
		FROM tasks t JOIN flash_details d ON d.task_id=t.id JOIN flash_resource_holds h ON h.task_id=t.id
		WHERE t.id=?`, id).Scan(&outcome, &held, &issued)
	if err != nil || outcome != "unknown" || held != "recovery" || issued != "false" {
		t.Fatalf("staging interruption: %s %s %s %v", outcome, held, issued, err)
	}
}
