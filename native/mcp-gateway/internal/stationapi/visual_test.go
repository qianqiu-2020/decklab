package stationapi

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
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

func TestVisualNativeMCPOwnerDesktopCase(t *testing.T) {
	var posts, reads atomic.Int32
	hash, id := strings.Repeat("c", 64), strings.Repeat("a", 32)
	const app = "示例应用 2.0"
	args := Object{"device": serial, "connection_id": generation, "stage": "team-desktop", "revision": "first",
		"case_id": "TX-42", "run_id": id, "visual_sha256": hash, "preferred_app": app}
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		enc := json.NewEncoder(w)
		switch r.URL.Path {
		case "/api/devices":
			enc.Encode(Object{"devices": []Object{{"key": "demo", "alive": true, "connection_id": generation, "serial": serial}}})
		case visualRunPath:
			if r.Method == "POST" {
				posts.Add(1)
				var data Object
				if json.NewDecoder(r.Body).Decode(&data) != nil || data["stage"] != "team-desktop" ||
					data["case_id"] != "TX-42" || data["preferred_app"] != app || data["visual_sha256"] != hash || data["actor"] != "web" {
					t.Error("missing team case, version, target application or owner")
				}
				w.WriteHeader(503)
				return
			}
			receipt := Object{"run_id": id, "stage": "team-desktop", "revision": "first", "case_id": "TX-42", "camera_test_card": false,
				"visual_sha256": hash, "preferred_app": app, "board": Object{"key": "demo", "serial": serial, "connection_id": generation}}
			switch reads.Add(1) {
			case 2:
				receipt["preferred_app"] = "Other"
			case 3:
				receipt["visual_sha256"] = strings.Repeat("d", 64)
			}
			enc.Encode(receipt)
		default:
			t.Error("unexpected request")
			w.WriteHeader(404)
		}
	})
	s.actor = "decklab-mcp"
	if _, e := s.Visual(t.Context(), "start_visual_case_run", args); !errors.Is(e, errOwner) {
		t.Fatal("device grant unexpectedly accepted for local team execution")
	}
	s.actor = "web"
	for _, fields := range []Object{
		{"visual_sha256": nil}, {"visual_sha256": "bad"}, {"case_id": "42"}, {"case_id": "TX-0"},
		{"stage": "desktop"}, {"stage": "login", "visual_sha256": nil}, {"preferred_app": " "},
		{"stage": "desktop", "case_id": nil, "visual_sha256": nil},
	} {
		bad := maps.Clone(args)
		maps.Copy(bad, fields)
		if _, e := s.Visual(t.Context(), "start_visual_case_run", bad); e == nil {
			t.Fatal("invalid team selection accepted", fields)
		}
	}
	if posts.Load() != 0 || reads.Load() != 0 {
		t.Fatal("attempted to submit an invalid case")
	}
	if receipt, e := s.Visual(t.Context(), "start_visual_case_run", args); e != nil || receipt["visual_sha256"] != hash {
		t.Fatal("could not recover the matching owner receipt", e)
	}
	for i := 0; i < 2; i++ {
		_, e := s.Visual(t.Context(), "start_visual_case_run", args)
		var f *Failure
		if !errors.As(e, &f) || f.Detail["code"] != "visual-run-unconfirmed" {
			t.Fatal("accepted a different application or team definition")
		}
	}
	if posts.Load() != 3 || reads.Load() != 3 {
		t.Fatal("submission was retried")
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

func TestVisualNativeMCPVolumeFrames(t *testing.T) {
	const step = "TX-1-1"
	run := strings.Repeat("b", 32)
	var reads atomic.Int32
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || q.Get("run_id") != run {
			t.Error("wrong run")
		}
		if reads.Add(1) == 1 && r.URL.Path == "/api/visual-case-run" {
			json.NewEncoder(w).Encode(Object{"results": []Object{{"id": step,
				"input_observations": []Object{{"input_index": 1}, {"input_index": 2}, {"input_index": 8}, {"input_index": 9, "frame": Object{"id": "lower"}}},
				"volume_comparison":  Object{"initial_before_input": 3, "before_input": 4},
			}}})
			return
		}
		if r.URL.Path != "/api/visual-case-replay" || q.Get("case_id") != step || q.Get("recorded") != "1" || q.Get("before") != "4" || q.Has("frame_id") {
			t.Error("wrong saved observation")
		}
		json.NewEncoder(w).Encode(Object{"frame": Object{"id": "lower"}})
	})
	s.actor = "decklab-mcp"
	record, err := s.Visual(t.Context(), "get_visual_case_run", Object{"run_id": run})
	if err != nil {
		t.Fatal(err)
	}
	result := record["results"].([]any)[0].(Object)
	observation := result["input_observations"].([]any)[3].(Object)
	args := Object{"run_id": run, "case_id": result["id"], "recorded": true, "before_input": result["volume_comparison"].(Object)["before_input"]}
	image, err := s.Visual(t.Context(), "get_visual_case_replay", args)
	if err != nil || image["frame"].(Object)["id"] != observation["frame"].(Object)["id"] {
		t.Fatal("wrong frame", err)
	}
	args["before_input"] = observation["input_index"]
	if _, err := s.Visual(t.Context(), "get_visual_case_replay", args); err == nil || reads.Load() != 2 {
		t.Fatal("used an input number as a saved image slot")
	}
}

