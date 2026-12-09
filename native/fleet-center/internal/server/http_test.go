package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/fleet-center/internal/store"
)

func TestExistingStationContractAndProjectIsolation(t *testing.T) {
	ctx := context.Background()
	database := filepath.Join(t.TempDir(), "center.sqlite")
	storage, err := store.Open(ctx, database)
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
	call("GET", "/api/fleet/work", token, "", 401)
	call("GET", "/api/fleet/events", nodeToken, "", 401)
	call("GET", "/api/fleet/events?after=unknown", token, "", 400)
	cursor := func(projectToken string) string {
		t.Helper()
		return call("GET", "/api/fleet/events", projectToken, "", 200)["revision"].(string)
	}
	waitForReceipt := func(after string) func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		t.Cleanup(cancel)
		r := httptest.NewRequest("GET", base+"/api/fleet/events?after="+after, nil).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+token)
		response := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			response <- w
		}()
		return func() {
			t.Helper()
			select {
			case w := <-response:
				var event map[string]string
				if err := json.Unmarshal(w.Body.Bytes(), &event); err != nil || w.Code != 200 ||
					event["revision"] == "" || event["revision"] == after {
					t.Fatalf("receipt event did not advance after %s: %d %s", after, w.Code, w.Body)
				}
			case <-ctx.Done():
				t.Fatal("project did not receive the event before the refresh interval")
			}
		}
	}
	waitForMailbox := func() func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		t.Cleanup(cancel)
		r := httptest.NewRequest("GET", base+"/api/fleet/work", nil).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+nodeToken)
		response := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			response <- w
		}()
		return func() {
			t.Helper()
			select {
			case w := <-response:
				if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"ready":true}` {
					t.Fatalf("mailbox wake returned %d %s", w.Code, w.Body)
				}
			case <-ctx.Done():
				t.Fatal("station did not receive the wake-up before the heartbeat interval")
			}
		}
	}
	wokeForClaim := waitForMailbox()
	initial, outsideInitial := cursor(token), cursor(outside)
	sawAllocation := waitForReceipt(initial)
	request := `{"request_id":"allocate-first","model":"pico-itx","capabilities":["serial"]}`
	allocation := call("POST", "/api/fleet/allocations", token, request, 200)["allocation"].(map[string]any)
	wokeForClaim()
	sawAllocation()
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
	wokeForOperation := waitForMailbox()
	command := call("POST", path+"/commands", token, operation, 200)["command"].(map[string]any)
	wokeForOperation()
	cid := command["id"].(string)
	if got := heartbeat("[]")[0].(map[string]any); got["command_id"] != cid || got["kind"] != "terminal-open" {
		t.Fatalf("unexpected delivery: %v", got)
	}
	beforeReceipt := cursor(token)
	sawReceipt := waitForReceipt(beforeReceipt)
	heartbeat(`[{"command_id":"` + cid + `","status":"ok","result":{"session_id":"fixture-session","nested":{"password":"fixture-private"}}}]`)
	sawReceipt()
	if got := call("GET", "/api/fleet/events?after="+beforeReceipt, token, "", 200)["revision"]; got != cursor(token) {
		t.Fatalf("reconnected project received stale cursor: %v", got)
	}
	if cursor(outside) != outsideInitial {
		t.Fatal("project observed another project's event")
	}
	result := call("GET", path+"/commands/"+cid, token, "", 200)["command"]
	data, err := json.Marshal(result)
	if err != nil || bytes.Contains(data, []byte("fixture-private")) || !bytes.Contains(data, []byte("fixture-session")) {
		t.Fatalf("receipt filtering failed: %s (%v)", data, err)
	}
	if other := call("GET", "/api/fleet/resources", outside, "", 200)["resources"].([]any); len(other) != 0 {
		t.Fatalf("outside project saw resources: %v", other)
	}
	last := cursor(token)
	if err := storage.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	handler, err = New(reopened, Options{Port: "8900", Version: "1.19.170"})
	if err != nil {
		t.Fatal(err)
	}
	if got := call("GET", "/api/fleet/events?after="+beforeReceipt, token, "", 200)["revision"]; got != last {
		t.Fatalf("restarted center returned cursor %v, want %s", got, last)
	}
	resultAfterRestart := call("GET", path+"/commands/"+cid, token, "", 200)["command"].(map[string]any)
	if resultAfterRestart["id"] != cid || resultAfterRestart["status"] != "ok" {
		t.Fatalf("restarted center returned a different operation: %v", resultAfterRestart)
	}
	if got := heartbeat("[]"); len(got) != 0 {
		t.Fatalf("acknowledged operation was delivered again after restart: %v", got)
	}
}
