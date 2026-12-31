//go:build decklab_registry_slice

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationweb"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type taskFields = stationapi.Object

// The only fake is the collector. Requests pass through the real Web
// authentication, scope checks, MCP SDK, catalog and stationapi client.
type taskFixture struct {
	t                         *testing.T
	store                     *stationaccess.Store
	cfg                       stationweb.Config
	web                       *stationweb.Server
	token, owner, other       string
	grant                     stationaccess.Grant
	mu                        sync.Mutex
	jobs                      map[string]taskFields
	starts, cancels, confirms int
	wait                      chan struct{}
	listening, stopped        chan struct{}
}

func newTaskFixture(t *testing.T) *taskFixture {
	t.Helper()
	base := t.TempDir()
	f := &taskFixture{t: t, owner: stationapi.RandomID(32), jobs: make(map[string]taskFields), wait: make(chan struct{}), listening: make(chan struct{}, 8), stopped: make(chan struct{}, 8)}
	store, err := stationaccess.Open(t.Context(), filepath.Join(base, "agent-grants.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	f.store = store
	t.Cleanup(func() { f.store.Close() })
	issue := func() (string, stationaccess.Grant) {
		token, g, e := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "all", Role: "maintainer"})
		if e != nil {
			t.Fatal(e)
		}
		return token, g
	}
	f.token, f.grant = issue()
	f.other, _ = issue()
	backend, stop := stationweb.DemoLink(t.Context(), http.HandlerFunc(f.collect))
	t.Cleanup(stop)
	f.cfg = stationweb.Config{Store: store, Password: f.owner, RequireLogin: true, Backend: backend, StaticRoot: base, PublicOrigin: "https://example.test"}
	f.restart()
	t.Cleanup(func() { f.web.CloseAgent() })
	return f
}

func (f *taskFixture) restart() {
	f.t.Helper()
	if f.web != nil {
		f.web.CloseAgent()
		if err := f.store.Close(); err != nil {
			f.t.Fatal(err)
		}
		store, err := stationaccess.Open(f.t.Context(), filepath.Join(f.cfg.StaticRoot, "agent-grants.sqlite3"))
		if err != nil {
			f.t.Fatal(err)
		}
		f.store, f.cfg.Store = store, store
	}
	c, err := nativeCatalog("mcp-catalog.json")
	if err != nil {
		f.t.Fatal(err)
	}
	web, err := nativeWeb(f.cfg, c)
	if err != nil {
		f.t.Fatal(err)
	}
	f.web = web
}