func TestVisualNativeMCPVideoFrames(t *testing.T) {
	testVisualPlaybackFrames(t, "video_comparison")
}

func TestVisualNativeMCPMusicFrames(t *testing.T) {
	testVisualPlaybackFrames(t, "music_comparison")
}

func testVisualPlaybackFrames(t *testing.T, kind string) {
	const step = "TX-1-1"
	run := strings.Repeat("a", 32)
	var reads atomic.Int32
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || q.Get("run_id") != run || q.Has("before") || q.Has("recorded") {
			t.Error("unexpected selector")
		}
		n := reads.Add(1)
		if n == 1 && r.URL.Path == "/api/visual-case-run" {
			json.NewEncoder(w).Encode(Object{"results": []Object{{"id": step, kind: Object{
				"previous": Object{"replay_frame": "frame-a"}, "current": Object{"replay_frame": "frame-b"},
			}}}})
			return
		}
		if r.URL.Path != "/api/visual-case-replay" || q.Get("case_id") != step || n > 3 || q.Get("frame_id") != []string{"frame-a", "frame-b"}[n-2] {
			t.Error("wrong case or frame")
		}
		json.NewEncoder(w).Encode(Object{"frame": Object{"id": q.Get("frame_id")}})
	})
	s.actor = "decklab-mcp"
	record, e := s.Visual(t.Context(), "get_visual_case_run", Object{"run_id": run})
	if e != nil {
		t.Fatal(e)
	}
	result := record["results"].([]any)[0].(Object)
	for _, k := range []string{"previous", "current"} {
		id := result[kind].(Object)[k].(Object)["replay_frame"]
		image, e := s.Visual(t.Context(), "get_visual_case_replay", Object{"run_id": run, "case_id": result["id"], "frame_id": id})
		if e != nil || image["frame"].(Object)["id"] != id {
			t.Fatal(e)
		}
	}
	if reads.Load() != 3 {
		t.Fatal("unexpected number of reads")
	}
}

func TestVisualNativeMCPSaveCase(t *testing.T) {
	var posts atomic.Int32
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		var body Object
		if r.Method != "POST" || r.URL.Path != visualDefinitionPath || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("unexpected request when saving a case")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if body["steps"] == "out of sync" && has(body, "step_pairs") {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(Object{"error": "conflicting text"})
			return
		}
		json.NewEncoder(w).Encode(body)
	})
	pairs := []any{Object{"command": "打开菜单", "expected": "菜单出现"}, Object{"command": "关闭菜单", "expected": "菜单消失"}}
	version := json.Number("3")
	cases := []Object{
		{"title": "Menu", "steps": "Open", "assertion": "Visible"},
		{"title": "Menu", "step_pairs": pairs, "desktop": "interact", "input_limits": Object{"click_desktop": json.Number("2")}},
		{"title": "Menu", "step_pairs": pairs, "case_id": "CASE-A", "version": version, "desktop": nil, "input_limits": nil},
		{"title": "Menu", "step_pairs": pairs, "steps": "1. 打开菜单\n2. 关闭菜单", "assertion": "1. 菜单出现\n2. 菜单消失"},
		{"title": "Menu", "steps": "Open", "assertion": "Visible", "case_id": "CASE-A", "version": version},
	}
	for i, args := range cases {
		want := maps.Clone(args)
		maps.DeleteFunc(want, func(_ string, v any) bool { return v == nil })
		want["actor"], want["action"] = "web", "save"
		got, err := s.Visual(t.Context(), "save_visual_case", args)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("case %d: unexpected save payload %#v, error %v", i, got, err)
		}
	}
	// Keep duplicate text intact so the catalogue can reject a conflicting edit.
	_, err := s.Visual(t.Context(), "save_visual_case", Object{"title": "Menu", "step_pairs": pairs, "steps": "out of sync"})
	var f *Failure
	if !errors.As(err, &f) || !f.Rejected || f.Detail["error"] != "conflicting text" || int(posts.Load()) != len(cases)+1 {
		t.Fatal("did not preserve the catalogue rejection in one request", err)
	}
}

