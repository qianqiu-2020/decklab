//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// A wait-usb step moves the running sequence to the board's verified
// enumeration on its next path.
func TestFastbootSequenceRetargetsHoldsToTheVerifiedEnumeration(t *testing.T) {
	ctx := t.Context()
	db, req := flashProbeFixture(t)
	selector := `{"port_path":[1,2,3],"usb_address":7,"vendor_id":13852,"product_id":4097}`
	if _, err := db.ExecContext(ctx, "UPDATE flash_targets SET document=? WHERE id=?",
		`{"device":`+selector+`,"endpoint":"1.2.3"}`, req.TargetID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE transfer_artifacts(id TEXT PRIMARY KEY,state TEXT,task_id TEXT,updated REAL)"); err != nil {
		t.Fatal(err)
	}
	req.Sequence = &flashSequence{Name: "Fixture", Revision: strings.Repeat("d", 64), Script: "fastboot continue\nwait-usb 1001 uboot 60",
		Steps: 2}
	req.RequestID, req.InputDigest = "fixture-sequence-01", strings.Repeat("e", 64)
	if _, err := flashProbeJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	req.Action = "issue"
	if _, err := flashProbeJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	next, generation := strings.Repeat("f", 24), strings.Repeat("9", 24)
	peer := `{"port_path":[2,3,1],"usb_address":9,"vendor_id":13852,"product_id":4097}`
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_targets(id,serial,generation,document,seen,present) VALUES(?,NULL,?,?,1,1)`,
		next, generation, `{"device":`+peer+`,"endpoint":"2.3.1","mode":"loader"}`); err != nil {
		t.Fatal(err)
	}
	evidence := func(device, eeprom string) json.RawMessage {
		return json.RawMessage(`{"device":` + device + `,"mode":"loader","supported":true,"identity":{"eeprom-serial":"` + eeprom +
			`","version-bootloader":"U-Boot 2022.10-example-ram"}}`)
	}
	retarget := req
	retarget.Action, retarget.NextTarget, retarget.NextGen = "sequence-retarget", next, generation
	for _, invalid := range []struct {
		name     string
		document json.RawMessage
		status   int
	}{
		{"another board", evidence(peer, "OTHER-BOARD-02"), 409},
		{"another attachment", evidence(selector, req.Serial), 409},
	} {
		retarget.Document = invalid.document
		_, err := flashProbeJournal(ctx, db, retarget)
		checkDesktopFailure(t, err, invalid.status)
	}
	// Another task's hold on the peer face blocks the move.
	holder := strings.Repeat("7", 24)
	for _, statement := range []string{"PRAGMA foreign_keys=OFF",
		"INSERT INTO flash_resource_holds VALUES('flash-usb:local:2.3.1','" + holder + "','active',1)", "PRAGMA foreign_keys=ON"} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	retarget.Document = evidence(peer, req.Serial)
	_, err := flashProbeJournal(ctx, db, retarget)
	checkDesktopFailure(t, err, 423)
	if _, err := db.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=?", holder); err != nil {
		t.Fatal(err)
	}
	if _, err := flashProbeJournal(ctx, db, retarget); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, "SELECT resource FROM flash_resource_holds WHERE task_id=? AND state='active' ORDER BY resource", req.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	var holds []string
	for rows.Next() {
		var resource string
		if err := rows.Scan(&resource); err != nil {
			t.Fatal(err)
		}
		holds = append(holds, resource)
	}
	rows.Close()
	want := []string{"board:" + req.Serial, "flash-target:" + next, "flash-usb:local:2.3.1"}
	slices.Sort(want)
	if !slices.Equal(holds, want) {
		t.Fatalf("holds did not follow the board: %v", holds)
	}
	var serial string
	if err := db.QueryRowContext(ctx, "SELECT serial FROM flash_targets WHERE id=?", next).
		Scan(&serial); err != nil || serial != req.Serial {
		t.Fatalf("verified enumeration was not bound to the board: %q %v", serial, err)
	}
	var source string
	if err := db.QueryRowContext(ctx, "SELECT json_extract(document,'$.serial_evidence.source') FROM flash_details WHERE task_id=?", req.TaskID).Scan(&source); err != nil || source != "eeprom" {
		t.Fatalf("retarget evidence: %s %v", source, err)
	}
	// The task still answers to its submitted attachment, and the same
	// enumeration cannot be pinned twice.
	_, err = flashProbeJournal(ctx, db, retarget)
	checkDesktopFailure(t, err, 409)
	finish := req
	finish.Action, finish.Cleanup, finish.Document = "finish", true, json.RawMessage(`{"steps_completed":2}`)
	if _, err := flashProbeJournal(ctx, db, finish); err != nil {
		t.Fatal(err)
	}
	var state, target string
	var left int
	if err := db.QueryRowContext(ctx, `SELECT state,json_extract(result,'$.flash_target'),
		(SELECT count(*) FROM flash_resource_holds WHERE task_id=?) FROM tasks WHERE id=?`, req.TaskID, req.TaskID).
		Scan(&state, &target, &left); err != nil || state != "completed" || left != 0 ||
		target != `{"serial":"`+req.Serial+`","target_id":"`+next+`","target_generation":"`+generation+`"}` {
		t.Fatalf("final receipt lost the verified target: %q %q %d %v", state, target, left, err)
	}
}

