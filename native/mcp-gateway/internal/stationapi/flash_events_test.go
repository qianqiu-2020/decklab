package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestFlashEventCursor(t *testing.T) {
	// Simulate retained audit events around discarded progress records.
	row := func(n string) Object { return Object{"event": "command", "cursor": json.Number(n)} }
	makePage := func(rows ...any) Object { return Object{"events": rows, "gap": false, "has_more": false} }
	for _, compact := range []bool{false, true} {
		page, err := flashEventPage(makePage(row("1"), row("2"), row("35")), taskID, 0, 2, compact)
		if err != nil || page["next_after"] != json.Number("2") || page["has_more"] != true || page["truncated_before"] != false {
			t.Fatal(page, err)
		}
		page, err = flashEventPage(makePage(row("35"), row("38")), taskID, 2, 2, compact)
		if err != nil || page["next_after"] != json.Number("38") || page["has_more"] != false || page["truncated_before"] != true {
			t.Fatal(page, err)
		}
		page, err = flashEventPage(makePage(row("1"), row("35")), taskID, 0, 2, compact)
		if err != nil || page["truncated_before"] != true || len(list(page, "events")) != 2 {
			t.Fatal("missed an internal gap", page, err)
		}
		page, err = flashEventPage(makePage(row("9007199254740993")), taskID, 9007199254740992, 1, compact)
		if err != nil || page["next_after"] != json.Number("9007199254740993") || page["truncated_before"] != false {
			t.Fatal("cursor lost precision", page, err)
		}
	}
	for _, invalid := range []Object{
		makePage(row("1"), row("1")), makePage(row("4"), row("2")), makePage(row("0")), makePage(Object{"event": "progress"}),
		{"events": []any{}, "has_more": true}, {"events": []any{}, "task_id": generation},
	} {
		if out, err := flashEventPage(invalid, taskID, 0, 20, true); err == nil || out != nil {
			t.Fatal("accepted invalid cursor or task", out)
		}
	}
}

