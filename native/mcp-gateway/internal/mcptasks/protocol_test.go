package mcptasks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/mcptasks"
	"decklab/mcp-gateway/internal/strictjson"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type object = map[string]any

type manager func(context.Context, http.Header, string, string, object) (*mcptasks.State, error)

func (m manager) Manage(ctx context.Context, header http.Header, method, id string, in object) (*mcptasks.State, error) {
	if m == nil {
		return nil, &jsonrpc.Error{Code: -32603, Message: "unexpected management call"}
	}
	if mcptasks.Enabled(ctx) || header.Get("Authorization") != "Bearer demo" {
		return nil, &jsonrpc.Error{Code: -32603, Message: "wrong request scope"}
	}
	return m(ctx, header, method, id, in)
}

func snapshot(id, status string) *mcptasks.State {
	return &mcptasks.State{TaskID: id, Status: status, CreatedAt: "2026-07-28T09:00:00Z",
		LastUpdatedAt: "2026-07-28T09:00:02Z", PollIntervalMs: 1500}
}

func gateway(t *testing.T, m manager) http.Handler {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "DeckLab", Version: "test"}, nil)
	if err := mcptasks.Register(s, m); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"short", "long"} {
		s.AddTool(&mcp.Tool{Name: name, InputSchema: object{"type": "object"}},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				if req.Extra.Header.Get("Authorization") != "Bearer demo" {
					return nil, errors.New("missing credential")
				}
				if name == "long" && mcptasks.Enabled(ctx) {
					task := snapshot("T", "working")
					task.StatusMessage = fmt.Sprintf("form=%v", mcptasks.Elicitation(ctx))
					// Only a get may expose details, even on a fast completion.
					task.Result = &mcp.CallToolResult{Content: []mcp.Content{}}
					task.Error = &jsonrpc.Error{Code: -32603}
					task.InputRequests = object{"key": object{}}
					mcptasks.Created(ctx, task)
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "immediate"}}}, nil
			})
	}
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
}

const (
	version = "2026-07-28"
	ext     = "io.modelcontextprotocol/tasks"
)

func supported() object {
	return object{"extensions": object{ext: object{}}}
}

type reply struct {
	status int
	Result object         `json:"result"`
	Error  *jsonrpc.Error `json:"error"`
	ID     json.Number    `json:"id"`
}

func (r reply) wantError(t *testing.T, status int, code int64) {
	t.Helper()
	if r.status != status || r.Error == nil || r.Error.Code != code || r.Result != nil {
		t.Fatalf("want HTTP %d with error %d, got %+v", status, code, r)
	}
}

func (r reply) wantResult(t *testing.T, kind string) object {
	t.Helper()
	if r.status != 200 || r.Error != nil || r.Result == nil || r.Result["resultType"] != kind {
		t.Fatalf("want %q result, got %+v", kind, r)
	}
	delete(r.Result, "_meta") // SDK serverInfo.
	return r.Result
}

