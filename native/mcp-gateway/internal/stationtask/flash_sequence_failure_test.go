//go:build decklab_registry_slice

package stationtask

import (
	"decklab/mcp-gateway/internal/stationflash"

	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func issuedSequence(t *testing.T, script string) (*sql.Conn, flashProbeRequest) {
	t.Helper()
	db, req := flashProbeFixture(t)
	for _, q := range []string{
		`UPDATE flash_targets SET document=json_set(document,'$.device.vendor_id',13852,'$.device.product_id',4097,
        '$.mode','loader','$.serial_evidence',json_object('serial',serial,'target_generation',generation,'source','eeprom','verified',json('true')))`,
		`CREATE TABLE transfer_artifacts(id TEXT PRIMARY KEY,state TEXT,task_id TEXT,updated REAL)`,
		`CREATE TABLE flash_events(task_id TEXT,cursor INTEGER,document TEXT,PRIMARY KEY(task_id,cursor))`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	req.Sequence = &flashSequence{Name: "fixture", Revision: strings.Repeat("d", 64), Script: script, Steps: strings.Count(script, "\n") + 1}
	req.RequestID, req.InputDigest = "fixture-sequence", strings.Repeat("e", 64)
	for _, action := range []string{"accept", "issue"} {
		req.Action = action
		if _, err := flashProbeJournal(t.Context(), db, req); err != nil {
			t.Fatal(err)
		}
	}
	return db, req
}

func recordStep(t *testing.T, db *sql.Conn, req flashProbeRequest, n int, command, state, message string) {
	t.Helper()
	req.Action = "sequence-event"
	req.Document, _ = json.Marshal(map[string]any{"event": "sequence-step", "step": n, "step_kind": "command", "status": state, "command": command, "error": message, "step_elapsed_ms": 9})
	if _, err := flashProbeJournal(t.Context(), db, req); err != nil {
		t.Fatal(err)
	}
}

func failedSequence(t *testing.T, db *sql.Conn, req flashProbeRequest, cleanup bool) flashProbeDetails {
	t.Helper()
	req.Action, req.Error, req.Cleanup = "finish", "protocol-failed", cleanup
	if _, err := flashProbeJournal(t.Context(), db, req); err != nil {
		t.Fatal(err)
	}
	reply := ReadReceipt(t.Context(), db, ReceiptQuery{Actor: req.Actor, TaskID: &req.TaskID})
	var d flashProbeDetails
	var result struct {
		Cleanup *bool `json:"cleanup_confirmed"`
	}
	if reply.Status != 200 || reply.Task == nil || json.Unmarshal(reply.Task.Flash, &d) != nil || json.Unmarshal(reply.Task.Result, &result) != nil ||
		result.Cleanup == nil || *result.Cleanup != cleanup || d.Cleanup != cleanup || d.Recovery == cleanup ||
		d.Evidence == nil || d.Evidence.Verified || d.Evidence.Previous != "eeprom" {
		t.Fatalf("archived receipt: %+v %+v", reply, reply.Task)
	}
	expected := map[string]string{"unknown": `"unknown"`, "not-started": `"not-issued"`}[d.Write]
	if string(reply.Task.Outcome) != expected || (reply.Task.State == "cancelled") != req.Cancelled ||
		len(reply.Task.Error) > 2048 || !utf8.ValidString(reply.Task.Error) {
		t.Fatalf("invalid terminal receipt: %+v", reply.Task)
	}
	return d
}

func TestSequenceFailureUsesWholeHistory(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write int
		wide  bool
	}{
		{"read-only", 0, false}, {"early-write", 5, false}, {"failed-write", 100, false}, {"byte-budget", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := make([]string, 100)
			for i := range lines {
				lines[i] = "getvar:serialno"
				if i+1 == tc.write {
					lines[i] = "flash:boot"
				}
			}
			db, req := issuedSequence(t, strings.Join(lines, "\n"))
			for i, command := range lines {
				state, message := "completed", ""
				if i == 99 {
					state, message = "failed", "FAIL: Variable not implemented"
				}
				if tc.wide {
					message = strings.Repeat("测", 200)
				}
				recordStep(t, db, req, i+1, command, "running", "")
				recordStep(t, db, req, i+1, command, state, message)
			}
			d := failedSequence(t, db, req, true)
			if d.Failure == nil || d.Failure.Step != 100 || d.Failure.WriteStarted == nil || *d.Failure.WriteStarted != (tc.write != 0) ||
				d.Completed == nil || *d.Completed != 99 || !d.Truncated || len(d.Receipts) == 0 || len(d.Receipts) > 64 ||
				d.Receipts[0].Step <= 5 || flashJSONSize(d.Receipts) > 16<<10 || flashJSONSize(d) > 64<<10 ||
				(d.Write == "not-started") != (tc.write == 0) || (d.StorageWrites == "none") != (tc.write == 0) {
				t.Fatalf("lost evidence: %s %+v %d", d.Write, d.Failure, len(d.Receipts))
			}
			if tc.wide && (len(d.Receipts) >= 64 || len(d.Failure.Error) != 510) {
				t.Fatal("incorrect byte bound")
			}
			t.Logf("kept %d steps, escaped receipt bytes %d, details bytes %d", len(d.Receipts), flashJSONSize(d.Receipts), flashJSONSize(d))
		})
	}
}

