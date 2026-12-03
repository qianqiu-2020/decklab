//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestStationRegistryShellCaseLibraryKeepsTheSavedRevision(t *testing.T) {
	ctx := t.Context()
	conn, _ := desktopFixture(t)
	const legacyID = "shell-1234567890abcdef12345678"
	if _, err := conn.ExecContext(ctx, `CREATE TABLE board_test_cases (
		id TEXT PRIMARY KEY,name TEXT NOT NULL,script TEXT NOT NULL,timeout INTEGER NOT NULL,
		revision INTEGER NOT NULL,commands TEXT NOT NULL DEFAULT '[]');
		INSERT INTO board_test_cases VALUES (?, 'Legacy', 'true', 180, 3, '[]')`, legacyID); err != nil {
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
	request("lookup", map[string]any{"id": legacyID, "revision": 4}, 200)
}
