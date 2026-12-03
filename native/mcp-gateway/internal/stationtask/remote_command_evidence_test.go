//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestRemoteBoardInputAndCaseStayBoundThroughDispatch(t *testing.T) {
	for _, kind := range []string{adbBoardTask, sshBoardTask} {
		t.Run(kind, func(t *testing.T) {
			conn, admission := boardJournalFixture(t)
			ctx := t.Context()
			size, round := int64(1), 2
			input := remoteBoardInput{ID: strings.Repeat("a", 24), Size: &size, SHA256: strings.Repeat("b", 64)}
			test := serialCaseContext{JobID: "job-1", CommandID: "step-1", CaseCode: "APT", Round: &round}
			admission.Kind, admission.Remote = kind, &remoteBoardAdmission{Input: &input, TitanX: &test}
			if _, err := conn.ExecContext(ctx, testArtifactSchema); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.ExecContext(ctx, `INSERT INTO transfer_artifacts
				(id,actor,serial,direction,name,size,received,sha256,state,created,updated)
				VALUES (?,?,?,'upload','titanx-case-command',1,1,?,'ready',100,100)`,
				input.ID, admission.Actor, "wrong-board", input.SHA256); err != nil {
				t.Fatal(err)
			}
			_, err := acceptBoard(ctx, conn, admission)
			checkDesktopFailure(t, err, 409)
			if _, err := conn.ExecContext(ctx, "UPDATE transfer_artifacts SET serial=?", admission.Serial); err != nil {
				t.Fatal(err)
			}
			id := claimBoardJournalTask(t, conn, admission)
			caseID := test
			receipt := func(state, digest, preview string, cleanup bool) json.RawMessage {
				t.Helper()
				evidence, err := json.Marshal(caseID)
				if err != nil {
					t.Fatal(err)
				}
				exitCode := "null"
				if state == "exited" {
					exitCode = "0"
				}
				return json.RawMessage(fmt.Sprintf(`{"cleanup_confirmed":%t,%q:{
					"command":"cat","state":%q,"usb_port":%q,"stdout":"","stderr":"",
					"exit_code":%s,"identity_channel":"adb","transport_id":"42",
					"serial_window":{"connection_id":%q,"start_off":1},"stdin_size":1,
					"stdin_sha256":%q,"stdin_role":"command","titanx":%s%s}}`,
					cleanup, boardReceiptKey(kind), state, admission.USBPort, exitCode, admission.ConnectionID,
					digest, evidence, preview))
			}
			call := func(event, outcome string, result json.RawMessage, want int) {
				t.Helper()
				req := boardTransition{desktopTransition: desktopTransition{TaskID: id, Event: event, Outcome: outcome, Result: result}}
				if event == "issue" {
					req.Proof = admission.Proof
				}
				changed, err := changeBoard(ctx, conn, req)
				if want != 200 {
					checkDesktopFailure(t, err, want)
				} else if err != nil || !changed {
					t.Fatalf("%s: changed=%v error=%v", event, changed, err)
				}
			}
			preview := `,"script_preview":"a"`
			call("update", "", receipt("checking", input.SHA256, "", false), 200)
			call("issue", "", receipt("running", input.SHA256, preview, false), 409)
			if _, err := conn.ExecContext(ctx, "UPDATE transfer_artifacts SET state='claimed',task_id=?", id); err != nil {
				t.Fatal(err)
			}
			call("issue", "", receipt("running", strings.Repeat("c", 64), preview, false), 409)
			caseID.JobID = "wrong-job"
			call("issue", "", receipt("running", input.SHA256, preview, false), 409)
			caseID = test
			call("issue", "", receipt("running", input.SHA256, "", false), 409)
			call("issue", "", receipt("running", input.SHA256, preview, false), 200)
			call("issue", "", receipt("running", input.SHA256, preview, false), 409)
			call("update", "observed", receipt("exited", input.SHA256, `,"script_preview":"b"`, true), 409)
			exited := receipt("exited", input.SHA256, preview, true)
			call("update", "observed", exited, 200)
			call("complete", "", exited, 200)
			replay, err := acceptBoard(ctx, conn, admission)
			if err != nil || !replay.Replayed || replay.TaskID != id {
				t.Fatalf("original request was not replayed: %+v %v", replay, err)
			}
			receipts, err := readTitanxEvidence(ctx, conn, titanxEvidenceRequest{
				Action: "receipts", Serial: admission.Serial, JobID: test.JobID, CaseCode: test.CaseCode, Round: round, Kind: kind,
			})
			if err != nil || receipts.Receipts == nil || len(*receipts.Receipts) != 1 || (*receipts.Receipts)[0].ID != id {
				t.Fatalf("original receipt is missing: %+v %v", receipts, err)
			}
		})
	}
}
