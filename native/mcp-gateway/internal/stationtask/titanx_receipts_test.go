//go:build decklab_registry_slice

package stationtask

import (
	"fmt"
	"strings"
	"testing"
)

func TestTitanxReceiptReadbackOriginalBoardAndScript(t *testing.T) {
	conn, admission := boardJournalFixture(t)
	admission.Kind, admission.USBPort = serialBoardTask, ""
	id := claimBoardJournalTask(t, conn, admission)
	digest := strings.Repeat("a", 64)
	result := fmt.Sprintf(`{"serial_receipt":{"command":"file='/tmp/shell-cases/fixture.sh'\nsha256sum",
        "exit_code":0,"reservation_id":%q,"titanx":{"job_id":"job-1","command_id":"step-1",
        "case_code":"APT","round":2},"stdin_sha256":%q,"stdin_size":13,"script_preview":"fixture input"},
        "_task_outcome":"observed"}`, admission.Proof.ID, digest)
	if _, err := conn.ExecContext(t.Context(), "UPDATE tasks SET state='completed',created=100,result=? WHERE id=?", result, id); err != nil {
		t.Fatal(err)
	}
	req := titanxEvidenceRequest{Action: "receipts", Serial: admission.Serial, JobID: "job-1", CaseCode: "apt", Round: 2, Kind: serialBoardTask}
	reply, err := readTitanxEvidence(t.Context(), conn, req)
	if err != nil || reply.Receipts == nil || len(*reply.Receipts) != 1 || (*reply.Receipts)[0].ID != id {
		t.Fatalf("original receipt: %+v %v", reply, err)
	}
	for _, mismatch := range []titanxEvidenceRequest{
		{Action: "receipts", Serial: "another-board", JobID: "job-1", CaseCode: "APT", Round: 2, Kind: serialBoardTask},
		{Action: "receipts", Serial: admission.Serial, JobID: "job-1", CaseCode: "APT", Round: 1, Kind: serialBoardTask},
		{Action: "receipts", Serial: admission.Serial, JobID: "another-job", CaseCode: "APT", Round: 2, Kind: serialBoardTask},
		{Action: "receipts", Serial: admission.Serial, JobID: "job-1", CaseCode: "APT", Round: 2, Kind: serialBoardTask,
			Reservation: &titanxReservation{Lease: admission.Proof.ID, Actor: admission.Actor, Start: 99, End: 101}},
	} {
		reply, err := readTitanxEvidence(t.Context(), conn, mismatch)
		if err != nil || reply.Receipts == nil || len(*reply.Receipts) != 0 {
			t.Fatalf("mismatched receipt: %+v %v", reply, err)
		}
	}
	scriptReq := titanxEvidenceRequest{Action: "script", Serial: admission.Serial, ScriptPath: "/tmp/shell-cases/fixture.sh",
		Reservation: &titanxReservation{Actor: admission.Actor, Start: 99, End: 101}}
	reply, err = readTitanxEvidence(t.Context(), conn, scriptReq)
	if err != nil || len(reply.Script) != 4 {
		t.Fatalf("original script: %+v %v", reply, err)
	}
	scriptReq.Reservation.Actor = "another-actor"
	reply, err = readTitanxEvidence(t.Context(), conn, scriptReq)
	if err != nil || len(reply.Script) != 0 {
		t.Fatalf("mismatched script: %+v %v", reply, err)
	}
}
