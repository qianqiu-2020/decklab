//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// insertUSBOnlyEEPROMTarget records one BootROM enumeration on the known port
// with the vendor and USB address an EEPROM read accepts.
func insertUSBOnlyEEPROMTarget(t *testing.T, conn *sql.Conn, id string, address int) (string, string) {
	t.Helper()
	selector := fmt.Sprintf(`{"port_path":[1,2,3],"usb_address":%d,"vendor_id":13852}`, address)
	if _, err := conn.ExecContext(t.Context(), `INSERT INTO flash_targets(id,serial,generation,document,seen,present)
		VALUES(?,NULL,?,json_object('device',json(?),'endpoint','1.2.3','mode','bootrom','supported',json('false')),?,1)`,
		id, strings.Repeat("3", 24), selector, desktopJournalTime()); err != nil {
		t.Fatal(err)
	}
	return selector, strings.Repeat("3", 24)
}

// usbOnlyReader admits the EEPROM child of a USB-only download after the
// BootROM candidate was discarded, like the collector worker does.
func usbOnlyReader(t *testing.T, conn *sql.Conn, parent controlDownloadRequest, targetID, generation, selector string) flashPrepareRequest {
	t.Helper()
	var client string
	if err := conn.QueryRowContext(t.Context(), "SELECT client_id FROM tasks WHERE id=?", parent.TaskID).Scan(&client); err != nil {
		t.Fatal(err)
	}
	return flashPrepareRequest{Action: "accept", Actor: "web", ClientID: client, TaskID: strings.Repeat("9", 24),
		ParentTaskID: parent.TaskID, RequestID: usbOnlyDownloadReaderRequest(parent.TaskID),
		InputDigest: strings.Repeat("b", 64), TargetID: targetID, Generation: generation,
		Selector: selector, EEPROMOperation: flashEEPROMRead}
}

func discardUSBOnlyCandidate(t *testing.T, conn *sql.Conn, req *controlDownloadRequest, row flashObservationRow, selector string) {
	t.Helper()
	req.Action, req.TargetID, req.Generation, req.Selector = "discard-candidate", row.ID, row.Generation, selector
	if _, err := controlDownloadJournal(t.Context(), conn, *req); err != nil {
		t.Fatal(err)
	}
}

