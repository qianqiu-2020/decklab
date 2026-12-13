package stationapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReconnectSerialUnknownResponse(t *testing.T) {
	for _, mode := range []string{"ok", "lost", "mismatch", "rejected", "unsupported"} {
		t.Run(mode, func(t *testing.T) {
			var posted, lookup atomic.Int32
			a := Attachment{Key: "pending", Connection: taskID}
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				id := a.Connection
				if mode == "mismatch" {
					id = generation
				}
				task := Object{"task": Object{"id": taskID, "request_id": request, "actor": "web", "kind": "serial-rescue", "state": "running", "targets": []any{Object{"connection_id": id}}}}
				switch r.URL.Path {
				case "/api/capabilities":
					json.NewEncoder(w).Encode(Object{"features": Object{"serial_reconnect_task": mode != "unsupported"}})
				case "/api/rescue":
					posted.Add(1)
					var d Object
					if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&d) != nil || d["key"] != a.Key || d["connection_id"] != a.Connection || d["mode"] != "rebind" || d["request_id"] != request {
						t.Error("missing attachment")
					}
					if mode == "lost" || mode == "rejected" {
						if mode == "lost" {
							w.WriteHeader(502)
						} else {
							w.WriteHeader(423)
						}
						io.WriteString(w, `{"error":"busy"}`)
						return
					}
					json.NewEncoder(w).Encode(task)
				case "/api/task":
					lookup.Add(1)
					if r.Method != "GET" || r.URL.Query().Get("request_id") != request {
						t.Error("unexpected lookup")
					}
					json.NewEncoder(w).Encode(task)
				default:
					t.Error("unexpected request")
				}
			})
			_, e := s.reconnectSerial(t.Context(), a, Object{"confirmed": true, "connection_id": a.Connection, "request_id": request})
			if (e == nil) != (mode == "ok" || mode == "lost") || posted.Load() > 1 || (posted.Load() == 1) != (mode != "unsupported") || (lookup.Load() == 1) != (mode == "lost" || mode == "mismatch") {
				t.Fatal(mode, e, posted.Load(), lookup.Load())
			}
		})
	}
}
func TestConfirmArchiveRequiresOriginalOffer(t *testing.T) {
	for _, mode := range []string{"ok", "prior", "response"} {
		t.Run(mode, func(t *testing.T) {
			var posts atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/task":
					conn := generation
					if mode == "prior" {
						conn = taskID
					}
					json.NewEncoder(w).Encode(Object{"task": Object{"kind": "identify", "id": taskID, "actor": "web", "state": "failed", "result": Object{"code": "identity-confirmation-required", "identity_confirmation": Object{"connection_id": conn, "serial": serial, "nonce": "fixture"}}}})
				case "/api/capabilities":
					io.WriteString(w, strings.Replace(durable, "adb-command", "identify", 1))
				case "/api/task-start":
					posts.Add(1)
					var d Object
					if json.NewDecoder(r.Body).Decode(&d) != nil || obj(d, "association")["nonce"] != "fixture" || d["connection_id"] != generation || d["kind"] != "identify" {
						t.Error("bad association")
					}
					conn := generation
					if mode == "response" {
						conn = taskID
					}
					json.NewEncoder(w).Encode(Object{"task": Object{"request_id": request, "kind": "identify", "id": generation, "actor": "web", "state": "running", "targets": []any{Object{"connection_id": conn}}}})
				default:
					t.Error("unexpected request")
				}
			})
			_, e := s.confirmArchive(t.Context(), Attachment{Key: "pending", Connection: generation}, Object{"task_id": taskID, "confirmed": true, "reason": "operator verified", "connection_id": generation, "request_id": request, "serial": serial})
			if (e == nil) != (mode == "ok") || posts.Load() > 1 || (posts.Load() == 1) != (mode != "prior") {
				t.Fatal(mode, e, posts.Load())
			}
		})
	}
}
