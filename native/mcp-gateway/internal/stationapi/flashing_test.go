package stationapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestUSBReplayReadsExactAttachmentOnly(t *testing.T) {
	for _, reason := range []string{"lost", "rejected", "truncated", "request", "generation", "id", "revision", "operation", "additional"} {
		t.Run(reason, func(t *testing.T) {
			var posts, gets atomic.Int32
			scope := flashScope{ID: taskID, Generation: generation}
			data := Object{"request_id": request, "revision": strings.Repeat("a", 64)}
			session := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/api/flash-target" {
					posts.Add(1)
					switch reason {
					case "rejected":
						http.Error(w, "generation changed", 409)
					case "truncated":
						w.WriteHeader(http.StatusAccepted)
						_, _ = w.Write([]byte("{"))
					default:
						http.Error(w, "no reply", 502)
					}
					return
				}
				gets.Add(1)
				if r.Method != "GET" || r.URL.Path != "/api/task" || r.URL.Query().Get("request_id") != request || r.URL.Query().Get("target_id") != taskID {
					t.Error("lookup was not pinned to the original submission")
				}
				preset := Object{"revision": data["revision"]}
				scopeRow := Object{"target_id": taskID, "generation": generation}
				flash := Object{"operation": "fastboot-sequence", "fastboot_sequence": preset}
				task := Object{"state": "running", "id": taskID, "request_id": request, "flash": flash, "flash_targets": []Object{scopeRow}}
				switch reason {
				case "request":
					task["request_id"] = "another"
				case "generation":
					scopeRow["generation"] = taskID
				case "id":
					scopeRow["target_id"] = generation
				case "revision":
					preset["revision"] = "stale"
				case "operation":
					flash["operation"] = "eeprom-read"
				case "additional":
					task["flash_targets"] = []Object{scopeRow, scopeRow}
				}
				_ = json.NewEncoder(w).Encode(Object{"task": task})
			})
			receipt, err := session.submitUSB(t.Context(), scope, "fastboot-sequence", data)
			success := reason == "lost" || reason == "truncated"
			if (err == nil) != success || success && obj(receipt, "task")["id"] != taskID || !success && receipt != nil {
				t.Fatalf("invalid recovery: %v", err)
			}
			if posts.Load() != 1 || reason == "rejected" && gets.Load() != 0 || reason != "rejected" && gets.Load() != 1 {
				t.Fatalf("POST=%d lookup=%d", posts.Load(), gets.Load())
			}
		})
	}
}