func post(t *testing.T, h http.Handler, method string, caps, params object, edit ...func(http.Header)) reply {
	t.Helper()
	if caps != nil {
		params["_meta"] = object{mcp.MetaKeyProtocolVersion: version, mcp.MetaKeyClientCapabilities: caps}
	}
	const id = "9007199254740993"
	body, err := json.Marshal(object{"jsonrpc": "2.0", "id": json.Number(id), "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/mcp", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Authorization", "Bearer demo")
	if caps != nil {
		r.Header.Set("Mcp-Protocol-Version", version)
		r.Header.Set("Mcp-Method", method)
		if method == "tools/call" {
			r.Header.Set("Mcp-Name", params["name"].(string))
		} else if taskID, ok := params["taskId"].(string); ok {
			r.Header.Set("Mcp-Name", taskID)
		}
	}
	for _, f := range edit {
		f(r.Header)
	}
	w := httptest.NewRecorder()
	decoded, err := strictjson.Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	if mcptasks.CheckHeaders(w, r, decoded.(object)) {
		h.ServeHTTP(w, r)
	}
	checkOfficialSchemas(t, method, body, w.Body.Bytes())
	var result reply
	dec := json.NewDecoder(w.Body)
	dec.UseNumber()
	if err := dec.Decode(&result); err != nil || result.ID.String() != id {
		t.Fatalf("HTTP %d %s: invalid reply or id: %v %+v", w.Code, method, err, result)
	}
	result.status = w.Code
	return result
}

func TestDiscoveryAndPerRequestNegotiation(t *testing.T) {
	h := gateway(t, nil)
	// Even the very first call may accept a task. No discovery or list warmup.
	r := post(t, h, "tools/call", supported(), object{"name": "long"}).wantResult(t, "task")
	want := object{"taskId": "T", "status": "working", "resultType": "task", "statusMessage": "form=false",
		"createdAt": "2026-07-28T09:00:00Z", "lastUpdatedAt": "2026-07-28T09:00:02Z",
		"ttlMs": nil, "pollIntervalMs": json.Number("1500")}
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("unexpected seed: %v", r)
	}
	discovery := post(t, h, "server/discover", object{}, object{}).wantResult(t, "complete")
	caps := discovery["capabilities"].(object)
	if !reflect.DeepEqual(caps["extensions"], supported()["extensions"]) || caps["tasks"] != nil {
		t.Fatalf("discover: %v", caps)
	}
	init := post(t, h, "initialize", nil, object{"protocolVersion": "2025-11-25", "capabilities": supported(),
		"clientInfo": object{"name": "test", "version": "1"}})
	legacy := init.Result["capabilities"].(object)
	if legacy["extensions"] != nil || legacy["tasks"] != nil || init.Result["resultType"] != nil {
		t.Fatalf("legacy capabilities: %v", init.Result)
	}
	old := post(t, h, "tools/call", nil, object{"name": "long", "task": object{"ttl": 100},
		"_meta": object{mcp.MetaKeyClientCapabilities: supported()}})
	if old.Result["resultType"] != nil || old.Result["taskId"] != nil || old.Result["content"] == nil {
		t.Fatalf("legacy tool: %v", old)
	}
	for _, c := range []object{{}, {"tasks": object{}}, {"extensions": object{ext: true}}, {"extensions": object{ext: nil}}} {
		result := post(t, h, "tools/call", c, object{"name": "long"}).wantResult(t, "complete")
		if result["content"] == nil || result["taskId"] != nil {
			t.Fatalf("unexpected task for %v: %v", c, result)
		}
	}
	post(t, h, "tools/call", supported(), object{"name": "short"}).wantResult(t, "complete")
	post(t, h, "tools/call", supported(), object{"name": "unregistered"}).wantError(t, 400, -32602)
	post(t, h, "tasks/get", nil, object{"taskId": "T"}).wantError(t, 200, -32601)
	for _, method := range []string{"tasks/list", "tasks/result"} {
		post(t, h, method, supported(), object{}).wantError(t, 404, -32601)
	}
}

func TestElicitationAndWrites(t *testing.T) {
	answers := object{"approve": object{"action": "accept", "content": object{"approved": true},
		"_meta": object{"trace": "example"}}}
	h := gateway(t, func(ctx context.Context, _ http.Header, method, id string, in object) (*mcptasks.State, error) {
		if method == "tasks/update" {
			if !reflect.DeepEqual(answers, in) || !mcptasks.Elicitation(ctx) {
				return nil, errors.New("input lost")
			}
		} else if in != nil {
			return nil, errors.New("a read or cancellation submitted input")
		}
		state := snapshot(id, "working")
		if method == "tasks/get" && mcptasks.Elicitation(ctx) {
			state.Status = "input_required"
			state.InputRequests = object{"approve": object{"method": "elicitation/create",
				"params": object{"mode": "form", "message": "Continue?", "requestedSchema": object{
					"type": "object", "properties": object{"approved": object{"type": "boolean"}}}}}}
		}
		return state, nil
	})
	for _, c := range []struct {
		modes object
		form  bool
	}{{nil, false}, {object{}, true}, {object{"form": object{}}, true}, {object{"url": object{}}, false}} {
		caps := supported()
		if c.modes != nil {
			caps["elicitation"] = c.modes
		}
		start := post(t, h, "tools/call", caps, object{"name": "long"}).wantResult(t, "task")
		if start["statusMessage"] != fmt.Sprintf("form=%v", c.form) {
			t.Fatalf("wrong form capability: %v", start)
		}
		for range 2 {
			params := object{"taskId": "T", "inputResponses": answers}
			get := post(t, h, "tasks/get", caps, params).wantResult(t, "complete")
			if (get["status"] == "input_required") != c.form || (get["inputRequests"] != nil) != c.form {
				t.Fatalf("wrong input state: %v", get)
			}
			if c.form {
				for _, method := range []string{"tasks/update", "tasks/cancel"} {
					ack := post(t, h, method, caps, params).wantResult(t, "complete")
					if len(ack) != 1 {
						t.Fatalf("non-empty acknowledgement: %v", ack)
					}
				}
			}
		}
	}
}

func TestTaskVariants(t *testing.T) {
	h := gateway(t, func(_ context.Context, _ http.Header, method, id string, _ object) (*mcptasks.State, error) {
		s := snapshot(id, id)
		ttl := int64(90000)
		s.TTLms = &ttl
		switch id {
		case "completed":
			s.Result = &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "test failed"}}, IsError: true,
				StructuredContent: json.RawMessage(`{"offset":9223372036854775807}`)}
		case "failed":
			s.Error = &jsonrpc.Error{Code: -32603, Message: "worker exited"}
		case "cancelled", "working":
		case "storage":
			return nil, errors.New("private storage diagnostics")
		case "wrong":
			s.TaskID = "different"
		default:
			return nil, &jsonrpc.Error{Code: -32602, Message: "Task not found"}
		}
		return s, nil
	})
	for _, status := range []string{"working", "completed", "cancelled", "failed"} {
		get := post(t, h, "tasks/get", supported(), object{"taskId": status}).wantResult(t, "complete")
		if get["taskId"] != status || get["status"] != status || get["ttlMs"] != json.Number("90000") ||
			(get["result"] != nil) != (status == "completed") || (get["error"] != nil) != (status == "failed") {
			t.Fatalf("wrong status fields: %v", get)
		}
		if status == "completed" {
			want := object{"resultType": "complete", "isError": true,
				"content":           []any{object{"type": "text", "text": "test failed"}},
				"structuredContent": object{"offset": json.Number("9223372036854775807")}}
			if !reflect.DeepEqual(get["result"], want) {
				t.Fatalf("wrong nested CallToolResult: %v", get)
			}
		}
		if status == "failed" && get["error"].(object)["code"] != json.Number("-32603") {
			t.Fatalf("wrong error type: %v", get)
		}
	}
	for _, id := range []string{"wrong", "storage"} {
		r := post(t, h, "tasks/get", supported(), object{"taskId": id})
		r.wantError(t, 200, -32603)
		if strings.Contains(r.Error.Message, "private") {
			t.Fatal("leaked internal diagnostics")
		}
	}
	for _, method := range []string{"tasks/get", "tasks/update", "tasks/cancel"} {
		post(t, h, method, supported(), object{"taskId": "missing", "inputResponses": object{}}).wantError(t, 400, -32602)
	}
}

