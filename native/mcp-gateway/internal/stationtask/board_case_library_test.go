//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationdb"
)

func TestStationRegistryShellCaseLibraryRequiresTheSavedRevision(t *testing.T) {
	ctx := t.Context()
	conn, _ := desktopFixture(t)
	const legacyID = "shell-1234567890abcdef12345678"
	if _, err := conn.ExecContext(ctx, `CREATE TABLE board_test_cases (
		id TEXT PRIMARY KEY,name TEXT NOT NULL,script TEXT NOT NULL,timeout INTEGER NOT NULL,
		revision INTEGER NOT NULL,commands TEXT NOT NULL DEFAULT '[]');
		INSERT INTO board_test_cases VALUES (?, 'Legacy', 'true', 180, 3, '[]')`, legacyID); err != nil {
		t.Fatal(err)
	}

	if _, err := conn.ExecContext(ctx, stationdb.CaseDefinitionsTable); err != nil {
		t.Fatal(err)
	}
	var sequence int
	request := func(action string, fields map[string]any, status int) *boardCaseLibraryReply {
		t.Helper()
		sequence++
		message := map[string]any{
			"version": RegistryProtocolVersion, "sequence": sequence, "operation": "board-case-library", "action": action,
		}
		for name, value := range fields {
			message[name] = value
		}
		frame, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		if err := ServeStationRegistry(ctx, bytes.NewReader(append(frame, '\n')), &output, conn); err != nil {
			t.Fatal(err)
		}
		var reply registryReply
		if err := json.Unmarshal(output.Bytes(), &reply); err != nil || reply.Status != status {
			t.Fatalf("%s: wanted status %d, got %s, %v", action, status, output.String(), err)
		}
		return reply.CaseLibrary
	}

	initial := request("list", nil, 200)
	if initial == nil || initial.Cases == nil || len(*initial.Cases) != 1 || (*initial.Cases)[0].ID != legacyID {
		t.Fatalf("legacy case absent: %+v", initial)
	}
	pc := map[string]any{"name": "Read kernel", "target": "pc", "timeout": 30,
		"script": "# @case.target pc\ncase-cli exec --channel uart -- 'uname -r'", "commands": []any{},
		"prerequisite": "Shell ready", "step_pairs": []map[string]string{{"command": "Read kernel", "expected": "Nonempty"}}}
	host := request("save", pc, 200).Case
	if host == nil || !pcCaseID.MatchString(host.ID) || host.Revision != 1 || len(host.StepPairs) != 1 {
		t.Fatal("missing host metadata", host)
	}
	key := map[string]any{"id": host.ID, "revision": 1}
	got := request("lookup", key, 200).Case
	if got == nil || got.Prerequisite != "Shell ready" || len(got.StepPairs) != 1 || got.StepPairs[0]["expected"] != "Nonempty" {
		t.Fatal("lost definition", got)
	}
	pc["id"], pc["revision"] = host.ID, 1
	pc["target"] = "board"
	request("save", pc, 400)
	pc["target"] = "pc"
	pc["prerequisite"] = strings.Repeat("x", 501)
	request("save", pc, 400)
	pc["prerequisite"] = "New"
	pc["step_pairs"] = []map[string]string{{"command": "bad"}}
	request("save", pc, 400)
	delete(pc, "step_pairs")
	request("save", pc, 200)
	request("save", pc, 409)
	request("lookup", key, 409)
	key["revision"] = 2
	if got = request("lookup", key, 200).Case; got.Prerequisite != "New" || len(got.StepPairs) != 0 {
		t.Fatal("stale step metadata", got)
	}
	request("delete", key, 200)
	request("lookup", key, 409)
	var left int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM board_case_definitions WHERE case_id=?", host.ID).Scan(&left); err != nil || left != 0 {
		t.Fatal("orphan metadata", left, err)
	}
	script := strings.Repeat("\\", 8192)
	created := request("save", map[string]any{"name": "Full-sized", "script": script, "timeout": 120,
		"commands": []any{}}, 200)
	if created == nil || created.Case == nil || !shellCaseID.MatchString(created.Case.ID) ||
		created.Case.Revision != 1 || created.Case.Script != script {
		t.Fatalf("new case differs: %+v", created)
	}
	update := map[string]any{"id": legacyID, "revision": 3, "name": "Updated", "script": "",
		"timeout": 10, "commands": []map[string]string{{"command": "printf true", "expected": "true"}}}
	edited := request("save", update, 200)
	if edited == nil || edited.Case == nil || edited.Case.Revision != 4 {
		t.Fatalf("wrong revision: %+v", edited)
	}
	request("save", update, 409)
	request("lookup", map[string]any{"id": legacyID, "revision": 3}, 409)
	selected := request("lookup", map[string]any{"id": legacyID, "revision": 4}, 200)
	if selected == nil || selected.Case == nil || string(selected.Case.Commands) != string(edited.Case.Commands) {
		t.Fatalf("saved commands differ: %+v", selected)
	}
	update["commands"], update["revision"] = []map[string]any{{"command": "exit", "expected": nil}}, 4
	request("save", update, 400)

	mixed := map[string]any{"target": "mixed", "name": "Open and observe", "steps": []map[string]any{
		{"kind": "shell", "case_id": legacyID, "case_revision": 4},
		{"kind": "visual", "stage": "desktop", "case_id": "screen", "catalogue_revision": strings.Repeat("a", 64)},
	}}
	mixed["timeout"] = 1
	request("save", mixed, 400)
	delete(mixed, "timeout")
	pair := request("save", mixed, 200).Case
	if pair == nil || !mixedCaseID.MatchString(pair.ID) || pair.Revision != 1 || pair.Script != "" || !bytes.Contains(pair.Commands, []byte("screen")) {
		t.Fatalf("lost mixed references: %+v", pair)
	}
	mixedKey := map[string]any{"id": pair.ID, "revision": 1}
	request("lookup", mixedKey, 400)
	mixed["id"], mixed["revision"] = pair.ID, 1
	if updated := request("save", mixed, 200).Case; updated.Revision != 2 || !bytes.Equal(updated.Commands, pair.Commands) {
		t.Fatal(updated)
	}
	request("save", mixed, 409)
	request("delete", mixedKey, 409)
	mixedKey["revision"] = 2
	request("delete", mixedKey, 200)

	const history = `{"case":"` + legacyID + `","case_revision":4,"exit_code":0}`
	if _, err := conn.ExecContext(ctx, "INSERT INTO tasks (id,kind,state,result) VALUES ('fixture-task','board-test','completed',?)", history); err != nil {
		t.Fatal(err)
	}
	request("delete", map[string]any{"id": "rtc-wake", "revision": 4}, 400)
	request("delete", map[string]any{"id": legacyID}, 400)
	request("delete", map[string]any{"id": legacyID, "revision": 4, "name": "Updated"}, 400)
	request("delete", map[string]any{"id": legacyID, "revision": 3}, 409)
	request("lookup", map[string]any{"id": legacyID, "revision": 4}, 200)
	deletion := map[string]any{"id": legacyID, "revision": 4}
	removed := request("delete", deletion, 200)
	if removed == nil || removed.Deleted == nil || *removed.Deleted != (shellCaseVersion{ID: legacyID, Revision: 4}) {
		t.Fatalf("wrong deletion receipt: %+v", removed)
	}
	request("delete", deletion, 409)
	request("lookup", deletion, 409)
	remaining := request("list", nil, 200)
	if remaining == nil || remaining.Cases == nil || len(*remaining.Cases) != 1 || (*remaining.Cases)[0].ID != created.Case.ID {
		t.Fatalf("wrong remaining cases: %+v", remaining)
	}
	var storedHistory string
	if err := conn.QueryRowContext(ctx, "SELECT result FROM tasks WHERE id='fixture-task'").Scan(&storedHistory); err != nil || storedHistory != history {
		t.Fatalf("deletion changed the saved result: %s, %v", storedHistory, err)
	}
}
