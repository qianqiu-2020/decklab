//go:build decklab_registry_slice

package stationvisual

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"maps"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationagent"
)

func syntheticPNG(value byte) []byte {
	pic := image.NewGray(image.Rect(0, 0, 212, 118))
	for i := range pic.Pix {
		pic.Pix[i] = value
	}
	var raw bytes.Buffer
	_ = png.Encode(&raw, pic)
	return raw.Bytes()
}

type simulation struct {
	session, actor, secret             string
	proof                              Object
	frames, inputs                     int
	claimed, released, revoked, closed bool
}

func simulate(t *testing.T) *simulation {
	t.Helper()
	return &simulation{actor: "shared-agent/0123456789abcdef", secret: uid(), proof: Object{"id": uid(), "generation": 1, "token": uid()}}
}
func (f *simulation) bind(ctx context.Context) (*Backend, error) {
	return &Backend{Actor: f.actor, Check: func(context.Context) error { return nil }, Request: f.request, Revoke: func(context.Context) error { f.revoked = true; return nil }}, nil
}
func (f *simulation) request(ctx context.Context, path string, d Object, post bool) (Object, error) {
	if !post || path != "/api/input-claim" && !maps.Equal(obj(d, "execution_lease"), f.proof) {
		return nil, problem(403, "missing original proof")
	}
	switch path {
	case "/api/input-claim", "/api/input-renew":
		if path == "/api/input-claim" {
			f.claimed = true
		}
		return Object{"ok": true, "execution_lease": f.proof}, nil
	case "/api/input-release":
		f.released = true
		return Object{"ok": true}, nil
	case "/api/desktop/reserved-open":
		f.session = str(d, "sid")
		return Object{"session": Object{"serial": "example-board", "id": f.session, "provider": "rdp", "login_stage": "login"}}, nil
	case "/api/desktop/reserved-close":
		if d["sid"] != f.session {
			return nil, problem(404, "wrong sid")
		}
		f.closed = true
		return Object{"ok": true}, nil
	case "/api/desktop/reserved-frame":
		if d["sid"] != f.session {
			return nil, problem(404, "wrong sid")
		}
		f.frames++
		return Object{"session": Object{"id": f.session, "serial": "example-board"}, "frame": Object{"id": fmt.Sprintf("frame-%d", f.frames), "width": 212, "height": 118}, "png_base64": base64.StdEncoding.EncodeToString(syntheticPNG(byte(f.frames * 44)))}, nil
	case "/api/desktop/reserved-input":
		if d["sid"] != f.session || d["frame_id"] != fmt.Sprintf("frame-%d", f.frames) || d["action"] == "secret" && d["text"] != f.secret {
			return nil, problem(409, "missing original frame or credential")
		}
		f.inputs++
		return Object{"task": Object{"state": "completed", "request_id": d["request_id"], "kind": "desktop-input", "id": uid(), "outcome": "acknowledged"}}, nil
	case "/api/task-start":
		command := str(d, "command")
		if d["kind"] != "adb-command" || strings.Contains(command, f.secret) {
			return nil, problem(409, "unexpected operation")
		}
		session := "Id=g1\nClass=greeter\nType=wayland\nActive=yes\nRemote=yes\n"
		if f.inputs == 3 {
			session = "Id=g2\nClass=user\nName=demo\nLockedHint=no\nType=wayland\nActive=yes\nRemote=yes\n"
		}
		stdout := "00000000-0000-0000-0000-000000000000\n1001\n" + `{"data":[["/org/freedesktop/Accounts/User1001"]]}` + "\n" + session
		if strings.Contains(command, "IsSessionRunning") {
			stdout = "b true\n"
		}
		return Object{"task": Object{"request_id": d["request_id"], "id": uid(), "state": "completed", "outcome": "acknowledged", "result": Object{"cleanup_confirmed": true, "adb_receipt": Object{"exit_code": 0, "stdout": stdout}}}}, nil
	}
	return nil, problem(400, "unexpected backend route")
}

