//go:build decklab_registry_slice

package stationagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func cleanModel(t *testing.T) {
	t.Helper()
	for _, k := range []string{"MODEL", "URL", "KEY", "HTTPS_PROXY"} {
		t.Setenv("DECKLAB_DEVICE_AGENT_"+k, "")
	}
}
func simulatedModel(t *testing.T, handler func(http.ResponseWriter, Object)) *Model {
	t.Helper()
	cleanModel(t)
	key := NewID()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("provider authorization or path changed")
			w.WriteHeader(403)
			return
		}
		body, e := io.ReadAll(r.Body)
		if e != nil || strings.Contains(string(body), key) || strings.Contains(string(body), "execution_lease") {
			t.Error("sensitive prompt")
			w.WriteHeader(400)
			return
		}
		var m Object
		if json.Unmarshal(body, &m) != nil {
			w.WriteHeader(400)
			return
		}
		handler(w, m)
	}))
	t.Cleanup(server.Close)
	return &Model{Name: "fixture", key: key, endpoint: server.URL + "/chat/completions", transport: server.Client().Transport.(*http.Transport)}
}
func TestAgentModelGuards(t *testing.T) {
	cleanModel(t)
	base := t.TempDir()
	root := t.TempDir()
	if _, e := ModelConfig(base, root); !statusIs(e, 503) {
		t.Fatal("built-in provider reached without configuration")
	}
	prior := ModelStatus(base, root)
	key := NewID()
	rev := NewID()
	doc := Object{"url": "https://models.example.test/v1/", "expected_url": prior["url"], "expected_revision": prior["config_revision"], "request_id": rev, "key": key}
	if id, e := SaveModel(base, root, doc); e != nil || id != rev {
		t.Fatal("initial setup", e)
	}
	state := ModelStatus(base, root)
	if state["url"] != "https://models.example.test/v1/chat/completions" || state["runtime"] != "ready" || strings.Contains(jsonText(state), key) {
		t.Fatal("unsafe model status")
	}
	if _, e := SaveModel(base, root, doc); !statusIs(e, 409) {
		t.Fatal("stale revision")
	}
	for _, address := range []string{"http://models.example.test", "https://user@models.example.test", "https://models.example.test:0", "https://models.example.test/a?token=x", "https://models.example.test/#x", "https://models.example.test:444", "https://other.example.test", "https://models.example.test\\@other.example.test"} {
		if _, e := SaveModel(base, root, Object{"url": address}); !statusIs(e, 400) {
			t.Fatal("key reuse allowed", address)
		}
	}
	if _, e := SaveModel(base, root, Object{"url": "https://MODELS.example.test:443/changed"}); e != nil {
		t.Fatal("same-origin guard", e)
	}
	m, e := ModelConfig(base, root)
	if e != nil || m.key != key {
		t.Fatal("key not retained")
	}
	if _, e := os.Stat(filepath.Join(base, "device-agent.json")); e != nil {
		t.Fatal(e)
	}
	t.Setenv("DECKLAB_DEVICE_AGENT_HTTPS_PROXY", "http://proxy.example.test:80")
	if _, e := modelTransport(); e == nil {
		t.Fatal("remote model proxy accepted")
	}
}
func TestAgentUnreadableSavedModelDoesNotChangeProvider(t *testing.T) {
	cleanModel(t)
	base := t.TempDir()
	root := t.TempDir()
	t.Setenv("DECKLAB_DEVICE_AGENT_URL", "https://fallback.example.test")
	t.Setenv("DECKLAB_DEVICE_AGENT_KEY", NewID())
	if _, e := ModelConfig(base, root); e != nil {
		t.Fatal("missing file must allow explicit environment", e)
	}
	path := filepath.Join(base, "device-agent.json")
	if e := os.Mkdir(path, 0700); e != nil {
		t.Fatal(e)
	}
	reject := func() {
		t.Helper()
		if ModelStatus(base, root)["configured"] != false {
			t.Fatal("fallback model advertised despite saved configuration")
		}
		if _, e := ModelConfig(base, root); !statusIs(e, 503) {
			t.Fatal("fallback model activated despite saved configuration")
		}
	}
	reject()
	if e := os.Remove(path); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, []byte("{"), 0600); e != nil {
		t.Fatal(e)
	}
	reject()
	if _, e := SaveModel(base, root, Object{"url": "https://models.example.test", "key": NewID()}); e != nil {
		t.Fatal(e)
	}
	if m, e := ModelConfig(base, root); e != nil || !sameOrigin(m.endpoint, "https://models.example.test") {
		t.Fatal("reconfigured provider unavailable", e)
	}
}

