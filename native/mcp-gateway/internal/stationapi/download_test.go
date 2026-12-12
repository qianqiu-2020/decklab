package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	caller     = "mcpc-12345678abcdef12"
	taskID     = "aabbccddeeff001122334455"
	generation = "ffffffffffff000000000000"
	serial     = "MY-BOARD"
	request    = "request-123"
)

func httpStation(t *testing.T, fn http.HandlerFunc) *Session {
	t.Helper()
	listener := httptest.NewServer(fn)
	t.Cleanup(listener.Close)
	srv, err := Local(listener.URL)
	if err != nil {
		t.Fatal(err)
	}
	return srv.Session("Bearer fixture", "web", caller)
}

func TestLocalOnly(t *testing.T) {
	for _, target := range []string{"http://example.test:80", "http://192.0.2.9:3001", "http://127.0.0.1:80/path", "http://127.0.0.1:80?",
		"http://127.0.0.1:80#x", "http://user@127.0.0.1:80", "http://0.0.0.0:80", "http://127.0.0.1", "https://127.0.0.1:80"} {
		if _, err := Local(target); err == nil {
			t.Error(target)
		}
	}
	if _, err := Local("http://[::1]:9999"); err != nil {
		t.Fatal(err)
	}
}

func TestNoDispatchWithoutExactScanAndCaller(t *testing.T) {
	var posts atomic.Int32
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) { posts.Add(1); w.WriteHeader(403) })
	d := Download{Request: request, Scan: "live", Revision: "version", Slot: "controller/2"}
	scan := Object{"scan": d.Scan, "revision": d.Revision, "slots": []any{
		Object{"key": d.Slot, "present": true, "serial": serial, "slot_digest": "digest", "name": "Controller"},
	}}
	ctx := context.Background()
	if _, err := s.DownloadBoard(ctx, d, true); err == nil {
		t.Error("no scan")
	}
	s.server.scans.remember(caller, scan)
	for _, key := range []string{"scan", "revision", "slot", "caller", "role", "request"} {
		test, session := d, *s
		switch key {
		case "scan":
			test.Scan = "old"
		case "revision":
			test.Revision = "next"
		case "slot":
			test.Slot = "controller/3"
		case "caller":
			session.caller = "other"
		case "role":
			session.actor = "guest"
		case "request":
			test.Request = "?"
		}
		if _, err := session.DownloadBoard(ctx, test, true); err == nil {
			t.Error(key)
		}
	}
	stale, cancel := context.WithCancel(ctx)
	cancel()
	result, err := s.DownloadBoard(stale, d, true)
	if err != nil || result["started"] != false || result["timed_out"] != true {
		t.Fatal(result, err)
	}
	for i := range 32 {
		scan["scan"] = string(rune('A' + i))
		s.server.scans.remember(caller, scan)
	}
	if _, err := s.DownloadBoard(ctx, d, true); err == nil {
		t.Error("evicted scan accepted")
	}
	if posts.Load() != 0 {
		t.Fatal("unexpected submission")
	}
}

func TestControlPostTimeBoundAndNoRedirect(t *testing.T) {
	for _, mode := range []string{"drip", "redirect", "busy", "reset", "console"} {
		t.Run(mode, func(t *testing.T) {
			var posts, gets atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" {
					gets.Add(1)
					if r.URL.Path != "/api/task" || r.URL.Query().Get("request_id") != request {
						t.Error("redirect followed or wrong lookup")
					}
					w.WriteHeader(404)
					return
				}
				posts.Add(1)
				if r.URL.Path != "/api/usb-download-resolve" || r.Header.Get("X-DeckLab-Client-Id") != caller {
					t.Error("wrong target")
				}
				switch mode {
				case "drip":
					for range 100 {
						if _, err := w.Write([]byte(" ")); err != nil {
							return
						}
						w.(http.Flusher).Flush()
						select {
						case <-time.After(time.Millisecond * 10):
						case <-r.Context().Done():
							return
						}
					}
				case "redirect":
					http.Redirect(w, r, "/wrong", 307)
				case "busy":
					w.WriteHeader(423)
					json.NewEncoder(w).Encode(Object{"error": "busy", "blocking_task_id": taskID})
				case "reset":
					w.Header().Set("Content-Length", "900")
					w.WriteHeader(202)
					w.Write([]byte("{}"))
				case "console":
					json.NewEncoder(w).Encode(Object{"ok": true, "available": true, "serial": serial, "mode": "console"})
				}
			})
			ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
			defer cancel()
			start := time.Now()
			reply, err := s.DownloadBoard(ctx, Download{Serial: serial, Request: request}, false)
			if err != nil || reply["entered"] != false || posts.Load() != 1 {
				t.Fatal(err, reply)
			}
			switch mode {
			case "drip":
				if reply["unknown"] != true || reply["timed_out"] != true || time.Since(start) > 800*time.Millisecond || gets.Load() != 0 {
					t.Error(reply)
				}
			case "redirect", "reset":
				if gets.Load() != 1 || reply["unknown"] != true || reply["lookup_error"] == nil {
					t.Error(reply)
				}
			case "busy":
				if reply["started"] != false || reply["blocking_task_id"] != taskID || gets.Load() != 0 {
					t.Error(reply)
				}
			case "console":
				if reply["started"] != false || reply["ok"] != true || reply["board_state_after"] != "unchanged" {
					t.Error(reply)
				}
			}
		})
	}
}