func TestVisualNativeMCPSavePreflight(t *testing.T) {
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid or unauthorized save reached the server")
		w.WriteHeader(http.StatusForbidden)
	})
	pairs := []any{Object{"command": "Open", "expected": "Visible"}, Object{"command": "Close", "expected": "Gone"}}
	for i, args := range []Object{
		{"step_pairs": pairs},
		{"title": "Menu"},
		{"title": "Menu", "steps": "Open"},
		{"title": "Menu", "assertion": "Visible"},
		{"title": "Menu", "steps": "Open", "assertion": "Visible", "step_pairs": nil},
		{"title": "Menu", "steps": "Open", "assertion": "Visible", "step_pairs": []any{}},
		{"title": "Menu", "steps": nil, "step_pairs": pairs},
		{"title": "Menu", "assertion": "  ", "step_pairs": pairs},
		{"title": "Menu", "step_pairs": pairs, "case_id": "CASE-A"},
		{"title": "Menu", "step_pairs": pairs, "version": json.Number("1")},
		{"title": "Menu", "step_pairs": pairs, "case_id": " ", "version": json.Number("1")},
		{"title": "Menu", "step_pairs": pairs, "case_id": "CASE-A", "version": json.Number("0")},
		{"title": "Menu", "steps": "Open", "assertion": "Visible", "step_pair": pairs},
	} {
		if _, err := s.Visual(t.Context(), "save_visual_case", args); err == nil {
			t.Fatalf("accepted invalid case %d", i)
		}
	}
	s.actor = "decklab-mcp"
	if _, err := s.Visual(t.Context(), "save_visual_case", Object{"title": "Menu", "step_pairs": pairs}); !errors.Is(err, errOwner) {
		t.Fatal("non-owner can save structured cases", err)
	}
}

func TestInitialUserNativeSubmission(t *testing.T) {
	sActor := func(tc string) string {
		if tc == "maintenance" {
			return "decklab-mcp"
		}
		return "web"
	}
	const boot = "00000000-1111-2222-3333-444444444444"
	rid, rev := strings.Repeat("a", 32), strings.Repeat("b", 64)
	args := Object{"device": serial, "connection_id": generation, "run_id": rid, "revision": rev, "boot_id": boot, "login_account_revision": rev, "stage": "initial-user", "desktop_transport": "usb"}
	for _, tc := range []string{"lost", "reboot", "connection", "rejected", "lease", "extra", "without-usb", "maintenance", "ordinary", "missing-boot"} {
		t.Run(tc, func(t *testing.T) {
			var posts, gets atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				enc := json.NewEncoder(w)
				if r.URL.Path == "/api/devices" {
					enc.Encode(Object{"devices": []Object{{"key": "demo", "alive": true, "serial": serial, "connection_id": generation}}})
					return
				}
				if r.URL.Path != visualRunPath {
					t.Error("unexpected API", r.URL.Path)
					w.WriteHeader(400)
					return
				}
				if r.Method == "POST" {
					var d Object
					if json.NewDecoder(r.Body).Decode(&d) != nil || len(d) != 10 || d["key"] != "demo" || d["serial"] != serial || d["actor"] != sActor(tc) {
						t.Error("wrong initial request")
					}
					for k, v := range args {
						if k != "device" && d[k] != v {
							t.Error("missing field", k)
						}
					}
					posts.Add(1)
					if tc == "rejected" {
						w.WriteHeader(403)
						enc.Encode(Object{"error": "not allowed"})
						return
					}
					w.WriteHeader(503)
					return
				}
				gets.Add(1)
				if r.Method != "GET" || r.URL.Query().Get("run_id") != rid {
					t.Error("wrong recovery")
				}
				b := Object{"key": "demo", "serial": serial, "connection_id": generation}
				receipt := Object{"board": b, "run_id": rid, "revision": rev, "stage": "initial-user", "desktop_transport": "usb", "boot_id": boot, "state": "running"}
				if tc == "reboot" {
					receipt["boot_id"] = "00000000-1111-2222-3333-555555555555"
				}
				if tc == "connection" {
					b["connection_id"] = "changed"
				}
				enc.Encode(receipt)
			})
			s.actor = "web"
			input := maps.Clone(args)
			wantPosts, wantGets := int32(0), int32(0)
			switch tc {
			case "lost", "reboot", "connection":
				wantPosts, wantGets = 1, 1
			case "rejected":
				wantPosts = 1
			case "lease":
				input["execution_lease"] = Object{"id": "reserved", "generation": 1, "token": strings.Repeat("x", 32)}
			case "extra":
				input["case_id"] = "GUI-25"
			case "without-usb":
				delete(input, "desktop_transport")
			case "ordinary":
				s.actor = "decklab-mcp"
			case "maintenance":
				s.actor = sActor(tc)
				s.CaseMaintainer = true
				wantPosts, wantGets = 1, 1
			case "missing-boot":
				delete(input, "boot_id")
			}
			result, e := s.Visual(t.Context(), "start_visual_case_run", input)
			if (e == nil) != (tc == "lost" || tc == "maintenance") || e == nil && result["run_id"] != rid || posts.Load() != wantPosts || gets.Load() != wantGets {
				t.Fatalf("submission err=%v posts=%d reads=%d", e, posts.Load(), gets.Load())
			}
		})
	}
}

