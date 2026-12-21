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
	"time"
)

func sliderPNG(x int) string {
	pic := image.NewRGBA(image.Rect(0, 0, 1280, 800))
	draw.Draw(pic, image.Rect(520, 318, x+1, 322), image.NewUniform(color.RGBA{53, 132, 228, 255}), image.Point{}, draw.Src)
	var b bytes.Buffer
	_ = png.Encode(&b, pic)
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func TestVolumeComparison(t *testing.T) {
	original, lower, short := sliderPNG(1002), sliderPNG(747), sliderPNG(999)
	for _, mode := range []string{"exact", "short", "stale", "other-boot", "other-session", "unconfirmed", "over-cap", "missing", "same", "wrong-action", "wrong-frame", "wrong-end", "wrong-row", "no-login"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			parent := &DesktopTurn{Serial: "board", SessionID: "sid", reserved: mode != "no-login", Connection: Object{"boot_id": "boot", "provider": "rdp"}}
			d := &DesktopTurn{Serial: "board", SessionID: "sid", Mode: "interact", IncludeScreenshot: true}
			err := d.BindVolumeComparison(parent, "boot")
			if mode == "no-login" {
				if err == nil {
					t.Fatal("missing login")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			images := []string{"unrelated", original, lower, original}
			if mode == "short" {
				images[3] = short
			}
			if mode == "same" {
				images[2] = original
			}
			n, writes := 0, 0
			d.Request = func(ctx context.Context, path string, p Object, post bool) (Object, error) {
				if path == "/api/desktop/frame" {
					n++
					session := Object{"id": "sid", "serial": "board", "boot_id": "boot", "provider": "rdp"}
					frame := Object{"width": 1280, "height": 800, "id": fmt.Sprint("screen-", n)}
					if n == 4 {
						switch mode {
						case "stale":
							frame["id"] = "screen-3"
						case "other-boot":
							session["boot_id"] = "other"
						case "other-session":
							session["id"] = "other"
						}
					}
					return Object{"session": session, "frame": frame, "png_base64": images[n-1]}, nil
				}
				if path != "/api/desktop/input" {
					t.Fatal(path)
				}
				writes++
				outcome := "acknowledged"
				if writes == 3 && mode == "unconfirmed" {
					outcome = "unknown"
				}
				return Object{"task": Object{"id": NewID(), "request_id": p["request_id"], "state": "completed", "outcome": outcome}}, nil
			}
			for i, tool := range []string{"click_desktop", "drag_desktop", "drag_desktop"} {
				d.captureAfter = time.Time{}
				if _, e := d.Capture(ctx); e != nil {
					t.Fatal(e)
				}
				if mode == "over-cap" && i == 2 {
					d.retained = 6 << 20
				}
				a := Object{"frame_id": d.frame["id"], "x": []int{10, 1010, 755}[i], "y": 320, "end_x": []int{0, 755, 1010}[i], "end_y": 320}
				r, e := d.Input(ctx, tool, a)
				if e != nil {
					t.Fatal(e)
				}
				r["ok"], r["tool"] = r["outcome"] == "acknowledged", tool
				d.Events = append(d.Events, r)
			}
			d.captureAfter = time.Time{}
			_, e := d.Capture(ctx)
			if mode == "stale" || mode == "other-boot" || mode == "other-session" {
				if e == nil || d.VolumeEvidence() != nil {
					t.Fatal("stale identity accepted")
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			if mode == "wrong-frame" {
				d.Events[2]["frame_id"] = "screen-1"
			}
			if mode == "wrong-end" {
				obj(d.Events[1]["input"])["end_x"] = 1020
			}
			if mode == "wrong-row" {
				obj(d.Events[1]["input"])["end_y"] = 440
			}
			if mode == "wrong-action" {
				obj(d.Events[2]["input"])["action"] = "click"
			}
			if mode == "missing" {
				d.IntermediateScreenshots = d.IntermediateScreenshots[:2]
			}
			if d.VolumeEvidence() != nil {
				t.Fatal("evidence before being shown")
			}
			if _, e = d.Input(ctx, "drag_desktop", Object{"frame_id": d.frame["id"], "x": 1010, "end_x": 755, "y": 320, "end_y": 320}); e == nil || writes != 3 {
				t.Fatal("extra drag")
			}
			show := mode == "exact" || mode == "short"
			m := simulatedModel(t, func(w http.ResponseWriter, body Object) {
				raw := jsonText(body["messages"])
				images := 1
				if show {
					images = 3
				}
				if strings.Count(raw, "data:image/png;base64,") != images || strings.Contains(raw, "unrelated") ||
					strings.Contains(raw, lower) != show || strings.Contains(raw, "screen-3") || strings.Contains(raw, "screen-2") {
					t.Error("wrong frames shared with model")
				}
				json.NewEncoder(w).Encode(Object{"choices": []Object{{"message": Object{"content": ""}}}})
			})
			turn, e := m.Start(ctx, TurnOptions{Desktop: d, Assertion: "test"})
			if e != nil {
				t.Fatal(e)
			}
			defer turn.Close()
			turn.frame, turn.image = str(d.frame["id"]), str(d.Screenshot["png_base64"])
			for _, report := range []bool{false, true} {
				if _, _, _, err := turn.request(ctx, turn.messages, report); err != nil {
					t.Fatal(err)
				}
				ev := d.VolumeEvidence()
				if show != (ev != nil) || show && (ev["before_input"] != 3 || ev["initial_before_input"] != 2 || ev["frame_id"] != "screen-3" || ev["initial_frame_id"] != "screen-2" || ev["current_frame_id"] != "screen-4" || ev["restored"] != (mode == "exact") || ev["initial_x"] != 1002 || ev["lower_x"] != 747 || mode == "short" && ev["current_x"] != 999) {
					t.Fatal("wrong evidence", ev)
				}
			}
		})
	}
}