func (f *taskFixture) collect(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-DeckLab-Task-Scope", "2")
	send := func(body taskFields) { _ = json.NewEncoder(w).Encode(body) }
	if r.Header.Get("Authorization") != "" {
		f.t.Error("Bearer leaked to collector")
	}
	switch r.URL.Path {
	case "/api/devices":
		var rows []taskFields
		for _, k := range []string{"a", "b", "c", "d"} {
			rows = append(rows, taskFields{"key": k, "serial": "board-" + k, "connection_id": "link-" + k, "alive": true})
		}
		send(taskFields{"devices": rows})
		return
	case "/api/capabilities":
		io.WriteString(w, `{"api_version":1,"contract":{"name":"decklab-execution","revision":1},
"tasks":{"request_dedup":{"supported":true,"persistent":true,"parameter":"request_id","scope":["actor","request_id"],"kinds":["board-test","adb-command"]},
"request_lookup":{"supported":true,"endpoint":"/api/task","parameter":"request_id"},
"outcome":{"field":"outcome","independent_of_state":true,"values":["verified","unknown","not-issued","issued","observed","acknowledged"]}}}`)
		return
	case "/api/flash-capabilities":
		send(taskFields{"board_serial": "board-a"})
		return
	case "/api/session":
		f.listening <- struct{}{}
		select {
		case <-r.Context().Done():
			f.stopped <- struct{}{}
			return
		case <-f.wait:
			send(taskFields{"key": "a", "sid": "serial", "alive": true, "off": 5, "data_b64": "aGVsbG8="})
			return
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var input taskFields
	if r.Method == "POST" {
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			f.t.Error("missing submission")
			w.WriteHeader(400)
			return
		}
	}
	switch r.URL.Path {
	case "/api/image-download":
		f.starts++
		actor := r.Header.Get("X-DeckLab-Actor")
		if actor == "" && r.Header.Get("X-DeckLab-Owner") == "1" {
			actor = "web"
		}
		task := taskFields{"id": strings.Repeat("f", 24), "actor": actor, "state": "running",
			"kind": "image-download", "request_id": "original-download", "targets": []taskFields{{"serial": "", "connection_id": "image-downloads"}}}
		if input["request_id"] == "completed-alias" {
			task["state"] = "completed"
			task["result"] = taskFields{"preparation_task": taskFields{"id": strings.Repeat("e", 24)}}
		}
		f.jobs[taskString(task["id"])] = task
		send(taskFields{"task": task, "request_id": input["request_id"], "cache_hit": true})
	case "/api/task-start":
		f.starts++
		for _, j := range f.jobs {
			if j["request_id"] == input["request_id"] && j["actor"] == r.Header.Get("X-DeckLab-Actor") {
				send(taskFields{"task": j})
				return
			}
			if taskRunning(j) && j["key"] == input["key"] {
				w.WriteHeader(423)
				send(taskFields{"code": "busy", "detail": "board is busy", "blocking_task_id": j["id"]})
				return
			}
		}
		id := stationapi.RandomID(12)
		j := taskFields{"id": id, "request_id": input["request_id"], "actor": r.Header.Get("X-DeckLab-Actor"), "key": input["key"], "kind": input["kind"], "state": "running", "outcome": "issued", "cancel_requested": false,
			"board_targets": []any{input["serial"]}, "targets": []taskFields{{"serial": input["serial"], "connection_id": input["connection_id"]}}, "progress": taskFields{"phase": "board-test-round", "round": 1, "rounds": 3}}
		if input["kind"] == "flash" {
			j["protected"] = true
			j["progress"] = taskFields{"phase": "writing", "partition": "rootfs", "partition_done": 4096, "partition_total": 16384}
			j["board_targets"] = []string{"board-a"}
			j["flash_targets"] = []taskFields{{"target_id": input["target_id"], "generation": input["target_generation"]}}
			j["flash"] = taskFields{"plan_id": input["plan_id"], "binding_revision": input["binding_revision"],
				"target_id": input["target_id"], "target_generation": input["target_generation"], "dispatch_issued": true}
			f.jobs[id] = j
			// The collector committed this write, but the admission response
			// was lost. Only an original-request lookup can confirm it.
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if input["kind"] == "nor-backup" {
			target, gen := input["target_id"], input["target_generation"]
			layout := strings.Repeat("f", 64)
			j["kind"], j["progress"] = "flash", taskFields{"phase": "awaiting-selection"}
			j["flash_targets"] = []taskFields{{"target_id": target, "generation": gen}}
			j["board_targets"] = []string{"board-a"}
			j["flash"] = taskFields{
				"operation": "nor-workspace", "attempt_id": id, "request_serial": "board-a", "target_id": target, "target_generation": gen,
				"selection_workspace": true, "dispatch_issued": false, "recovery_required": false, "plan_id": "", "selection_layout": layout,
				"selection_deadline": time.Now().Add(time.Minute).Unix(), "inspection": taskFields{"layout_digest": layout}, "nor_before": taskFields{"layout_digest": layout},
			}
		}
		f.jobs[id] = j
		send(taskFields{"task": j})
	case "/api/task":
		j := f.jobs[r.URL.Query().Get("id")]
		if request := r.URL.Query().Get("request_id"); request != "" {
			for _, row := range f.jobs {
				if row["request_id"] == request && row["actor"] == r.Header.Get("X-DeckLab-Actor") {
					j = row
					break
				}
			}
		}
		if r.URL.Query().Get("request_id") == "running-alias" {
			j = maps.Clone(f.jobs[strings.Repeat("f", 24)])
			j["request_id"] = "running-alias"
		}
		if j == nil {
			w.WriteHeader(404)
			send(taskFields{"detail": "task not found"})
			return
		}
		send(taskFields{"task": j})
	case "/api/flash-selection":
		j := f.jobs[taskString(input["id"])]
		if j == nil || input["plan_id"] != strings.Repeat("c", 24) || input["layout_digest"] != strings.Repeat("f", 64) || input["target_id"] != strings.Repeat("a", 24) {
			w.WriteHeader(409)
			return
		}
		f.confirms++
		taskObject(j["flash"])["selection_request"] = input
		j["progress"] = taskFields{"phase": "writing"}
		send(taskFields{"task": j})
	case "/api/task-cancel":
		j := f.jobs[taskString(input["id"])]
		if j == nil || j["actor"] != r.Header.Get("X-DeckLab-Actor") {
			w.WriteHeader(403)
			return
		}
		f.cancels++
		if j["protected"] == true {
			w.WriteHeader(409)
			send(taskFields{"code": "unsafe-task-cancel", "detail": "unsafe to stop"})
			return
		}
		j["cancel_requested"] = true
		send(taskFields{"task": j})
	default:
		f.t.Error("unexpected collector path", r.URL.Path)
		w.WriteHeader(403)
	}
}

func (f *taskFixture) change(request string, patch taskFields) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, j := range f.jobs {
		if j["request_id"] == request {
			maps.Copy(j, patch)
			return
		}
	}
	f.t.Fatal("missing job", request)
}

const tasksVersion = "2026-07-28"

func (f *taskFixture) rpc(token, version, method string, params taskFields, capable bool) (int, taskFields) {
	f.t.Helper()
	params = maps.Clone(params)
	if version == tasksVersion {
		caps := taskFields{}
		if capable {
			caps["extensions"] = taskFields{"io.modelcontextprotocol/tasks": taskFields{}}
		}
		if params["form"] == true {
			caps["elicitation"] = taskFields{"form": taskFields{}}
		}
		delete(params, "form")
		structuredOnly := taskObject(params["_meta"])["io.decklab/structuredOnly"] == true
		params["_meta"] = taskFields{"io.modelcontextprotocol/protocolVersion": version,
			"io.modelcontextprotocol/clientInfo":         taskFields{"name": "test", "version": "1"},
			"io.modelcontextprotocol/clientCapabilities": caps}
		if structuredOnly {
			taskObject(params["_meta"])["io.decklab/structuredOnly"] = true
		}
	}
	body, _ := json.Marshal(taskFields{"jsonrpc": "2.0", "method": method, "id": 1, "params": params})
	ctx, disconnect := context.WithCancel(f.t.Context())
	defer disconnect()
	r := httptest.NewRequestWithContext(ctx, "POST", "/mcp", bytes.NewReader(body))
	r.TLS = &tls.ConnectionState{}
	r.Host = "example.test"
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Mcp-Protocol-Version", version)
	r.Header.Set("Mcp-Method", method)
	// Must be stripped even for another valid grant.
	r.Header.Set("X-DeckLab-MCP-Principal", f.grant.Actor)
	r.Header.Set("X-DeckLab-MCP-Owner", "1")
	if name := taskString(params["name"]); name != "" {
		r.Header.Set("Mcp-Name", name)
	}
	if id := taskString(params["taskId"]); id != "" {
		r.Header.Set("Mcp-Name", id)
	}
	w := httptest.NewRecorder()
	f.web.ServeHTTP(w, r)
	var reply taskFields
	if strings.Contains(w.Body.String(), token) {
		f.t.Fatal("credential in response")
	}
	if json.Unmarshal(w.Body.Bytes(), &reply) != nil {
		f.t.Fatalf("%s HTTP %d: %.350s", method, w.Code, w.Body.String())
	}
	return w.Code, reply
}

func (f *taskFixture) send(method string, p taskFields) taskFields {
	f.t.Helper()
	code, resp := f.rpc(f.token, tasksVersion, method, p, true)
	if code != 200 || resp["error"] != nil {
		f.t.Fatalf("%s HTTP %d %+v", method, code, resp)
	}
	return taskObject(resp["result"])
}

func caseParams(key, request string) taskFields {
	return taskFields{"name": "run_local_test_case", "arguments": taskFields{"device": key, "connection_id": "link-" + key, "request_id": request, "case_id": "saved", "case_revision": 4, "rounds": 3}}
}

func (f *taskFixture) start(p taskFields) string {
	f.t.Helper()
	r := f.send("tools/call", p)
	id := taskString(r["taskId"])
	if !taskHandle.MatchString(id) || r["resultType"] != "task" || r["createdAt"] == nil || r["lastUpdatedAt"] == nil || r["ttlMs"] == nil || r["result"] != nil || r["content"] != nil {
		f.t.Fatalf("expected flat CreateTaskResult, got %+v", r)
	}
	return id
}

func (f *taskFixture) get(id, status string) taskFields {
	f.t.Helper()
	r := f.send("tasks/get", taskFields{"taskId": id})
	if r["resultType"] != "complete" || r["status"] != status || r["taskId"] != id || taskString(r["statusMessage"]) == "" || (r["result"] != nil) != (status == "completed") || (r["error"] != nil) != (status == "failed") {
		f.t.Fatalf("expected %s got %+v", status, r)
	}
	return r
}

func TestNativeTasks(t *testing.T) {
	f := newTaskFixture(t)
	p := caseParams("a", "test-case-a")
	id := f.start(p)
	if f.start(p) != id {
		t.Fatal("retry changed handle")
	}
	first := f.get(id, "working")
	if f.get(id, "working")["lastUpdatedAt"] != first["lastUpdatedAt"] {
		t.Fatal("poll mutated task")
	}
	for _, method := range []string{"tasks/get", "tasks/update", "tasks/cancel"} {
		for _, token := range []string{f.owner, f.other} {
			_, msg := f.rpc(token, tasksVersion, method, taskFields{"taskId": id, "inputResponses": taskFields{}}, true)
			if taskObject(msg["error"])["code"] != float64(-32602) {
				t.Fatal("cross-principal access", msg)
			}
		}
	}
	if r := f.send("tools/call", caseParams("a", "busy-case-a")); r["isError"] != true || r["taskId"] != nil {
		t.Fatal("same board operation allowed", r)
	}
	id2 := f.start(caseParams("b", "test-case-b"))
	f.get(id2, "working")
	f.restart()
	f.get(id, "working")
	if f.start(p) != id {
		t.Fatal("restart replay changed handle")
	}
	f.change("test-case-a", taskFields{"state": "completed", "outcome": "verified", "result": taskFields{"ok": true}})
	completed := f.get(id, "completed")
	result := taskObject(completed["result"])
	if result["isError"] == true || taskObject(result["structuredContent"])["receipt"] == nil || completed["ttlMs"].(float64) >= first["ttlMs"].(float64) {
		t.Fatal(completed)
	}
	f.change("test-case-b", taskFields{"state": "failed", "error": "simulated failure"})
	if taskObject(f.get(id2, "completed")["result"])["isError"] != true {
		t.Fatal("equipment failure lost")
	}
	f.restart()
	f.get(id2, "completed")
	if f.starts != 3 || f.cancels != 0 {
		t.Fatal("unexpected dispatches", f.starts, f.cancels)
	}
}

func TestNativeTasksRetention(t *testing.T) {
	created := time.Unix(1_800_000_000, 0)
	record := newTaskRecord(created, "test", "run_test_plan")
	terminal := created.Add(taskAdmission + 7*24*time.Hour + 5*time.Minute + time.Hour)
	if *taskState(record, "plan").TTLms < terminal.Add(taskRetention).Sub(created).Milliseconds() {
		t.Fatal("long plan would lose its handle before the result could be retrieved")
	}
	setTaskState(record, terminal, "completed", "done")
	if record.Expires != terminal.Add(taskRetention).UnixMilli() {
		t.Fatal("plan did not enter result retention")
	}
	record = newTaskRecord(created, "test", "start_flash")
	expiry := created.Add(taskLifetime)
	setTaskState(record, expiry.Add(-time.Minute), "completed", "done")
	if record.Expires != expiry.UnixMilli() || *taskState(record, "flash").TTLms != taskLifetime.Milliseconds() {
		t.Fatal("a late first observation extended the original TTL")
	}
}

func TestNativeTasksWallClock(t *testing.T) {
	if os.Getenv("DECKLAB_TEST_MCP_LONG") != "1" {
		t.Skip("set DECKLAB_TEST_MCP_LONG=1 for 10, 61 and 601 second simulated jobs")
	}
	f := newTaskFixture(t)
	started := time.Now()
	var ids []string
	durations := []time.Duration{10 * time.Second, 61 * time.Second, 601 * time.Second}
	var workers sync.WaitGroup
	ctx, cancel := context.WithCancel(t.Context())
	defer func() { cancel(); workers.Wait() }()
	for i, duration := range durations {
		key := string(rune('a' + i))
		req := "long-test-" + key
		id := f.start(caseParams(key, req))
		ids = append(ids, id)
		f.get(id, "working")
		workers.Go(func() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(duration):
				f.change(req, taskFields{"state": "completed", "outcome": "verified", "result": taskFields{"ok": true}})
			}
		})
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("task creation waited for execution")
	}
	f.restart()
	for i, duration := range durations {
		for {
			before := time.Now()
			r := f.send("tools/call", taskFields{"name": "list_devices", "arguments": taskFields{}})
			if r["taskId"] != nil || r["isError"] == true || time.Since(before) > 2*time.Second {
				t.Fatal("slow sync query", r)
			}
			state := f.send("tasks/get", taskFields{"taskId": ids[i]})
			if state["status"] == "completed" {
				if time.Since(started) < duration || taskObject(state["result"])["isError"] == true {
					t.Fatal(state)
				}
				t.Logf("%s complete at %s with a responsive list_devices", duration, time.Since(started))
				break
			}
			if state["status"] != "working" || time.Since(started) > duration+10*time.Second {
				t.Fatal(state)
			}
			time.Sleep(time.Second)
		}
	}
	if f.starts != len(ids) {
		t.Fatal(fmt.Sprintf("expected 3 original starts, got %d", f.starts))
	}
}