func TestUSBOnlyDownloadReadsEEPROMAsAChildOfTheDiscardedBootROM(t *testing.T) {
	ctx := t.Context()
	conn, req, transition := usbOnlyTask(t)
	dispatchUSBOnly(t, conn, req, transition)
	selector, _ := insertUSBOnlyEEPROMTarget(t, conn, strings.Repeat("5", 24), 10)
	req.Action = "candidate"
	reply, err := controlDownloadJournal(ctx, conn, req)
	if err != nil || reply.Target == nil || *reply.Target == nil {
		t.Fatalf("candidate: %+v %v", reply, err)
	}
	row := *reply.Target
	discardUSBOnlyCandidate(t, conn, &req, *row, selector)
	if holds := taskHolds(t, conn, req.TaskID); len(holds) != 1 || holds[0] != "board:"+req.Serial {
		t.Fatalf("discarded parent holds: %v", holds)
	}
	child := usbOnlyReader(t, conn, req, row.ID, row.Generation, selector)
	wrong := child
	wrong.RequestID = "usb-download-eeprom-other"
	_, err = flashEEPROMJournal(ctx, conn, wrong)
	checkManualRecoveryFailure(t, err, 409, controlDownloadStale.Detail)
	if _, err := flashEEPROMJournal(ctx, conn, child); err != nil {
		t.Fatalf("the discarded BootROM was not readable: %v", err)
	}
	if holds := taskHolds(t, conn, child.TaskID); strings.Join(holds, " ") !=
		"flash-target:"+row.ID+" flash-usb:local:1.2.3" {
		t.Fatalf("reader holds: %v", holds)
	}
	var reader string
	if err := conn.QueryRowContext(ctx, "SELECT coalesce(json_extract(document,'$.control_download.usb_download_reader'),'') FROM flash_details WHERE task_id=?",
		req.TaskID).Scan(&reader); err != nil || reader != child.TaskID {
		t.Fatalf("the parent did not name its reader: %q %v", reader, err)
	}
	worker := child
	// Only the accept call names its parent; the reader's later calls use its
	// own task ID, as the collector worker does.
	worker.ParentTaskID = ""
	flashEEPROMCall(t, conn, worker, "issue")
	worker.Cleanup = true
	worker.Action = "finish"
	worker.Result = json.RawMessage(fmt.Sprintf(`{"ok":true,"serial":%q,"mac":"","digest":%q}`,
		req.Serial, strings.Repeat("a", 64)))
	if _, err := flashEEPROMJournal(ctx, conn, worker); err != nil {
		t.Fatalf("reader finish: %v", err)
	}
	var stored string
	if err := conn.QueryRowContext(ctx, `SELECT coalesce(json_extract(result,'$.usb_download.serial'),'') FROM tasks WHERE id=?`,
		req.TaskID).Scan(&stored); err != nil || stored != req.Serial {
		t.Fatalf("the parent did not record the verified serial: %q %v", stored, err)
	}
	var cleared string
	if err := conn.QueryRowContext(ctx, `SELECT coalesce(json_extract(document,'$.control_download.usb_download_reader'),'') FROM flash_details WHERE task_id=?`,
		req.TaskID).Scan(&cleared); err != nil || cleared != "" {
		t.Fatalf("the reader stayed attached: %q %v", cleared, err)
	}
	loader, _ := insertUSBOnlyEEPROMTarget(t, conn, strings.Repeat("6", 24), 11)
	mustExec(t, conn, `UPDATE flash_targets SET document=json_set(document,'$.mode','loader') WHERE id=?`, strings.Repeat("6", 24))
	req.Action = "candidate"
	reply, err = controlDownloadJournal(ctx, conn, req)
	if err != nil || *reply.Target == nil || (*reply.Target).ID != strings.Repeat("6", 24) {
		t.Fatalf("the loader was not offered: %+v %v", reply, err)
	}
	loaderRow := *reply.Target
	req.Action, req.TargetID, req.Generation, req.Selector = "publish", loaderRow.ID, loaderRow.Generation, loader
	req.StrongSerial, req.Observation = true, loaderObservation(loader, req.Serial, req.Serial)
	published, err := controlDownloadJournal(ctx, conn, req)
	if err != nil || published.FlashTarget == nil || published.FlashTarget.Serial != req.Serial {
		t.Fatalf("publish after the reader: %+v %v", published, err)
	}
}

func TestUSBOnlyDownloadRefusesAReaderSerialForAnotherBoard(t *testing.T) {
	ctx := t.Context()
	conn, req, transition := usbOnlyTask(t)
	dispatchUSBOnly(t, conn, req, transition)
	selector, _ := insertUSBOnlyEEPROMTarget(t, conn, strings.Repeat("5", 24), 10)
	req.Action = "candidate"
	reply, err := controlDownloadJournal(ctx, conn, req)
	if err != nil || *reply.Target == nil {
		t.Fatalf("candidate: %+v %v", reply, err)
	}
	row := *reply.Target
	discardUSBOnlyCandidate(t, conn, &req, *row, selector)
	child := usbOnlyReader(t, conn, req, row.ID, row.Generation, selector)
	if _, err := flashEEPROMJournal(ctx, conn, child); err != nil {
		t.Fatal(err)
	}
	worker := child
	worker.ParentTaskID = ""
	flashEEPROMCall(t, conn, worker, "issue")
	worker.Cleanup, worker.Action = true, "finish"
	worker.Result = json.RawMessage(fmt.Sprintf(`{"ok":true,"serial":"SN-EXAMPLE-2","mac":"","digest":%q}`,
		strings.Repeat("a", 64)))
	_, err = flashEEPROMJournal(ctx, conn, worker)
	checkManualRecoveryFailure(t, err, 409, controlDownloadIdentity.Detail)
	// The parent transaction rolled back: the reader is still attached and no
	// serial was recorded.
	var reader, serial string
	if err := conn.QueryRowContext(ctx, `SELECT coalesce(json_extract(d.document,'$.control_download.usb_download_reader'),''),
		coalesce(json_extract(t.result,'$.usb_download.serial'),'') FROM tasks t JOIN flash_details d ON d.task_id=t.id
		WHERE t.id=?`, req.TaskID).Scan(&reader, &serial); err != nil || reader != child.TaskID || serial != "" {
		t.Fatalf("a mismatched read changed the parent: %q %q %v", reader, serial, err)
	}
}
