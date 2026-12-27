//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationweb"
)

// Exercise the public tools, Web authorization and native catalogue together.
// No model is needed to create and revise a test. The collector must stay idle.
func TestVisualCaseNativeMCP(t *testing.T) {
	base := t.TempDir()
	builtin := `{"gui_checks":[{"id":"PANEL","title":"Panel","steps":"Observe","assertion":"Visible","session":"desktop","desktop":"observe"}]}`
	if err := os.WriteFile(filepath.Join(base, "visual-cases.json"), []byte(builtin), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := stationaccess.Open(t.Context(), filepath.Join(base, "access"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	link, stop := stationweb.DemoLink(t.Context(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected board access", r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer stop()
	owner := stationagent.NewID()
	cfg := stationweb.Config{Store: store, Password: owner, RequireLogin: true, Backend: link, StaticRoot: base, PublicOrigin: "https://example.test"}
	if err = stationweb.ConfigureAgent(&cfg, stationweb.AgentOptions{Base: base, Root: base}); err != nil {
		t.Fatal(err)
	}
	cat, err := nativeCatalog("mcp-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	web, err := nativeWeb(cfg, cat)
	if err != nil {
		t.Fatal(err)
	}
	defer web.CloseAgent()
	token, _, err := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "device", Serial: "BOARD", Role: "maintainer"})
	if err != nil {
		t.Fatal(err)
	}
	invoke := checkedMCP(t, web, owner, stationagent.NewID())
	type object = map[string]any
	tools := func(auth string) map[string]bool {
		t.Helper()
		var list struct {
			Result struct{ Tools []struct{ Name string } }
		}
		if err := json.Unmarshal([]byte(invoke(auth, "", nil, true)), &list); err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		for _, tool := range list.Result.Tools {
			names[tool.Name] = true
		}
		return names
	}
	author, runner := tools(owner), tools(token)
	for _, name := range []string{"list_visual_cases", "start_visual_case_run", "get_visual_case_run", "get_visual_case_replay", "list_local_test_cases", "run_local_test_case", "get_local_test_round"} {
		if !author[name] || !runner[name] {
			t.Fatal("missing case tool", name)
		}
	}
	for _, name := range []string{"save_visual_case", "save_local_test_case"} {
		if !author[name] || !runner[name] {
			t.Fatal("incorrect shared catalogue write permission", name)
		}
	}
	call := func(name string, args object) object {
		t.Helper()
		var reply struct {
			Result struct{ StructuredContent object }
		}
		if err := json.Unmarshal([]byte(invoke(owner, name, args, true)), &reply); err != nil || reply.Result.StructuredContent == nil {
			t.Fatal("missing case receipt", name)
		}
		return reply.Result.StructuredContent
	}
	pairs := []any{
		object{"command": "Open menu", "expected": "Menu is visible"},
		object{"command": "Read title", "expected": "Menu title is visible"},
	}
	draft := object{"title": "Menu", "step_pairs": pairs, "desktop": "interact", "input_limits": object{"click_desktop": 1}}
	limited, _, err := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "device", Serial: "BOARD", Role: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	if tools(limited)["save_visual_case"] {
		t.Fatal("operator can edit shared definitions")
	}
	invoke(limited, "save_visual_case", draft, false)
	invoke(token, "save_visual_case", object{"title": "Offline", "step_pairs": pairs, "desktop": "observe"}, true)
	for _, invalid := range []object{
		{"title": "Incomplete", "step_pairs": []any{pairs[0], object{"command": "Read"}}},
		{"title": "Conflict", "step_pairs": pairs, "steps": "Other action", "assertion": "Other outcome"},
		{"title": "Over limit", "step_pairs": []any{pairs[0], object{"command": strings.Repeat("x", 2000), "expected": "Visible"}}},
	} {
		invoke(owner, "save_visual_case", invalid, false)
	}
	created := call("save_visual_case", draft)
	before := call("list_visual_cases", object{})
	if created["version"] != float64(1) || !reflect.DeepEqual(created["step_pairs"], draft["step_pairs"]) || created["id"] == nil {
		t.Fatal("missing saved steps")
	}
	draft["case_id"], draft["version"] = created["id"], created["version"]
	pairs[1].(object)["expected"] = "Menu title matches the selected item"
	delete(draft, "desktop")
	delete(draft, "input_limits")
	changed := call("save_visual_case", draft)
	invoke(owner, "save_visual_case", draft, false)
	after := call("list_visual_cases", object{})
	if changed["version"] != float64(2) || before["revision"] == after["revision"] {
		t.Fatal("edit did not advance both versions")
	}
	items, _ := after["cases"].([]any)
	if len(items) != 3 || created["input_limits"] == nil {
		t.Fatal("unexpected cases or missing input limits")
	}
	for _, entry := range items {
		item := entry.(object)
		if item["id"] != created["id"] {
			continue
		}
		if !reflect.DeepEqual(item["step_pairs"], draft["step_pairs"]) || !reflect.DeepEqual(item["input_limits"], created["input_limits"]) {
			t.Fatal("lost step pairs or changed input limits")
		}
		return
	}
	t.Fatal("updated case is missing")
}
