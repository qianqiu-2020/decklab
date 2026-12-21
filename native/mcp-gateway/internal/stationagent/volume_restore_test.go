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
	"testing"
	"time"
)

func TestVolumeRestoreReceipt(t *testing.T) {
	// A light circular handle over a neutral unfilled track.
	handle := func(x int) string {
		img := image.NewRGBA(image.Rect(0, 0, 400, 60))
		fill := func(area image.Rectangle, c color.Color) {
			draw.Draw(img, area, image.NewUniform(c), image.Point{}, draw.Src)
		}
		fill(img.Bounds(), color.Gray{220})
		fill(image.Rect(40, 28, 362, 32), color.Gray{176})
		fill(image.Rect(40, 28, x, 32), color.RGBA{40, 90, 220, 255})
		for i := -10; i < 10; i++ {
			for j := -10; j < 10; j++ {
				if (2*i+1)*(2*i+1)+(2*j+1)*(2*j+1) <= 400 {
					img.Set(x+i, 30+j, color.Gray{255})
				}
			}
		}
		var buf bytes.Buffer
		_ = png.Encode(&buf, img)
		return base64.StdEncoding.EncodeToString(buf.Bytes())
	}
	first, lower := handle(360), handle(100)
	for _, mode := range []string{"exact", "short", "lost-reply", "unknown", "not-full", "stale", "no-proof", "cap", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			parent := &DesktopTurn{reserved: true, Serial: "board", SessionID: "sid", Connection: Object{"provider": "rdp", "boot_id": "boot"}}
			d := &DesktopTurn{Mode: "interact", Serial: "board", SessionID: "sid", IncludeScreenshot: true}
			if err := d.BindVolumeComparison(parent, "boot"); err != nil {
				t.Fatal(err)
			}
			images := []string{first, lower, first}
			if mode == "short" {
				images[2] = handle(354)
			}
			if mode == "not-full" {
				images[0] = handle(359)
			}
			reads, writes, lookups := 0, 0, 0
			var task Object
			adjusted := mode == "exact" || mode == "short" || mode == "lost-reply" || mode == "unknown"
			d.Request = func(_ context.Context, path string, q Object, post bool) (Object, error) {
				switch path {
				case "/api/desktop/frame":
					reads++
					return Object{"frame": Object{"id": fmt.Sprint("f", reads), "width": 400, "height": 60}, "session": Object{"id": "sid", "serial": "board", "provider": "rdp", "boot_id": "boot"}, "png_base64": images[reads-1]}, nil
				case "/api/desktop/input":
					writes++
					wantX, wantEnd := 358, 102
					if writes == 2 {
						wantX, wantEnd = 102, 358
						if adjusted {
							wantX, wantEnd = 100, 368
						}
					}
					if writes > 2 || q["x"] != wantX || q["end_x"] != wantEnd || q["frame_id"] != fmt.Sprint("f", writes) {
						t.Fatal("incorrect input", writes, q)
					}
					task = Object{"id": NewID(), "request_id": q["request_id"], "kind": "desktop-input", "state": "completed", "outcome": "acknowledged"}
					if writes == 2 && (mode == "lost-reply" || mode == "unknown") {
						return nil, fail(502, "reply lost")
					}
				case "/api/task":
					lookups++
					if post || lookups != 1 || q["request_id"] != task["request_id"] {
						t.Fatal("new request after lost reply")
					}
					if mode == "unknown" {
						return nil, fail(404, "unknown")
					}
				default:
					t.Fatal(path)
				}
				return Object{"task": task}, nil
			}
			m := simulatedModel(t, func(w http.ResponseWriter, b Object) {
				_ = json.NewEncoder(w).Encode(Object{"choices": []Object{{"message": Object{"content": ""}}}})
			})
			chats, run, id := testChat(t, "visual")
			turn, e := m.Start(ctx, TurnOptions{Desktop: d, Assertion: "exact", Chats: chats, TurnID: id})
			if e != nil {
				t.Fatal(e)
			}
			defer turn.Close()
			for i := 0; i < 2; i++ {
				d.captureAfter = time.Time{}
				if _, e = turn.invoke(ctx, "capture_desktop", Object{}); e != nil {
					t.Fatal(e)
				}
				if i == 1 {
					switch mode {
					case "stale":
						turn.events[1]["frame_id"] = "bad"
					case "no-proof":
						turn.events[1]["outcome"] = "unknown"
					case "cap":
						d.retained = 6 << 20
					case "cancel":
						cancel()
					}
				}
				args := Object{"x": []int{358, 102}[i], "y": 30, "end_x": []int{102, 358}[i], "end_y": 30, "frame_id": d.frame["id"]}
				reply, e := turn.record(ctx, "drag_desktop", args, "restore")
				if mode == "cancel" && i == 1 {
					if writes != 1 || reply["outcome"] != "not-issued" {
						t.Fatal("cancelled return drag dispatched")
					}
					return
				}
				if e != nil || (reply["requested_input"] != nil) != (adjusted && i == 1) {
					t.Fatal("wrong receipt", e, reply)
				}
			}
			if writes != 2 || (lookups == 1) != (mode == "lost-reply" || mode == "unknown") || d.InputUnconfirmed != (mode == "unknown") {
				t.Fatal("unsafe recovery", writes, lookups)
			}
			saved, e := chats.Turn(ctx, run, id)
			if e != nil {
				t.Fatal(e)
			}
			drag := ReplaySteps(objects(saved["events"]))[3]
			if adjusted && (number(obj(drag["requested_input"])["x"]) != 102 || number(obj(drag["input"])["end_x"]) != 368 || drag["request_id"] != task["request_id"]) {
				t.Fatal("missing actual replay", drag)
			}
			d.captureAfter = time.Time{}
			if _, e = turn.invoke(ctx, "capture_desktop", Object{}); e != nil {
				t.Fatal(e)
			}
			if _, _, _, e = turn.request(ctx, turn.messages, true); e != nil {
				t.Fatal(e)
			}
			ev := d.VolumeEvidence()
			if adjusted && mode != "unknown" {
				if ev["restored"] != (mode != "short") || obj(ev["restore_drag"])["request_id"] != task["request_id"] {
					t.Fatal("wrong evidence", ev)
				}
			} else if ev["restored"] == true || ev["restore_drag"] != nil {
				t.Fatal("false restore", ev)
			}
			if _, err := d.Input(ctx, "drag_desktop", Object{"frame_id": "f3", "x": 102, "y": 30, "end_x": 358, "end_y": 30}); err == nil {
				t.Fatal("third drag")
			}
		})
	}
}
