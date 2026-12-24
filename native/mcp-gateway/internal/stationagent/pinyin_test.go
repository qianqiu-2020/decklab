//go:build decklab_registry_slice

package stationagent

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

func TestPinyinKeyboardSteps(t *testing.T) {
	for _, tc := range []struct {
		step    int
		actions string
		allowed bool
	}{
		{1, "Super_L t e x t space e d i t o r Return Control_L+n", true},
		{1, "Super_L t e x t Return Control_L+n", true},
		{1, "Super_L click Control_L+n", true},
		{1, "click Control_L+n", true},
		{1, "Control_L+n", false},
		{1, "Super_L Return", false},
		{1, "Super_L t e r", false},
		{1, "Super_L Control_L+v", false},
		{1, "Super_L Shift_L+Insert", false},
		{1, "Control_L+Alt_L+t", false},
		{2, "Control_L+space", true},
		{2, "Control_L+space Control_L+space", false},
		{3, "n", true}, {4, "i", true}, {5, "h", true}, {6, "a", true}, {7, "o", true},
		{3, "i", false}, {3, "n+i", false}, {4, "Control_L+i", false}, {5, "click", false}, {6, "a a", false},
		{8, "1", true}, {8, "space", true}, {8, "click", true}, {8, "0", false}, {8, "Control_L+v", false},
		{9, "Control_L+space", true}, {9, "space", false},
		{10, "Control_L+w Tab Return", true}, {10, "Control_L+w click", true},
		{10, "Control_L+w Return", false}, {10, "Control_L+s", false}, {10, "Alt_L+F4", false},
	} {
		p := pinyinStep{step: tc.step}
		ok := false
		for _, action := range strings.Fields(tc.actions) {
			op := Object{"action": "key", "keys": strings.Split(action, "+")}
			if action == "click" {
				op = Object{"action": "click", "button": "left"}
			}
			p.progress, ok = p.next(op)
			if !ok {
				break
			}
		}
		if ok != tc.allowed || ok && !p.progress.complete {
			t.Errorf("step %d actions %q got allowed=%v complete=%v", tc.step, tc.actions, ok, p.progress.complete)
		}
	}
}

