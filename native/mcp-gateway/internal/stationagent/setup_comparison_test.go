//go:build decklab_registry_slice

package stationagent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSetupComparison(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		actions    []string
		want       int
	}{
		{"menu", SetupMenu, []string{"click", "Escape"}, 2},
		{"language", SetupLanguage, []string{"click", "English", "click"}, 3},
		{"clear-first", SetupLanguage, []string{"click", "click", "English", "click"}, 4},
		{"no-room", SetupMenu, []string{"click", "Escape"}, 0},
		{"lost", SetupMenu, []string{"click", "Escape"}, 0},
		{"changed", SetupMenu, []string{"click", "Escape"}, 0},
		{"stale", SetupMenu, []string{"click", "Escape"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			owner := &DesktopTurn{Serial: "board", SessionID: "sid", initialSetup: true, reserved: true, Connection: Object{"boot_id": "boot"}}
			d := &DesktopTurn{Mode: "interact", SessionID: owner.SessionID, Serial: owner.Serial, IncludeScreenshot: true}
			if e := d.BindSetupComparison(owner, tc.kind); e != nil {
				t.Fatal(e)
			}
			frames, writes := 0, 0
			d.Request = func(ctx context.Context, path string, req Object, post bool) (Object, error) {
				switch path {
				case "/api/desktop/frame":
					frames++
					s := Object{"id": "sid", "serial": "board", "login_stage": "initial", "boot_id": "boot"}
					id := fmt.Sprint("frame-", frames)
					if tc.name == "changed" && frames == 3 {
						s["boot_id"] = "new"
					}
					if tc.name == "stale" && frames == 3 {
						id = "frame-2"
					}
					return Object{"session": s, "frame": Object{"id": id, "width": 64, "height": 64}, "png_base64": fmt.Sprint("image-", frames)}, nil
				case "/api/desktop/input":
					writes++
					outcome := "acknowledged"
					if tc.name == "lost" && writes == 2 {
						outcome = "unknown"
					}
					return Object{"task": Object{"id": NewID(), "state": "completed", "outcome": outcome, "request_id": req["request_id"]}}, nil
				default:
					t.Fatalf("unexpected %s", path)
					return nil, nil
				}
			}
			for i, op := range tc.actions {
				d.captureAfter = time.Time{}
				if _, e := d.Capture(ctx); e != nil {
					t.Fatal(e)
				}
				args := Object{"frame_id": d.frame["id"], "x": 1, "y": 1}
				tool := "click_desktop"
				switch op {
				case "English":
					tool = "type_desktop_text"
					for _, invalid := range []string{"english", "English ", NewID()} {
						args["text"] = invalid
						if _, e := d.Input(ctx, tool, args); e == nil || writes != i {
							t.Fatal("sent wrong text")
						}
					}
					args["text"] = op
				case "Escape":
					tool = "press_desktop_key"
					args["keys"] = []string{"Ctrl", "Escape"}
					if _, e := d.Input(ctx, tool, args); e == nil || writes != i {
						t.Fatal("sent wrong chord")
					}
					args["keys"] = []string{"Esc"}
				}
				if tc.name == "no-room" && i == 1 {
					d.retained = 6 << 20
				}
				if _, e := d.Input(ctx, tool, args); e != nil {
					t.Fatal(e)
				}
			}
			if writes != len(tc.actions) {
				t.Fatal("wrong input count")
			}
			d.captureAfter = time.Time{}
			_, e := d.Capture(ctx)
			if tc.name == "changed" || tc.name == "stale" {
				if e == nil || d.Screenshot != nil || d.SetupEvidence() != nil {
					t.Fatal("accepted stale frame")
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			if _, e := d.Input(ctx, "click_desktop", Object{"frame_id": d.frame["id"], "x": 2, "y": 3}); e == nil || writes != len(tc.actions) {
				t.Fatal("replayed inputs")
			}
			if d.SetupEvidence() != nil {
				t.Fatal("reported evidence before model request")
			}
			m := simulatedModel(t, func(w http.ResponseWriter, body Object) {
				raw := jsonText(body["messages"])
				expected := 1
				if tc.want != 0 {
					expected++
				}
				if strings.Count(raw, "data:image/png;base64,") != expected || body["max_tokens"] != float64(1200) ||
					strings.Contains(raw, "frame-1") || strings.Contains(raw, "image-1") ||
					!strings.Contains(raw, fmt.Sprint("image-", frames)) ||
					tc.want != 0 && !strings.Contains(raw, fmt.Sprint("image-", tc.want)) {
					t.Error("wrong comparison or budget")
				}
				json.NewEncoder(w).Encode(Object{"choices": []Object{{"message": Object{"content": ""}}}})
			})
			turn, err := m.Start(ctx, TurnOptions{Desktop: d, Assertion: "verified"})
			if err != nil {
				t.Fatal(err)
			}
			defer turn.Close()
			turn.frame, turn.image = str(d.frame["id"]), str(d.Screenshot["png_base64"])
			for _, report := range []bool{false, true} {
				if _, _, _, err := turn.request(ctx, turn.messages, report); err != nil {
					t.Fatal(err)
				}
				ev := d.SetupEvidence()
				if tc.want == 0 && ev != nil || tc.want != 0 && (ev["before_input"] != tc.want || ev["current_frame_id"] != turn.frame) {
					t.Fatal("wrong evidence", ev)
				}
			}
		})
	}
}

func TestSetupRequiresFreshVerifiedTurn(t *testing.T) {
	for _, bad := range []string{"login", "wrong-session", "wrong-serial", "no-lease", "previous-step", "other"} {
		parent := &DesktopTurn{Serial: "board", SessionID: "sid", initialSetup: true, reserved: true}
		d := &DesktopTurn{Mode: "interact", Serial: "board", SessionID: "sid", IncludeScreenshot: true}
		kind := SetupLanguage
		switch bad {
		case "login":
			parent.initialSetup = false
		case "wrong-session":
			d.SessionID = "other"
		case "wrong-serial":
			parent.Serial = "other"
		case "no-lease":
			parent.reserved = false
		case "previous-step":
			d.IntermediateScreenshots = []Object{{"png_base64": "older"}}
		case "other":
			kind = bad
		}
		if d.BindSetupComparison(parent, kind) == nil || d.setup != nil {
			t.Fatal(bad)
		}
	}
}
