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

// The directory is the only request permitted here. A failed check must
// leave neither a child identifier nor a dispatch intent, even under a
// multi-board maintainer grant with other rows still visible.
func TestPlanDispatchCheck(t *testing.T) {
	for _, tc := range []struct {
		mode, reason, state string
		reads               int
	}{
		{"degraded", "directory-unavailable", "failed", 3},
		{"connection", "identity-changed", "failed", 2},
		{"serial", "identity-changed", "failed", 2},
		{"key", "identity-changed", "failed", 2},
		{"offline", "identity-changed", "failed", 2},
		{"port", "identity-changed", "failed", 2},
		{"missing", "identity-changed", "failed", 2},
		{"conflict", "identity-changed", "failed", 2},
		{"expired", "authorization-changed", "failed", 2},
		{"revoked", "authorization-changed", "failed", 2},
		{"bad-gateway", "directory-unavailable", "failed", 1},
		{"bad-json", "directory-unavailable", "failed", 1},
		{"deadline", "directory-unavailable", "failed", 2},
		{"cancel", "cancelled", "cancelled", 1},
		{"cancel-during-read", "cancelled", "cancelled", 2},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				reads := 0
				s := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != "GET" || r.URL.Path != "/api/devices" {
						t.Fatal("unexpected dispatch", r.URL.Path)
					}
					reads++
					row := Object{"key": "demo", "serial": "board", "connection_id": "link", "alive": true}
					items := []Object{row, {"key": "other", "serial": "other", "connection_id": "another", "alive": true}}
					// Mismatches take precedence even if the new snapshot is also degraded.
					if reads > 1 {
						switch tc.mode {
						case "connection":
							row["connection_id"] = "reconnected"
						case "serial":
							row["serial"] = "replacement"
						case "key":
							row["key"] = "renamed"
						case "offline":
							row["alive"] = false
						case "port":
							row["management_mode"] = "port"
						case "missing":
							items = items[1:]
						case "conflict":
							items = append(items, row)
						case "expired":
							http.Error(w, "private-detail", 401)
							return
						case "revoked":
							http.Error(w, "private-detail", 403)
							return
						case "cancel-during-read":
							recipeDirectory(w, "link")
							return
						case "deadline":
							<-r.Context().Done()
							recipeDirectory(w, "link")
							return
						}
					}
					switch tc.mode {
					case "bad-gateway":
						w.WriteHeader(503)
						_, _ = w.Write([]byte(`{"error":"private-detail"}`))
						return
					case "bad-json":
						_, _ = w.Write([]byte("private-detail"))
						return
					}
					json.NewEncoder(w).Encode(Object{"registry_degraded": true, "devices": items})
				}), true, "test")
				var last Object
				plan := CasePlan{Name: "plan", Steps: []CaseStep{{Kind: "titanx", CaseID: "1", Rounds: 1}}}
				s.ExecutePlan(recipeBoard, strings.Repeat("d", 24), plan, PlanReview{Items: []Object{{"name": "test"}}}, func(data Object) (bool, error) {
					raw, _ := json.Marshal(data)
					if strings.Contains(string(raw), "private-detail") {
						t.Fatal("leaked directory reply")
					}
					last, _ = Decode(raw)
					if tc.mode == "cancel-during-read" && reads == 2 {
						return false, nil
					}
					if last["state"] == "running" && (last["outcome"] != "not-issued" || obj(last, "progress")["dispatch_check"] != "directory-retrying") {
						t.Fatal("invalid pending receipt", last)
					}
					return tc.mode != "cancel", nil
				})
				if reads != tc.reads || last["state"] != tc.state || last["outcome"] != "not-issued" || time.Since(start) > 5*time.Second {
					t.Fatal(reads, last)
				}
				if tc.mode == "deadline" && time.Since(start) != 5*time.Second {
					t.Fatal("unexpected check timeout")
				}
				step := list(last, "report")[0].(Object)
				if has(step, "attempts") || has(step, "platform_task_id") || step["state"] != tc.state || step["message"] == "" {
					t.Fatal(step)
				}
				task := Object{"kind": "case-plan", "state": tc.state, "progress": last["progress"], "result": Object{"report": last["report"]}}
				compact := taskView(Object{"task": task}, true)
				entries, _ := obj(compact, "result")["case_results"].([]Object)
				if len(entries) != 1 || has(entries[0], "task_id") {
					t.Fatal(compact)
				}
				for _, row := range []Object{step, obj(last, "progress"), obj(compact, "progress"), entries[0]} {
					n, _ := number64(row, "directory_retries")
					if row["dispatch_check"] != tc.reason || n != int64(reads-1) {
						t.Fatal("wrong directory evidence", row)
					}
				}
			})
		})
	}
}

func TestPlanDirectoryCheckpointFailure(t *testing.T) {
	reads := 0
	s := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads++
		json.NewEncoder(w).Encode(Object{"devices": []Object{{"key": "demo", "serial": "board", "connection_id": "link", "alive": true, "registry_degraded": true}}})
	}), false, "test")
	r := planRun{ctx: context.Background(), session: s, board: recipeBoard, row: Object{}, save: func(Object) (bool, error) { return false, errors.New("lost save") }}
	if _, err := r.intent("adb", 1); err == nil || !r.uncertain || reads != 1 || has(r.row, "attempts") {
		t.Fatalf("continued without checkpoint: %#v", r.row)
	}
}
