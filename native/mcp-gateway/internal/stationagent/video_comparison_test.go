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
	"strings"
	"testing"
)

func videoSample(n uint8) string {
	pic := image.NewRGBA(image.Rect(0, 0, 12, 10))
	pic.Set(1, 2, color.RGBA{n, 58, 180, 255})
	var buf bytes.Buffer
	_ = png.Encode(&buf, pic)
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestVideoComparison(t *testing.T) {
	for _, mode := range []string{"pair", "equal-time", "reversed", "same-image", "not-archived", "wrong-content", "duplicate", "other-run", "other-turn", "other-boot", "other-session", "unconfirmed", "input-between", "missing-reading", "stalled", "mixed", "no-report", "last-click", "last-capture", "early-report", "no-input", "dimension"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			chats, run, id := testChat(t, "visual")
			p := &DesktopTurn{reserved: true, Serial: "board", SessionID: "sid", Connection: Object{"provider": "rdp", "boot_id": "boot"}}
			d := &DesktopTurn{Serial: "board", SessionID: "sid", Mode: "interact", IncludeScreenshot: true}
			if e := d.BindVideoComparison(p, "boot", run, id); e != nil {
				t.Fatal(e)
			}
			if d.BindVolumeComparison(p, "boot") == nil {
				t.Fatal("combined unrelated evidence")
			}
			images := []string{videoSample(1), videoSample(2), videoSample(3)}
			if mode == "same-image" {
				images[2] = images[1]
			}
			n := 0
			d.Request = func(_ context.Context, path string, _ Object, _ bool) (Object, error) {
				if path != "/api/desktop/frame" || n >= 3 {
					t.Fatal("unexpected desktop operation")
				}
				sid := Object{"id": "sid", "serial": "board", "boot_id": "boot", "provider": "rdp"}
				frame := Object{"id": fmt.Sprintf("f%d", n), "width": 12, "height": 10}
				if n == 2 {
					switch mode {
					case "other-boot":
						sid["boot_id"] = "changed"
					case "other-session":
						sid["id"] = "changed"
					case "dimension":
						frame["width"] = 13
					case "duplicate":
						frame["id"] = "f0"
					}
				}
				n++
				return Object{"session": sid, "frame": frame, "png_base64": images[n-1]}, nil
			}
			pair := mode == "pair" || mode == "same-image" || mode == "stalled" || mode == "missing-reading" || mode == "last-click" || mode == "last-capture" || mode == "mixed" || mode == "no-report" || mode == "early-report"
			m := simulatedModel(t, func(w http.ResponseWriter, b Object) {
				messages := jsonText(b["messages"])
				if strings.Contains(messages, images[0]) || strings.Count(messages, "data:image/png;base64,") > 2 ||
					(strings.Count(messages, "data:image/png;base64,") == 2) != pair ||
					pair && (!strings.Contains(messages, images[1]) || !strings.Contains(messages, images[2]) ||
						strings.Index(messages, images[1]) > strings.LastIndex(messages, images[2])) {
					t.Error("wrong adjacent screenshots")
				}
				tools := objects(b["tools"])
				if mode != "early-report" && (len(tools) != 1 || obj(tools[0]["function"])["name"] != "report_test_result") {
					t.Error("last request allows another action")
				}
				readings := Object{"verdict": "PASS", "reason": "1.000 to 2.000", "previous_ms": 1000, "current_ms": 2000}
				if mode == "stalled" {
					readings["current_ms"] = 1000
				}
				if mode == "missing-reading" {
					delete(readings, "previous_ms")
				}
				call := func(name string, args Object) Object {
					return Object{"id": NewID(), "function": Object{"name": name, "arguments": jsonText(args)}}
				}
				calls := []Object{call("report_test_result", readings)}
				switch mode {
				case "last-click":
					calls = []Object{call("click_desktop", Object{"frame_id": "f2", "x": 1, "y": 1})}
				case "last-capture":
					calls = []Object{call("capture_desktop", Object{})}
				case "mixed":
					calls = append(calls, call("capture_desktop", Object{}))
				case "no-report":
					calls = nil
				}
				_ = json.NewEncoder(w).Encode(Object{"choices": []Object{{"message": Object{"content": "", "tool_calls": calls}}}})
			})
			turn, e := m.Start(ctx, TurnOptions{Desktop: d, Assertion: "progress", Chats: chats, TurnID: id})
			if e != nil {
				t.Fatal(e)
			}
			defer turn.Close()
			input := Object{"tool": "click_desktop", "outcome": "acknowledged", "ok": true}
			if mode != "no-input" {
				turn.remember(input)
			}
			for i := 0; i < 3; i++ {
				if i == 2 && mode == "input-between" {
					turn.remember(input)
				}
				if e = turn.event(ctx, Object{"step": fmt.Sprintf("model-%d", i), "tool": "call_model", "phase": "tool-end"}); e != nil {
					t.Fatal(e)
				}
				if _, e = turn.invoke(ctx, "capture_desktop", Object{}); e != nil {
					t.Fatal(e)
				}
			}
			// Give the actual SQLite receipts deterministic clock readings.
			stored, e := chats.Turn(ctx, run, id)
			if e != nil {
				t.Fatal(e)
			}
			events := objects(stored["events"])
			for i, v := range events {
				v["at"] = 1000 + i
			}
			switch mode {
			case "equal-time":
				events[8]["at"] = 1005
			case "reversed":
				events[8]["at"] = 1002
			case "not-archived":
				delete(events[5], "replay_frame")
			case "wrong-content":
				_, e = chats.db.Exec("UPDATE replay_frames SET png=(SELECT png FROM replay_frames WHERE turn_id=? AND frame_id='f0') WHERE turn_id=? AND frame_id='f1'", id, id)
			case "other-run":
				d.video.run = NewID()
			case "other-turn":
				d.video.turn = NewID()
			case "unconfirmed":
				d.InputUnconfirmed = true
			}
			if e != nil {
				t.Fatal(e)
			}
			if _, e = chats.db.Exec("UPDATE turns SET events=? WHERE id=?", jsonText(events), id); e != nil {
				t.Fatal(e)
			}
			if mode != "early-report" {
				turn.requests = turn.limit - 1
			}
			bridge := &caseBridge{turn: turn}
			if _, e = bridge.model(ctx, Object{"messages": []any{turn.messages[0], turn.messages[1]}}); e != nil {
				t.Fatal(e)
			}
			rejected := mode == "last-click" || mode == "last-capture" || mode == "no-report" || mode == "mixed"
			if rejected != (len(bridge.expected) == 0) {
				t.Fatal("unexpected tool queue")
			}
			if !rejected {
				next := bridge.expected[0]
				if next.name != "report_test_result" {
					t.Fatal("unexpected input")
				}
				if _, e = bridge.tool(ctx, Object{"jsonrpc": "2.0", "method": "tools/call", "params": Object{"name": next.name, "arguments": next.args}}); e != nil {
					t.Fatal(e)
				}
			}
			ev, progress := d.VideoEvidence()
			if (ev != nil) != pair || progress != (mode == "pair" || mode == "early-report") || turn.requests > 20 || n != 3 {
				t.Fatal("invalid video evidence or budget", ev, turn.requests, n)
			}
			if pair && (obj(ev["previous"])["replay_frame"] != "f1" || obj(ev["current"])["replay_frame"] != "f2" || obj(ev["previous"])["index"] != 4 || obj(ev["current"])["index"] != 6) {
				t.Fatal("wrong archived references", ev)
			}
			if rejected && turn.verdict != nil {
				t.Fatal("accepted unreported verdict")
			}
			if _, err := d.Input(ctx, "click_desktop", Object{"frame_id": "f1", "x": 1, "y": 1}); err == nil {
				t.Fatal("previous frame became an input target")
			}
			if d.Connection != nil {
				d.Connection["boot_id"] = "new"
			}
			if stale, _ := d.VideoEvidence(); stale != nil {
				t.Fatal("stale boot")
			}
		})
	}
}