func TestSequenceFailureMissingEvidenceAndCleanup(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		step          int
		safe          bool
	}{
		{"before write", "getvar:serialno", 1, true}, {"no events", "", 0, false}, {"redacted", "", 1, false},
		{"step gap", "getvar:serialno", 2, false}, {"unexpected write", "oem test", 1, false},
		{"cancelled", "getvar:serialno", 1, false}, {"cursor gap", "getvar:serialno", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, req := issuedSequence(t, "fastboot getvar serialno\ngetvar:serialno\nerase:boot")
			req.Cancelled = tc.name == "cancelled"
			if tc.step > 0 {
				recordStep(t, db, req, tc.step, tc.command, "running", "")
				if !req.Cancelled {
					recordStep(t, db, req, tc.step, tc.command, "failed", "FAIL: Variable not implemented")
				}
			}
			if tc.name == "cursor gap" {
				if _, err := db.ExecContext(t.Context(), "DELETE FROM flash_events WHERE cursor=1"); err != nil {
					t.Fatal(err)
				}
			}
			d := failedSequence(t, db, req, false)
			if (d.Write == "not-started") != tc.safe || d.StorageWrites != "possible" {
				t.Fatalf("wrong write result: %+v", d)
			}
			if tc.safe && (d.Failure == nil || d.Failure.Error != "FAIL: Variable not implemented" || d.Failure.Elapsed == nil || *d.Failure.Elapsed != 9 ||
				d.Completed == nil || *d.Completed != 0 || len(d.Receipts) != 1) {
				t.Fatalf("lost step: %+v", d)
			}
			req.Action, req.Attempt, req.Stopped, req.Reason = "recover", req.TaskID, true, "fixture stopped"
			if _, err := flashProbeJournal(t.Context(), db, req); err != nil {
				t.Fatal(err)
			}
			var confirmed bool
			if err := db.QueryRowContext(t.Context(), `SELECT json_type(result,'$.cleanup_confirmed')='true' AND
                json_type(document,'$.cleanup_confirmed')='true' FROM tasks JOIN flash_details ON task_id=id WHERE id=?`, req.TaskID).Scan(&confirmed); err != nil || !confirmed {
				t.Fatalf("cleanup %v %v", confirmed, err)
			}
		})
	}
}

func TestLatestFlashOSSkipsUnstartedWrites(t *testing.T) {
	db, req := flashProbeFixture(t)
	for i, write := range []string{"unknown", "not-started"} {
		id := strings.Repeat(string(rune('d'+i)), 24)
		if _, err := db.ExecContext(t.Context(), `INSERT INTO tasks(id,kind,state,created,updated) VALUES(?,'flash','failed',?,?)`, id, i, i); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), "INSERT INTO task_board_targets VALUES(?,?)", id, req.Serial); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), `INSERT INTO flash_details VALUES(?,json_object('system_os',?,'write_result',?),0)`, id, write, write); err != nil {
			t.Fatal(err)
		}
	}
	if os, err := lookupLatestFlashOS(t.Context(), db, req.Serial); err != nil || os.Family != "unknown" {
		t.Fatalf("latest system: %+v %v", os, err)
	}
}

func TestSequenceFailureBudgetIncludesScriptAndRecovery(t *testing.T) {
	d := flashProbeDetails{Sequence: &flashSequence{Script: strings.Repeat("stage "+strings.Repeat("样", 78)+"\n", 98)}}
	receipts := make([]sequenceReceipt, 64)
	for i := range receipts {
		receipts[i] = sequenceReceipt{Step: i + 1, Operation: "download", State: "completed", Error: strings.Repeat("测", 100)}
	}
	d.boundReceipts(receipts)
	d.Recovered = &flashProbeRecovery{Reason: strings.Repeat("界", 682), Stopped: true}
	if !d.Truncated || len(d.Receipts) == 0 || flashJSONSize(d) > 64<<10 {
		t.Fatalf("recovered metadata: %d bytes, %d steps", flashJSONSize(d), len(d.Receipts))
	}
}

