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
	"image/draw"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/visualframe"
)

// Deliberately synthetic. The title strip, paper and pencil move together.
func editorFrame(t *testing.T, field bool, size int, positions ...int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 480, 320))
	fill := func(r image.Rectangle, c color.RGBA) {
		draw.Draw(img, r, image.NewUniform(c), image.Point{}, draw.Src)
	}
	fill(img.Bounds(), color.RGBA{32, 30, 35, 255})
	if field {
		fill(image.Rect(240-4*size, 20, 240+4*size, 40), color.RGBA{65, 64, 68, 255})
	}
	for _, x := range positions {
		const top = 264
		fill(image.Rect(x-size/2, top, x+size/2, top+size), color.RGBA{225, 224, 222, 255})
		fill(image.Rect(x-size/2, top, x+size/2, top+4), color.RGBA{52, 130, 225, 255})
		for i := -size / 4; i <= size/4; i++ {
			y := top + size*3/5 - i
			fill(image.Rect(x+i, y-2, x+i+1, y+3), color.RGBA{255, 131, 25, 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestPinyinEditorLaunchHint(t *testing.T) {
	for _, size := range []int{24, 40} {
		for _, x := range []int{110, 310} {
			raw := editorFrame(t, true, size, x)
			box := visualframe.EditorLauncher(raw, 480, 320)
			if !image.Pt(x, 264+size/2).In(box) || !visualframe.EditorLauncher(raw, 480, 321).Empty() {
				t.Fatalf("unexpected editor hint %v", box)
			}
		}
	}
	for _, raw := range [][]byte{nil, editorFrame(t, true, 24), editorFrame(t, false, 24, 110), editorFrame(t, true, 24, 120, 250)} {
		if box := visualframe.EditorLauncher(raw, 480, 320); !box.Empty() {
			t.Fatalf("unexpected editor hint for missing or ambiguous evidence %v", box)
		}
	}
}

func TestPinyinLaunchOnCurrentFrame(t *testing.T) {
	overview := base64.StdEncoding.EncodeToString(editorFrame(t, true, 24, 310))
	plain := base64.StdEncoding.EncodeToString(originalImage(t))
	for _, tc := range []struct {
		name, actions string
		dockFrame     int
		writes        int
		confirmed     bool
	}{
		{"already-open", "click new", 1, 2, true},
		{"ordinary-desktop", "super click shortcut", 2, 3, true},
		{"other-theme-search", "super t e x t Return new", 0, 7, true},
		{"toggle-would-close", "super", 1, 0, false},
		{"wrong-target", "miss", 1, 0, false},
		{"chord-instead-of-search", "super chord", 0, 1, false},
		{"launched-without-new-document", "click", 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, id := testChat(t, "visual")
			parent := &DesktopTurn{SessionID: "session", Serial: "sample", reserved: true, Connection: Object{"boot_id": "boot", "provider": "rdp", "transport": "usb"}}
			d := &DesktopTurn{SessionID: parent.SessionID, Serial: parent.Serial, Mode: "interact", IncludeScreenshot: true, CompareFirstInput: true}
			if err := d.BindPinyinStep(parent, 1); err != nil || d.CompareFirstInput || d.InputLimits["press_desktop_key"] != 14 || d.InputLimits["click_desktop"] != 1 {
				t.Fatal("wrong first step", err)
			}
			frames, writes := 0, 0
			d.Request = func(_ context.Context, path string, data Object, post bool) (Object, error) {
				switch path {
				case "/api/desktop/frame":
					frames++
					img := plain
					if frames == tc.dockFrame {
						img = overview
					}
					session := Object{"id": "session", "serial": "sample", "boot_id": "boot", "provider": "rdp", "transport": "usb"}
					return Object{"session": session, "frame": Object{"id": fmt.Sprint("frame", frames), "width": 480, "height": 320}, "png_base64": img}, nil
				case "/api/desktop/input":
					writes++
					if !post || data["frame_id"] != fmt.Sprint("frame", frames) || data["sid"] != "session" || data["text"] != nil {
						t.Fatal("stale input")
					}
					return Object{"task": Object{"id": fmt.Sprint("job", writes), "kind": "desktop-input", "state": "completed", "outcome": "acknowledged", "request_id": data["request_id"]}}, nil
				}
				t.Fatal("unexpected desktop request")
				return nil, nil
			}
			turn, err := (&Model{Name: "fixture", key: NewID()}).Start(t.Context(), TurnOptions{Desktop: d, Chats: c, TurnID: id, Assertion: "blank document"})
			if err != nil {
				t.Fatal(err)
			}
			defer turn.Close()
			role := str(turn.messages[0]["content"])
			if strings.Contains(role, "Open the Activities search") || !strings.Contains(role, desktopPrerequisite) || !strings.Contains(role, desktopSafety) {
				t.Fatal("conflicting guidance or missing desktop guard")
			}
			if _, err = turn.invoke(t.Context(), "capture_desktop", Object{}); err != nil {
				t.Fatal(err)
			}
			for _, action := range strings.Fields(tc.actions) {
				defs, _ := d.editorTools(turn.definitions, turn.frame, turn.image)
				if turn.image == overview && (strings.Contains(jsonText(defs), "press_desktop_key") || !strings.Contains(jsonText(defs), "click_desktop")) {
					t.Fatal("wrong tools for the current overview")
				}
				name, args := "press_desktop_key", Object{"frame_id": turn.frame}
				switch action {
				case "super":
					args["keys"] = []any{"Super_L"}
				case "click", "miss":
					name = "click_desktop"
					args["x"], args["y"] = 310, 278
					if action == "miss" {
						args["x"] = 400
					}
				case "chord":
					args["keys"] = []any{"t", "e", "x", "t"}
				case "new":
					args["keys"] = []any{"Control_L", "n"}
				case "shortcut":
					args["keys"] = []any{"Ctrl+n"}
				default:
					args["keys"] = []any{action}
				}
				if _, err = turn.invoke(t.Context(), name, args); err != nil {
					t.Fatal(err)
				}
			}
			if writes != tc.writes || frames != writes+1 || d.PinyinInputConfirmed(1) != tc.confirmed || (turn.visualStop != "") != (writes < len(strings.Fields(tc.actions))) {
				t.Fatalf("writes=%d frames=%d confirmed=%v stop=%q", writes, frames, d.PinyinInputConfirmed(1), turn.visualStop)
			}
		})
	}
}

func TestPinyinRejectsCombinedToolCalls(t *testing.T) {
	m := simulatedModel(t, func(w http.ResponseWriter, req Object) {
		tools := jsonText(req["tools"])
		if strings.Contains(tools, "press_desktop_key") || strings.Contains(tools, "click_desktop") || !strings.Contains(tools, "capture_desktop") {
			t.Error("input offered before the first screenshot")
		}
		calls := []Object{{"function": Object{"name": "press_desktop_key"}}, {"function": Object{"name": "click_desktop"}}}
		_ = json.NewEncoder(w).Encode(Object{"choices": []Object{{"message": Object{"tool_calls": calls}}}})
	})
	d := &DesktopTurn{Mode: "interact", pinyin: &pinyinStep{step: 1}}
	turn, err := m.Start(t.Context(), TurnOptions{Desktop: d, Assertion: "blank document"})
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Close()
	if _, _, calls, err := turn.request(t.Context(), turn.messages, false); err != nil || len(calls) != 0 || turn.visualStop == "" {
		t.Fatalf("combined actions were not rejected: %v", err)
	}
}