func TestOutstandingFormRequiresCurrentCapability(t *testing.T) {
	h := gateway(t, func(ctx context.Context, _ http.Header, method, id string, _ object) (*mcptasks.State, error) {
		state := snapshot(id, "input_required")
		state.InputRequests = object{"selection": object{"method": "elicitation/create", "params": object{
			"mode": "form", "message": "Continue?", "requestedSchema": object{"type": "object", "properties": object{}}}}}
		return state, nil
	})
	caps := supported()
	caps["elicitation"] = object{}
	post(t, h, "tasks/get", caps, object{"taskId": "T"}).wantResult(t, "complete")
	caps["elicitation"] = object{"url": object{}}
	r := post(t, h, "tasks/get", caps, object{"taskId": "T"})
	r.wantError(t, 400, -32021)
	var data object
	if json.Unmarshal(r.Error.Data, &data) != nil || !reflect.DeepEqual(data,
		object{"requiredCapabilities": object{"elicitation": object{"form": object{}}}}) {
		t.Fatalf("unexpected form requirement: %s", r.Error.Data)
	}
}

func TestRejectInconsistentSnapshots(t *testing.T) {
	h := gateway(t, func(_ context.Context, _ http.Header, method, id string, _ object) (*mcptasks.State, error) {
		s := snapshot(id, id)
		switch id {
		case "badtime":
			s.Status, s.CreatedAt = "working", ""
		case "stale":
			s.Status, s.InputRequests = "working", object{"k": object{}}
		case "retry":
			s.Status, s.Result = "completed", &mcp.CallToolResult{RequestState: "private"}
		case "empty":
			s.Status, s.Result = "completed", &mcp.CallToolResult{}
		}
		return s, nil
	})
	for _, id := range []string{"completed", "failed", "input_required", "unknown", "stale", "badtime", "retry"} {
		post(t, h, "tasks/get", supported(), object{"taskId": id}).wantError(t, 200, -32603)
	}
	get := post(t, h, "tasks/get", supported(), object{"taskId": "empty"}).wantResult(t, "complete")
	if !reflect.DeepEqual(get["result"], object{"resultType": "complete", "content": []any{}}) {
		t.Fatalf("invalid empty result: %v", get)
	}
}

