package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func batchTargets(n int, task bool) ([]Object, []any) {
	devices := make([]Object, n)
	targets := make([]any, n)
	for i := range n {
		key, conn := fmt.Sprintf("board-%d", i), fmt.Sprintf("current-%d", i)
		devices[i] = Object{"key": key, "connection_id": conn, "serial": "SN-" + key}
		entry := Object{"device": key, "connection_id": conn}
		if task {
			entry["request_id"] = "request-" + key
		}
		targets[i] = entry
	}
	return devices, targets
}

func TestBatchValidationPrecedesIO(t *testing.T) {
	s := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected access", r.URL.Path)
	})).Session("Bearer sample", "web", "")
	_, tooMany := batchTargets(21, false)
	_, targets := batchTargets(2, true)
	_, repeated := batchTargets(2, true)
	repeated[1].(Object)["request_id"] = repeated[0].(Object)["request_id"]
	_, invalidLogin := batchTargets(2, true)
	invalidLogin[1].(Object)["login_os"] = "guess"
	for _, tc := range []struct {
		name string
		args Object
	}{
		{"send_input", Object{"targets": tooMany}},
		{"send_input", Object{"targets": []any{}}},
		{"send_input", Object{"targets": []any{Object{"device": "key"}}}},
		{"send_input", Object{"targets": []any{Object{"device": "key", "connection_id": "live", "data": "override"}}}},
		{"execute_adb_command", Object{"targets": repeated}},
		{"execute_session_command", Object{"targets": repeated, "channel": "serial", "command": "true"}},
		{"execute_session_command", Object{"targets": tooMany, "channel": "adb", "command": "true"}},
		{"execute_adb_command", Object{"targets": []any{targets[0], targets[0]}}},
		{"execute_adb_command", Object{"targets": targets, "execution_lease": Object{}}},
		{"run_local_test_case", Object{"device": "mixed", "targets": targets}},
		{"run_team_test_case", Object{"targets": targets, "script_sha256": strings.Repeat("a", 64)}},
		{"start_task", Object{"targets": targets, "kind": "hardware-reset"}},
		{"start_task", Object{"targets": targets, "kind": "identify", "resolve_flash_target": true}},
		{"start_task", Object{"targets": targets, "kind": "identify", "login_os": "ubuntu"}},
		{"start_task", Object{"targets": invalidLogin, "kind": "identify"}},
		{"start_flash", Object{"targets": targets}},
	} {
		if _, err := s.Batch(t.Context(), tc.name, tc.args); err == nil {
			t.Error("accepted invalid batch", tc.name)
		}
	}
}

func TestBatchInputBoundedAndIndependent(t *testing.T) {
	devices, targets := batchTargets(20, false)
	targets[17].(Object)["connection_id"] = "previous"
	var active, reads, sends atomic.Int32
	ready := make(chan struct{})
	s := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/devices" {
			reads.Add(1)
			json.NewEncoder(w).Encode(Object{"devices": devices})
			return
		}
		var fields Object
		if r.URL.Path != "/api/session-send" || json.NewDecoder(r.Body).Decode(&fields) != nil ||
			fields["data"] != "好\r" || fields["sid"] != "serial" || fields["key"] == "board-17" ||
			fields["serial"] != "SN-"+str(fields, "key") || fields["connection_id"] != "current-"+strings.TrimPrefix(str(fields, "key"), "board-") {
			t.Error("wrong input or attachment", fields)
		}
		defer active.Add(-1)
		if active.Add(1) > 4 {
			t.Error("too many concurrent sends")
		}
		if sends.Add(1) == 4 {
			close(ready)
		}
		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			t.Error("input was serialized")
		}
		if fields["key"] == "board-3" {
			w.WriteHeader(503)
			json.NewEncoder(w).Encode(Object{"ok": false, "code": "input-audit-unavailable"})
			return
		}
		if fields["key"] == "board-4" {
			w.WriteHeader(503)
			json.NewEncoder(w).Encode(Object{"ok": false, "code": "input-audit-unavailable", "outcome": "not-issued",
				"error": "input audit unavailable; nothing was sent", "written": 1})
			return
		}
		written := 4
		if fields["key"] == "board-2" {
			written--
		}
		json.NewEncoder(w).Encode(Object{"ok": true, "written": written})
	})).Session("Bearer sample", "web", "")
	rows, err := s.Batch(t.Context(), "send_input", Object{"targets": targets, "data": "好", "enter": true,
		"connection_id": "", "control_id": "", "execution_lease": nil, "sid": "serial"})
	if err != nil || len(rows) != 20 || reads.Load() != 1 || sends.Load() != 19 {
		t.Fatalf("rows=%d reads=%d sends=%d err=%v", len(rows), reads.Load(), sends.Load(), err)
	}
	for i, row := range rows {
		wantError := i == 2 || i == 3 || i == 4 || i == 17
		if row.Data["device"] != targets[i].(Object)["device"] || (row.Err != nil) != wantError {
			t.Errorf("unexpected row %d: %v %v", i, row.Data, row.Err)
		}
	}
	var f *Failure
	if !errors.As(rows[2].Err, &f) || f.Detail["outcome"] != "unknown" || rows[2].Data["written"] != int64(3) {
		t.Error("short write not preserved")
	}
	if !errors.As(rows[3].Err, &f) || !f.Rejected || rows[3].Data["outcome"] != "not-issued" {
		t.Error("pre-write rejection reported as uncertain")
	}
	if !errors.As(rows[4].Err, &f) || f.Rejected || f.Detail["outcome"] != "unknown" || rows[4].Data["outcome"] != "unknown" ||
		strings.Contains(f.Error(), "nothing was sent") || strings.Contains(str(f.Detail, "error"), "nothing was sent") {
		t.Error("conflicting receipt reported as safe to retry")
	}
}

