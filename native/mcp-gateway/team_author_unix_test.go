//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationweb"
)

func TestDefinitionGrantNativeMCP(t *testing.T) {
	type object = map[string]any
	base := t.TempDir()
	store, err := stationaccess.Open(t.Context(), filepath.Join(base, "access"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ttl := int64(3600)
	token, g, err := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: stationaccess.CaseScope, Role: stationaccess.CaseRole, TTL: &ttl})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("b", 32)
	var reads, writes atomic.Int32
	link, stop := stationweb.DemoLink(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/team-test-cases" || r.Header.Get("X-DeckLab-Owner") != "0" || r.Header.Get("X-DeckLab-Case-Author") != "1" || r.Header.Get("X-DeckLab-Actor") != g.Actor || r.Header.Get("X-DeckLab-Grant-Generation") == "" || r.Header.Get("Authorization") != "" {
			t.Error("invalid collector identity", r.URL.Path)
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			reads.Add(1)
			if !stationaccess.CaseRequest(r.URL.Query(), nil) {
				t.Error("invalid view")
			}
			if project := r.URL.Query().Get("project"); project != "" {
				if r.URL.Query().Get("view") != "cases" || project != "K3" {
					t.Error("unexpected project", project)
				}
				json.NewEncoder(w).Encode(object{"ok": true, "project": project, "projects": []object{{"code": project, "name": "Example"}}})
				return
			}
			json.NewEncoder(w).Encode(object{"ok": true, "name": "fixture"})
			return
		}
		writes.Add(1)
		var d object
		if json.NewDecoder(r.Body).Decode(&d) != nil || d["action"] != "create" || d["request_id"] != id || d["actor"] != g.Actor {
			t.Error("invalid creation payload")
		}
		json.NewEncoder(w).Encode(object{"ok": true, "request_id": id, "action": "create", "state": "accepted", "case_code": "TEST_0001", "case_id": 1, "effective": true})
	}))
	defer stop()
	owner := stationagent.NewID()
	cfg := stationweb.Config{Store: store, Password: owner, RequireLogin: true, Backend: link, StaticRoot: base, PublicOrigin: "https://example.test"}
	cat, err := nativeCatalog("mcp-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	web, err := nativeWeb(cfg, cat)
	if err != nil {
		t.Fatal(err)
	}
	defer web.CloseAgent()
	invoke := checkedMCP(t, web, owner, stationagent.NewID())
	var listing struct {
		Result struct{ Tools []struct{ Name string } }
	}
	if json.Unmarshal([]byte(invoke(token, "", nil, true)), &listing) != nil || len(listing.Result.Tools) != 3 {
		t.Fatal("wrong tool count")
	}
	for _, tool := range listing.Result.Tools {
		if !stationaccess.CaseTool(tool.Name) {
			t.Fatal(tool.Name)
		}
	}
	read := "get_team_test_case_authoring"
	invoke(token, "list_team_test_cases", object{"name": "fixture"}, true)
	if result := invoke(token, "list_team_test_cases", object{"name": "fixture", "project": "K3"}, true); !strings.Contains(result, "K3") {
		t.Fatal("missing project")
	}
	invoke(token, "list_team_test_cases", object{"project": "bad code"}, false)
	invoke(token, "list_team_test_cases", object{"view": "plans", "project": "K3"}, false)
	invoke(token, read, object{"view": "options"}, true)
	invoke(token, read, object{"view": "case", "case_code": "TEST_0001"}, true)
	invoke(token, read, object{"view": "guide"}, true)
	create := object{"request_id": id, "code_prefix": "TEST", "name": "fixture", "level": "L", "domain": "D", "module": "M", "submodule": "S", "execution_mode": "script", "steps": []object{{"command": "open", "expected": "shown"}}}
	if reply := invoke(token, "create_team_test_case", create, true); !strings.Contains(reply, "effective") {
		t.Error("missing activation state")
	}
	for _, view := range []string{"script", "reviewers", "devices", "verification"} {
		invoke(token, read, object{"view": view}, false)
	}
	for _, tool := range []string{"list_devices", "run_team_test_case", "submit_team_test_case_script", "submit_team_test_case_review", "self_review_team_test_case", "start_flash"} {
		invoke(token, tool, object{}, false)
	}
	for _, path := range []string{"https://example.test/api/devices", "https://example.test/api/team-test-cases?view=authoring&action=options", "http://example.test/mcp"} {
		r := httptest.NewRequest("GET", path, nil)
		r.URL.Host, r.URL.Scheme = "", ""
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		web.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Errorf("unexpected %d at %s", w.Code, path)
		}
	}
	if reads.Load() != 5 || writes.Load() != 1 {
		t.Errorf("unexpected calls %d/%d", reads.Load(), writes.Load())
	}
	if _, err := store.Revoke(t.Context(), g.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "https://example.test/mcp", strings.NewReader("{}"))
	r.URL.Host, r.URL.Scheme = "", ""
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	web.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatalf("revoked grant returned %d", w.Code)
	}
}