func TestMissingCapabilityAndInvalidParams(t *testing.T) {
	h := gateway(t, nil)
	for _, method := range []string{"tasks/get", "tasks/update", "tasks/cancel", "subscriptions/listen"} {
		params := object{"taskId": "T", "notifications": object{"taskIds": []string{"T"}}}
		r := post(t, h, method, object{"tasks": object{}}, params)
		r.wantError(t, 400, -32021)
		var data object
		if err := json.Unmarshal(r.Error.Data, &data); err != nil ||
			!reflect.DeepEqual(data, object{"requiredCapabilities": supported()}) {
			t.Fatalf("missing capability data: %s", r.Error.Data)
		}
	}
	for _, method := range []string{"tasks/get", "tasks/update", "tasks/cancel"} {
		for _, params := range []object{{}, {"taskId": ""}, {"taskId": nil}, {"taskId": 17}} {
			post(t, h, method, supported(), params).wantError(t, 400, -32602)
		}
	}
	for _, params := range []object{{"taskId": "T"}, {"taskId": "T", "inputResponses": nil},
		{"taskId": "T", "inputResponses": []any{}}, {"taskId": "T", "inputResponses": "private answer"}} {
		r := post(t, h, "tasks/update", supported(), params)
		r.wantError(t, 400, -32602)
		if strings.Contains(r.Error.Message, "private answer") {
			t.Fatal("invalid params leaked the request")
		}
	}
}