func TestNativeTasksCancellation(t *testing.T) {
	f := newTaskFixture(t)
	id := f.start(caseParams("a", "cancel-case-a"))
	p := taskFields{"taskId": id}
	f.change("cancel-case-a", taskFields{"protected": true})
	_, reply := f.rpc(f.token, tasksVersion, "tasks/cancel", p, true)
	if e := taskObject(reply["error"]); e["code"] != float64(-32603) || taskObject(e["data"])["code"] != "unsafe-task-cancel" {
		t.Fatal("unsafe cancellation succeeded", reply)
	}
	f.get(id, "working")
	f.change("cancel-case-a", taskFields{"protected": false})
	for range 2 {
		if ack := f.send("tasks/cancel", p); ack["taskId"] != nil || ack["status"] != nil || ack["resultType"] != "complete" {
			t.Fatal(ack)
		}
	}
	if !strings.Contains(taskString(f.get(id, "working")["statusMessage"]), "取消") {
		t.Fatal("cancel intent invisible")
	}
	f.change("cancel-case-a", taskFields{"state": "cancelled", "cancel_effective": true})
	f.get(id, "cancelled")
	f.send("tasks/cancel", p)
	if f.cancels != 2 {
		t.Fatal("cancellation repeated", f.cancels)
	}
	id = f.start(caseParams("a", "cancel-case-b"))
	f.change("cancel-case-b", taskFields{"state": "cancelled", "cancel_effective": true, "result": taskFields{"cleanup_confirmed": false}})
	if taskObject(f.get(id, "completed")["result"])["isError"] != true {
		t.Fatal("unconfirmed cleanup hidden")
	}
	id = f.start(caseParams("a", "lost-worker"))
	f.change("lost-worker", taskFields{"state": "interrupted", "outcome": "unknown", "result": taskFields{"recovery_required": true}})
	f.restart()
	if taskObject(f.get(id, "completed")["result"])["isError"] != true || f.starts != 3 {
		t.Fatal("uncertain collector execution replayed")
	}
	id = f.start(caseParams("a", "cancel-unknown"))
	f.change("cancel-unknown", taskFields{"state": "cancelled", "cancel_effective": true, "outcome": "unknown"})
	if taskObject(f.get(id, "completed")["result"])["isError"] != true {
		t.Fatal("unconfirmed cancellation must retain the tool's error receipt")
	}
}