func TestAgentModelStreamAndFailure(t *testing.T) {
	var text string
	stream := `data: {"choices":[{"delta":{"content":"a","tool_calls":[{"index":0,"id":"call_","function":{"name":"capture","arguments":"{"}}]}}]}

data: {"choices":[{"delta":{"content":"b","tool_calls":[{"index":0,"id":"1","function":{"name":"_desktop","arguments":"}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`
	v, e := readStream(strings.NewReader(stream), "test", func(s string) error { text = s; return nil })
	if e != nil || text != "ab" {
		t.Fatal("stream", e)
	}
	msg := obj(objects(v["choices"])[0]["message"])
	call := objects(msg["tool_calls"])[0]
	if call["id"] != "call_1" || obj(call["function"])["arguments"] != "{}" || obj(call["function"])["name"] != "capture_desktop" {
		t.Fatal("tool deltas")
	}
	for _, s := range []string{strings.Split(stream, "\n\n")[0], strings.Replace(stream, `"index":0`, `"index":-1`, 1), "data: [DONE]\n", "data: {\n"} {
		if _, e = readStream(strings.NewReader(s), "test", nil); e == nil {
			t.Fatal("accepted broken stream")
		}
	}
	var requests atomic.Int32
	model := simulatedModel(t, func(w http.ResponseWriter, d Object) {
		switch requests.Add(1) {
		case 1:
			if d["stream"] != true {
				t.Error("missing stream")
			}
			w.WriteHeader(422)
			fmt.Fprint(w, "stream unsupported")
		case 2:
			if d["stream"] != false {
				t.Error("unexpected fallback")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
		case 3:
			w.Header().Set("Location", "https://invalid.example.test")
			w.WriteHeader(302)
		case 4:
			w.WriteHeader(401)
			fmt.Fprint(w, "secret body")
		default:
			t.Error("unexpected model request")
		}
	})
	d := Object{"model": model.Name}
	if _, e = model.request(t.Context(), d, func(string) error { return nil }); e != nil || requests.Load() != 2 {
		t.Fatal("unsupported stream fallback", e)
	}
	for _, code := range []int{302, 401} {
		_, e = model.Request(t.Context(), d)
		var f *Error
		if !errors.As(e, &f) || f.Details["code"] != "http" || f.Details["http_status"] != code || strings.Contains(f.Message, "secret body") {
			t.Fatal("provider handling", code)
		}
	}
}
func TestAgentBrowserStepReplayLiveAndCleanup(t *testing.T) {
	c, chat, id := testChat(t, "web")
	ctx := t.Context()
	var calls atomic.Int32
	m := simulatedModel(t, func(w http.ResponseWriter, d Object) {
		if d["stream"] != true || d["parallel_tool_calls"] != false || len(objects(d["tools"])) != 3 {
			t.Error("unexpected model tool scope")
		}
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, `{"choices":[{"message":{"content":"","tool_calls":[{"id":"id","function":{"name":"get_device_status","arguments":"{\"reason\":\"check\"}"}}]}}]}`)
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"all good\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Error("browser replay repeated a model request")
		}
	})
	tools := 0
	turn, e := m.Start(ctx, TurnOptions{Message: "status", Chats: c, TurnID: id, Stream: true, Call: func(context.Context, string, Object) (Object, error) { tools++; return Object{"online": true}, nil }})
	if e != nil {
		t.Fatal(e)
	}
	reg := &BrowserTurns{}
	defer reg.Close()
	st, e := reg.Start(turn, "reader", func(v Object, status int) Object {
		if e := c.Finish(ctx, id, v, status); e != nil {
			t.Error(e)
		}
		return v
	})
	if e != nil {
		t.Fatal(e)
	}
	token := str(st["browser_token"])
	if _, _, e := reg.Advance(ctx, id, "other", token, "model", 0); !statusIs(e, 404) {
		t.Fatal("cross-principal step")
	}
	if _, _, e := reg.Advance(ctx, id, "reader", NewID(), "model", 0); !statusIs(e, 403) {
		t.Fatal("wrong token")
	}
	if _, _, e := reg.Advance(ctx, id, "reader", token, "tools/call", 0); !statusIs(e, 409) {
		t.Fatal("wrong method")
	}
	var result Object
	for step, method := range []string{"model", "tools/call", "model"} {
		for range 2 {
			var code int
			result, code, e = reg.Advance(ctx, id, "reader", token, method, step)
			if e != nil || code != 200 {
				t.Fatal("advance", step, e)
			}
		}
		if step == 1 {
			live, e := c.Turn(ctx, chat, id)
			if e != nil || live["state"] != "running" || len(objects(live["events"])) != 4 {
				t.Fatal("missing live tool receipt")
			}
		}
	}
	if tools != 1 || calls.Load() != 2 || result["answer"] != "all good" {
		t.Fatal("replay failed")
	}
	archived, e := c.Turn(ctx, chat, id)
	events := objects(archived["events"])
	if e != nil || archived["state"] != "completed" || len(events) != 6 || events[3]["decision"] != "check" || events[3]["duration_ms"] == nil || events[0]["model"] != "fixture" {
		t.Fatal("missing archive fields")
	}
}
func TestAgentToolBudgetLeavesRoomForAnswer(t *testing.T) {
	c, chat, id := testChat(t, "web")
	ctx := t.Context()
	var requests atomic.Int32
	var tools int
	model := simulatedModel(t, func(w http.ResponseWriter, d Object) {
		n := requests.Add(1)
		if _, offered := d["tools"]; offered {
			if n > 16 {
				t.Error("no dedicated final answer")
			}
			fmt.Fprintf(w, `{"choices":[{"message":{"tool_calls":[{"id":"status-%d","function":{"name":"get_device_status","arguments":"{}"}}]}}]}`, n)
			return
		}
		if _, ok := d["parallel_tool_calls"]; ok || !strings.Contains(jsonText(d["messages"]), "receipt-16") {
			t.Error("final request missing evidence or still offering tools")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"已核对最后一项"}}]}`)
	})
	turn, err := model.Start(ctx, TurnOptions{Message: "inspect", Browser: true, Chats: c, TurnID: id, Call: func(context.Context, string, Object) (Object, error) {
		tools++
		return Object{"id": fmt.Sprintf("receipt-%d", tools)}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Close()
	if left := time.Until(turn.Deadline); left <= 2*time.Minute || left > 3*time.Minute {
		t.Fatal("browser turn budget", left)
	}
	reg := &BrowserTurns{}
	defer reg.Close()
	reply, err := reg.Start(turn, "web", func(res Object, status int) Object {
		if err := c.Finish(ctx, id, res, status); err != nil {
			t.Error(err)
		}
		return res
	})
	if err != nil {
		t.Fatal(err)
	}
	for step := 0; step < 33; step++ {
		token, method := str(reply["browser_token"]), str(reply["browser_method"])
		for range 2 {
			var status int
			reply, status, err = reg.Advance(ctx, id, "web", token, method, step)
			if err != nil || status != 200 {
				t.Fatal("advance or replay", step, status, reply["error"], err)
			}
		}
	}
	if tools != 16 || requests.Load() != 17 || reply["answer"] != "已核对最后一项" {
		t.Fatal("missing dedicated answer or repeated action", tools, requests.Load())
	}
	archive, err := c.Turn(ctx, chat, id)
	events := objects(archive["events"])
	if err != nil || archive["state"] != "completed" || len(events) != 66 || events[63]["id"] != "receipt-16" || events[65]["step"] != "model-17" || events[65]["decision"] == "" {
		t.Fatal("missing archived answer or receipt", err)
	}
}

func TestAgentOversizedBatchNotPartlyExecuted(t *testing.T) {
	var requests atomic.Int32
	model := simulatedModel(t, func(w http.ResponseWriter, d Object) {
		if requests.Add(1) == 1 {
			var calls []Object
			for i := 0; i <= deviceToolLimit; i++ {
				calls = append(calls, Object{"id": fmt.Sprintf("read-%d", i), "function": Object{"name": "get_device_status", "arguments": "{}"}})
			}
			fmt.Fprint(w, jsonText(Object{"choices": []Object{{"message": Object{"tool_calls": calls}}}}))
			return
		}
		if d["tools"] != nil || !strings.Contains(jsonText(d["messages"]), "None of that batch was executed") {
			t.Error("model not informed that the batch was declined")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"未执行这一批操作"}}]}`)
	})
	turn, err := model.Start(t.Context(), TurnOptions{Message: "inspect", Call: func(context.Context, string, Object) (Object, error) {
		t.Fatal("part of an oversized batch executed")
		return nil, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Close()
	reply, err := turn.Run(t.Context())
	if err != nil || requests.Load() != 2 || reply["answer"] != "未执行这一批操作" || turn.tools != 0 {
		t.Fatal("oversized tool batch", err, reply)
	}
}

func TestAgentFinalAnswerNeverDispatchesAnotherTool(t *testing.T) {
	var requests atomic.Int32
	model := simulatedModel(t, func(w http.ResponseWriter, d Object) {
		n := requests.Add(1)
		if n == 2 && d["tools"] != nil {
			t.Error("tool definitions offered during final answer")
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"tool_calls":[{"id":"status-%d","function":{"name":"get_device_status","arguments":"{}"}}]}}]}`, n)
	})
	var tools int
	turn, err := model.Start(t.Context(), TurnOptions{Message: "inspect", Call: func(context.Context, string, Object) (Object, error) {
		tools++
		return Object{"id": "receipt"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Close()
	if _, err = turn.Advance(t.Context(), "model"); err != nil || turn.Method() != "tools/call" {
		t.Fatal("expected a pending action", err)
	}
	turn.Deadline = time.Now().Add(20 * time.Second)
	_, err = turn.Run(t.Context())
	if !statusIs(err, 502) || tools != 0 || requests.Load() != 2 || len(turn.events) != 1 || turn.events[0]["outcome"] != "not-issued" {
		t.Fatal("provider tried another tool in a summary", tools, requests.Load(), err)
	}
}

func TestAgentBrowserDeadline(t *testing.T) {
	m := &Model{Name: "test"}
	turn, e := m.Start(t.Context(), TurnOptions{TurnID: NewID()})
	if e != nil {
		t.Fatal(e)
	}
	turn.Deadline = time.Now().Add(10 * time.Millisecond)
	var r BrowserTurns
	defer r.Close()
	done := make(chan int, 1)
	if _, e = r.Start(turn, "web", func(v Object, status int) Object { done <- status; return v }); e != nil {
		t.Fatal(e)
	}
	select {
	case code := <-done:
		if code != 504 {
			t.Fatal("timeout status")
		}
	case <-time.After(time.Second):
		t.Fatal("timeout did not clean up")
	}
}