func TestCompactFlashEventBounds(t *testing.T) {
	long := strings.Repeat("失败", 2048)
	events := make([]any, 100)
	for i := range events {
		events[i] = Object{"event": "sequence-step", "cursor": i + 1, "error": long, "reply": long, "status": "failed"}
	}
	events[0].(Object)["exit_status"] = nil
	raw, err := json.Marshal(Object{"events": events, "task_id": taskID, "state": "failed", "outcome": "unknown", "error": long,
		"details": Object{"plan": long, "lease_released": false, "component_results": Object{
			"nor":    Object{"write_result": "completed", "verify_result": "verified", "output": long},
			"system": Object{"write_result": "unknown", "verify_result": "not-completed"}},
			"failure": Object{"step": 2, "error": long, "write_started": false}}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	first, err := flashEventPage(data, taskID, 0, 100, true)
	if err != nil {
		t.Fatal(err)
	}
	details := obj(first, "details")
	parts := obj(details, "component_results")
	event := list(first, "events")[0].(Object)
	if details["lease_released"] != false || obj(parts, "nor")["verify_result"] != "verified" || has(obj(parts, "nor"), "output") ||
		obj(parts, "system")["write_result"] != "unknown" || !has(event, "exit_status") || event["exit_status"] != nil || has(event, "done") {
		t.Fatal("lost per-medium evidence or misreported an unknown exit")
	}
	failure := obj(details, "failure")
	n := len(list(first, "events"))
	next, _ := number64(first, "next_after")
	encoded, _ := json.Marshal(first)
	if len(encoded) > 12<<10 || n == 0 || n >= 100 || int64(n) != next || first["has_more"] != true ||
		first["text_truncated"] != true || failure["text_truncated"] != true || failure["write_started"] != false ||
		!strings.HasPrefix(long, str(failure, "error")) || first["outcome"] != "unknown" || first["truncated_before"] != false {
		t.Fatalf("incorrect byte-limited page, %d events / %d bytes", n, len(encoded))
	}
	data["events"] = list(data, "events")[n:]
	second, err := flashEventPage(data, taskID, next, 1, true)
	if err != nil || list(second, "events")[0].(Object)["text_truncated"] != true || second["truncated_before"] != false ||
		str(obj(obj(data, "details"), "failure"), "error") != long {
		t.Fatal("continuation dropped an event or modified the original error")
	}
}

func TestCompactFlashEventWait(t *testing.T) {
	for _, scenario := range []string{"terminal", "new-event", "timeout", "cancel", "legacy", "wrong-id", "missing-task", "forbidden"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				polls, reads := 0, 0
				api := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					q := r.URL.Query()
					if r.Method != "GET" || q.Get("id") != taskID || q.Get("serial") != serial || q.Get("target_id") != generation {
						t.Fatal("changed flash task, USB scope or request method", r.URL)
					}
					if r.URL.Path == "/api/task" {
						reads++
						if q.Has("target_generation") || q.Has("include_task") {
							t.Fatal("legacy lookup used a live USB generation")
						}
						if scenario == "missing-task" {
							w.WriteHeader(404)
							return
						}
						id := taskID
						if scenario == "wrong-id" {
							id = generation
						}
						json.NewEncoder(w).Encode(Object{"task": Object{"id": id, "state": "interrupted", "outcome": "unknown", "error": "original"}})
						return
					}
					if r.URL.Path != "/api/flash-events" || q.Get("after") != "5" || q.Get("include_task") != "1" || q.Get("target_generation") != taskID {
						t.Fatal("changed flash event selection", r.URL)
					}
					polls++
					page := Object{"events": []any{}, "task_id": taskID, "state": "running", "outcome": "issued", "next_after": 5}
					switch scenario {
					case "legacy", "wrong-id", "missing-task":
						page = Object{"events": []any{}, "next_after": 5}
						if scenario == "legacy" && polls == 2 {
							page["events"], page["next_after"] = []Object{{"event": "executor-error", "cursor": 6}}, 6
						}
					case "forbidden":
						w.WriteHeader(403)
						return
					case "cancel":
						cancel()
					case "terminal":
						if polls == 2 {
							page["state"], page["outcome"] = "failed", "unknown"
						}
					case "new-event":
						if polls == 2 {
							page["events"], page["next_after"] = []Object{{"event": "phase", "cursor": 6}}, 6
						}
					}
					json.NewEncoder(w).Encode(page)
				}))
				start := time.Now()
				result, err := api.Session("Bearer fixture", "web", caller).Flash(ctx, "get_flash_events", Object{
					"task_id": taskID, "after": json.Number("5"), "wait_seconds": json.Number("60"), "compact": true,
					"target": Object{"target_id": generation, "target_generation": taskID, "serial": serial},
				})
				switch scenario {
				case "cancel", "forbidden", "wrong-id", "missing-task":
					if err == nil || result != nil || scenario == "wrong-id" && !errors.Is(err, errReceipt) ||
						(scenario == "forbidden" || scenario == "cancel") && reads > 0 {
						t.Fatalf("invalid fallback after %s: %v %v", scenario, err, result)
					}
					return
				case "legacy":
					if reads != 1 || polls != 2 || result["next_after"] != json.Number("6") || result["state"] != "interrupted" || result["error"] != "original" || result["outcome"] != "unknown" {
						t.Fatal("lost original task state", result, err)
					}
				case "terminal":
					if reads != 0 || polls != 2 || result["state"] != "failed" || result["outcome"] != "unknown" || result["timed_out"] != nil {
						t.Fatal("missed terminal receipt", result, err)
					}
				case "new-event":
					if reads != 0 || polls != 2 || result["next_after"] != json.Number("6") || result["state"] != "running" {
						t.Fatal("missed live event", result, err)
					}
				case "timeout":
					if time.Since(start) != 45*time.Second || reads != 0 || result["timed_out"] != true || result["next_after"] != json.Number("5") {
						t.Fatal("incorrect long-poll deadline", time.Since(start), result, err)
					}
				}
				if err != nil || result["task_id"] != taskID {
					t.Fatal(result, err)
				}
			})
		})
	}
}
