//go:build decklab_registry_slice

package main

import (
	"encoding/json"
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
	var writes atomic.Int32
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