func TestInitialAccountLookupRequiresExplicitEcho(t *testing.T) {
	const boot = "01234567-89ab-cdef-0123-456789abcdef"
	id := strings.Repeat("a", 32)
	for _, tc := range []string{"reuse", "recover", "old", "wrong-run", "wrong-boot", "empty", "missing", "no-login", "both", "bad", "null", "ordinary"} {
		t.Run(tc, func(t *testing.T) {
			var gets atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				enc := json.NewEncoder(w)
				if r.URL.Path == "/api/devices" {
					enc.Encode(Object{"devices": []Object{{"key": "demo", "alive": true, "serial": serial, "connection_id": generation}}})
					return
				}
				if r.Method != "GET" || r.URL.Path != visualAccountPath {
					t.Error("unexpected account operation")
					w.WriteHeader(400)
					return
				}
				gets.Add(1)
				q := r.URL.Query()
				out := Object{"can_start_login": true}
				switch {
				case q.Get("initial_setup_boot_id") == boot && !q.Has("initial_user_run_id"):
					out["initial_setup_boot_id"], out["initial_setup_run_id"] = boot, id
				case q.Get("initial_user_run_id") == id && !q.Has("initial_setup_boot_id"):
					out["initial_user_boot_id"], out["initial_user_run_id"] = boot, id
				default:
					t.Error("missing selector")
				}
				switch tc {
				case "old":
					out = Object{"can_start_login": true}
				case "wrong-run":
					out["initial_user_run_id"] = strings.Repeat("c", 32)
				case "wrong-boot":
					out["initial_setup_boot_id"] = "00000000-1111-2222-3333-555555555555"
				case "empty":
					out["initial_setup_run_id"] = ""
				case "missing":
					delete(out, "initial_setup_run_id")
				case "no-login":
					out["can_start_login"] = false
				}
				enc.Encode(out)
			})
			s.actor = "decklab-mcp"
			s.CaseMaintainer = true
			args := Object{"device": serial, "connection_id": generation, "initial_user_run_id": id}
			expect := int32(1)
			switch tc {
			case "recover", "wrong-boot", "empty", "missing":
				delete(args, "initial_user_run_id")
				args["initial_setup_boot_id"] = boot
			case "both":
				args["initial_setup_boot_id"] = boot
				expect = 0
			case "ordinary":
				s.CaseMaintainer = false
				expect = 0
			case "bad":
				args["initial_user_run_id"] = ""
				expect = 0
			case "null":
				args["initial_user_run_id"] = nil
				expect = 0
			}
			_, e := s.Visual(t.Context(), "get_visual_login_account", args)
			if (e == nil) != (tc == "reuse" || tc == "recover" || tc == "empty") || gets.Load() != expect {
				t.Fatal("account selector", e, gets.Load())
			}
		})
	}
}
