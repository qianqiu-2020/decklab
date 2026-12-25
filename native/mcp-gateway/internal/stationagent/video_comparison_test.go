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
	"time"
)

func videoSample(n uint8) string {
	pic := image.NewRGBA(image.Rect(0, 0, 12, 10))
	pic.Set(1, 2, color.RGBA{n, 58, 180, 255})
	var buf bytes.Buffer
	_ = png.Encode(&buf, pic)
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestVideoComparison(t *testing.T) {
	testPlaybackComparison(t, VideoComparison)
}

func TestMusicComparison(t *testing.T) {
	testPlaybackComparison(t, MusicComparison)
}

func TestMusicPostClickCapture(t *testing.T) {
	ctx := t.Context()
	chats, run, id := testChat(t, "visual")
	p := &DesktopTurn{reserved: true, Serial: "board", SessionID: "sid", Connection: Object{"provider": "rdp", "boot_id": "boot"}}
	d := &DesktopTurn{Serial: "board", SessionID: "sid", Mode: "interact", IncludeScreenshot: true}
	if err := d.BindPlaybackComparison(MusicComparison, p, "boot", run, id); err != nil {
		t.Fatal(err)
	}
	reads, writes := 0, 0
	var observed time.Time
	d.Request = func(_ context.Context, path string, params Object, _ bool) (Object, error) {
		switch path {
		case "/api/desktop/frame":
			reads++
			observed = time.Now()
			frame := Object{"id": fmt.Sprint("f", reads), "width": 12, "height": 10}
			session := Object{"id": "sid", "serial": "board", "boot_id": "boot", "provider": "rdp"}
			return Object{"session": session, "frame": frame, "png_base64": videoSample(uint8(reads))}, nil
		case "/api/desktop/input":
			writes++
			if params["frame_id"] != "f1" || params["action"] != "click" {
				t.Fatal("wrong input")
			}
			return Object{"task": Object{"id": NewID(), "request_id": params["request_id"], "state": "completed", "outcome": "acknowledged"}}, nil
		}
		t.Fatal("unexpected operation", path)
		return nil, nil
	}
	m := &Model{Name: "fixture"}
	turn, err := m.Start(ctx, TurnOptions{Desktop: d, Assertion: "advanced", Chats: chats, TurnID: id})
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Close()
	if _, err = turn.invoke(ctx, "capture_desktop", Object{}); err != nil {
		t.Fatal(err)
	}
	if _, err = turn.invoke(ctx, "click_desktop", Object{"x": 1, "y": 2, "frame_id": "f1"}); err != nil {
		t.Fatal(err)
	}
	if reads != 2 || writes != 1 || d.captureAfter.Sub(observed) < time.Second || turn.frame != "f2" {
		t.Fatal("missing post-click evidence or immediate follow-up allowed")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = d.Capture(cancelled); err == nil || reads != 2 || writes != 1 {
		t.Fatal("read or input after cancellation")
	}
	if _, err = turn.invoke(ctx, "capture_desktop", Object{}); err != nil {
		t.Fatal(err)
	}
	if reads != 3 || writes != 1 || turn.frame != "f3" {
		t.Fatal("unexpected replay of a confirmed input")
	}
	previous, pair := turn.playbackImages(ctx)
	if previous != videoSample(2) || obj(pair["current"])["replay_frame"] != "f3" || !d.captureAfter.IsZero() {
		t.Fatal("pair did not use post-click frame and next observation", pair)
	}
}

func testPlaybackComparison(t *testing.T, kind string) {
	modes := []string{"pair", "equal-time", "reversed", "same-image", "not-archived", "wrong-content", "duplicate", "other-run", "other-turn", "other-boot", "other-session", "unconfirmed", "input-between", "missing-reading", "stalled", "mixed", "no-report", "last-click", "last-capture", "early-report", "no-input", "dimension"}
	music := kind == MusicComparison
	if music {
		modes = append(modes, "other-player", "unclear", "no-player", "fractional", "backwards", "early-mixed", "from-zero")
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			chats, run, id := testChat(t, "visual")
			p := &DesktopTurn{reserved: true, Serial: "board", SessionID: "sid", Connection: Object{"provider": "rdp", "boot_id": "boot"}}
			d := &DesktopTurn{Serial: "board", SessionID: "sid", Mode: "interact", IncludeScreenshot: true}
			if e := d.BindPlaybackComparison(kind, p, "boot", run, id); e != nil {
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
			pair := false
			switch mode {
			case "pair", "same-image", "stalled", "missing-reading", "last-click", "last-capture", "mixed", "no-report", "early-report",
				"other-player", "unclear", "no-player", "fractional", "backwards", "early-mixed", "from-zero":
				pair = true
			}
			early := mode == "early-report" || mode == "early-mixed"
			m := simulatedModel(t, func(w http.ResponseWriter, b Object) {
				messages := jsonText(b["messages"])
				if strings.Contains(messages, images[0]) || strings.Count(messages, "data:image/png;base64,") > 2 ||
					(strings.Count(messages, "data:image/png;base64,") == 2) != pair ||
					pair && (!strings.Contains(messages, images[1]) || !strings.Contains(messages, images[2]) ||
						strings.Index(messages, images[1]) > strings.LastIndex(messages, images[2])) {
					t.Error("wrong adjacent screenshots")
				}
				tools := objects(b["tools"])
				if !early && (len(tools) != 1 || obj(tools[0]["function"])["name"] != "report_test_result") {
					t.Error("last request allows another action")
				}
				if strings.Contains(jsonText(tools), musicPlaying) != music ||
					strings.Contains(messages, "GNOME Music") != music ||
					pair && strings.Contains(messages, "left elapsed") != music {
					t.Error("wrong playback prompt or report schema")
				}
				readings := Object{"verdict": "PASS", "reason": "1.000 to 2.000", "previous_ms": 1000, "current_ms": 2000}
				if music {
					readings = Object{"verdict": "PASS", "reason": "DeckLab Tone 42, Pause, 0:06 to 0:09", "previous_ms": 6000, "current_ms": 9000, "player": musicPlaying}
					switch mode {
					case "other-player":
						readings["player"] = "other"
					case "unclear":
						readings["player"] = "unclear"
					case "no-player":
						delete(readings, "player")
					case "fractional":
						readings["current_ms"] = 6100
					case "backwards":
						readings["current_ms"] = 5000
					case "from-zero":
						readings["previous_ms"] = 0
					}
				}
				if mode == "stalled" {
					readings["current_ms"] = readings["previous_ms"]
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
				case "mixed", "early-mixed":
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
				d.playback.run = NewID()
			case "other-turn":
				d.playback.turn = NewID()
			case "unconfirmed":
				d.InputUnconfirmed = true
			}
			if e != nil {
				t.Fatal(e)
			}
			if _, e = chats.db.Exec("UPDATE turns SET events=? WHERE id=?", jsonText(events), id); e != nil {
				t.Fatal(e)
			}
			turn.requests = 3 // The three stored model decisions used steps 0..2.
			if !early {
				turn.requests = turn.limit - 1
			}
			bridge := &caseBridge{turn: turn}
			if _, e = bridge.model(ctx, Object{"messages": []any{turn.messages[0], turn.messages[1]}}); e != nil {
				t.Fatal(e)
			}
			rejected := mode == "last-click" || mode == "last-capture" || mode == "no-report" || mode == "mixed" || mode == "early-mixed"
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
			ev, progress := d.PlaybackEvidence(kind)
			if (ev != nil) != pair || progress != (mode == "pair" || mode == "early-report" || mode == "from-zero") || turn.requests > 20 || n != 3 {
				t.Fatal("invalid playback evidence or budget", ev, turn.requests, n)
			}
			stored, e = chats.Turn(ctx, run, id)
			if e != nil {
				t.Fatal(e)
			}
			replay := ReplaySteps(objects(stored["events"]))
			last := replay[len(replay)-1]
			if last["tool"] != "call_model" || (obj(last[kind]) != nil) != pair || obj(last[kind])["reported"] != nil {
				t.Fatal("wrong archived comparison", last)
			}
			if pair {
				for _, key := range []string{"previous", "current"} {
					ref := obj(ev[key])
					at := number(ref["index"]) - 1
					if jsonText(ref) != jsonText(obj(last[kind])[key]) || at < 0 || at >= len(replay) || replay[at]["replay_frame"] != ref["replay_frame"] {
						t.Fatal("mismatched model and replay frames", ref)
					}
				}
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
			if stale, _ := d.PlaybackEvidence(kind); stale != nil {
				t.Fatal("stale boot")
			}
		})
	}
}
