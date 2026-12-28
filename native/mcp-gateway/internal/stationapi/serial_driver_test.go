package stationapi

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func serialDriverRequest() Object {
	return Object{"kind": "hardware-driver", "device": "DEMO", "connection_id": "first", "request_id": "measure-v-01", "wiring_revision": strings.Repeat("c", 64), "driver_action": "read-v"}
}

func TestSerialDriverRequiresReviewedCustomAction(t *testing.T) {
	api := InProcess(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("invalid operation reached station") })).Session("Bearer sample", "agent", "")
	a := Attachment{Key: "port", Serial: "DEMO", Connection: "first"}
	bad := func(a Attachment, args Object) {
		t.Helper()
		if _, e := api.Action(t.Context(), a, "start_task", args); e == nil {
			t.Fatal("accepted", args)
		}
	}
	for key, values := range map[string][]any{
		"kind":          {"hardware-reset", "identify"},
		"connection_id": {"", "later"}, "request_id": {"", "x"},
		"wiring_revision":     {"", strings.Repeat("Z", 64), strings.Repeat("d", 63), nil},
		"driver_action":       {"reset", "power-on", "power-off", "enter-download", "wake", "flash", "driver", "x/y", "Read", strings.Repeat("a", 49), nil},
		"driver_action_label": {"spoof"},
		"send_hex":            {"00"}, "slot": {0}, "command": {"test"}, "resolve_flash_target": {true},
	} {
		for _, value := range values {
			args := serialDriverRequest()
			args[key] = value
			bad(a, args)
		}
	}
	args := serialDriverRequest()
	delete(args, "driver_action")
	bad(a, args)
	a.Serial = ""
	bad(a, serialDriverRequest())
}

func TestSerialDriverSubmissionAndOriginalLookup(t *testing.T) {
	for _, mode := range []string{"queued", "lost", "wrong-action", "wrong-board", "unsupported"} {
		t.Run(mode, func(t *testing.T) {
			var posts, reads atomic.Int32
			args := serialDriverRequest()
			target := Object{"serial": "DEMO", "connection_id": "first"}
			control := Object{"provider": "serial-driver", "driver": "meter", "driver_action": "read-v", "acknowledged": true}
			task := Object{"id": "0123456789abcdef01234567", "request_id": args["request_id"], "kind": args["kind"], "state": "completed", "outcome": "acknowledged", "targets": []any{target}, "result": Object{"control": control}}
			switch mode {
			case "queued":
				task["state"], task["outcome"] = "queued", "not-issued"
				delete(task, "result")
			case "wrong-action":
				control["driver_action"] = "read-a"
			case "wrong-board":
				target["serial"] = "OTHER"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/hardware":
					if r.URL.Query().Get("connection_id") != "first" || r.URL.Query().Get("serial") != "DEMO" {
						t.Error("lost board selection")
					}
					json.NewEncoder(w).Encode(Object{"serial_drivers": []Object{{"id": "meter", "revision": args["wiring_revision"], "actions": []Object{{"id": "read-v", "unit": "V"}}}}})
					return
				case "/api/capabilities":
					caps := durable
					if mode != "unsupported" {
						caps = strings.Replace(durable, "adb-command", "hardware-driver", 1)
					}
					io.WriteString(w, caps)
					return
				case "/api/task-start":
					posts.Add(1)
					var data Object
					if json.NewDecoder(r.Body).Decode(&data) != nil || r.Method != http.MethodPost || data["key"] != "port" || data["serial"] != "DEMO" {
						t.Error("lost target")
					}
					for _, key := range []string{"request_id", "connection_id", "kind", "driver_action", "wiring_revision"} {
						if data[key] != args[key] {
							t.Errorf("lost %s", key)
						}
					}
					if mode != "queued" {
						c, _, e := w.(http.Hijacker).Hijack()
						if e != nil {
							t.Error(e)
							return
						}
						c.Close()
						return
					}
				case "/api/task":
					reads.Add(1)
					if r.URL.Query().Get("request_id") != args["request_id"] || r.Method != http.MethodGet {
						t.Error("not original lookup")
					}
				default:
					t.Error("unexpected", r.URL.Path)
				}
				json.NewEncoder(w).Encode(Object{"task": task})
			}))
			defer server.Close()
			s, err := Connect(server.URL, "sample", "agent", time.Second)
			if err != nil {
				t.Fatal(err)
			}
			a := Attachment{Key: "port", Serial: "DEMO", Connection: "first"}
			caps, err := s.Hardware(t.Context(), a, nil)
			if err != nil || len(list(caps, "serial_drivers")) != 1 || caps["connection_id"] != "first" {
				t.Fatal("missing driver capability", caps, err)
			}
			result, err := s.Action(t.Context(), a, "start_task", maps.Clone(args))
			wantPosts, wantReads := int32(1), int32(1)
			switch mode {
			case "unsupported":
				wantPosts, wantReads = 0, 0
				if err == nil {
					t.Error("unsupported station admitted")
				}
			case "queued", "lost":
				if mode == "queued" {
					wantReads = 0
				}
				if err != nil || obj(result, "task")["id"] != task["id"] {
					t.Fatal(result, err)
				}
			default:
				var f *Failure
				if !errors.As(err, &f) || f.Detail["code"] != "submission-unconfirmed" || f.Detail["request_id"] != args["request_id"] {
					t.Error("mismatched original was accepted", err)
				}
			}
			if posts.Load() != wantPosts || reads.Load() != wantReads {
				t.Fatal("unexpected dispatch or retry", posts.Load(), reads.Load())
			}
		})
	}
}

