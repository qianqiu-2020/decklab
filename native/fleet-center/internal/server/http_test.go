package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"decklab/fleet-center/internal/store"
)

func TestExistingStationContractAndProjectIsolation(t *testing.T) {
	ctx := context.Background()
	storage, err := store.Open(ctx, filepath.Join(t.TempDir(), "center.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { storage.Close() })
	token, err := storage.IssueProjectToken(ctx, "firmware")
	if err != nil {
		t.Fatal(err)
	}
	outside, err := storage.IssueProjectToken(ctx, "other-team")
	if err != nil {
		t.Fatal(err)
	}
	invite, err := storage.Invite(ctx, "firmware", "rack")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := New(storage, Options{Port: "8900", Version: "1.19.170"})
	if err != nil {
		t.Fatal(err)
	}
	const base = "http://127.0.0.1:8900"
	call := func(method, path, bearerToken, body string, status int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, base+path, strings.NewReader(body))
		if bearerToken != "" {
			r.Header.Set("Authorization", "Bearer "+bearerToken)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-DeckLab-Station-Version", "1.19.168")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s status %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	nodeToken := strings.Repeat("n", 43)
	enrollment := `{"name":"example rack","token":"` + nodeToken + `"}`
	enrolled := call("POST", "/api/fleet/enroll", invite, enrollment, 200)
	if retry := call("POST", "/api/fleet/enroll", invite, enrollment, 200); retry["node_id"] != enrolled["node_id"] {
		t.Fatal("enrollment retry created another node")
	}
	call("GET", "/api/fleet/nodes", nodeToken, "", 401)
	heartbeat := func(receipts string) []any {
		t.Helper()
		data := `{"resources":[{"id":"pico","serial":"TEST-BOARD-01","model":"Pico-ITX","capabilities":["serial"],
			"available":true,"connection_id":"uart-1"}],"paused":false,"receipts":` + receipts + `}`
		return call("POST", "/api/fleet/sync", nodeToken, data, 200)["commands"].([]any)
	}
	if got := heartbeat("[]"); len(got) != 0 {
		t.Fatalf("idle station received commands: %v", got)
	}
	nodes := call("GET", "/api/fleet/nodes", token, "", 200)["nodes"].([]any)
	if node := nodes[0].(map[string]any); node["version"] != "1.19.168" || node["online"] != true {
		t.Fatalf("registered node status: %v", node)
	}
	request := `{"request_id":"allocate-first","model":"pico-itx","capabilities":["serial"]}`
	allocation := call("POST", "/api/fleet/allocations", token, request, 200)["allocation"].(map[string]any)
	if allocation["model"] != "pico-itx" || allocation["state"] != "claiming" || allocation["serial"] != "TEST-BOARD-01" {
		t.Fatalf("claim was not scheduled: %v", allocation)
	}
	path := "/api/fleet/allocations/" + allocation["id"].(string)
	call("GET", path, outside, "", 404)
	first := heartbeat("[]")[0].(map[string]any)
	retry := heartbeat("[]")[0].(map[string]any)
	if first["command_id"] != retry["command_id"] || first["valid_until"] != retry["valid_until"] {
		t.Fatalf("claim changed between polls: %v and %v", first, retry)
	}
	claim := `[{"command_id":"` + first["command_id"].(string) + `","status":"ok","result":{"execution_lease":"fixture-private"}}]`
	heartbeat(claim)
	heartbeat(claim)
	if active := call("GET", path, token, "", 200)["allocation"].(map[string]any); active["state"] != "active" {
		t.Fatalf("receipt did not activate allocation: %v", active)
	}
	operation := `{"request_id":"terminal-first","kind":"terminal-open","args":{"channel":"serial"}}`
	command := call("POST", path+"/commands", token, operation, 200)["command"].(map[string]any)
	cid := command["id"].(string)
	if got := heartbeat("[]")[0].(map[string]any); got["command_id"] != cid || got["kind"] != "terminal-open" {
		t.Fatalf("unexpected delivery: %v", got)
	}
	heartbeat(`[{"command_id":"` + cid + `","status":"ok","result":{"session_id":"fixture-session","nested":{"password":"fixture-private"}}}]`)
	result := call("GET", path+"/commands/"+cid, token, "", 200)["command"]
	data, err := json.Marshal(result)
	if err != nil || bytes.Contains(data, []byte("fixture-private")) || !bytes.Contains(data, []byte("fixture-session")) {
		t.Fatalf("receipt filtering failed: %s (%v)", data, err)
	}
	if other := call("GET", "/api/fleet/resources", outside, "", 200)["resources"].([]any); len(other) != 0 {
		t.Fatalf("outside project saw resources: %v", other)
	}
}