func TestPinyinTurnOriginalFramesAndRecovery(t *testing.T) {
	ctx := t.Context()
	c, _, id := testChat(t, "visual")
	parent := &DesktopTurn{Serial: "sample", SessionID: "session", reserved: true, Connection: Object{"boot_id": "boot", "provider": "rdp", "transport": "usb"}}
	d := &DesktopTurn{Serial: parent.Serial, SessionID: parent.SessionID, Mode: "interact", IncludeScreenshot: true}
	if err := d.BindPinyinStep(parent, 3); err != nil {
		t.Fatal(err)
	}
	frames, writes, lookups := 0, 0, 0
	session := Object{"id": "session", "serial": "sample", "boot_id": "boot", "provider": "rdp", "transport": "usb"}
	img := base64.StdEncoding.EncodeToString(originalImage(t))
	var request string
	d.Request = func(_ context.Context, path string, data Object, post bool) (Object, error) {
		switch path {
		case "/api/desktop/frame":
			frames++
			return Object{"session": session, "frame": Object{"id": fmt.Sprint("frame", frames), "width": 480, "height": 320}, "png_base64": img}, nil
		case "/api/desktop/input":
			writes++
			if !post || data["action"] != "key" || data["frame_id"] != "frame1" || strings.Join(names(data["keys"]), "+") != "n" || data["text"] != nil {
				t.Fatal("incorrect operation reached desktop")
			}
			request = str(data["request_id"])
			return nil, fail(503, "lost")
		case "/api/task":
			lookups++
			if post || request == "" || data["request_id"] != request {
				t.Fatal("lookup must use original request")
			}
			return Object{"task": Object{"kind": "desktop-input", "id": "job", "request_id": request, "state": "completed", "outcome": "acknowledged"}}, nil
		}
		t.Fatal("unexpected request")
		return nil, nil
	}
	turn, err := (&Model{Name: "fixture", key: NewID()}).Start(ctx, TurnOptions{Message: "demo", Assertion: "visible", Chats: c, TurnID: id, Desktop: d})
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Close()
	if _, err = turn.invoke(ctx, "capture_desktop", Object{}); err != nil {
		t.Fatal(err)
	}
	if d.PinyinInputConfirmed(3) {
		t.Fatal("capture alone accepted")
	}
	if _, err = d.Input(ctx, "type_desktop_text", Object{"frame_id": "frame1", "text": "sample"}); err == nil {
		t.Fatal("text accepted")
	}
	for _, bad := range []string{"Ctrl+v", "Shift+Insert", "i", "n+i"} {
		if _, err = d.Input(ctx, "press_desktop_key", Object{"frame_id": "frame1", "keys": []any{bad}}); err == nil {
			t.Fatal("unexpected key accepted")
		}
	}
	if writes != 0 {
		t.Fatal("denied operation reached desktop")
	}
	receipt, err := turn.invoke(ctx, "press_desktop_key", Object{"frame_id": "frame1", "keys": []any{"n"}})
	if err != nil || frames != 2 || writes != 1 || lookups != 1 || !d.PinyinInputConfirmed(3) || d.PinyinInputConfirmed(4) {
		t.Fatalf("recovery error=%v frames=%d writes=%d lookups=%d", err, frames, writes, lookups)
	}
	if receipt["shortcut"] != nil || obj(receipt["input"])["keys"] != nil || obj(receipt["input"])["text"] != nil {
		t.Fatal("letter leaked into receipt")
	}
	for _, m := range []struct {
		target Object
		key    string
		value  any
	}{
		{d.Events[0], "replay_frame", "other"},
		{obj(d.Events[0]["frame"]), "image_digest", strings.Repeat("f", 64)},
		{d.Events[1], "outcome", "unknown"},
		{d.Events[1], "request_id", "other"},
		{d.Events[1], "id", "other"},
		{d.Events[1], "session_id", "other"},
		{d.Events[1], "frame_id", "frame2"},
		{d.Events[2], "replay_frame", "frame1"},
		{d.Screenshot, "png_base64", "other"},
		{d.Connection, "transport", "network"},
	} {
		original := m.target[m.key]
		m.target[m.key] = m.value
		if d.PinyinInputConfirmed(3) {
			t.Errorf("accepted changed %s", m.key)
		}
		m.target[m.key] = original
	}
	session["boot_id"] = "new"
	if _, err = d.Capture(ctx); err == nil || d.PinyinInputConfirmed(3) {
		t.Fatal("lost session accepted")
	}
}

func TestPinyinTaskMustConfirmOriginalInput(t *testing.T) {
	for _, field := range []string{"request_id", "kind"} {
		for _, poll := range []bool{false, true} {
			writes, reads, total := 0, 0, 0
			d := &DesktopTurn{pinyin: &pinyinStep{}}
			d.Request = func(_ context.Context, path string, q Object, post bool) (Object, error) {
				total++
				task := Object{"request_id": "original", "id": "job", "kind": "desktop-input", "state": "completed", "outcome": "acknowledged"}
				switch {
				case post && path == "/api/desktop/input":
					writes++
					if poll {
						task["state"] = "running"
					} else {
						delete(task, field)
					}
				case !post && path == "/api/task" && q["id"] == "job":
					delete(task, field)
				case !post && path == "/api/task" && q["request_id"] == "original":
					reads++
					return nil, fail(503, "unknown")
				default:
					t.Fatal("unexpected call")
				}
				return Object{"task": task}, nil
			}
			result := d.submit(t.Context(), Object{"request_id": "original"})
			if writes != 1 || reads != 1 || total > 3 || result["state"] == "completed" {
				t.Fatal("accepted incomplete task or issued input again", field, poll)
			}
		}
	}
}
