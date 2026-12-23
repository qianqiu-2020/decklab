package stationapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestPlanActiveReceiptUnavailable(t *testing.T) {
	for _, tc := range []struct {
		mode  string
		reads int
		ok    bool
	}{
		{"recovered", 2, true}, {"late", 6, true}, {"persistent", 6, false},
		{"failed-child", 2, true}, {"missing", 1, false}, {"forbidden", 1, false},
		{"busy", 1, false}, {"bad-gateway", 1, false}, {"cancel", 1, false},
		{"changed-request", 2, false}, {"changed-id", 2, false}, {"changed-board", 2, false},
		{"changed-connection", 2, false}, {"unknown", 2, false}, {"cleanup", 2, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				const id = "0123456789abcdef01234567"
				const request = "fixture-request"
				target := Object{"serial": "board", "connection_id": "link"}
				child := Object{"id": id, "request_id": request, "state": "running", "outcome": "issued", "targets": []any{target}}
				reads := 0
				client := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					q := req.URL.Query()
					if req.Method != "GET" || req.URL.Path != "/api/task" || q.Get("id") != id || q.Get("key") != recipeBoard.Key || q.Has("request_id") {
						t.Fatal("unexpected request or dispatch")
					}
					reads++
					switch tc.mode {
					case "forbidden":
						w.WriteHeader(403)
						return
					case "missing":
						w.WriteHeader(404)
						return
					case "busy":
						w.WriteHeader(429)
						return
					case "bad-gateway":
						w.WriteHeader(502)
						return
					case "cancel":
						time.AfterFunc(100*time.Millisecond, cancel)
					}
					if reads == 1 || tc.mode == "persistent" || tc.mode == "late" && reads < 6 {
						w.WriteHeader(503)
						return
					}
					child["state"], child["outcome"] = "completed", "observed"
					switch tc.mode {
					case "changed-request":
						child["request_id"] = "another-request"
					case "changed-id":
						child["id"] = strings.Repeat("f", 24)
					case "changed-board":
						target["serial"] = "other"
					case "changed-connection":
						target["connection_id"] = "other"
					case "unknown":
						child["outcome"] = "unknown"
					case "cleanup":
						child["result"] = Object{"cleanup_confirmed": false}
					case "failed-child":
						child["state"] = "failed"
					}
					json.NewEncoder(w).Encode(Object{"task": child})
				}), true, "fixture")
				r := planRun{ctx: ctx, session: client, board: recipeBoard, save: func(Object) (bool, error) { return true, nil }}
				attempt := Object{"request_id": request}
				got, err := r.wait(attempt, Object{"task": child}, nil, nil, nil)
				if (err == nil) != tc.ok || r.uncertain == tc.ok || reads != tc.reads || time.Since(start) > 26*time.Second || attempt["task_id"] != id {
					t.Fatalf("reads %d, receipt %v, uncertain %v, error %v", reads, attempt, r.uncertain, err)
				}
				if tc.ok && (got["state"] != child["state"] || got["id"] != id || got["request_id"] != request) {
					t.Fatal("changed the original outcome")
				}
				if tc.reads > 1 && (attempt["receipt_retries"] != tc.reads-1 || attempt["receipt_http_status"] != 503) {
					t.Fatal("read attempts were not recorded", attempt)
				}
			})
		})
	}
}