func TestSequenceFailureRedactsPrivateDiagnosticAndCommand(t *testing.T) {
	db, req := issuedSequence(t, "getvar:serialno")
	recordStep(t, db, req, 1, "getvar:token", "failed", "failed /example/fixture")
	d := failedSequence(t, db, req, true)
	if d.Write != "unknown" || d.Failure == nil || d.Failure.Command != "" || d.Failure.Error != "" || d.Failure.WriteStarted != nil {
		t.Fatalf("untrusted step: %+v", d.Failure)
	}
}

func TestSequenceFailureScriptTruncationPreservesFullWriteEvidence(t *testing.T) {
	// A prefix alone would lose the write when legacy recovery drops new fields.
	lines := strings.Repeat("stage "+strings.Repeat("é", 120)+"\n", 88)
	db, req := issuedSequence(t, lines+"erase:boot\ngetvar:serialno")
	for i := 1; i <= 88; i++ {
		event := req
		event.Action = "sequence-event"
		event.Document, _ = json.Marshal(map[string]any{"event": "sequence-step", "step": i, "step_kind": "download", "status": "completed"})
		if _, err := flashProbeJournal(t.Context(), db, event); err != nil {
			t.Fatal(err)
		}
	}
	recordStep(t, db, req, 89, "erase:boot", "completed", "")
	recordStep(t, db, req, 90, "getvar:serialno", "failed", "FAIL")
	d := failedSequence(t, db, req, false)
	if !d.Truncated || !d.ScriptTruncated || d.Sequence.Steps != 90 || !strings.Contains(d.Sequence.Script, "# omitted") ||
		!strings.HasSuffix(d.Sequence.Script, "erase:boot\ngetvar:serialno") || stationflash.SequenceStorageWrites(d.Sequence.Script) != "possible" ||
		d.Write != "unknown" || d.StorageWrites != "possible" || d.Failure == nil || d.Failure.Step != 90 ||
		d.Failure.WriteStarted == nil || !*d.Failure.WriteStarted {
		t.Fatalf("truncation changed evidence: %s %s %+v", d.Write, d.StorageWrites, d.Failure)
	}
	req.Action, req.Attempt, req.Stopped, req.Reason = "recover", req.TaskID, true, strings.Repeat("&", 2048)
	if _, err := flashProbeJournal(t.Context(), db, req); err != nil {
		t.Fatal(err)
	}
	var document string
	if err := db.QueryRowContext(t.Context(), "SELECT document FROM flash_details WHERE task_id=?", req.TaskID).Scan(&document); err != nil || len(document) > 64<<10 || flashJSONSize(json.RawMessage(document)) > 64<<10 {
		t.Fatalf("recovered details: %d bytes %v", len(document), err)
	}
}

func TestSequenceFailureKeepsClassificationWhenEscapedCommandsExceedBudget(t *testing.T) {
	for _, tc := range []struct{ verb, class string }{
		{"fastboot flash:", "possible"}, {"vendor:", "unknown"}, {"getvar:", "none"},
	} {
		line := tc.verb + strings.Repeat("&", 240)
		script := strings.TrimSuffix(strings.Repeat(line+"\n", 100), "\n")
		db, req := issuedSequence(t, script)
		// With no events, even a read-only script cannot prove what ran.
		d := failedSequence(t, db, req, false)
		if !d.ScriptTruncated || d.Failure != nil || d.Write != "unknown" || flashJSONSize(d) > d.failureLimit() ||
			d.StorageWrites != tc.class || stationflash.SequenceStorageWrites(d.Sequence.Script) != tc.class {
			t.Fatalf("%s: %d bytes, %s, %s", tc.verb, flashJSONSize(d), d.Write, d.StorageWrites)
		}
		lines := strings.Split(d.Sequence.Script, "\n")
		if len(lines) != 100 || lines[0] != line || lines[99] != "# omitted step 100" {
			t.Fatal("lost step positions or classification evidence")
		}
		if d.Sequence.valid() {
			t.Fatal("an archived excerpt is not an executable sequence")
		}
	}
}