func TestNativeTasksBatch(t *testing.T) {
	f := newTaskFixture(t)
	targets := []taskFields{}
	for _, k := range []string{"a", "b"} {
		targets = append(targets, taskFields{"device": k, "connection_id": "link-" + k, "request_id": "batch-job-" + k})
	}
	args := taskFields{"name": "run_local_test_case", "arguments": taskFields{"targets": targets, "case_id": "saved", "rounds": 3, "case_revision": 4}}
	id := f.start(args)
	if f.start(args) != id {
		t.Fatal("duplicate batch accepted")
	}
	f.change("batch-job-a", taskFields{"state": "completed", "outcome": "verified"})
	if !strings.Contains(taskString(f.get(id, "working")["statusMessage"]), "1/2") {
		t.Fatal("missing partial progress")
	}
	f.send("tasks/cancel", taskFields{"taskId": id})
	if f.cancels != 1 || f.starts != 2 {
		t.Fatal("batch should cancel only remaining jobs")
	}
	f.change("batch-job-b", taskFields{"state": "cancelled", "cancel_effective": true})
	result := taskObject(f.get(id, "completed")["result"])
	if result["isError"] != true || taskObject(result["structuredContent"])["failed_count"] != float64(1) {
		t.Fatal(result)
	}
}

func TestNativeTasksPartialBatch(t *testing.T) {
	f := newTaskFixture(t)
	busy := f.start(caseParams("a", "occupied"))
	targets := []taskFields{
		{"device": "a", "connection_id": "link-a", "request_id": "partial-job-a"},
		{"device": "b", "connection_id": "link-b", "request_id": "partial-job-b"},
	}
	args := taskFields{"name": "run_local_test_case", "arguments": taskFields{"targets": targets, "case_id": "saved", "rounds": 3, "case_revision": 4}}
	reply := f.send("tools/call", args)
	data := taskObject(reply["structuredContent"])
	rows, ok := data["results"].([]any)
	if reply["resultType"] != "complete" || reply["taskId"] != nil || reply["isError"] == true ||
		data["ok"] != false || data["failed_count"] != float64(1) || !ok || len(rows) != 2 {
		t.Fatal("partially issued batch must preserve the immediate recovery instructions", reply)
	}
	other := taskObject(taskObject(rows[1])["task"])
	if taskObject(rows[0])["ok"] != false || other["request_id"] != "partial-job-b" || !collectorID.MatchString(taskString(other["id"])) {
		t.Fatal("partial batch lost a rejection or an accepted receipt", rows)
	}
	// Cancelling the original board's job cannot cancel the independently
	// admitted board or repeat the rejected submission.
	f.send("tasks/cancel", taskFields{"taskId": busy})
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.jobs) != 2 || f.jobs[taskString(other["id"])]["cancel_requested"] != false || f.starts != 3 || f.cancels != 1 {
		t.Fatal("partial batch created another job or coupled independent cancellations")
	}
}