func completion(t *testing.T, s *Service, id string) Object {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		status, e := s.Status(id, "web", "")
		if e != nil {
			t.Fatal(e)
		}
		if status["state"] != "running" {
			return status
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("execution timed out")
	return nil
}

func TestVisualNativeLiveAndArchived(t *testing.T) {
	ctx := t.Context()
	s := fixture(t, Object{"id": "UI", "title": "桌面观察", "steps": "按回车", "assertion": "出现对话框", "desktop": "interact", "session": "desktop", "required_inputs": []string{"press_desktop_key"}, "input_limits": Object{"press_desktop_key": 1}, "pixel_check": "nonblack"})
	f := simulate(t)
	modelReady := make(chan struct{})
	resume := make(chan struct{})
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	model := &Model{Name: "test", Run: func(ctx context.Context, message, assertion string, d *stationagent.DesktopTurn, chats *stationagent.Chats, turn string) (Object, error) {
		capture := func() (Object, error) {
			m, e := d.Capture(ctx)
			if e != nil {
				return nil, e
			}
			frame := obj(m, "frame")
			if ok, e := chats.SaveFrame(ctx, turn, frame, str(m, "image")); !ok || e != nil {
				return nil, errors.New("frame not saved")
			}
			return frame, chats.Event(ctx, turn, Object{"tool": "capture_desktop", "phase": "tool-end", "step": frame["id"], "replay_frame": frame["id"], "frame": frame, "ok": true})
		}
		frame, e := capture()
		if e != nil {
			return nil, e
		}
		close(modelReady)
		<-resume
		receipt, e := d.Input(ctx, "press_desktop_key", Object{"frame_id": frame["id"], "keys": []string{"Return"}})
		if e != nil {
			return nil, e
		}
		receipt["tool"], receipt["ok"], receipt["step"], receipt["phase"] = "press_desktop_key", true, receipt["request_id"], "tool-end"
		d.Events = []Object{receipt}
		if e = chats.Event(ctx, turn, receipt); e != nil {
			return nil, e
		}
		if _, e = capture(); e != nil {
			return nil, e
		}
		return Object{"verdict": "PASS", "answer": "对话框可见"}, nil
	}}
	catalog, _ := s.Catalogue()
	id := uid()
	req := Object{"revision": catalog["revision"], "run_id": id, "stage": "desktop", "case_id": "UI"}
	load := func(context.Context) (*Model, error) { return model, nil }
	if _, e := s.Start(req, "web", testBoard(), false, f.bind, load); e != nil {
		t.Fatal(e)
	}
	select {
	case <-modelReady:
		if s.Idle() {
			t.Fatal("detached visual run reported idle")
		}
	case <-time.After(5 * time.Second):
		st, _ := s.Status(id, "web", "")
		t.Fatal("model did not start", st["state"], st["error"])
	}
	store, e := stationagent.OpenChats(ctx, s.base)
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	q := Object{"run_id": id, "case_id": "UI"}
	live, _, e := s.Replay(ctx, store, "example-board", q)
	if e != nil || live["run_state"] != "running" || len(rows(live["steps"])) != 1 {
		t.Fatal("missing live trace", e)
	}
	if _, _, e = s.Replay(ctx, store, "wrong", q); e == nil {
		t.Fatal("other serial saw replay")
	}
	close(resume)
	status := completion(t, s, id)
	if !s.Idle() {
		t.Fatal("completed visual run still active")
	}
	result := find(status["results"], "UI")
	if status["state"] != "completed" || result["verdict"] != "PASS" || !f.claimed || !f.closed || !f.released || !f.revoked || f.inputs != 1 {
		t.Fatal("missing evidence or cleanup", status["error"], result["answer"])
	}
	if _, e = s.Start(req, "web", testBoard(), false, f.bind, load); e != nil {
		t.Fatal(e)
	}
	archived, _, e := s.Replay(ctx, store, "example-board", q)
	if e != nil || len(rows(archived["steps"])) != 3 || len(obj(archived, "frames")) != 2 {
		t.Fatal("missing archived trace", e)
	}
	q["format"], q["frame_id"] = "png", "frame-2"
	_, raw, e := s.Replay(ctx, store, "example-board", q)
	if e != nil || !bytes.Equal(raw, syntheticPNG(88)) {
		t.Fatal("changed final screenshot")
	}
	delete(q, "frame_id")
	q["recorded"], q["before"] = "1", "1"
	_, raw, e = s.Replay(ctx, nil, "", q)
	if e != nil || !bytes.Equal(raw, syntheticPNG(44)) {
		t.Fatal("changed observation")
	}
	_, _, e = s.Replay(ctx, nil, "", Object{"run_id": id, "case_id": "UI", "recorded": "1", "before": "../../"})
	wantStatus(t, e, 404)
	data, _ := json.Marshal(status)
	if bytes.Contains(data, []byte(str(f.proof, "token"))) {
		t.Fatal("lease leaked")
	}
}

func TestVisualNativeDeterministicLogin(t *testing.T) {
	s := fixture(t, Object{"id": "LOGIN", "title": "登录桌面", "steps": "登录", "assertion": "GNOME 桌面可用", "desktop": "interact", "session": "login", "login_action": "sign-in"})
	f := simulate(t)
	board := testBoard()
	if _, e := s.Account(str(board, "serial"), true, Object{"action": "save", "username": "demo", "password": f.secret}); e != nil {
		t.Fatal(e)
	}
	catalog, _ := s.Catalogue()
	id := uid()
	request := Object{"revision": catalog["revision"], "run_id": id, "stage": "login"}
	_, e := s.Start(request, "web", board, true, f.bind, nil)
	wantStatus(t, e, 403)
	if _, e = s.Start(request, "web", board, false, f.bind, nil); e != nil {
		t.Fatal(e)
	}
	status := completion(t, s, id)
	result := find(status["results"], "LOGIN")
	if status["state"] != "completed" || result["verdict"] != "PASS" || f.inputs != 3 || !f.closed || !f.released || !f.revoked {
		t.Fatal("login failed", status["error"], result["answer"])
	}
	ctx := t.Context()
	store, e := stationagent.OpenChats(ctx, s.base)
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	replay, _, e := s.Replay(ctx, store, "", Object{"run_id": id, "case_id": "LOGIN"})
	if e != nil || obj(replay, "frames")["frame-4"] != nil || len(rows(replay["steps"])) < 5 {
		t.Fatal("intermediate secret frame or incomplete login audit", e)
	}
	if _, e = store.Frame(ctx, id, str(result, "turn_id"), "frame-4", ""); e == nil {
		t.Fatal("password frame stored")
	}
	serialized, _ := json.Marshal([]Object{status, replay})
	if bytes.Contains(serialized, []byte(f.secret)) {
		t.Fatal("login password leaked into evidence")
	}
}

func TestVisualNativeAdHocAndFencing(t *testing.T) {
	s := fixture(t)
	f := simulate(t)
	ctx := t.Context()
	message := Object{"chat_id": uid(), "request_id": uid(), "message": "读取", "assertion": "屏幕可见", "desktop": "observe", "execution_lease": f.proof, "include_screenshot": true}
	load := func(context.Context) (*Model, error) {
		return &Model{Name: "test", Run: func(ctx context.Context, msg, assertion string, d *stationagent.DesktopTurn, c *stationagent.Chats, id string) (Object, error) {
			m, e := d.Capture(ctx)
			if e != nil {
				return nil, e
			}
			ok, e := c.SaveFrame(ctx, id, obj(m, "frame"), str(m, "image"))
			if !ok || e != nil {
				return nil, errors.New("missing frame")
			}
			e = c.Event(ctx, id, Object{"tool": "capture_desktop", "step": "capture", "phase": "tool-end", "replay_frame": "frame-1", "frame": m["frame"]})
			return Object{"verdict": "PASS", "answer": "画面可见"}, e
		}}, nil
	}
	result, code, e := s.AdHoc(ctx, message, testBoard(), f.bind, load)
	if e != nil || code != 200 || result["verdict"] != "PASS" || !f.closed || f.claimed || f.released || f.revoked {
		t.Fatal("ad hoc result or caller-managed lease", e)
	}
	_, _, e = s.AdHoc(ctx, message, testBoard(), f.bind, load)
	if SafeError(e).Status != 409 {
		t.Fatal("duplicate turn allowed")
	}
	store, e := stationagent.OpenChats(ctx, s.base)
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	q := Object{"chat_id": message["chat_id"], "turn_id": message["request_id"], "frame_id": "frame-1", "format": "png"}
	_, raw, e := BoardReplay(ctx, store, "example-board", f.actor, q)
	if e != nil || !bytes.Equal(raw, syntheticPNG(44)) {
		t.Fatal("ad hoc frame mismatch")
	}
	if _, _, e = BoardReplay(ctx, store, "example-board", "other", q); e == nil {
		t.Fatal("other actor could read turn")
	}
}
