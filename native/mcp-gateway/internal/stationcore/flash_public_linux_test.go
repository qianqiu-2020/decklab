//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationweb"
)

func TestFlashPublicReceipts(t *testing.T) {
	f := apiStation(t, false)
	var calls atomic.Int32
	d := f.diskSetup(t, func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if op == "check-plan" {
			calls.Add(1)
		}
		return imageFixture(t, op, q)
	})
	file := f.stageNamed(t, "fixture.img", []byte("sealed"))
	q := planInput(d, text(file, "id"))
	requestID := randomID()
	q["request_id"] = requestID
	id := text(child(f.call(t, "flash-plan", q, 202), "task"), "id")
	row := f.waitJob(t, id)
	if row["state"] != "completed" {
		t.Fatal(row["state"], row["error"])
	}
	check := func(details object) {
		t.Helper()
		data, err := json.Marshal(details)
		if err != nil || details["request_id"] != requestID || details["preview_progress"] == nil || bytes.Contains(data, []byte(f.s.config.Base)) || bytes.Contains(data, []byte("workspace")) {
			t.Fatal("incomplete or private task details")
		}
	}
	checkRow := func(row object) {
		t.Helper()
		if row["id"] != id || row["request_id"] != requestID {
			t.Fatal("different receipt")
		}
		check(child(row, "flash"))
	}
	checkList := func(reply object) {
		t.Helper()
		rows, _ := reply["tasks"].([]any)
		for _, item := range rows {
			row, _ := item.(object)
			if row["id"] == id {
				checkRow(row)
				return
			}
		}
		t.Fatal("missing receipt")
	}
	for _, endpoint := range []string{"task?id=" + id, "task?request_id=" + requestID} {
		checkRow(child(f.call(t, endpoint, nil, 200), "task"))
	}
	checkList(f.call(t, "tasks?history=flash", nil, 200))
	check(child(f.call(t, "flash-events?id="+id+"&after=0", nil, 200), "details"))
	checkRow(child(f.call(t, "flash-plan", q, 202), "task"))
	if calls.Load() != 1 {
		t.Fatal("preview repeated")
	}

	// Use the MCP adapter through the actual Web handler and collector.
	store := f.s.grants
	link, closeLink := stationweb.DemoLink(t.Context(), f.s)
	defer closeLink()
	secret := randomID()
	web, e := stationweb.New(stationweb.Config{Store: store, Password: secret, RequireLogin: true, Backend: link, StaticRoot: t.TempDir()})
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(web)
	defer server.Close()
	api, e := stationapi.Local(server.URL)
	if e != nil {
		t.Fatal(e)
	}
	session := api.Session("Bearer "+secret, "web", "")
	for _, args := range []object{{"task_id": id}, {"request_id": requestID}} {
		reply, e := session.GetTask(t.Context(), stationapi.Attachment{}, args)
		if e != nil {
			t.Fatal(e)
		}
		checkRow(child(reply, "task"))
	}
	reply, e := session.ListTasks(t.Context(), stationapi.Attachment{}, object{"category": "flashing"})
	if e != nil {
		t.Fatal(e)
	}
	rows := reply["tasks"].([]any)
	if len(rows) == 0 || rows[0].(object)["id"] != id || rows[0].(object)["request_id"] != requestID ||
		child(rows[0].(object), "flash")["preview_progress"] != nil {
		t.Fatal("summary lost identity or included full preview")
	}
	reply, e = session.ListTasks(t.Context(), stationapi.Attachment{}, object{"category": "flashing", "compact": false})
	if e != nil {
		t.Fatal(e)
	}
	checkList(reply)
	reply, e = session.Flash(t.Context(), "get_flash_events", object{"task_id": id})
	if e != nil {
		t.Fatal(e)
	}
	check(child(reply, "details"))
	if _, exists := reply["task_id"]; exists {
		t.Fatal("the original event response changed")
	}
	page, e := session.Flash(t.Context(), "get_flash_events", object{"task_id": id, "compact": true, "limit": json.Number("1")})
	if e != nil || page["task_id"] != id || page["state"] != row["state"] || page["outcome"] != row["outcome"] ||
		page["error"] != row["error"] || child(page, "details")["request_id"] != requestID || child(page, "details")["preview_progress"] != nil {
		t.Fatal("compact events lost task identity or repeated preview details", page, e)
	}
	withTask := f.call(t, "flash-events?id="+id+"&include_task=1", nil, 200)
	if withTask["task_id"] != id || withTask["state"] != row["state"] || withTask["outcome"] != row["outcome"] || withTask["error"] != row["error"] {
		t.Fatal("HTTP page did not include the original task status")
	}
	check(child(withTask, "details"))

	t.Run("serial-bound capability query keeps the original role", func(t *testing.T) {
		// An older all-devices grant has no maintainer role. Only the caller
		// can supply the expected serial because the grant has no fixed board.
		token, grant, err := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "all"})
		if err != nil {
			t.Fatal(err)
		}
		client := api.Session("Bearer "+token, grant.Actor, "")
		target := object{"target_id": d["target_id"], "target_generation": d["target_generation"]}
		args := object{"target": target}
		for _, sn := range []string{"", "OTHER", "BOARD-1"} {
			if sn != "" {
				target["serial"] = sn
			}
			caps, err := client.Flash(t.Context(), "flash_capabilities", args)
			var failure *stationapi.Failure
			if sn != "BOARD-1" {
				if !errors.As(err, &failure) || failure.Status != 403 {
					t.Fatalf("unverified target accepted: %v", err)
				}
			} else if err != nil || caps["board_serial"] != sn || caps["supported"] != false {
				t.Fatalf("unexpected capabilities for original role: %v", err)
			}
		}
		probe, err := client.Flash(t.Context(), "probe_flash_target", args)
		if err != nil || child(probe, "target")["serial"] != "BOARD-1" {
			t.Fatalf("probe with the verified target: %v", err)
		}
		_, err = client.Flash(t.Context(), "preview_flash", object{"target": target, "request_id": randomID(), "artifact_id": file["id"], "mode": "full", "binding_revision": 1})
		var failure *stationapi.Failure
		if !errors.As(err, &failure) || failure.Status != 403 || calls.Load() != 1 {
			t.Fatalf("capability lookup must not enable preview: %v", err)
		}
	})

	for _, query := range []stationtask.ReceiptQuery{{Actor: "web", TaskID: &id}, {Actor: "web", RequestID: &requestID}, {Actor: "web", Limit: 20, FlashHistory: true}} {
		res, e := f.s.registry.Receipt(t.Context(), query)
		if e != nil {
			t.Fatal(e)
		}
		data, e := json.Marshal(res)
		if e != nil || !bytes.Contains(data, []byte(f.s.config.Base)) {
			t.Fatal("private receipt lost workspace")
		}
	}
}

