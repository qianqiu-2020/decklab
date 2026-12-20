//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestCaseHistoryFilteringAcrossTasks(t *testing.T) {
	db, board := boardJournalFixture(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, "ALTER TABLE task_flash_targets ADD COLUMN generation TEXT"); err != nil {
		t.Fatal(err)
	}
	add := func(created int, actor, kind, result string, bound bool) string {
		id := fmt.Sprintf("%024x", created)
		_, err := db.ExecContext(ctx, "INSERT INTO tasks(id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested) VALUES(?,?,?,'test','completed','{}',?,'',?,?,0)", id, kind, actor, result, created, created+1)
		if err != nil {
			t.Fatal(err)
		}
		if bound {
			if _, err := db.ExecContext(ctx, "INSERT INTO task_board_targets(task_id,serial) VALUES(?,?)", id, board.Serial); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	local := add(1, "web", "board-test", "{}", true)
	fingerprint := strings.Repeat("d", 64)
	plan := add(2, "worker", "team-plan", fmt.Sprintf(`{"platform_origin":%q,"personal":true,"case_code":"SAMPLE","platform_task_id":78,"target":"board"}`, fingerprint), true)
	query := titanxEvidenceRequest{Action: "target", Serial: board.Serial, Origin: fingerprint, PlanID: 78,
		JobID: "job-1", CaseRef: "42", CaseCode: "SAMPLE", Round: 2}
	if got, err := readTitanxEvidence(ctx, db, query); err != nil || got.Target != "board" {
		t.Fatal("expected saved script target", got, err)
	}
	query.PlanID++
	if got, err := readTitanxEvidence(ctx, db, query); err != nil || got.Target != "" {
		t.Fatal("incorrect plan binding", got, err)
	}
	port := add(3, "web", "serial-command", `{"serial_receipt":{"local_case":{"name":"sample","revision":1}}}`, false)
	// Chatty plans can generate thousands of newer step and preflight tasks.
	for i := 4; i < 120; i++ {
		add(i, "worker", "serial-command", `{"serial_receipt":{"titanx":{"round":1}}}`, true)
	}
	add(120, "web", "adb-command", "{}", true)
	add(121, "worker", "serial-command", `{"serial_receipt":{"local_case":null}}`, true)
	check := func(req ReceiptQuery, ids ...string) {
		t.Helper()
		req.CaseHistory = true
		reply := ReadReceipt(ctx, db, req)
		if reply.Status != 200 || reply.Tasks == nil || len(*reply.Tasks) != len(ids) {
			t.Fatalf("case page: %#v want %v", reply, ids)
		}
		for i, raw := range *reply.Tasks {
			var got TaskReceipt
			if err := json.Unmarshal(raw, &got); err != nil || got.ID != ids[i] {
				t.Fatalf("receipt %d: %s %v", i, raw, err)
			}
		}
	}
	check(ReceiptQuery{Actor: "web", Limit: 2}, port, plan)
	check(ReceiptQuery{Actor: "web", Limit: 2, Offset: 2}, local)
	if _, err := db.ExecContext(ctx, "UPDATE tasks SET state='running' WHERE id=?", local); err != nil {
		t.Fatal(err)
	}
	check(ReceiptQuery{Actor: "web", Limit: 1, ActiveCases: true}, local)
	check(ReceiptQuery{Actor: "web", Limit: 10, TargetSerial: &board.Serial}, plan, local)
	check(ReceiptQuery{Actor: "worker", Limit: 10, Serial: &board.Serial}, plan)
	another := "ANOTHER"
	check(ReceiptQuery{Actor: "web", Limit: 10, TargetSerial: &another})
}
