//go:build decklab_registry_slice

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationweb"
)

// Exercise the public tools through the Web authorization layer without a
// workstation, a real team catalogue or any attached boards.
func TestCaseBatchNativeMCP(t *testing.T) {
	type object = map[string]any
	base := t.TempDir()
	store, err := stationaccess.Open(t.Context(), filepath.Join(base, "access"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	token, grant, err := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "all", Role: "maintainer"})
	if err != nil {
		t.Fatal(err)
	}
	devices := []object{
		{"key": "a", "serial": "sn-a", "connection_id": "link-a", "alive": true},
		{"key": "b", "serial": "sn-b", "connection_id": "link-b", "alive": true},
	}
	for n := len(devices); n < 20; n++ {
		key := fmt.Sprintf("%02x", n)
		devices = append(devices, object{"key": key, "serial": "sn-" + key, "connection_id": "link-" + key, "alive": true})
	}
	var writes, plans atomic.Int32
	link, stop := stationweb.DemoLink(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("X-DeckLab-Maintainer-Scope") != "all" || r.Header.Get("X-DeckLab-Actor") != grant.Actor ||
			r.Header.Get("X-DeckLab-Owner") == "1" || r.Header.Get("Authorization") != "" {
			t.Error("invalid scoped request", r.URL.Path)
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/api/devices":
			json.NewEncoder(w).Encode(object{"devices": devices})
		case "/api/capabilities":
			io.WriteString(w, caseTaskCapabilities)
		case "/api/team-test-cases":
			q := r.URL.Query()
			if q.Get("view") == "retry" {
				if q.Get("key") != "a" || q.Get("serial") != "sn-a" || q.Get("connection_id") != "link-a" ||
					q.Get("plan_id") != "5" || q.Get("job_id") != "job" || q.Get("record_id") != "23" {
					t.Error("incorrect original round", q)
				}
			} else if r.Method != "GET" || q.Has("key") || q.Has("serial") || q.Get("view") == "members" && q.Get("id") != "7" {
				t.Error("unexpected catalogue request", q)
			}
			json.NewEncoder(w).Encode(object{"configured": true, "view": q.Get("view")})
		case "/api/case-plan-journal":
			// Existing parent tasks return their IDs. The native Web handler
			// must not dispatch their steps again, even in a mixed batch.
			var row object
			if json.NewDecoder(r.Body).Decode(&row) != nil || row["action"] != "start" ||
				row["serial"] != "sn-"+row["key"].(string) || row["connection_id"] != "link-"+row["key"].(string) ||
				row["request_id"] != "plan-request-"+row["key"].(string) {
				t.Error("wrong plan target")
				w.WriteHeader(400)
				return
			}
			plans.Add(1)
			key := row["key"].(string)
			json.NewEncoder(w).Encode(object{"task_id": strings.Repeat(key, 24/len(key)), "replayed": true})
		case "/api/task-start":
			writes.Add(1)
			var body object
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("missing submission")
				return
			}
			key, _ := body["key"].(string)
			kind := "board-test"
			if body["source"] == "titanx" {
				kind = "team-plan"
				if body["case"] != float64(42) {
					t.Error("incorrect team case")
				}
			} else if body["case"] != "saved" || body["case_revision"] != float64(4) {
				t.Error("incorrect local case")
			}
			wantID, rounds := kind+"-"+key, float64(3)
			if ref, ok := body["retry"].(object); ok {
				if kind != "team-plan" || key != "a" || ref["plan_id"] != "5" || ref["job_id"] != "job" || ref["record_id"] != "23" {
					t.Error("incorrect retry", ref)
				}
				wantID, rounds = "failed-round-a", 1
			}
			if (key != "a" && key != "b") || body["kind"] != "board-test" || body["actor"] != grant.Actor ||
				body["connection_id"] != "link-"+key || body["serial"] != "sn-"+key ||
				body["request_id"] != wantID || body["rounds"] != rounds {
				t.Error("submission did not match selected board and case", body)
				return
			}
			json.NewEncoder(w).Encode(object{"task": object{
				"id": strings.Repeat(key, 24), "request_id": body["request_id"], "kind": kind, "state": "queued",
				"board_targets": []string{"sn-" + key}, "targets": []object{{"serial": "sn-" + key, "connection_id": "link-" + key}},
			}})
		default:
			t.Error("unexpected path", r.URL.Path)
			w.WriteHeader(403)
		}
	}))
	defer stop()
	cat, err := nativeCatalog("mcp-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	owner := stationagent.NewID()
	web, err := nativeWeb(stationweb.Config{Store: store, Password: owner, RequireLogin: true, Backend: link,
		StaticRoot: base, PublicOrigin: "https://example.test"}, cat)
	if err != nil {
		t.Fatal(err)
	}
	defer web.CloseAgent()
	call := checkedMCP(t, web, owner, stationagent.NewID())
	for tool, view := range map[string]string{"list_team_test_cases": "cases", "list_team_test_groups": "groups", "list_team_test_group_members": "members"} {
		args := object{}
		if view == "members" {
			args["group_id"] = 7
		}
		if !strings.Contains(call(token, tool, args, true), view) {
			t.Error("missing catalogue view", view)
		}
	}
	for tool, kind := range map[string]string{"run_local_test_case": "board-test", "run_team_test_case": "team-plan"} {
		targets := []object{
			{"device": "sn-a", "connection_id": "link-a", "request_id": kind + "-a"},
			{"device": "b", "connection_id": "link-b", "request_id": kind + "-b"},
		}
		args := object{"targets": targets, "rounds": 3, "case_id": 42}
		if kind == "board-test" {
			args["case_id"], args["case_revision"] = "saved", 4
		}
		var reply struct {
			Result struct {
				StructuredContent struct {
					OK      bool
					Results []struct {
						Serial  string
						Pending bool
						Task    struct{ Kind, ID string }
					}
				}
			}
		}
		raw := call(token, tool, args, true)
		if json.Unmarshal([]byte(raw), &reply) != nil || !reply.Result.StructuredContent.OK || len(reply.Result.StructuredContent.Results) != 2 {
			t.Fatalf("%s: %.600s", tool, raw)
		}
		for i, row := range reply.Result.StructuredContent.Results {
			if !row.Pending || row.Serial != devices[i]["serial"] || row.Task.Kind != kind || row.Task.ID != strings.Repeat(devices[i]["key"].(string), 24) {
				t.Errorf("wrong board receipt: %+v", row)
			}
		}
	}
	t.Run("test-plan", func(t *testing.T) {
		targets := []object{{"device": "sn-a", "connection_id": "link-a"}, {"device": "b", "connection_id": "link-b"}}
		plan := object{"name": "portable", "steps": []object{{"kind": "check", "systems": []string{"demo"}, "channels": []string{"serial", "adb"}}}}
		args := object{"targets": targets, "plan": plan, "action": "preview"}
		type result struct {
			OK, Pending, Replayed bool
			Serial, Review        string
			TaskID                string `json:"task_id"`
			Steps                 []object
		}
		invoke := func() []result {
			t.Helper()
			raw := call(token, "run_test_plan", args, true)
			var resp struct {
				Result struct {
					StructuredContent struct {
						Results []result
						Steps   []object
					}
				}
			}
			if json.Unmarshal([]byte(raw), &resp) != nil || len(resp.Result.StructuredContent.Results) != len(targets) {
				t.Fatalf("plan batch %.500s", raw)
			}
			data := resp.Result.StructuredContent
			if args["action"] == "preview" && (len(data.Steps) != 1 || data.Steps[0]["kind"] != "check") {
				t.Fatal("identical previews not shared", data.Steps)
			}
			for _, row := range data.Results {
				if row.Steps != nil {
					t.Fatal("repeated steps")
				}
			}
			return data.Results
		}
		checks := invoke()
		if plans.Load() != 0 || checks[0].Review == checks[1].Review {
			t.Fatal("missing independent checks", checks)
		}
		for i, v := range checks {
			if !v.OK || v.Serial != devices[i]["serial"] || v.Review == "" {
				t.Fatal("wrong preview", v)
			}
			targets[i]["request_id"] = "plan-request-" + devices[i]["key"].(string)
			targets[i]["review"] = checks[i].Review
		}
		args["action"] = "start"
		targets[1]["review"] = checks[0].Review
		rows := invoke()
		if plans.Load() != 1 || rows[1].OK || rows[1].Pending || rows[1].TaskID != "" || !rows[0].OK || !rows[0].Pending || !rows[0].Replayed ||
			rows[0].TaskID != strings.Repeat("a", 24) {
			t.Fatal("lost mixed batch", rows)
		}
		for _, count := range []int{4, 20} {
			targets = nil
			for _, device := range devices[:count] {
				targets = append(targets, object{"device": device["serial"], "connection_id": device["connection_id"]})
			}
			args["targets"], args["action"] = targets, "preview"
			before := plans.Load()
			for i, item := range invoke() {
				if !item.OK || item.Serial != devices[i]["serial"] || item.Review == "" {
					t.Fatalf("incomplete preview for %d of %d", i+1, count)
				}
				targets[i]["review"] = item.Review
				targets[i]["request_id"] = "plan-request-" + devices[i]["key"].(string)
			}
			args["action"] = "start"
			for i, item := range invoke() {
				key := devices[i]["key"].(string)
				if !item.OK || !item.Replayed || item.Serial != devices[i]["serial"] || item.TaskID != strings.Repeat(key, 24/len(key)) {
					t.Fatalf("mixed receipt for %d of %d: %+v", i+1, count, item)
				}
			}
			if plans.Load()-before != int32(count) {
				t.Fatalf("wrong number of submissions to %d boards", count)
			}
		}
	})
	ref := object{"device": "sn-a", "connection_id": "link-a", "plan_id": "5", "job_id": "job", "record_id": "23"}
	if !strings.Contains(call(token, "inspect_team_test_failure", ref, true), "retry") {
		t.Error("original failure not returned")
	}
	ref["case_id"], ref["request_id"], ref["rounds"] = 42, "failed-round-a", 1
	call(token, "retry_team_test_case", ref, true)
	ref["connection_id"] = "stale"
	call(token, "retry_team_test_case", ref, false)
	if writes.Load() != 5 {
		t.Fatalf("wanted four submissions and one confirmed retry, got %d", writes.Load())
	}
}

func TestCaseBatchDistinctPreviews(t *testing.T) {
	type object = map[string]any
	for _, ok := range []bool{true, false} {
		batch := object{"ok": ok}
		rows := []object{{"steps": []object{{"project": "one"}}}, {"steps": []object{{"project": "two"}}}}
		if !ok {
			rows[1]["steps"] = rows[0]["steps"]
		}
		sharePlanSteps(batch, rows)
		if batch["steps"] != nil || rows[0]["steps"] == nil || rows[1]["steps"] == nil {
			t.Fatal("combined different or incomplete reviews")
		}
	}
}