func TestNativeTasksFlashLostResponse(t *testing.T) {
	f := newTaskFixture(t)
	const request = "lost-flash-reply"
	plan := strings.Repeat("c", 24)
	args := taskFields{"target": taskFields{"target_id": strings.Repeat("a", 24), "target_generation": strings.Repeat("b", 24)},
		"binding_revision": 1, "plan_id": plan, "request_id": request}
	call := taskFields{"name": "start_flash", "arguments": args}
	id := f.start(call)
	f.restart()
	if f.start(call) != id {
		t.Fatal("original admission not recovered")
	}
	for range 2 {
		r := f.get(id, "working")
		message := taskString(r["statusMessage"])
		if !strings.Contains(message, "rootfs") || !strings.Contains(message, "4096/16384") || r["result"] != nil {
			t.Fatal("missing measured progress or premature result", r)
		}
	}
	_, refused := f.rpc(f.token, tasksVersion, "tasks/cancel", taskFields{"taskId": id}, true)
	if taskObject(taskObject(refused["error"])["data"])["code"] != "unsafe-task-cancel" {
		t.Fatal("write interruption was not refused", refused)
	}
	f.get(id, "working")
	f.change(request, taskFields{"state": "completed", "outcome": "verified", "result": taskFields{
		"ok": true, "write_result": "completed", "verify_result": "verified", "cleanup_confirmed": true}})
	result := taskObject(f.get(id, "completed")["result"])
	data := taskObject(result["structuredContent"])
	task := taskObject(data["task"])
	if result["isError"] == true || taskObject(task["flash"])["plan_id"] != plan || task["request_id"] != request ||
		taskObject(taskObject(data["events"])["arguments"])["task_id"] != task["id"] {
		t.Fatal("lost plan or original log selector", data)
	}
	f.restart()
	if f.start(call) != id || f.get(id, "completed")["result"] == nil || f.starts != 1 || len(f.jobs) != 1 {
		t.Fatal("retry or poll dispatched another write")
	}
}

func TestNativeTasksInput(t *testing.T) {
	f := newTaskFixture(t)
	args := taskFields{"target": taskFields{"target_id": strings.Repeat("a", 24), "target_generation": strings.Repeat("b", 24)}, "binding_revision": 1, "request_id": "storage-form"}
	id := f.start(taskFields{"name": "read_device_storage", "arguments": args, "form": true})
	p := taskFields{"taskId": id, "form": true}
	get := f.send("tasks/get", p)
	if get["status"] != "input_required" || get["result"] != nil || len(taskObject(get["inputRequests"])) != 1 {
		t.Fatal(get)
	}
	key := ""
	for k := range taskObject(get["inputRequests"]) {
		key = k
	}
	f.restart()
	if taskObject(f.send("tasks/get", p)["inputRequests"])[key] == nil {
		t.Fatal("pending form lost")
	}
	f.send("tasks/update", taskFields{"taskId": id, "inputResponses": taskFields{"other": taskFields{"action": "decline"}}})
	responses := taskFields{key: taskFields{"action": "accept", "content": taskFields{"approved": true, "plan_id": strings.Repeat("c", 24)}}}
	for _, m := range []string{"tasks/get", "tasks/update"} {
		code, r := f.rpc(f.token, tasksVersion, m, taskFields{"taskId": id, "inputResponses": responses}, true)
		if code != 400 || taskObject(r["error"])["code"] != float64(-32021) {
			t.Fatal("missing form capability", m, code, r)
		}
	}
	_, r := f.rpc(f.token, tasksVersion, "tasks/update", taskFields{"taskId": id, "form": true, "inputResponses": taskFields{key: taskFields{"action": "accept"}}}, true)
	if taskObject(r["error"])["code"] != float64(-32602) || f.confirms != 0 || f.cancels != 0 {
		t.Fatal("invalid form accepted", r)
	}
	p["inputResponses"] = responses
	for range 2 {
		if r := f.send("tasks/update", p); r["taskId"] != nil || r["status"] != nil || r["resultType"] != "complete" {
			t.Fatal(r)
		}
	}
	if f.confirms != 1 || f.cancels != 0 {
		t.Fatal("duplicate input dispatch")
	}
	f.get(id, "working")
	f.change("storage-form", taskFields{"state": "completed", "outcome": "verified"})
	f.get(id, "completed")
	args["request_id"] = "storage-decline"
	id = f.start(taskFields{"name": "read_device_storage", "arguments": args, "form": true})
	get = f.send("tasks/get", taskFields{"taskId": id, "form": true})
	for k := range taskObject(get["inputRequests"]) {
		f.send("tasks/update", taskFields{"taskId": id, "form": true, "inputResponses": taskFields{k: taskFields{"action": "decline"}}})
	}
	if f.cancels != 1 || f.confirms != 1 {
		t.Fatal("decline was not forwarded as cancellation")
	}
	f.get(id, "working")
}