func TestSerialDriverMissingOrAmbiguousDownloadProvider(t *testing.T) {
	hardware := Object{"providers": Object{"enter-download": "serial-driver"}, "wiring": Object{"revision": strings.Repeat("e", 64)}}
	entry := Object{"revision": strings.Repeat("b", 64), "actions": []any{Object{"id": "enter-download"}}}
	for _, drivers := range [][]any{nil, {entry, entry}, {Object{"revision": "", "actions": entry["actions"]}}} {
		hardware["serial_drivers"] = drivers
		if revision, err := downloadRevision(hardware); err == nil || revision != "" {
			t.Fatal("unexpected fallback to unrelated controller", revision)
		}
	}
}

func TestSerialDriverFlashPlanTracksDownloadBinding(t *testing.T) {
	serial := "DEMO"
	revision := strings.Repeat("c", 64)
	api := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Query().Get("serial") != serial {
			t.Error("review must only read the selected board")
		}
		switch r.URL.Path {
		case "/api/hardware":
			json.NewEncoder(w).Encode(Object{
				"wiring": Object{"revision": strings.Repeat("e", 64)}, "controlled_download_supported": true,
				"providers":      Object{"enter-download": "serial-driver"},
				"serial_drivers": []Object{{"revision": revision, "actions": []Object{{"id": "enter-download"}}}},
			})
		case "/api/image-library":
			json.NewEncoder(w).Encode(Object{"artifacts": []Object{{
				"id": "image", "serial": serial, "state": "ready", "sha256": strings.Repeat("a", 64),
				"preparation_task": Object{"state": "completed"},
			}}})
		default:
			t.Error("unexpected review route", r.URL.Path)
		}
	})
	var review PlanReview
	row, err := api.reviewFlash(t.Context(), Attachment{Key: "port", Serial: serial, Connection: "link"},
		CaseStep{Artifact: "image"}, &review)
	if err != nil || review.wiring != revision || row["wiring_revision"] != revision {
		t.Fatal("wrong download wiring", row, err)
	}
}

func TestSerialDriverCompactMeasurement(t *testing.T) {
	control := Object{"provider": "serial-driver", "driver": "meter", "driver_action": "read-v", "slot": json.Number("0"), "unit": json.Number("2"), "acknowledged": true, "observation": "not-checked", "raw": "private"}
	control["driver_action_label"] = "测量电压"
	reading := Object{"value": "-01.200", "unit": "V", "raw": "private"}
	data := Object{"control": control, "control_result": "acknowledged", "action": "driver", "reading": reading}
	task := Object{"kind": "hardware-driver", "state": "completed", "outcome": "acknowledged", "result": data}
	for _, row := range []Object{taskListRow(task), taskStatus(task), taskView(Object{"task": task}, true)} {
		result := obj(row, "result")
		got := obj(result, "control")
		encoded, _ := json.Marshal(row)
		if got["driver_action"] != "read-v" || got["driver_action_label"] != "测量电压" || got["unit"] != json.Number("2") || got["slot"] != json.Number("0") ||
			obj(result, "reading")["value"] != "-01.200" || obj(result, "reading")["unit"] != "V" || strings.Contains(string(encoded), "private") {
			t.Fatal("lost bounded measurement", row)
		}
	}
	for _, label := range []any{nil, true, "", " line", "bad\nname", strings.Repeat("测", 65)} {
		control["driver_action_label"] = label
		if has(obj(obj(taskStatus(task), "result"), "control"), "driver_action_label") {
			t.Fatal("invalid label was exposed")
		}
	}
	delete(control, "driver_action_label")
	for _, value := range []string{"NaN", strings.Repeat("1", 49), "42 volts"} {
		reading["value"] = value
		if has(obj(taskStatus(task), "result"), "reading") {
			t.Fatal("invalid reading", value)
		}
	}
	reading["value"] = "0"
	control["acknowledged"] = false
	if has(obj(taskStatus(task), "result"), "reading") {
		t.Fatal("unacknowledged result")
	}
}