func TestBatchTaskReconcilesOnlyOriginal(t *testing.T) {
	for name, kind := range map[string]string{
		"execute_adb_command": "adb-command", "run_team_test_case": "team-plan", "run_local_test_case": "board-test",
	} {
		t.Run(name, func(t *testing.T) {
			devices, targets := batchTargets(4, true)
			var posts, lookups atomic.Int32
			s := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				key := r.URL.Query().Get("key")
				switch r.URL.Path {
				case "/api/devices":
					json.NewEncoder(w).Encode(Object{"devices": devices})
					return
				case "/api/capabilities":
					io.WriteString(w, strings.Replace(durable, "adb-command", `adb-command","board-test`, 1))
					return
				case "/api/task-start":
					posts.Add(1)
					var body Object
					if json.NewDecoder(r.Body).Decode(&body) != nil {
						t.Error("invalid task")
					}
					key = str(body, "key")
					if body["request_id"] != "request-"+key || body["serial"] != "SN-"+key ||
						body["connection_id"] != "current-"+strings.TrimPrefix(key, "board-") ||
						(body["source"] == "titanx") != (kind == "team-plan") ||
						kind == "adb-command" && body["command"] != "uname" ||
						kind != "adb-command" && (body["kind"] != "board-test" || body["case"] != "saved") {
						t.Error("wrong task", body)
					}
					if key == "board-0" {
						w.WriteHeader(503)
						io.WriteString(w, "{}")
						return
					}
				case "/api/task":
					lookups.Add(1)
					if key != "board-0" || r.URL.Query().Get("request_id") != "request-board-0" {
						t.Error("unrelated lookup")
					}
				default:
					t.Error("unexpected request", r.URL.Path)
					return
				}
				conn := "current-" + strings.TrimPrefix(key, "board-")
				if key == "board-1" {
					conn = "replaced"
				}
				task := Object{
					"id": strings.Repeat("a", 24), "request_id": "request-" + key, "kind": kind,
					"state": "running", "outcome": "not-issued", "board_targets": []string{"SN-" + key},
					"targets": []Object{{"serial": "SN-" + key, "connection_id": conn}},
				}
				switch key {
				case "board-2":
					task["state"], task["outcome"] = "failed", "unknown"
				case "board-3":
					task["state"], task["outcome"] = "completed", "verified"
				}
				json.NewEncoder(w).Encode(Object{"task": task})
			})).Session("Bearer sample", "web", "")
			args := Object{"targets": targets}
			if kind == "adb-command" {
				args["command"] = "uname"
			} else {
				args["case_id"] = "saved"
			}
			rows, err := s.Batch(t.Context(), name, args)
			if err != nil || len(rows) != 4 || posts.Load() != 4 || lookups.Load() != 1 {
				t.Fatalf("err=%v posts=%d lookups=%d", err, posts.Load(), lookups.Load())
			}
			var f *Failure
			if rows[0].Data["pending"] != true || rows[0].Data["ok"] != true ||
				!errors.As(rows[1].Err, &f) || f.Detail["outcome"] != "unknown" ||
				rows[2].Data["ok"] != false || obj(rows[2].Data, "task")["state"] != "failed" ||
				rows[3].Data["ok"] != true || rows[3].Data["pending"] != false {
				t.Fatal(rows)
			}
		})
	}
}

func TestBatchCancellationAndTerminalStatus(t *testing.T) {
	devices, targets := batchTargets(5, false)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	s := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/devices" {
			t.Error("dispatch after cancellation")
		}
		stop()
		json.NewEncoder(w).Encode(Object{"devices": devices})
	})).Session("Bearer sample", "web", "")
	rows, err := s.Batch(ctx, "send_input", Object{"targets": targets, "data": "x"})
	if err == nil {
		for _, row := range rows {
			if row.Err == nil {
				t.Fatal("cancelled row counted as sent")
			}
		}
	}
	for _, status := range []int{0, 1} {
		data := Object{}
		reply := Object{"outcome": "observed", "exit_code": status, "stdout": strings.Repeat("好", 9000)}
		if err := batchResult(data, reply, "execute_terminal_command", batchItem{}, false); err != nil ||
			data["ok"] != (status == 0) || data["output_truncated"] != true || len([]rune(str(data, "stdout"))) != 8192 {
			t.Fatalf("wrong receipt for exit status %d", status)
		}
	}
}
