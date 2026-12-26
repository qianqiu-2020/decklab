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
	"os"
	"path/filepath"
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
	frames, inputs, opens, secrets     int
	lockedSession                      bool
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
		return Object{"ok": true, "input_owner": nil, "released_lease": Object{"id": f.proof["id"], "generation": f.proof["generation"], "serial": "example-board"}}, nil
	case "/api/desktop/reserved-open":
		f.opens++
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
		if d["action"] == "secret" {
			f.secrets++
		}
		return Object{"task": Object{"state": "completed", "request_id": d["request_id"], "kind": "desktop-input", "id": uid(), "outcome": "acknowledged"}}, nil
	case "/api/task-start":
		command := str(d, "command")
		if d["kind"] != "adb-command" || f.secret != TestUser && strings.Contains(command, f.secret) {
			return nil, problem(409, "unexpected operation")
		}
		session := "Id=g1\nClass=greeter\nType=wayland\nActive=yes\nRemote=yes\n"
		if f.lockedSession {
			session += "\nId=g2\nClass=user\nName=demo\nLockedHint=yes\nType=wayland\nActive=yes\nRemote=yes\n"
		}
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
	if status["state"] != "completed" || result["verdict"] != "PASS" || status["desktop_cleanup_confirmed"] != true || !f.claimed || !f.closed || !f.released || !f.revoked || f.inputs != 1 {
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

func TestVisualNativeVolumeArchive(t *testing.T) {
	s := &Service{runs: t.TempDir()}
	run := uid()
	if err := os.Mkdir(filepath.Join(s.runs, run), 0700); err != nil {
		t.Fatal(err)
	}
	r := registration{service: s, record: Object{"run_id": run}}
	result := Object{"id": "VOLUME"}
	var screens []Object
	for _, i := range []int{1, 2, 8, 9} {
		frame := Object{"id": fmt.Sprint("frame-", i), "width": 212, "height": 118}
		screens = append(screens, Object{"input_index": i, "frame": frame, "png_base64": base64.StdEncoding.EncodeToString(syntheticPNG(byte(i)))})
	}
	if err := r.saveObservations("VOLUME", result, screens); err != nil {
		t.Fatal(err)
	}
	obs := rows(result["input_observations"])
	if len(obs) != 4 || obs[2]["input_index"] != 8 || obs[3]["input_index"] != 9 || obj(evidence(result), "frame-9")["before"] != "4" {
		t.Fatal("lost original input number or archive position", obs)
	}
	raw, frame, err := s.recorded(run, "VOLUME", "4", result)
	if err != nil || frame["id"] != "frame-9" || !bytes.Equal(raw, syntheticPNG(9)) {
		t.Fatal("wrong saved frame", frame, err)
	}
	if _, _, err := s.recorded(run, "VOLUME", "9", result); err == nil {
		t.Fatal("archive position outside 1–4")
	}
}

func TestVisualNativeDeterministicLogin(t *testing.T) {
	s := fixture(t, Object{"id": "LOGIN", "title": "登录桌面", "steps": "登录", "assertion": "GNOME 桌面可用", "desktop": "interact", "session": "login", "login_action": "sign-in"})
	f := simulate(t)
	board := testBoard()
	account, err := s.Account(str(board, "serial"), true, Object{"action": "save", "username": "demo", "password": f.secret})
	if err != nil {
		t.Fatal(err)
	}
	catalog, _ := s.Catalogue()
	id := uid()
	request := Object{"revision": catalog["revision"], "run_id": id, "stage": "login", "login_account_revision": account["revision"]}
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

func TestVisualNativeSingleDesktopLogin(t *testing.T) {
	t.Run("fresh", func(t *testing.T) { singleDesktopLogin(t, false) })
	t.Run("resume", func(t *testing.T) { singleDesktopLogin(t, true) })
}

func singleDesktopLogin(t *testing.T, locked bool) {
	signIn := Object{"id": "LOGIN", "title": "登录", "steps": "登录", "assertion": "会话就绪", "desktop": "interact", "session": "login", "login_action": "sign-in"}
	check := Object{"id": "UI", "title": "检查桌面", "steps": "看桌面", "assertion": "桌面可见", "desktop": "observe", "session": "desktop"}
	negative := maps.Clone(signIn)
	negative["id"], negative["login_action"] = "NEGATIVE", "reject-password"
	camera := maps.Clone(check)
	camera["id"], camera["camera_test_card"] = "CAMERA", true
	s := fixture(t, check, negative, camera, signIn)
	f, board := simulate(t), testBoard()
	f.lockedSession = locked
	account, err := s.Account(str(board, "serial"), true, Object{"action": "save", "username": "demo", "password": f.secret, "allow_mcp": true})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := s.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	id := uid()
	request := Object{"stage": "login-desktop", "run_id": id, "case_id": "UI", "revision": catalog["revision"], "login_account_revision": account["revision"]}
	reject := func(principal string, agent bool, changes Object, status int) {
		t.Helper()
		req := maps.Clone(request)
		maps.Copy(req, changes)
		_, _, err := s.begin(req, principal, board, agent)
		wantStatus(t, err, status)
	}
	reject("web", true, nil, 403)
	reject(f.actor, false, nil, 403)
	reject("web", false, Object{"case_id": nil}, 400)
	reject("web", false, Object{"case_id": "NEGATIVE"}, 409)
	reject("web", false, Object{"case_id": "CAMERA"}, 409)
	reject("web", false, Object{"stage": "desktop"}, 400)
	reject("web", false, Object{"stage": "post-setup"}, 400)
	reject("web", false, Object{"execution_lease": f.proof}, 403)
	reject("web", false, Object{"login_account_revision": nil}, 400)
	reject("web", false, Object{"login_account_revision": strings.Repeat("a", 64)}, 409)
	load := func(context.Context) (*Model, error) {
		return &Model{Name: "test", Run: func(ctx context.Context, msg, assertion string, d *stationagent.DesktopTurn, c *stationagent.Chats, turn string) (Object, error) {
			if msg != check["steps"] || d.Mode != "observe" || d.SessionID == "" || d.SessionID != f.session || f.closed || f.released || f.secrets != 1 {
				return nil, errors.New("desktop did not inherit the authenticated session and selected case policy")
			}
			if _, e := d.Capture(ctx); e != nil {
				return nil, e
			}
			return Object{"verdict": "PASS", "answer": "已看到桌面"}, nil
		}}, nil
	}
	accepted, e := s.Start(request, "web", board, false, f.bind, load)
	if e != nil {
		t.Fatal(e)
	}
	cases := rows(accepted["cases"])
	if len(cases) != 2 || cases[0]["id"] != "LOGIN" || cases[1]["id"] != "UI" || accepted["title"] != "登录后运行 · 检查桌面" {
		t.Fatal("wrong selection")
	}
	status := completion(t, s, id)
	if (obj(status, "login")["resumed"] == true) != locked {
		t.Fatal("incorrect session handoff", status["error"])
	}
	if status["state"] != "completed" || obj(status, "login")["desktop_handoff"] == nil || find(status["results"], "LOGIN")["verdict"] != "PASS" || find(status["results"], "UI")["verdict"] != "PASS" {
		t.Fatal("login handoff failed", status["error"], find(status["results"], "UI")["answer"])
	}
	if !f.claimed || !f.released || !f.closed || !f.revoked || f.inputs != 3 || f.opens != 1 || f.secrets != 1 {
		t.Fatal("expected a single login and desktop under one lease")
	}
	if _, e = s.Account(str(board, "serial"), true, Object{"action": "remove", "expected_revision": account["revision"]}); e != nil {
		t.Fatal(e)
	}
	previous, e := s.Start(request, "web", board, false, f.bind, load)
	if e != nil || previous["state"] != "completed" || f.opens != 1 {
		t.Fatal("duplicate submission did not read original run", e)
	}
	reject("web", false, Object{"login_account_revision": strings.Repeat("b", 64)}, 409)
	for _, row := range []Object{accepted, status, previous} {
		raw, _ := json.Marshal(row)
		if has(row, "account_binding") || bytes.Contains(raw, []byte(f.secret)) || bytes.Contains(raw, []byte(str(account, "revision"))) {
			t.Fatal("private account state in response")
		}
	}
}

func TestVisualNativeRejectOtherDesktops(t *testing.T) {
	locked := map[string]string{"Id": "r1", "Name": "demo", "Class": "user", "Type": "wayland", "Remote": "yes", "Active": "yes", "LockedHint": "yes"}
	l := &loginRun{user: "demo", singleDesktop: true, priorSession: "r1"}
	if err := l.verifyLoginTarget(sessions{locked}); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"Id": "r2", "Name": "other", "Type": "x11", "Remote": "no", "Active": "no", "LockedHint": "no"} {
		s := maps.Clone(locked)
		s[key] = value
		wantStatus(t, l.verifyLoginTarget(sessions{s}), 409)
	}
	wantStatus(t, l.verifyLoginTarget(nil), 409)
	wantStatus(t, l.verifyLoginTarget(sessions{locked, locked}), 409)
	l.singleDesktop = false
	wantStatus(t, l.verifyLoginTarget(sessions{locked}), 409)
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

func TestVisualReleaseOriginalProof(t *testing.T) {
	claim := Object{"token": uid(), "id": uid(), "generation": 3}
	for _, mode := range []string{"valid", "wrong-board", "wrong-id", "missing", "conflict", "old", "absent-owner", "wrong-generation", "lost"} {
		for _, strict := range []bool{true, false} {
			b := Backend{Check: func(context.Context) error { return nil }, proof: claim}
			calls := 0
			b.Request = func(_ context.Context, path string, body Object, post bool) (Object, error) {
				calls++
				if !post || path != "/api/input-release" || !maps.Equal(obj(body, "execution_lease"), claim) {
					t.Fatal("lost release binding")
				}
				fields := Object{"serial": "sample", "id": claim["id"], "generation": 3, "extra": true}
				reply := Object{"ok": true, "input_owner": nil, "released_lease": fields}
				switch mode {
				case "wrong-board":
					fields["serial"] = "other"
				case "wrong-id":
					fields["id"] = "other"
				case "wrong-generation":
					fields["generation"] = 4
				case "missing":
					delete(fields, "generation")
				case "conflict":
					reply["input_owner"] = Object{"state": "active"}
				case "old":
					delete(reply, "released_lease")
				case "absent-owner":
					delete(reply, "input_owner")
				case "lost":
					return nil, errors.New("lost")
				}
				return reply, nil
			}
			receipt, ok := b.release(t.Context(), "sample", strict)
			if calls != 1 || ok != (mode == "valid" || mode == "old" && !strict) || mode == "valid" && (len(receipt) != 3 || receipt["extra"] != nil) {
				t.Fatalf("mode %s, strict %v", mode, strict)
			}
		}
	}
}
