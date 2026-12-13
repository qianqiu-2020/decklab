//go:build decklab_registry_slice

package stationagent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func originalImage(t *testing.T) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 480, 320))
	img.Set(100, 100, color.RGBA{255, 0, 0, 255})
	var b bytes.Buffer
	if e := png.Encode(&b, img); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func TestAgentDesktopEvidenceAndRedaction(t *testing.T) {
	c, chat, id := testChat(t, "visual")
	ctx := t.Context()
	raw := originalImage(t)
	typed, key := NewID(), NewID()
	d := &DesktopTurn{Serial: "sample", Mode: "interact", InputLimits: Object{"type_desktop_text": 1}}
	frames, writes, lookups := 0, 0, 0
	var request string
	d.Request = func(ctx context.Context, path string, data Object, post bool) (Object, error) {
		session := Object{"id": d.SessionID, "serial": "sample", "transport": "fake"}
		switch path {
		case "/api/desktop/open":
			return Object{"session": session}, nil
		case "/api/desktop/frame":
			frames++
			return Object{"session": session, "frame": Object{"id": fmt.Sprint("f", frames), "width": 480, "height": 320}, "png_base64": base64.StdEncoding.EncodeToString(raw)}, nil
		case "/api/desktop/input":
			writes++
			if !post || data["text"] != typed || data["frame_id"] != "f1" {
				t.Fatal("wrong input")
			}
			request = str(data["request_id"])
			return nil, fail(503, "lost response")
		case "/api/task":
			lookups++
			if post || data["request_id"] != request {
				t.Fatal("new input was submitted")
			}
			return Object{"task": Object{"id": "job", "kind": "desktop-input", "request_id": request, "state": "completed", "outcome": "acknowledged"}}, nil
		case "/api/desktop/close":
			return Object{"ok": true}, nil
		}
		t.Fatal("unexpected desktop request")
		return nil, nil
	}
	if e := d.OpenReserved(ctx, false, false); e != nil {
		t.Fatal(e)
	}
	defer d.Close(ctx)
	m := &Model{Name: "fixture", key: key}
	turn, e := m.Start(ctx, TurnOptions{Message: "demo", Assertion: "visible", Chats: c, TurnID: id, Desktop: d})
	if e != nil {
		t.Fatal(e)
	}
	defer turn.Close()
	if _, e := turn.invoke(ctx, "click_desktop", Object{}); e == nil {
		t.Fatal("undeclared input")
	}
	first, e := turn.invoke(ctx, "capture_desktop", Object{})
	if e != nil || first["image"] != nil || obj(first["frame"])["id"] != "f1" {
		t.Fatal("screenshot", e)
	}
	if _, e = d.Input(ctx, "type_desktop_text", Object{"frame_id": "old", "text": typed}); e == nil || writes != 0 {
		t.Fatal("stale frame allowed")
	}
	r, e := turn.invoke(ctx, "type_desktop_text", Object{"frame_id": "f1", "text": typed, "reason": "typing " + typed + " " + key})
	if e != nil || r["outcome"] != "acknowledged" || obj(obj(r["observation"])["frame"])["id"] != "f2" || writes != 1 || lookups != 1 || d.InputUnconfirmed {
		t.Fatal("receipt recovery", e)
	}
	if _, e = d.Input(ctx, "type_desktop_text", Object{"frame_id": "f2", "text": "again"}); e == nil || writes != 1 {
		t.Fatal("input limit")
	}
	if _, e = turn.invoke(ctx, "report_test_result", Object{"verdict": "PASS", "reason": "observed"}); e != nil {
		t.Fatal(e)
	}
	result, e := turn.finish("")
	if e != nil || result["verdict"] != "PASS" {
		t.Fatal("verdict", e)
	}
	if e = c.Finish(ctx, id, result, 200); e != nil {
		t.Fatal(e)
	}
	archive, e := c.Turn(ctx, chat, id)
	if e != nil {
		t.Fatal(e)
	}
	for _, v := range []string{typed, key, base64.StdEncoding.EncodeToString(raw)} {
		if strings.Contains(jsonText(archive), v) || strings.Contains(jsonText(result), v) {
			t.Fatal("sensitive input in trace")
		}
	}
	events := objects(archive["events"])
	if len(events) != 7 || events[4]["frame_id"] != "f1" || events[4]["request_id"] != request || events[6]["replay_frame"] != "f2" || obj(events[6]["frame"])["image_digest"] == nil {
		t.Fatal("broken source/result frame link")
	}
	for _, frame := range []string{"f1", "f2"} {
		saved, e := c.Frame(ctx, chat, id, frame, "web")
		if e != nil || !bytes.Equal(saved, raw) {
			t.Fatal("frame resampled", frame)
		}
	}
	if visualVerdict("PASS", turn.events[:2], "interact") != "INCONCLUSIVE" {
		t.Fatal("pass without result frame")
	}
}
func TestAgentDesktopUnconfirmedBlocksReplay(t *testing.T) {
	d := &DesktopTurn{Mode: "interact", SessionID: "desktop", frame: Object{"id": "f", "width": 80, "height": 60}}
	sent := 0
	d.Request = func(ctx context.Context, path string, data Object, post bool) (Object, error) {
		if path == "/api/desktop/input" {
			sent++
			return nil, fail(503, "lost")
		}
		if path == "/api/task" {
			return Object{"task": Object{"id": "another", "kind": "desktop-input", "state": "completed", "request_id": "wrong", "outcome": "acknowledged"}}, nil
		}
		return nil, fail(502, "unexpected")
	}
	args := Object{"frame_id": "f", "x": 80, "y": 1}
	if _, e := d.Input(t.Context(), "click_desktop", args); e == nil {
		t.Fatal("off-screen click")
	}
	args["x"] = 79
	r, e := d.Input(t.Context(), "click_desktop", args)
	if e != nil || r["outcome"] != "unknown" || !d.InputUnconfirmed {
		t.Fatal("unknown receipt handling")
	}
	d.frame = Object{"id": "f2", "width": 80, "height": 60}
	args["frame_id"] = "f2"
	if _, e := d.Input(t.Context(), "click_desktop", args); e == nil || sent != 1 {
		t.Fatal("replayed an uncertain input")
	}
	d.Request = func(ctx context.Context, path string, data Object, post bool) (Object, error) {
		if path == "/api/desktop/close" {
			return Object{"ok": true}, nil
		}
		return nil, fail(409, "rejected")
	}
	if e := d.OpenReserved(t.Context(), true, false); !statusIs(e, 409) || !d.Close(t.Context()) {
		t.Fatal("rejection confused with missing receipt")
	}
}
func TestAgentRustBridgeChecksExactTool(t *testing.T) {
	m := simulatedModel(t, func(w http.ResponseWriter, d Object) {
		_ = json.NewEncoder(w).Encode(Object{"choices": []Object{{"message": Object{"tool_calls": []Object{{"id": "once", "function": Object{"name": "capture_desktop", "arguments": "{}"}}}}}}})
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	d := &DesktopTurn{Mode: "observe", Serial: "board", Request: func(context.Context, string, Object, bool) (Object, error) { calls++; return nil, fail(409, "denied") }}
	turn, e := m.Start(ctx, TurnOptions{Desktop: d, Assertion: "visible"})
	if e != nil {
		t.Fatal(e)
	}
	defer turn.Close()
	bridge := &caseBridge{turn: turn, token: NewID(), cancel: cancel}
	send := func(route, token string, doc Object) int {
		r := httptest.NewRequest("POST", route, strings.NewReader(jsonText(doc)))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		bridge.ServeHTTP(w, r)
		return w.Code
	}
	req := Object{"messages": []Object{{"role": "user", "content": "view"}}}
	if send("/chat/completions", "wrong", req) != 403 || send("/chat/completions", bridge.token, req) != 200 {
		t.Fatal("private bridge")
	}
	if send("/mcp", bridge.token, Object{"jsonrpc": "2.0", "method": "tools/call", "params": Object{"name": "capture_desktop", "arguments": Object{"unexpected": true}}}) != 502 || calls != 0 || ctx.Err() == nil {
		t.Fatal("bridge allowed unrequested arguments")
	}
}
