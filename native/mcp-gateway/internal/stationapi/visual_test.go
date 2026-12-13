package stationapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestVisualNativeMCPSubmission(t *testing.T) {
	var posts, reads atomic.Int32
	id := strings.Repeat("a", 32)
	proof := Object{"id": "reserved", "generation": json.Number("2"), "token": strings.Repeat("x", 32)}
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		enc := json.NewEncoder(w)
		switch r.URL.Path {
		case "/api/devices":
			enc.Encode(Object{"devices": []Object{{"key": "demo", "alive": true, "connection_id": generation, "serial": serial}}})
		case visualRunPath:
			if r.Method == "POST" {
				posts.Add(1)
				var data Object
				if json.NewDecoder(r.Body).Decode(&data) != nil || obj(data, "execution_lease")["token"] != proof["token"] || data["actor"] != "decklab-mcp" || data["serial"] != serial || data["connection_id"] != generation {
					t.Error("missing lease or attachment")
				}
				w.WriteHeader(503)
				return
			}
			if r.URL.Query().Get("run_id") != id {
				t.Error("retried with another run")
			}
			selected := "GUI"
			if reads.Add(1) > 1 {
				selected = "OTHER"
			}
			enc.Encode(Object{"run_id": id, "stage": "desktop", "revision": "first", "case_id": selected, "camera_test_card": false, "board": Object{"key": "demo", "serial": serial, "connection_id": generation}, "external_lease": Object{"id": "reserved", "generation": 2}})
		default:
			t.Error("unexpected request")
			w.WriteHeader(404)
		}
	})
	s.actor = "decklab-mcp"
	args := Object{"device": serial, "connection_id": generation, "stage": "desktop", "revision": "first", "case_id": "GUI", "run_id": id, "execution_lease": proof}
	result, e := s.Visual(t.Context(), "start_visual_case_run", args)
	if e != nil || result["run_id"] != id || posts.Load() != 1 || reads.Load() != 1 {
		t.Fatal("did not recover original run", e)
	}
	_, e = s.Visual(t.Context(), "start_visual_case_run", args)
	var f *Failure
	if !errors.As(e, &f) || f.Detail["code"] != "visual-run-unconfirmed" || posts.Load() != 2 || reads.Load() != 2 {
		t.Fatal("accepted mismatched execution receipt")
	}
}

func TestVisualNativeMCPScope(t *testing.T) {
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/visual-case-replay" || r.URL.Query().Get("before") != "3" || r.URL.Query().Get("recorded") != "1" || r.URL.Query().Has("frame_id") {
			t.Error("unsafe query")
		}
		json.NewEncoder(w).Encode(Object{"frame": Object{"id": "original"}})
	})
	s.actor = "decklab-mcp"
	for _, name := range []string{"save_visual_case", "draft_visual_case", "save_visual_login_account", "remove_visual_login_account", "set_visual_login_access"} {
		if _, e := s.Visual(t.Context(), name, Object{}); !errors.Is(e, errOwner) {
			t.Fatal("owner-only tool exposed", name)
		}
	}
	args := Object{"before_input": json.Number("3"), "recorded": true}
	if _, e := s.Visual(t.Context(), "get_visual_case_replay", args); e != nil {
		t.Fatal(e)
	}
	args["frame_id"] = "conflict"
	if _, e := s.Visual(t.Context(), "get_visual_case_replay", args); e == nil {
		t.Fatal("accepted ambiguous image selector")
	}
}