func TestNativeTasksAuthorization(t *testing.T) {
	f := newTaskFixture(t)
	id := f.start(caseParams("a", "authorized-task"))
	for _, m := range []string{"tasks/get", "tasks/update", "tasks/cancel"} {
		for _, invalid := range []string{"missing", strings.Repeat("0", 32)} {
			code, r := f.rpc(f.token, tasksVersion, m, taskFields{"taskId": invalid, "inputResponses": taskFields{}}, true)
			if code != 400 || taskObject(r["error"])["code"] != float64(-32602) {
				t.Fatal("invalid task ID", code, r)
			}
		}
		code, r := f.rpc(f.token, tasksVersion, m, taskFields{"taskId": id, "inputResponses": taskFields{}}, false)
		if code != 400 || taskObject(r["error"])["code"] != float64(-32021) {
			t.Fatal("missing capability", code, r)
		}
	}
	f.change("authorized-task", taskFields{"actor": "another-actor"})
	_, r := f.rpc(f.token, tasksVersion, "tasks/get", taskFields{"taskId": id}, true)
	if taskObject(r["error"])["code"] != float64(-32602) {
		t.Fatal("wrong collector identity", r)
	}
	f.change("authorized-task", taskFields{"actor": f.grant.Actor})
	if e := f.store.MCPTasks().Expire(t.Context(), time.Now().Add(2*taskLifetime)); e != nil {
		t.Fatal(e)
	}
	code, r := f.rpc(f.token, tasksVersion, "tasks/get", taskFields{"taskId": id}, true)
	if code != 400 || taskObject(r["error"])["code"] != float64(-32602) {
		t.Fatal("expired task", code, r)
	}
	id = f.start(caseParams("b", "revoked-task"))
	if _, err := f.store.Revoke(t.Context(), f.grant.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	code, _ = f.rpc(f.token, tasksVersion, "tasks/cancel", taskFields{"taskId": id}, true)
	if code != 401 || f.cancels != 0 {
		t.Fatal("revoked grant kept control", code)
	}
}

func (f *taskFixture) untilTerminal(id, status string) taskFields {
	t := f.t
	t.Helper()
	for deadline := time.Now().Add(12 * time.Second); time.Now().Before(deadline); {
		r := f.send("tasks/get", taskFields{"taskId": id})
		if r["status"] == status {
			return f.get(id, status)
		}
		if r["status"] != "working" {
			t.Fatal(r)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("worker did not exit")
	return nil
}

func TestNativeTasksWebWait(t *testing.T) {
	f := newTaskFixture(t)
	p := taskFields{"name": "read_terminal", "arguments": taskFields{"device": "a", "connection_id": "link-a", "wait_seconds": 5}}
	wait := func(ch chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("backend wait was not started or stopped")
		}
	}
	id := f.start(p)
	wait(f.listening)
	f.get(id, "working")
	f.send("tasks/cancel", taskFields{"taskId": id})
	wait(f.stopped)
	f.untilTerminal(id, "cancelled")
	f.send("tasks/cancel", taskFields{"taskId": id})
	id = f.start(p)
	wait(f.listening)
	f.restart()
	wait(f.stopped)
	failed := f.get(id, "failed")
	if taskObject(failed["error"])["code"] != float64(-32603) {
		t.Fatal(failed)
	}
	id = f.start(p)
	wait(f.listening)
	f.get(id, "working")
	close(f.wait)
	done := f.untilTerminal(id, "completed")
	if taskObject(taskObject(done["result"])["structuredContent"])["off"] != float64(5) {
		t.Fatal(done)
	}
	saved, err := f.store.MCPTasks().Lookup(t.Context(), f.grant.Actor, webKey(id), time.Now())
	if err != nil || len(saved.Sealed) == 0 || bytes.Contains(saved.Sealed, []byte("hello")) || bytes.Contains(saved.Sealed, []byte("aGVsbG8=")) {
		t.Fatal("plaintext terminal data persisted", err)
	}
	f.restart()
	f.get(id, "completed")
}

func TestNativeTasksCompatibility(t *testing.T) {
	f := newTaskFixture(t)
	for i, version := range []string{"2025-11-25", tasksVersion} {
		key := []string{"a", "b"}[i]
		p := caseParams(key, "legacy-case-"+key)
		code, msg := f.rpc(f.token, version, "tools/call", p, false)
		r := taskObject(msg["result"])
		if code != 200 || r["resultType"] == "task" || r["taskId"] != nil || taskObject(r["structuredContent"])["task"] == nil || r["content"] == nil {
			t.Fatalf("legacy response changed %+v", msg)
		}
	}
	if f.starts != 2 {
		t.Fatal("wrong execution count")
	}
	close(f.wait)
	r := f.send("tools/call", taskFields{"name": "read_terminal", "arguments": taskFields{"device": "a", "wait_seconds": 0}})
	if r["resultType"] != "complete" || r["taskId"] != nil || r["isError"] == true {
		t.Fatal("non-waiting tool became async", r)
	}
}

func TestNativeTasksConcurrentRetry(t *testing.T) {
	f := newTaskFixture(t)
	concurrent := func(method string, params taskFields) []taskFields {
		t.Helper()
		var replies [6]taskFields
		var group sync.WaitGroup
		for i := range replies {
			group.Go(func() { replies[i] = f.send(method, params) })
		}
		group.Wait()
		return replies[:]
	}
	starts := concurrent("tools/call", caseParams("a", "concurrent-submission"))
	id := taskString(starts[0]["taskId"])
	for _, result := range starts {
		if id == "" || result["taskId"] != id {
			t.Fatal("duplicate dispatch", result)
		}
	}
	for _, state := range concurrent("tasks/get", taskFields{"taskId": id}) {
		if state["status"] != "working" {
			t.Fatal(state)
		}
	}
	concurrent("tasks/cancel", taskFields{"taskId": id})
	if f.starts != 1 || f.cancels != 1 {
		t.Fatal(f.starts, f.cancels)
	}
}

func TestNativeTasksWorkerFailure(t *testing.T) {
	f := newTaskFixture(t)
	j := f.store.MCPTasks()
	s := newStationTasks(catalog{}, j)
	defer s.close()
	for _, exit := range []string{"orphan", "panic"} {
		handle := stationapi.RandomID(32)
		now := time.Now()
		record := &stationaccess.MCPTask{ID: webKey(handle), Tool: "read_terminal", Actor: f.grant.Actor, Status: "working", Created: now.UnixMilli(), Updated: now.UnixMilli(), Expires: now.Add(taskLifetime).UnixMilli()}
		if _, e := j.Bind(t.Context(), record); e != nil {
			t.Fatal(e)
		}
		if exit == "panic" {
			s.runWeb(t.Context(), record, handle, func() *mcp.CallToolResult { panic("private failure data") })
		}
		failed := f.get(handle, "failed")
		if strings.Contains(fmt.Sprint(failed), "private failure data") || taskObject(failed["error"])["code"] != float64(-32603) {
			t.Fatal(failed)
		}
		f.send("tasks/cancel", taskFields{"taskId": handle})
		if f.get(handle, "failed")["lastUpdatedAt"] != failed["lastUpdatedAt"] {
			t.Fatal("re-executed missing worker")
		}
	}
}

func TestNativeTasksDiscovery(t *testing.T) {
	f := newTaskFixture(t)
	code, msg := f.rpc(f.token, tasksVersion, "server/discover", taskFields{}, false)
	capabilities := taskObject(taskObject(msg["result"])["capabilities"])
	if code != 200 || taskObject(capabilities["extensions"])["io.modelcontextprotocol/tasks"] == nil || capabilities["tasks"] != nil {
		t.Fatal("incorrect discovery", code, capabilities)
	}
	params := taskFields{"notifications": taskFields{"taskIds": []string{"example"}}}
	for _, capable := range []bool{false, true} {
		code, r := f.rpc(f.token, tasksVersion, "subscriptions/listen", params, capable)
		expect, status := -32021, 400
		if capable {
			expect, status = -32601, 404
		}
		if code != status || taskObject(r["error"])["code"] != float64(expect) {
			t.Fatal("subscriptions", code, r)
		}
	}
}

func TestNativeTasksSingleBatchAndWait(t *testing.T) {
	f := newTaskFixture(t)
	selection := taskFields{"device": "a", "connection_id": "link-a", "request_id": "single-batch-row"}
	id := f.start(taskFields{"name": "run_local_test_case", "arguments": taskFields{"targets": []taskFields{selection}, "case_id": "saved", "rounds": 3, "case_revision": 4}})
	f.change("single-batch-row", taskFields{"state": "completed", "outcome": "verified"})
	data := taskObject(taskObject(f.get(id, "completed")["result"])["structuredContent"])
	rows, ok := data["results"].([]any)
	if !ok || len(rows) != 1 || data["total"] != float64(1) || taskObject(rows[0])["serial"] != "board-a" || taskObject(rows[0])["connection_id"] != "link-a" {
		t.Fatal("batch shape/target changed", data)
	}
	wait := f.start(taskFields{"name": "get_task", "arguments": taskFields{"task_id": taskObject(rows[0])["task_id"], "wait_seconds": 5}, "_meta": taskFields{"io.decklab/structuredOnly": true}})
	view := taskObject(f.untilTerminal(wait, "completed")["result"])
	if content, ok := view["content"].([]any); !ok || len(content) != 0 || taskObject(taskObject(view["structuredContent"])["task"])["id"] != taskObject(rows[0])["task_id"] {
		t.Fatal("structured-only option lost", view)
	}
}

func TestNativeTasksPolicy(t *testing.T) {
	c, err := nativeCatalog("mcp-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	modes := map[taskPolicy]int{}
	for _, tool := range c.Tools {
		args := taskFields{"action": "start", "kind": "identify", "wait_seconds": float64(5)}
		modes[taskMode(tool.Name, args)]++
	}
	if modes[collectorTask] != 34 || modes[webTask] != 4 || modes[synchronous] != 160 {
		t.Fatalf("review the tool inventory and docs/development/mcp-tasks.md: %v", modes)
	}
	for name, args := range map[string]taskFields{
		"start_task": {"kind": "hardware-reset"}, "run_test_plan": {"action": "preview"}, "download_controller_image": {"lookup_only": true},
		"get_task": {"wait_seconds": float64(0)}, "get_flash_events": {}, "read_terminal": {}, "execute_command": {"timeout": float64(10)},
		"execute_terminal_command": {"timeout": float64(900)}, "list_devices": {}, "cancel_task": {}, "replace_serial_controller": {},
		"list_channels": {}, "open_channel": {}, "call_channel": {}, "renew_channel": {}, "close_channel": {}, "get_channel_request": {},
	} {
		if taskMode(name, args) != synchronous {
			t.Errorf("%s must keep its immediate result", name)
		}
	}
	s := newStationTasks(c, nil)
	h := make(http.Header)
	h.Set("X-DeckLab-MCP-Grant-Scope", stationaccess.CaseDebugMCP)
	h.Set("X-DeckLab-MCP-Principal", "test")
	h.Set("X-DeckLab-MCP-Caller", "mcpc-"+strings.Repeat("a", 16))
	if !s.visible(h, "get_task") || s.visible(h, "cancel_task") || s.begin(t.Context(), h, "run_team_test_case", nil, nil, false) != nil {
		t.Fatal("a case debug grant has no cancel_task permission")
	}
}

func TestNativeTasksImageDownloadAlias(t *testing.T) {
	f := newTaskFixture(t)
	f.token = f.owner
	download := func(alias string) taskFields {
		return taskFields{"name": "download_controller_image", "arguments": taskFields{"url": "https://example.test/fixture.img", "request_id": alias}}
	}
	id := f.start(download("running-alias"))
	f.get(id, "working")
	f.restart()
	f.change("original-download", taskFields{"state": "completed", "outcome": "verified"})
	final := taskObject(taskObject(f.get(id, "completed")["result"])["structuredContent"])
	if taskObject(final["task"])["request_id"] != "running-alias" || f.starts != 1 {
		t.Fatal("lost download alias", final)
	}
	hit := f.send("tools/call", download("completed-alias"))
	body := taskObject(hit["structuredContent"])
	if hit["resultType"] != "complete" || taskObject(taskObject(taskObject(body["task"])["result"])["preparation_task"])["id"] != strings.Repeat("e", 24) {
		t.Fatal("lost fresh preparation on completed cache hit", hit)
	}
}

func TestNativeTasksReadLimit(t *testing.T) {
	id := strings.Repeat("a", 24)
	for _, name := range []string{"get_task", "get_flash_events"} {
		args, _ := json.Marshal(taskFields{"task_id": id, "commands_after": 137, "after": 39})
		original := stationResult(taskFields{"task": taskFields{"id": id, "kind": "board-test", "state": "running"}, "timed_out": false, "payload": strings.Repeat("log", 120000)})
		result := boundedWait(name, args, original)
		data := result.StructuredContent.(json.RawMessage)
		row, err := stationapi.Decode(data)
		ref := taskObject(row["receipt"])
		selector := taskObject(ref["arguments"])
		if err != nil || result.IsError || len(data) > 1024 || row["timed_out"] != false || row["truncated"] != true || ref["tool"] != name || selector["task_id"] != id || selector["wait_seconds"] != nil {
			t.Fatalf("missing compact read reference: %v (%d bytes)", err, len(data))
		}
		if name == "get_task" && selector["commands_after"] != json.Number("137") || name == "get_flash_events" && selector["after"] != json.Number("39") {
			t.Fatal("skipped omitted output", selector)
		}
	}
}

func TestNativeTasksWorkerOutcomes(t *testing.T) {
	f := newTaskFixture(t)
	j := f.store.MCPTasks()
	s := newStationTasks(catalog{}, j)
	defer s.close()
	for _, tc := range []struct{ mode, tool, status string }{
		{"before", "execute_command", "cancelled"}, {"unsent", "execute_command", "cancelled"},
		{"sent", "execute_command", "completed"}, {"timeout", "get_task", "completed"}, {"truncated", "execute_command", "completed"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			handle := stationapi.RandomID(32)
			now := time.Now()
			record := &stationaccess.MCPTask{ID: webKey(handle), Tool: tc.tool, Actor: f.grant.Actor, Status: "working", Created: now.UnixMilli(), Updated: now.UnixMilli(), Expires: now.Add(taskLifetime).UnixMilli()}
			if _, e := j.Bind(t.Context(), record); e != nil {
				t.Fatal(e)
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			if tc.mode == "before" {
				cancel(errTaskCancelled)
			}
			s.runWeb(ctx, record, handle, func() *mcp.CallToolResult {
				switch tc.mode {
				case "before":
					t.Fatal("cancelled work started")
				case "timeout":
					cancel(context.DeadlineExceeded)
				case "truncated":
					return stationResult(taskFields{"ok": true, "sent": true, "completed": true, "exit_code": 0, "output": strings.Repeat("好", 20000)})
				default:
					cancel(errTaskCancelled)
				}
				sent := tc.mode == "sent"
				return stationResult(taskFields{"ok": false, "sent": sent, "completed": false, "session_closed": !sent, "session_persistent": sent, "may_still_be_running": sent})
			})
			result := taskObject(f.get(handle, tc.status)["result"])
			body := taskObject(result["structuredContent"])
			switch tc.mode {
			case "truncated":
				if body["output_truncated"] != true || len(taskString(body["output"])) > 16<<10 || body["exit_code"] != float64(0) {
					t.Fatal("output limit lost receipt")
				}
			case "sent":
				if result["isError"] != true || body["may_still_be_running"] != true || body["session_persistent"] != true {
					t.Fatal("lost remote execution uncertainty")
				}
			case "timeout":
				if result["isError"] != true {
					t.Fatal("wait timeout hidden")
				}
			}
		})
	}
}
