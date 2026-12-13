package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
)

func TestSlotSubmission(t *testing.T) {
	for _, mode := range []string{"batch", "dropped", "prior", "wrong", "conflict", "missing", "serial", "scan", "ambiguous"} {
		t.Run(mode, func(t *testing.T) {
			batch := mode != "serial" && mode != "scan" && mode != "ambiguous"
			var writes, discovery, reads atomic.Int32
			session := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				send := func(m Object) { w.Header().Set("Content-Type", "application/json"); json.NewEncoder(w).Encode(m) }
				var m Object
				if r.Method == "GET" {
					if r.URL.Path != "/api/task" || r.URL.Query().Get("lookup_actor") != "web" || r.URL.Query().Get("request_id") != request {
						t.Error(r.URL)
					}
					if reads.Add(1) == 1 && batch && mode != "prior" {
						w.WriteHeader(404)
						send(Object{"error": "not found"})
						return
					}
				} else {
					if e := json.NewDecoder(r.Body).Decode(&m); e != nil || m["actor"] != "web" {
						t.Error(m, e)
					}
					switch m["action"] {
					case "list":
						send(Object{"revision": "v1", "controllers": []Object{{"id": "ctrl", "origin": "https://example.test", "credential_saved": true}}})
						return
					case "discover":
						discovery.Add(1)
						if m["revision"] != "v1" || m["controller"] != "ctrl" {
							t.Error(m)
						}
						send(Object{"revision": "v2", "scan": "scan", "slots": []Object{{"key": "ctrl/2", "present": mode != "missing"}, {"key": "ctrl/0", "present": true}}})
						return
					}
					if m["request_id"] != request || writes.Add(1) != 1 {
						t.Error("wrong request", m)
					}
					if batch {
						if r.URL.Path != "/api/identify-batch" || m["revision"] != "v2" || m["allow_agent"] != false || m["restore_os"] != false || !reflect.DeepEqual(m["slots"], []any{"ctrl/0", "ctrl/2"}) {
							t.Error(m)
						}
					} else if r.URL.Path != "/api/control-slots" || (mode == "serial") != (m["action"] == "identify-serial-slot") {
						t.Error(m)
					}
					switch mode {
					case "conflict":
						w.WriteHeader(423)
						send(Object{"error": "busy"})
						return
					case "dropped", "ambiguous":
						w.WriteHeader(502)
						send(Object{"error": "lost"})
						return
					}
				}
				conn := generation
				if batch {
					conn = taskID
				}
				if mode == "wrong" || mode == "ambiguous" {
					conn = "another"
				}
				send(Object{"task": Object{"request_id": request, "id": taskID, "kind": "hardware-enter-download", "state": "running", "targets": []Object{{"connection_id": conn}}, "result": Object{"slots": []Object{{"slot": 0, "code": "waiting", "internal": true}}}}})
			})
			args := Object{"request_id": request, "controller": "ctrl", "slots": []any{json.Number("2"), json.Number("0")}, "allow_agent": false}
			if !batch {
				args = Object{"request_id": request, "slot": "ctrl/2", "scan": "scan", "revision": "v1", "connection_id": generation, "key": "uart"}
				if mode == "serial" {
					delete(args, "scan")
					args["controller_key"], args["controller_connection_id"], args["slot"] = "port", "link", json.Number("1")
				}
			}
			result, err := session.IdentifySlots(context.Background(), args, batch)
			switch mode {
			case "prior":
				if writes.Load() != 0 || discovery.Load() != 0 || err != nil {
					t.Fatal(writes.Load(), discovery.Load(), err)
				}
			case "missing":
				if err == nil || writes.Load() != 0 {
					t.Fatal(err)
				}
			case "conflict":
				if err == nil || reads.Load() != 1 || writes.Load() != 1 {
					t.Fatal(err)
				}
			case "wrong", "ambiguous":
				var f *Failure
				if !errors.As(err, &f) || f.Detail["code"] != "submission-unconfirmed" || writes.Load() != 1 {
					t.Fatal(err)
				}
			default:
				if writes.Load() != 1 || err != nil {
					t.Fatal(writes.Load(), err)
				}
				if batch {
					rows := result["slots"].([]Object)
					if len(rows) != 1 || rows[0]["code"] != "waiting" || has(rows[0], "internal") {
						t.Error(rows)
					}
				}
			}
		})
	}
}
func TestSlotSubmissionRejectsBeforeRead(t *testing.T) {
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected request") })
	for _, m := range []Object{
		{"slots": []any{json.Number("0"), json.Number("0")}}, {"slots": []any{false}}, {"slots": []any{json.Number("4")}},
		{"slots": []any{json.Number("0")}, "allow_agent": 1},
	} {
		m["controller"], m["request_id"] = "ctrl", request
		if _, err := s.IdentifySlots(context.Background(), m, true); err == nil {
			t.Fatal(m)
		}
	}
	s.actor = "decklab-mcp"
	if _, err := s.IdentifySlots(context.Background(), Object{"request_id": request}, false); err != errOwner {
		t.Fatal(err)
	}
}
