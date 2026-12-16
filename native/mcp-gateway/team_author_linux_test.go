//go:build decklab_registry_slice

package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationweb"
)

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
		if r.URL.Path != "/api/team-test-cases" || r.Header.Get("X-DeckLab-Owner") != "1" || r.Header.Get("X-DeckLab-Actor") != "web" || r.Header.Get("Authorization") != "" {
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
	for _, name := range []string{read, write, self, "create_team_test_case", "submit_team_test_case_review"} {
		if strings.Contains(invoke(token, "", nil, true), name) {
			t.Fatalf("maintainer can see %s", name)
		}
	}
	invoke(token, read, object{"view": "guide"}, false)
	invoke(token, write, args, false)
	invoke(token, self, decision, false)
	if reads.Load() != 1 || writes.Load() != 2 {
		t.Fatal("unexpected platform dispatch", reads.Load(), writes.Load())
	}
}
