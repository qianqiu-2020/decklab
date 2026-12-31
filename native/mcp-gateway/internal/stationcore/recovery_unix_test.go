//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestRecoveryCurrentReceiptOnly(t *testing.T) {
	f := apiStation(t, false)
	args := f.serialArgs(t)
	id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	f.readWire(t, id, "\r")
	f.v.feed(t, "root@fixture:~# ")
	f.readWire(t, id, "}\r")
	task := f.call(t, "task?id="+id, nil, 200)["task"].(object)
	body := object{"id": id, "expected_updated": task["updated"], "reason": "fixture operation interrupted", "force": true}
	f.call(t, "task-recovery", body, 409)
	f.call(t, "task-cancel", object{"id": id}, 200)
	row := f.waitJob(t, id)
	f.call(t, "task-recovery", body, 409)
	delete(body, "force")
	body["expected_updated"] = row["updated"]
	f.call(t, "task-recovery", body, 400)
	body["process_stopped_confirmed"] = true
	attempt := func(maintainer string, want int) object {
		t.Helper()
		b, _ := json.Marshal(body)
		req, e := http.NewRequest("POST", f.server.URL+"/api/task-recovery", bytes.NewReader(b))
		if e != nil {
			t.Fatal(e)
		}
		if maintainer != "" {
			req.Header.Set("X-DeckLab-Recovery-Maintainer", maintainer)
		}
		resp, e := f.client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		var got object
		if e = json.NewDecoder(resp.Body).Decode(&got); e != nil || resp.StatusCode != want {
			t.Fatalf("recovery: want %d got %d %v", want, resp.StatusCode, got["error"])
		}
		return got
	}
	attempt("", 403)
	attempt(`{"actor":"collaborator/1234567812345678","serial":"BOARD-2"}`, 403)
	operator := `{"actor":"collaborator/1234567812345678","serial":""}`
	confirmed := attempt(operator, 200)
	if confirmed["recovered_by"] != "collaborator/1234567812345678" || confirmed["audit_pending"] != nil {
		t.Fatal("missing audit actor")
	}
	recovered := confirmed["task"].(object)
	receipt := recovered["result"].(object)
	if receipt["recovery_confirmation"] == nil || receipt["cleanup_confirmed"] != false || recovered["outcome"] != row["outcome"] {
		t.Fatal("original outcome changed")
	}
	attempt(operator, 409)
	f.expect(t, "")
}
func TestRecoveryActorAndBoardScope(t *testing.T) {
	who := "shared-agent/0123456789abcdef"
	f := apiStation(t, false)
	r := request{ctx: t.Context(), actor: who}
	raw := `{"actor":"shared-agent/0123456789abcdef","serial":"BOARD-1"}`
	for _, v := range []string{"{}", strings.Replace(raw, "shared-agent", "collaborator", 1), strings.Replace(raw, "BOARD-1", "BOARD-1\",\"serial\":\"", 1)} {
		if r.readPrincipal(v) == nil {
			t.Fatal("invalid authority")
		}
	}
	if err := r.readPrincipal(raw); err != nil {
		t.Fatal(err)
	}
	if r.principal.covers(nil) || r.principal.covers([]string{"BOARD-1", "OTHER"}) || !r.principal.covers([]string{"BOARD-1"}) {
		t.Fatal("board scope")
	}
	if err := f.s.authorizeRecovery(r, []string{"BOARD-1"}, "", "fleet/example"); err == nil {
		t.Fatal("recovered center allocation")
	}
}

func TestBoardRecoveryDistinguishesSerialKeyboardFromTaskHold(t *testing.T) {
	f := apiStation(t, false)
	const path = "input-owner?serial=BOARD-1"
	input := object{"serial": "BOARD-1", "connection_id": f.a.id, "client_id": "tab-a"}
	keyboard := child(f.call(t, "input-claim", input, 200), "input_owner")
	board := child(f.call(t, "input-claim", object{"serial": "BOARD-1", "connection_id": f.a.id, "client_id": "tab-a", "scope": "board"}, 200), "input_owner")
	row := f.call(t, "devices?session_activity=1", nil, 200)["devices"].([]any)[0].(object)
	if child(row, "input_owner")["id"] != board["id"] || child(row, "serial_input_owner")["id"] != keyboard["id"] || row["task_busy"] != false {
		t.Fatal("the directory must report both owners and task activity independently")
	}
	req := object{"serial": "BOARD-1", "scope": "board", "expected_generation": board["generation"], "process_stopped_confirmed": true, "reason": "fixture idle"}
	busy := f.call(t, "input-release", req, 423)
	if busy["code"] != "serial-input-held" || busy["blocking_task_id"] != nil {
		t.Fatalf("keyboard conflict was misreported as a task: %v", busy)
	}
	if child(f.call(t, path, nil, 200), "input_owner")["state"] != "recovery" || child(f.call(t, path+"&scope=serial", nil, 200), "input_owner")["id"] != keyboard["id"] {
		t.Fatal("failed recovery changed owners")
	}
	input["id"] = keyboard["id"]
	input["client_id"] = "another-tab"
	f.call(t, "input-release", input, 403)
	input["client_id"] = "tab-a"
	f.call(t, "input-release", input, 200)
	if child(f.call(t, path, nil, 200), "input_owner")["state"] != "recovery" {
		t.Fatal("returning keyboard retired board lease")
	}
	f.call(t, "input-release", req, 200)
	if f.call(t, path, nil, 200)["input_owner"] != nil || f.call(t, path+"&scope=serial", nil, 200)["input_owner"] != nil {
		t.Fatal("input still owned")
	}
	f.expect(t, "")
}