func TestFlashPublicNested(t *testing.T) {
	id := randomID()
	task := &stationtask.TaskReceipt{RequestID: &id, Flash: json.RawMessage(`{"request_id":"old","workspace":"hidden","payload":[{"source_workspaces":["hidden"],"files":[],"receipt_path":"hidden","size":9007199254740993}]}`)}
	m := object{"artifacts": []object{{"preparation_task": task}}, "downloads": []any{task}, "device": object{"flash": object{"workspace": "other"}}}
	nested, _ := json.Marshal(object{"preparation_task": task})
	m["task"] = &stationtask.TaskReceipt{Kind: "image-download", Result: nested}
	before, _ := json.Marshal(m)
	w := httptest.NewRecorder()
	respond(w, 200, m, nil)
	delete(m, "ok")
	after, _ := json.Marshal(m)
	b := w.Body.Bytes()
	if w.Code != 200 || bytes.Contains(b, []byte("hidden")) || bytes.Count(b, []byte(id)) != 6 || bytes.Count(b, []byte("9007199254740993")) != 3 || !bytes.Contains(b, []byte("other")) || !bytes.Equal(before, after) {
		t.Fatal("invalid nested task projection")
	}
	task.Flash = json.RawMessage(`["hidden"]`)
	w = httptest.NewRecorder()
	respond(w, 200, m, nil)
	if w.Code != 500 || bytes.Contains(w.Body.Bytes(), []byte("hidden")) {
		t.Fatal("malformed task exposed")
	}
}