func usbTask() Object {
	target := Object{"serial": serial, "target_id": taskID, "target_generation": generation}
	return Object{
		"id": taskID, "state": "completed", "outcome": "observed", "request_id": request, "actor": "web", "client_id": caller,
		"kind": "hardware-enter-download", "targets": []any{Object{"serial": serial, "connection_id": ""}}, "board_targets": []any{serial},
		"flash_targets": []any{Object{"target_id": taskID, "generation": generation}},
		"flash": Object{"usb_only": true, "resolve_flash_target": true, "request_id": request, "attempt_id": request,
			"control_download": Object{"usb_only": true, "known_port": "1.2", "published": true, "candidate": Object{
				"target_id": taskID, "target_generation": generation, "endpoint": "1.2"}}},
		"result": Object{"action": "enter-download", "control_result": "acknowledged", "usb_only": true, "known_port": "1.2", "flash_target": target,
			"serial_evidence": Object{"serial": serial, "source": "eeprom", "verified": true, "target_generation": generation}},
	}
}

func TestDownloadConflictingEvidence(t *testing.T) {
	for _, field := range []string{"", "attempt", "old-alias", "caller", "usb-only", "source", "target", "port", "duplicate", "generation", "control", "cancel", "unknown", "device", "number", "pending"} {
		t.Run(field, func(t *testing.T) {
			task := usbTask()
			result, flash := obj(task, "result"), obj(task, "flash")
			current := Object{"board_serial": serial, "target_id": taskID, "target_generation": generation, "present": true}
			switch field {
			case "attempt":
				flash["attempt_id"] = "another-request"
			case "old-alias":
				task["request_id"] = "another-request"
			case "caller":
				task["client_id"] = "other"
			case "usb-only":
				flash["usb_only"] = false
			case "source":
				obj(result, "serial_evidence")["source"] = "cached"
			case "target":
				obj(result, "flash_target")["serial"] = "other"
			case "port":
				obj(obj(flash, "control_download"), "candidate")["endpoint"] = "2.3"
			case "duplicate":
				task["targets"] = append(list(task, "targets"), Object{})
			case "generation":
				current["target_generation"] = strings.Repeat("b", 24)
			case "control":
				result["control_result"] = "unknown"
			case "cancel":
				task["cancel_requested"] = 0
			case "unknown":
				task["outcome"] = "new-state"
			case "device":
				current["board_serial"] = "other"
			case "number":
				flash["control_download"] = json.Number("1")
			case "pending":
				task["state"] = "running"
				task["outcome"] = "issued"
			}
			var writes atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					writes.Add(1)
					w.WriteHeader(202)
					json.NewEncoder(w).Encode(Object{"ok": true, "available": true, "mode": "usb-only", "task": task})
				} else if r.URL.Path == "/api/flash-capabilities" && r.URL.Query().Get("target_generation") == generation {
					json.NewEncoder(w).Encode(Object{"capabilities": current})
				} else {
					t.Error("unexpected read")
					w.WriteHeader(500)
				}
			})
			zero := 0
			reply, err := s.DownloadBoard(context.Background(), Download{Request: request, Serial: serial, Wait: &zero}, false)
			if err != nil || writes.Load() != 1 || reply["ok"] != (field == "") || reply["entered"] != (field == "") ||
				(reply["flash_target"] != nil) != (field == "") {
				t.Fatal(reply, err)
			}
			if field == "pending" && (reply["state"] != "running" || reply["hint"] == nil || reply["timed_out"] != false) {
				t.Fatal(reply)
			}
		})
	}
}

func TestVerifyUARTBindingAndSlot(t *testing.T) {
	b := &binding{"digest", serial, "ctrl", 1}
	check := downloadCheck{request, serial, caller, "web", b}
	task := usbTask()
	target := list(task, "targets")[0].(Object)
	target["serial"] = ""
	target["connection_id"] = taskID
	target["resolved_serial"] = serial
	candidate := obj(obj(obj(task, "flash"), "control_download"), "candidate")
	slot := Object{"slot_digest": b.digest, "prior_serial": serial, "controller": b.controller, "slot_number": json.Number("1"), "verify": true, "any_uart": true}
	task["flash"] = Object{"request_id": request, "attempt_id": request, "slot_control": slot,
		"slot_evidence": Object{"reader": taskID, "uart_connection_id": taskID, "usb": candidate}}
	result := obj(task, "result")
	result["serial"] = serial
	result["uart_connection_id"] = taskID
	result["verified_by"] = "uart-echo"
	result["flash_usb"] = "1.2"
	result["identity_task_id"] = taskID
	result["control"] = Object{"provider": "home-assistant", "controller": b.controller, "slot": json.Number("1")}
	reply := Object{"task": task}
	if _, err := check.match(reply, taskID); err != nil || check.publication(task) == nil {
		t.Fatal(err)
	}
	result["uart_connection_id"] = "different"
	if check.publication(task) != nil {
		t.Error("crossed connections")
	}
	for _, bad := range []any{true, "1", json.Number("1.0"), json.Number("2")} {
		slot["slot_number"] = bad
		if _, err := check.match(reply, taskID); !errors.Is(err, errDownload) {
			t.Fatal(bad)
		}
	}
}
