//go:build decklab_registry_slice

package stationagent

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/strictjson"
)

type invocation struct {
	name string
	args Object
}
type caseBridge struct {
	turn     *Turn
	token    string
	cancel   context.CancelFunc
	mu       sync.Mutex
	expected []invocation
	err      error
}

func (b *caseBridge) model(ctx context.Context, req Object) (Object, error) {
	messages, ok := req["messages"].([]any)
	if len(b.expected) > 0 || !ok {
		return nil, fail(502, "图形执行器的模型请求与当前步骤不符")
	}
	t := b.turn
	stop := Object{"choices": []Object{{"message": Object{"content": "", "role": "assistant"}, "finish_reason": "stop"}}}
	if t.verdict != nil || t.requests >= t.limit || t.visualStop != "" {
		return stop, nil
	}
	history := objects(messages)
	response, _, calls, e := t.request(ctx, history, false)
	if e != nil {
		return nil, e
	}
	// A missing verdict gets at most one report-only request, within the
	// original budget. Never replay the free-form answer or queue new input.
	if len(calls) == 0 {
		// A rejected batch is never a request for a replacement action.
		if response == nil {
			return stop, nil
		}
		if t.frame == "" || t.image == "" || t.Desktop.InputUnconfirmed || t.requests >= t.limit {
			return stop, nil
		}
		if e = t.check(ctx); e != nil {
			return nil, e
		}
		t.visualStop += "按原画面补报一次后仍无有效判定。"
		response, _, calls, e = t.request(ctx, history, true)
		if e != nil {
			return nil, e
		}
		if len(calls) != 1 || obj(calls[0]["function"])["name"] != "report_test_result" {
			return stop, nil
		}
	}
	if len(calls) > 1 {
		for _, call := range calls {
			if obj(call["function"])["name"] == "report_test_result" {
				t.visualStop = "模型同时请求提交判定和其他操作，本批请求均未执行。"
				return stop, nil
			}
		}
	}
	for _, call := range calls {
		f := obj(call["function"])
		name := str(f["name"])
		if t.schemas[name] == nil {
			return nil, fail(502, "图形用例执行器只能使用本用例的桌面工具")
		}
		args, e := strictjson.Decode([]byte(str(f["arguments"])))
		if e != nil || obj(args) == nil {
			return nil, modelError("invalid-response", "模型服务返回了无效的工具参数")
		}
		b.expected = append(b.expected, invocation{name, obj(args)})
	}
	return response, nil
}
func (b *caseBridge) tool(ctx context.Context, req Object) (Object, error) {
	params := obj(req["params"])
	if req["jsonrpc"] != "2.0" || req["method"] != "tools/call" || params == nil || len(b.expected) == 0 {
		return nil, fail(502, "图形执行器调用了本用例以外的工具")
	}
	next := b.expected[0]
	if params["name"] != next.name || !reflect.DeepEqual(params["arguments"], next.args) || b.turn.verdict != nil {
		return nil, fail(502, "图形执行器请求与模型指令不符")
	}
	b.expected = b.expected[1:]
	reply, e := b.turn.invoke(ctx, next.name, next.args)
	if e != nil {
		return nil, e
	}
	return Object{"jsonrpc": "2.0", "id": req["id"], "result": Object{"content": []any{}, "structuredContent": reply}}, nil
}
func (b *caseBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+b.token)) != 1 {
		w.WriteHeader(403)
		return
	}
	if r.Method != "POST" || r.RequestURI != "/chat/completions" && r.RequestURI != "/mcp" {
		w.WriteHeader(404)
		return
	}
	if r.ContentLength <= 0 || r.ContentLength > 1<<20 {
		w.WriteHeader(400)
		return
	}
	raw, e := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if e != nil {
		w.WriteHeader(400)
		return
	}
	v, e := strictjson.Decode(raw)
	if e != nil || obj(v) == nil {
		w.WriteHeader(400)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		w.WriteHeader(502)
		return
	}
	ctx := r.Context()
	var reply Object
	if e = b.turn.check(ctx); e == nil {
		if r.RequestURI == "/mcp" {
			reply, e = b.tool(ctx, obj(v))
		} else {
			reply, e = b.model(ctx, obj(v))
		}
	}
	if e != nil {
		b.err = e
		w.WriteHeader(502)
		b.cancel()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reply)
}

var prepareRunner = func(*exec.Cmd) {}

func RunnerPath(root string) string {
	if !filepath.IsAbs(root) {
		return ""
	}
	name := "decklab-visual-runner"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	for _, dir := range []string{root, filepath.Join(root, "build", "visual-runner-local")} {
		path := filepath.Join(dir, name)
		if info, e := os.Lstat(path); e == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0111 != 0) {
			return path
		}
	}
	return ""
}
func (t *Turn) runRust(parent context.Context) (Object, error) {
	binary := RunnerPath(t.model.root)
	if binary == "" {
		return nil, fail(503, "缺少图形用例执行器，请使用完整安装包")
	}
	ctx, cancel := context.WithDeadline(parent, t.Deadline)
	defer cancel()
	if e := t.check(ctx); e != nil {
		return nil, e
	}
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		return nil, fail(503, "无法打开图形用例执行器通信端口")
	}
	defer ln.Close()
	b := &caseBridge{turn: t, token: NewID() + NewID(), cancel: cancel}
	srv := &http.Server{Handler: b, ReadTimeout: 2 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8192, BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(ln) }()
	// A one-turn local token is all the child receives. Model credentials and
	// execution leases stay in this process. No child output enters the trace.
	config := Object{"url": "http://" + ln.Addr().String(), "token": b.token, "model": t.model.Name, "instructions": t.messages[0]["content"], "prompt": t.messages[1]["content"], "max_iterations": t.limit + 1, "tools": t.functions}
	cmd := exec.CommandContext(ctx, binary)
	cmd.Stdin = strings.NewReader(jsonText(config))
	cmd.Env = []string{"NO_PROXY=127.0.0.1"}
	if runtime.GOOS == "windows" {
		for _, k := range []string{"SYSTEMROOT", "WINDIR"} {
			if v := os.Getenv(k); v != "" {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
		}
	}
	prepareRunner(cmd)
	startErr := cmd.Start()
	if startErr == nil {
		e = cmd.Wait()
	}
	_ = srv.Close()
	<-done
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return nil, b.err
	}
	if startErr != nil {
		return nil, fail(503, "无法启动图形用例执行器，请检查安装包")
	}
	if ctx.Err() != nil {
		return nil, fail(504, "图形用例超过本轮执行时间")
	}
	if e != nil || len(b.expected) > 0 {
		return nil, fail(502, "图形用例执行器提前退出，请核对原任务回执")
	}
	return t.finish("")
}