// A SuperSpeed enumeration may be identified by the USB iSerialNumber the host
// read, even when the loader itself answers no serial.
func TestSequenceIdentityAcceptsAUsbDescriptorSerial(t *testing.T) {
	serial := "FIXTURE-BOARD-01"
	proven := func(device, eeprom string) bool {
		observed := flashPreviewTarget{Mode: "loader", Supported: true, Device: json.RawMessage(device)}
		observed.Identity.EEPROM = eeprom
		return sequenceIdentityProven(observed, serial, false)
	}
	if !proven(`{"port_path":[2,3,1],"usb_address":9,"usb_serial":"`+serial+`"}`, "") {
		t.Fatal("a USB descriptor serial of the board was not accepted")
	}
	if !proven(`{"port_path":[2,3,1],"usb_address":9}`, serial) {
		t.Fatal("an EEPROM serial of the board was not accepted")
	}
	if proven(`{"port_path":[2,3,1],"usb_address":9,"usb_serial":"OTHER-BOARD-02"}`, "") {
		t.Fatal("another board's USB descriptor serial was accepted")
	}
	if proven(`{"port_path":[2,3,1],"usb_address":9}`, "") {
		t.Fatal("an enumeration without any board identity was accepted")
	}
	// Linux reports the K3 SPL descriptor serial in lower case.
	if !proven(`{"port_path":[2,3,1],"usb_address":9,"usb_serial":"fixture-board-01"}`, "") {
		t.Fatal("a lower-case USB descriptor serial of the board was not accepted")
	}
}

// On the port chain the task holds, a loader that answers no serial (SPL on
// K1 and K3) is the board's; one that names another board is not.
func TestSequenceIdentityOnTheHeldPortChain(t *testing.T) {
	serial := "FIXTURE-BOARD-01"
	silent := flashPreviewTarget{Mode: "loader", Supported: true, Device: json.RawMessage(`{"port_path":[1,2,3],"usb_address":8}`)}
	if !sequenceIdentityProven(silent, serial, true) {
		t.Fatal("a silent loader on the held port chain was rejected")
	}
	if sequenceIdentityProven(silent, serial, false) {
		t.Fatal("a silent loader on another path was accepted")
	}
	other := silent
	other.Identity.EEPROM = "OTHER-BOARD-02"
	if sequenceIdentityProven(other, serial, true) {
		t.Fatal("another board on the held port chain was accepted")
	}
	// K1 SPL answers U-Boot's default serial and its ROM descriptor names dfu-device.
	k1 := flashPreviewTarget{Mode: "loader", Supported: true,
		Device: json.RawMessage(`{"port_path":[1,2,3],"usb_address":8,"usb_serial":"dfu-device"}`)}
	k1.Identity.Serial = "0123456789ABCDEF"
	if !sequenceIdentityProven(k1, serial, true) {
		t.Fatal("K1 SPL with the default serial was rejected on the held port chain")
	}
	if sequenceIdentityProven(k1, serial, false) {
		t.Fatal("a default serial proved a board on another path")
	}
}