// The authoring tools must take the same path as the Web editor. In
// particular, an escaped 60 KiB source can exceed the normal MCP body cap.
func TestTeamAuthorNativeMCP(t *testing.T) {
	type object = map[string]any
	base := t.TempDir()
	store, err := stationaccess.Open(t.Context(), filepath.Join(base, "access"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	owner := stationagent.NewID()
	id := strings.Repeat("a", 32)
	reviewID, revision := strings.Repeat("b", 32), strings.Repeat("c", 64)
	source := strings.Repeat("<", 60*1024)
	var reads, writes atomic.Int32
	link, stop := stationweb.DemoLink(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isOwner := r.Header.Get("X-DeckLab-Owner") == "1" && r.Header.Get("X-DeckLab-Actor") == "web"
		manager := r.Header.Get("X-DeckLab-Owner") == "0" && strings.HasPrefix(r.Header.Get("X-DeckLab-Actor"), "shared-agent/") &&
			(r.Header.Get("X-DeckLab-Maintainer-Scope") == "all" || r.Header.Get("X-DeckLab-Case-Maintainer") != "")
		if r.URL.Path != "/api/team-test-cases" || !isOwner && !manager || r.Header.Get("Authorization") != "" {
			t.Error("unexpected route or identity", r.URL.Path)
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			q := r.URL.Query()
			if q.Get("view") != "authoring" || q.Get("action") != "guide" || len(q) != 2 {
				t.Error("invalid authoring query", q)
			}
			reads.Add(1)
			json.NewEncoder(w).Encode(object{"ok": true, "guide": "fixture guide", "commit": strings.Repeat("c", 40)})
			return
		}
		var d object
		if json.NewDecoder(r.Body).Decode(&d) != nil {
			t.Error("invalid authoring payload")
			w.WriteHeader(400)
			return
		}
		writes.Add(1)
		if d["action"] == "self_review" {
			if d["request_id"] != reviewID || d["case_code"] != "DEMO_0001" || d["revision"] != revision ||
				d["decision"] != "reject" || d["comment"] != "缺少预期结果" {
				t.Error("self-review changed in transit")
			}
			json.NewEncoder(w).Encode(object{"ok": true, "request_id": reviewID, "action": "self_review", "case_code": "DEMO_0001",
				"state": "accepted", "case_id": 1, "revision": revision, "decision": "reject", "review_status": 3,
				"review_id": "42", "review_url": "https://example.test/case/casereview/review/42?caseCode=DEMO_0001", "reviewed_draft": true})
			return
		}
		if d["script"] != source || d["action"] != "submit_script" || d["request_id"] != id || d["device_code"] != "auto" {
			t.Error("script submission changed in transit")
		}
		json.NewEncoder(w).Encode(object{"ok": true, "request_id": id, "action": "submit_script", "case_code": "DEMO_0001", "state": "accepted", "verify_id": "aa000000-0000-4000-8000-000000000001"})
	}))
	defer stop()
	cfg := stationweb.Config{Store: store, Password: owner, RequireLogin: true, Backend: link, StaticRoot: base, PublicOrigin: "https://example.test"}
	cat, err := nativeCatalog("mcp-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	web, err := nativeWeb(cfg, cat)
	if err != nil {
		t.Fatal(err)
	}
	defer web.CloseAgent()
	token, _, err := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "all", Role: "maintainer"})
	if err != nil {
		t.Fatal(err)
	}
	invoke := checkedMCP(t, web, owner, stationagent.NewID())
	read, write := "get_team_test_case_authoring", "submit_team_test_case_script"
	args := object{"request_id": id, "case_code": "DEMO_0001", "guide_commit": strings.Repeat("c", 40), "target": "board", "device_code": "auto", "script": source}
	if reply := invoke(owner, read, object{"view": "guide"}, true); !strings.Contains(reply, "fixture guide") {
		t.Error("missing guide")
	}
	if reply := invoke(owner, write, args, true); !strings.Contains(reply, "aa000000-0000-4000-8000-000000000001") {
		t.Error("missing verification number")
	}
	args["script"] = "fixture"
	const self = "self_review_team_test_case"
	decision := object{"case_code": "DEMO_0001", "revision": revision, "request_id": reviewID, "decision": "reject"}
	invoke(owner, self, decision, false)
	decision["comment"] = "缺少预期结果"
	if reply := invoke(owner, self, decision, true); !strings.Contains(reply, "reviewed_draft") || !strings.Contains(reply, "reject") {
		t.Error("missing self-review result")
	}
	board, _, err := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "device", Serial: "SAMPLE", Role: "maintainer"})
	if err != nil {
		t.Fatal(err)
	}
	port, _, err := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "connection", Connection: "attached", Key: "path", Role: "maintainer"})
	if err != nil {
		t.Fatal(err)
	}
	for _, credential := range []string{token, board, port} {
		list := invoke(credential, "", nil, true)
		for _, name := range []string{read, write, self, "create_team_test_case", "submit_team_test_case_review"} {
			if strings.Contains(list, name) != (credential != port) {
				t.Fatalf("wrong case tool visibility for %s", name)
			}
		}
		invoke(credential, read, object{"view": "guide"}, credential != port)
	}
	args["script"] = source
	invoke(token, write, args, true)
	invoke(board, write, args, false) // no lab/auto for a board grant
	invoke(board, self, decision, true)
	invoke(port, self, decision, false)
	if reads.Load() != 3 || writes.Load() != 4 {
		t.Fatal("unexpected platform dispatch", reads.Load(), writes.Load())
	}
}
