//go:build decklab_registry_slice

package stationcore

import (
	"testing"
	"time"
)

func TestBatchSlotLifecycle(t *testing.T) {
	for _, mode := range []string{"any", "wired", "rotate", "offline", "lost", "cancel", "silent", "two", "placeholder", "ambiguous", "pair"} {
		t.Run(mode, func(t *testing.T) {
			f, req, issued := slotSetup(t, mode)
			body := object{"request_id": req["request_id"], "revision": req["revision"], "scan": req["scan"], "slots": []string{req["slot"].(string)}, "allow_agent": false}
			if mode == "pair" {
				f.call(t, "identify-batch", body, 409)
				if issued.Load() != 0 {
					t.Fatal("unsupported reader reset")
				}
				return
			}
			id := text(child(f.call(t, "identify-batch", body, 200), "task"), "id")
			if mode == "cancel" {
				for end := time.Now().Add(1 * time.Second); issued.Load() == 0 && time.Now().Before(end); {
					time.Sleep(time.Millisecond)
				}
				time.Sleep(50 * time.Millisecond)
				f.call(t, "task-cancel", object{"id": id}, 200)
			}
			task := f.waitJob(t, id)
			result := child(task, "result")
			entries, _ := result["slots"].([]any)
			if len(entries) != 1 {
				t.Fatalf("missing slots %v %v %v", task["state"], task["error"], result)
			}
			row := entries[0].(object)
			ok := task["state"] == "completed" && row["status"] == "failed"
			switch mode {
			case "wired", "any", "rotate":
				status, sn := "bound", "BOARD-1"
				if mode == "rotate" {
					status, sn = "rotated", "BOARD-2"
				}
				v, err := f.s.selectView("", sn, "")
				ok = task["state"] == "completed" && row["status"] == status && row["serial"] == sn && child(row, "slot_binding")["state"] == "saved" && err == nil && v.live() && child(row, "identity")["connection_id"] == v.connection()
				if mode == "rotate" && v.a == f.a {
					t.Fatal("reused old attachment")
				}
				if v.live() {
					routes := f.s.boardControls(sn, "decklab-mcp")
					if len(routes) > 0 {
						t.Error("agent permission was enabled")
					}
				}
			case "lost":
				ok = task["state"] == "failed" && result["cleanup_confirmed"] == false
			case "cancel":
				ok = task["state"] == "cancelled" && result["cleanup_confirmed"] == true
			}
			if !ok {
				t.Fatalf("unexpected %s state=%v error=%v row=%v result=%v", mode, task["state"], task["error"], row["status"], result)
			}
			if replay := child(f.call(t, "identify-batch", body, 200), "task"); replay["id"] != id {
				t.Fatal(replay)
			}
			if mode != "offline" && issued.Load() != 1 {
				t.Error("dispatches", issued.Load())
			}
			body["allow_agent"] = true
			f.call(t, "identify-batch", body, 409)
		})
	}
}
