//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

func TestFlashObservationKeepsOriginalAttachmentAndRecovery(t *testing.T) {
	ctx := t.Context()
	conn, _ := desktopFixture(t)
	target, generation, task := strings.Repeat("a", 24), strings.Repeat("b", 24), strings.Repeat("c", 24)
	usb := flashObservation{Selector: `{"port_path":[2,3,1],"usb_address":7,"usb_serial":"\u00e9<&"}`,
		Mode: "loader"}
	seen, err := normalizeObservedFlashDevice(usb)
	if err != nil {
		t.Fatal(err)
	}
	document, err := json.Marshal(map[string]any{
		"endpoint": seen.Endpoint, "fingerprint": seen.Fingerprint, "device": json.RawMessage(usb.Selector),
		"mode": "bootrom", "profile": map[string]string{"id": "preserve-legacy"}, "supported": true,
		"uart_link": map[string]string{"state": "linked", "serial": "mock-board"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{"CREATE TABLE flash_targets(id TEXT PRIMARY KEY,generation TEXT,serial TEXT,document TEXT,seen REAL,present INTEGER)", nil},
		{"CREATE TABLE task_flash_targets(task_id REFERENCES tasks(id),target_id REFERENCES flash_targets(id),generation TEXT)", nil},
		{"INSERT INTO flash_targets VALUES(?,?,?,?,?,1)", []any{target, generation, "mock-board", string(document), 1.0}},
		{"INSERT INTO tasks(id,kind,state) VALUES(?,'flash','interrupted')", []any{task}},
		{"INSERT INTO task_flash_targets VALUES(?,?,?)", []any{task, target, generation}},
		{"INSERT INTO flash_resource_holds VALUES(?,?,?,1)", []any{"usb:" + target, task, "recovery"}},
	} {
		if _, err := conn.ExecContext(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	speed := 5
	usb.LinkSpeed = &speed
	result, err := commitFlashSnapshot(ctx, conn, []flashObservation{usb})
	if err != nil || len(*result.Seen) != 1 || (*result.Seen)[0] != target {
		t.Fatalf("moved attachment: %+v %v", result, err)
	}
	request := flashObservationRequest{Action: "get", TargetID: target, Generation: &generation, RequirePresent: true}
	get := func(req flashObservationRequest) *flashObservationRow {
		t.Helper()
		found, err := readFlashTarget(ctx, conn, req)
		if err != nil {
			t.Fatal(err)
		}
		return found.Target
	}
	before := get(request)
	var row map[string]any
	if err := json.Unmarshal(before.Document, &row); err != nil || before.Serial == nil ||
		*before.Serial != "mock-board" || row["supported"] != true || row["mode"] != "bootrom" ||
		row["usb_link_speed"] != float64(speed) || row["profile"].(map[string]any)["id"] != "preserve-legacy" {
		t.Fatalf("lost verified metadata: %+v / %v", row, err)
	}
	presence, err := readFlashObservations(ctx, conn, true)
	if err != nil || len(*presence.Targets) != 1 {
		t.Fatalf("known board missing: %+v %v", presence, err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO identity_conflicts VALUES('mock-board')"); err != nil {
		t.Fatal(err)
	}
	presence, err = readFlashObservations(ctx, conn, true)
	if err != nil || len(*presence.Targets) != 0 {
		t.Fatalf("conflicting board exposed: %+v %v", presence, err)
	}
	_, err = commitFlashSnapshot(ctx, conn, []flashObservation{usb, usb})
	checkManualRecoveryFailure(t, err, 409, "multiple flashing devices occupy the same physical selector")
	after := get(request)
	if before.Seen != after.Seen || string(before.Document) != string(after.Document) {
		t.Fatalf("duplicate observation changed stored attachment: %+v / %+v", before, after)
	}
	result, err = commitFlashSnapshot(ctx, conn, []flashObservation{})
	if err != nil || len(*result.Seen) != 0 {
		t.Fatalf("empty snapshot failed: %+v %v", result, err)
	}
	_, err = readFlashTarget(ctx, conn, request)
	checkManualRecoveryFailure(t, err, 409, "USB flash connection changed; detect the device again")
	pending, err := readFlashObservations(ctx, conn, false)
	if err != nil || len(*pending.Targets) != 1 || (*pending.Targets)[0].Present || (*pending.Targets)[0].ID != target {
		t.Fatalf("offline recovery target missing: %+v %v", pending, err)
	}
	usb.Selector = strings.Replace(usb.Selector, ":7,", ":8,", 1)
	result, err = commitFlashSnapshot(ctx, conn, []flashObservation{usb})
	if err != nil || len(*result.Seen) != 1 || (*result.Seen)[0] != target {
		t.Fatalf("replacement moved resource: %+v %v", result, err)
	}
	fresh := get(flashObservationRequest{TargetID: target, RequirePresent: true})
	if fresh.Generation == generation || fresh.Serial != nil {
		t.Fatalf("replacement inherited stale verified identity: %+v", fresh)
	}
	var freshDocument map[string]any
	if err := json.Unmarshal(fresh.Document, &freshDocument); err != nil ||
		freshDocument["last_verified_serial"] != "mock-board" || freshDocument["supported"] != false ||
		freshDocument["uart_link"] != nil || freshDocument["profile"] != nil {
		t.Fatalf("replacement must retain only the routing hint: %+v / %v", freshDocument, err)
	}
	var oldGeneration, state string
	if err := conn.QueryRowContext(ctx, `SELECT x.generation,h.state FROM task_flash_targets x
		JOIN flash_resource_holds h ON x.task_id=h.task_id WHERE x.target_id=?`, target).Scan(&oldGeneration, &state); err != nil || oldGeneration != generation || state != "recovery" {
		t.Fatalf("replacement changed original recovery state: %q %q %v", oldGeneration, state, err)
	}
}

func TestFlashObservationRollsBackPartiallyProcessedSnapshot(t *testing.T) {
	ctx := t.Context()
	conn, _ := desktopFixture(t)
	for _, statement := range []string{
		"CREATE TABLE flash_targets(id TEXT PRIMARY KEY,generation TEXT,serial TEXT,document TEXT,seen REAL,present INTEGER)",
		"CREATE TRIGGER reject_second BEFORE INSERT ON flash_targets WHEN json_extract(NEW.document,'$.endpoint')='2.2' " +
			"BEGIN SELECT RAISE(ABORT, 'fixture rejects second observation'); END",
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	_, err := commitFlashSnapshot(ctx, conn, []flashObservation{
		{Selector: `{"port_path":[2,1]}`, Mode: "bootrom"},
		{Selector: `{"port_path":[2,2]}`, Mode: "bootrom"},
	})
	if err == nil {
		t.Fatal("failed second observation was acknowledged")
	}
	var id string
	if err := conn.QueryRowContext(ctx, "SELECT id FROM flash_targets").Scan(&id); err != sql.ErrNoRows {
		t.Fatalf("first observation escaped rollback: %s %v", id, err)
	}
}

func TestFlashObservationReuseRequiresANewProbeForSerialVerification(t *testing.T) {
	ctx := t.Context()
	db, req := flashProbeFixture(t)
	usb := flashObservation{Selector: `{"port_path":[1,2,3],"product_id":4097,"usb_address":7,"vendor_id":13852}`}
	seen, err := normalizeObservedFlashDevice(usb)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE flash_targets SET document=json_set(document,'$.device',json(?),'$.fingerprint',?)`, usb.Selector, seen.Fingerprint); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"accept", "issue", "finish"} {
		req.Action = action
		if action == "finish" {
			req.Cleanup = true
			req.Document = json.RawMessage(`{"mode":"loader","supported":true,"identity":{"serialno":"mock-board","eeprom-serial":"mock-board"},"device":` + usb.Selector + `}`)
		}
		if _, err := flashProbeJournal(ctx, db, req); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{"bootrom", "loader", "loader"} {
		usb.Mode = mode
		if _, err := commitFlashSnapshot(ctx, db, []flashObservation{usb}); err != nil {
			t.Fatal(err)
		}
		row, err := readFlashTarget(ctx, db, flashObservationRequest{TargetID: req.TargetID, Generation: &req.Generation, RequirePresent: true})
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Mode      string          `json:"mode"`
			ScanMode  string          `json:"scan_mode"`
			Supported bool            `json:"supported"`
			Identity  json.RawMessage `json:"identity"`
			Evidence  serialEvidence  `json:"serial_evidence"`
		}
		if err := json.Unmarshal(row.Target.Document, &doc); err != nil {
			t.Fatal(err)
		}
		if mode == "bootrom" && (doc.Mode != "" || doc.ScanMode != mode || doc.Supported || doc.Identity != nil) {
			t.Fatalf("stale loader: %s", row.Target.Document)
		}
		if doc.Evidence.Verified || doc.Evidence.Previous != "eeprom" || strings.Contains(string(row.Target.Document), "matched") ||
			selectedSerial(req.Serial, *row.Target).Previous != "eeprom" {
			t.Fatalf("unprobed snapshot: %s", row.Target.Document)
		}
	}
	var archived string
	if err := db.QueryRowContext(ctx, `SELECT json_type(document,'$.serial_evidence.verified') FROM flash_details WHERE task_id=?`, req.TaskID).Scan(&archived); err != nil || archived != "true" {
		t.Fatalf("changed original evidence: %s %v", archived, err)
	}
}