// Another port chain is proved only by the board serial itself: a BootROM or a
// console echo does not stand in for it, as in Python's _verified. The probe's
// serials are compared exactly, as Python's _evidence does, so a serial that
// differs only in case is another board's.
func TestSequenceIdentityOnAnotherPathRequiresTheBoardSerial(t *testing.T) {
	serial := "FIXTURE-BOARD-01"
	loader := func() flashPreviewTarget {
		return flashPreviewTarget{Mode: "loader", Supported: true,
			Device: json.RawMessage(`{"port_path":[2,3,1],"usb_address":9}`)}
	}
	bootROM := func() flashPreviewTarget {
		observed := loader()
		observed.Mode, observed.Preparable = "bootrom", true
		observed.Profile.ID, observed.Profile.Chip = "auto-spacemit-gpt-v1", "k3"
		observed.Profile.BootROM = json.RawMessage(`{"IC":"k3"}`)
		return observed
	}
	withReported := func(value string) flashPreviewTarget {
		observed := loader()
		observed.Identity.Serial = value
		return observed
	}
	withEEPROM := func(value string) flashPreviewTarget {
		observed := loader()
		observed.Identity.EEPROM = value
		return observed
	}
	echoed := func() flashPreviewTarget {
		observed := loader()
		observed.UARTLink = json.RawMessage(`{"state":"linked","serial":"` + serial + `"}`)
		return observed
	}
	if !bootROM().bootROM() {
		t.Fatal("the fixture is not a BootROM observation")
	}
	for _, test := range []struct {
		name     string
		observed flashPreviewTarget
		samePort bool
		want     bool
	}{
		{"BootROM on the held port chain", bootROM(), true, true},
		{"BootROM on another path", bootROM(), false, false},
		{"console echo on the held port chain", echoed(), true, true},
		{"console echo on another path", echoed(), false, false},
		{"reported serial on another path", withReported(serial), false, true},
		{"EEPROM serial on another path", withEEPROM(serial), false, true},
		{"lower-case reported serial on another path", withReported(strings.ToLower(serial)), false, false},
		{"lower-case EEPROM serial on another path", withEEPROM(strings.ToLower(serial)), false, false},
		{"lower-case reported serial on the held port chain", withReported(strings.ToLower(serial)), true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := sequenceIdentityProven(test.observed, serial, test.samePort); got != test.want {
				t.Fatalf("sequenceIdentityProven = %t, want %t", got, test.want)
			}
		})
	}
}

func TestFastbootSequenceRetargetDropsLoaderEvidenceInBootROM(t *testing.T) {
	ctx := t.Context()
	db, req := issuedSequence(t, "continue\nwait-usb 1001 bootrom")
	next, generation := strings.Repeat("9", 24), strings.Repeat("8", 24)
	selector := `{"port_path":[1,2,3],"usb_address":9,"vendor_id":13852,"product_id":4097}`
	if _, err := db.ExecContext(ctx, `INSERT INTO flash_targets VALUES(?,NULL,?,?,1,1)`, next, generation,
		`{"device":`+selector+`,"endpoint":"1.2.3","mode":"bootrom"}`); err != nil {
		t.Fatal(err)
	}
	req.Action, req.NextTarget, req.NextGen = "sequence-retarget", next, generation
	req.Document = controlledDownloadProbe(controlDownloadRequest{}, selector, req.Serial, req.Serial, "")
	if _, err := flashProbeJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	req.Action, req.Cleanup, req.Document = "finish", true, json.RawMessage(`{"steps_completed":2}`)
	if _, err := flashProbeJournal(ctx, db, req); err != nil {
		t.Fatal(err)
	}
	var target, details, result string
	if err := db.QueryRowContext(ctx, `SELECT json_extract(f.document,'$.serial_evidence'),
        json_extract(d.document,'$.serial_evidence'),json_extract(t.result,'$.serial_evidence')
        FROM tasks t JOIN flash_details d ON t.id=d.task_id JOIN flash_targets f ON f.id=? WHERE t.id=?`, next, req.TaskID).
		Scan(&target, &details, &result); err != nil {
		t.Fatal(err)
	}
	var proof serialEvidence
	if target != details || details != result || json.Unmarshal([]byte(result), &proof) != nil || proof.Verified ||
		proof.Source != "board-binding" || proof.Proof != "port-hold" || proof.Previous != "" {
		t.Fatalf("stale proof after retarget: %s / %s / %s", target, details, result)
	}
}