func TestHeaderValidation(t *testing.T) {
	h := gateway(t, func(_ context.Context, _ http.Header, method, id string, _ object) (*mcptasks.State, error) {
		return snapshot(id, "working"), nil
	})
	for _, method := range []string{"tasks/get", "tasks/cancel", "tasks/update"} {
		params := object{"taskId": "T", "inputResponses": object{}}
		for _, key := range []string{"Mcp-Name", "Mcp-Method", "Mcp-Protocol-Version"} {
			for _, edit := range []func(http.Header){
				func(h http.Header) { h.Del(key) },
				func(h http.Header) { h.Add(key, h.Get(key)) },
				func(h http.Header) { h.Set(key, "wrong") },
			} {
				post(t, h, method, supported(), params, edit).wantError(t, 400, -32020)
			}
		}
		post(t, h, method, supported(), params, func(h http.Header) {
			h.Set("Mcp-Name", "=?base64?***?=")
		}).wantError(t, 400, -32020)
		post(t, h, method, supported(), params, func(h http.Header) {
			h.Set("Mcp-Name", "=?base64?VA==?=")
		}).wantResult(t, "complete")
	}
	for _, id := range []string{"任务", " padded ", "a\tb"} {
		post(t, h, "tasks/get", supported(), object{"taskId": id}).wantError(t, 400, -32020)
	}
	post(t, h, "tasks/get", supported(), object{"taskId": "任务"}, func(h http.Header) {
		h.Set("Mcp-Name", "=?base64?5Lu75Yqh?=")
	}).wantResult(t, "complete")
	for _, meta := range []object{{}, {mcp.MetaKeyProtocolVersion: version}} {
		post(t, h, "tasks/get", nil, object{"taskId": "T", "_meta": meta}, func(h http.Header) {
			h.Set("Mcp-Protocol-Version", version)
			h.Set("Mcp-Method", "tasks/get")
			h.Set("Mcp-Name", "T")
		}).wantError(t, 400, -32602)
	}
	// An ambiguous request cannot silently bypass taskId header validation.
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/mcp", nil)
	r.Header.Set("Mcp-Protocol-Version", version)
	r.Header.Set("Mcp-Method", "tasks/cancel")
	w := httptest.NewRecorder()
	if mcptasks.CheckHeaders(w, r, nil) || w.Code != 400 || strings.Contains(w.Body.String(), `"id"`) {
		t.Fatalf("ambiguous parameters accepted: %d", w.Code)
	}
}

func TestInvalidIDCannotTriggerAWrite(t *testing.T) {
	meta := object{mcp.MetaKeyProtocolVersion: version, mcp.MetaKeyClientCapabilities: supported()}
	for _, method := range []string{"tasks/cancel", "tasks/update", "tools/call"} {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/mcp", nil)
		r.Header.Set("Mcp-Protocol-Version", version)
		r.Header.Set("Mcp-Method", method)
		r.Header.Set("Mcp-Name", "T")
		body := object{"method": method, "params": object{"_meta": meta, "taskId": "T", "name": "T"}}
		for _, id := range []any{nil, true, object{}, 1.3, json.Number("1.3"), json.Number("9223372036854775808")} {
			w := httptest.NewRecorder()
			body["id"] = id
			if mcptasks.CheckHeaders(w, r, body) || w.Code != 400 || strings.Contains(w.Body.String(), `"id"`) ||
				!strings.Contains(w.Body.String(), `"code":-32600`) {
				t.Fatalf("%s accepted invalid request id %v: %s", method, id, w.Body.String())
			}
		}
		for _, id := range []any{"request", 0, float64(2)} {
			body["id"] = id
			if !mcptasks.CheckHeaders(httptest.NewRecorder(), r, body) {
				t.Fatalf("%s rejected a valid ID %v", method, id)
			}
		}
	}
}

func TestConcurrentRequestsKeepTheirCapabilities(t *testing.T) {
	h := gateway(t, nil)
	for i := range 24 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			caps, kind := supported(), "task"
			if i%3 == 0 {
				caps, kind = object{}, "complete"
			}
			if i%2 == 0 {
				caps["elicitation"] = object{"form": object{}}
			}
			r := post(t, h, "tools/call", caps, object{"name": "long"}).wantResult(t, kind)
			if kind == "task" && r["statusMessage"] != fmt.Sprintf("form=%v", i%2 == 0) {
				t.Fatalf("wrong scope: %v", r)
			}
		})
	}
}
