package stationapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationlog"
)

func TestLogListRetainsSelectedCapture(t *testing.T) {
	const prior = "0123456789abcdef01234567"
	a := Attachment{Key: "fixture", Connection: "current"}
	for _, modern := range []bool{false, true} {
		var calls atomic.Int32
		client := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			q := r.URL.Query()
			if r.Method != "GET" || r.URL.Path != "/api/logs" || q.Get("key") != a.Key ||
				q.Get("connection_id") != a.Connection || q.Get("archive_connection") != prior {
				t.Error(r.URL)
			}
			boots := []Object{{"id": "boot-1"}}
			files := []Object{{"name": "first.log"}, {"name": "other.log"}}
			for i := range 8 {
				files = append(files, Object{"name": fmt.Sprintf("file-%d.log", i)})
			}
			files = append(files, Object{"name": "older.log", "alias": "fixture", "size": 42})
			connections := []Object{{"id": "current"}, {"id": prior}}
			data := Object{"archive_connection": prior, "boots": boots, "files": files, "connections": connections}
			if modern && q.Get("view") == "page" {
				if q.Get("offset") != "1" || q.Get("limit") != "1" {
					t.Error(q)
				}
				stationlog.ListingPage(data, boots, files, connections, 1, 1)
			}
			json.NewEncoder(w).Encode(data)
		})
		for _, args := range []Object{{"offset": json.Number("-1")}, {"limit": json.Number("51")}, {"limit": false}} {
			if _, err := client.Logs(t.Context(), a, args); err == nil {
				t.Fatal("accepted invalid log cursor")
			}
		}
		page, err := client.Logs(t.Context(), a, Object{"archive_connection": prior, "offset": json.Number("1"), "limit": json.Number("1")})
		if err != nil || page["more"] != true || fmt.Sprint(page["next_offset"]) != "2" || page["archive_connection"] != prior ||
			len(list(page, "boots")) != 0 || len(list(page, "files")) != 1 || list(page, "files")[0].(Object)["name"] != "other.log" ||
			len(list(page, "connections")) != 1 || list(page, "connections")[0].(Object)["id"] != prior {
			t.Fatal(page, err)
		}
		file, err := client.LogDownload(t.Context(), a, Object{"archive_connection": prior, "file": "older.log"})
		if err != nil || file["file"] != "older.log" || !strings.Contains(str(file, "download_path"), "archive_connection="+prior) || calls.Load() != 2 {
			t.Fatal(file, err, calls.Load())
		}
	}
}

func TestLogListRejectsStalledCursorOrUnboundedPage(t *testing.T) {
	for _, data := range []Object{
		{"view": "page", "offset": 0, "more": true, "next_offset": 0},
		{"view": "page", "offset": 1, "more": false},
		{"view": "page", "offset": 0, "more": false, "files": []Object{{}, {}}},
	} {
		client := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(data)
		})
		if _, err := client.Logs(t.Context(), Attachment{Key: "board"}, Object{"limit": json.Number("1")}); err == nil {
			t.Fatal("accepted invalid archive page", data)
		}
	}
}

func TestBootTailLegacyAndWindow(t *testing.T) {
	const archive = "0123456789abcdef01234567"
	const raw = "a启动成功"
	for _, modern := range []bool{false, true} {
		var calls atomic.Int32
		client := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			q := r.URL.Query()
			if r.URL.Path != "/api/boot-log" || q.Get("key") != "fixture" || q.Get("archive_connection") != archive ||
				q.Get("id") != "original" || q.Get("view") != "bytes" || q.Get("tail") != "1" || q.Get("off") != "1" || q.Get("limit") != "8" {
				t.Errorf("invalid archived read: %s", r.URL)
			}
			page := stationlog.Body([]byte(raw), 0, int64(len(raw)))
			if modern {
				page = stationlog.Body([]byte(raw[len(raw)-8:]), int64(len(raw)-8), int64(len(raw)))
				page["view"], page["current"] = "bytes", false
			}
			page["id"] = "original"
			json.NewEncoder(w).Encode(page)
		})
		page, err := client.Boot(t.Context(), Attachment{Key: "fixture"}, Object{
			"archive_connection": archive, "boot_id": "original", "tail": true, "offset": json.Number("1"), "limit": json.Number("8"),
		})
		if err != nil || calls.Load() != 1 || page["data"] != "成功" || page["off"] != int64(len(raw)) ||
			page["start_off"] != int64(7) || page["truncated_bytes"] != int64(6) || page["more"] != false ||
			has(page, "data_b64") || has(page, "current") != modern {
			t.Fatal(modern, page, err)
		}
	}
}

func TestBootWindowRejectsWrongReceipt(t *testing.T) {
	invalid := Object{"id": "other", "off": 1, "size": 1, "data_b64": "", "more": true, "view": "unexpected"}
	for key, bad := range invalid {
		client := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
			page := stationlog.Body([]byte("ok"), 0, 2)
			page["id"], page["view"] = "original", "bytes"
			page[key] = bad
			json.NewEncoder(w).Encode(page)
		})
		if _, err := client.Boot(t.Context(), Attachment{Key: "board"}, Object{"boot_id": "original"}); err == nil {
			t.Errorf("invalid %s accepted", key)
		}
	}
}

func TestOlderWindowBinaryOffsetsAndPublicFields(t *testing.T) {
	const start = 9007199254741001
	input := []byte("中ab文")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("key") != "fixture" || q.Get("serial") != "card" {
			t.Error("unscoped read")
		}
		if r.URL.Path == "/api/input-owner" {
			if q.Has("connection_id") {
				t.Error("board owner tied to a serial connection")
			}
			io.WriteString(w, `{"input_owner":{"id":"only","token":"private","generation":3},"execution_lease":"private"}`)
			return
		}
		if r.URL.Path != "/api/session" || q.Get("connection_id") != "observed" || q.Get("include_owner") != "1" || q.Get("wait") != "0" || q.Get("max_bytes") != "2" {
			t.Error(q)
		}
		fmt.Fprintf(w, `{"key":"fixture","sid":"serial","data_b64":"%s","off":%d}`, base64.StdEncoding.EncodeToString(input), start+len(input))
	}))
	defer srv.Close()
	api, err := Local(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := api.Session("Bearer sample", "web", "")
	a := Attachment{Key: "fixture", Serial: "card", Connection: "observed"}
	var raw []byte
	for i := range 4 {
		args := Object{"mode": "page", "offset": json.Number(fmt.Sprint(start + 2*i)), "limit": json.Number("2")}
		r, err := client.Terminal(t.Context(), a, args)
		if err != nil || r["gap"] != false || r["more"] != (i < 3) || r["start_off"] != int64(start+2*i) || r["off"] != int64(start+2*i+2) {
			t.Fatal(err, r)
		}
		if i == 0 && r["data"] != "�" {
			t.Errorf("split UTF-8: %q", r["data"])
		}
		chunk, err := base64.StdEncoding.DecodeString(str(r, "data_b64"))
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, chunk...)
	}
	if string(raw) != string(input) {
		t.Fatal("different raw bytes")
	}
	r, err := client.Terminal(t.Context(), a, Object{"offset": json.Number("1"), "limit": json.Number("2")})
	if err != nil || r["gap"] != true || has(r, "data_b64") || r["truncated_bytes"] != int64(len(input)-2) {
		t.Fatal(r, err)
	}
	owner, err := client.InputOwner(t.Context(), a, nil)
	b, _ := json.Marshal(owner)
	if err != nil || strings.Contains(string(b), "private") || obj(owner, "input_owner")["id"] != "only" {
		t.Fatal(err)
	}
}

func TestArchiveCursorStaysInOriginalFile(t *testing.T) {
	for _, raw := range []string{`{"off":0,"file":"other"}`, `{"seek":0,"after":0}`, `{"tail":true}`, `{"off":-1,"file":"sample"}`, `{"after":9007199254740992}`, `{"file":"sample","off":0,"before":false}`} {
		cursor, _ := Decode([]byte(raw))
		if err := previewCursor(Object{"file": "sample"}, cursor); err == nil {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{`{"seek":0}`, `{"after":9007199254740991}`, `{"off":0,"file":"sample","before":"1"}`, `{"tail":1}`} {
		cursor, _ := Decode([]byte(raw))
		if err := previewCursor(Object{"file": "sample"}, cursor); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSerialWaitWarningInCurrentDeviceStatus(t *testing.T) {
	health := Object{"status": "ok", "last_success": 1}
	row := Object{"key": "a", "connection_id": "one", "alive": true, "serial_health": health}
	a := Attachment{Key: "a", Connection: "one", Row: row}
	for _, silent := range []bool{false, true, false} {
		if silent {
			health["no_rx_since"] = 3
		} else {
			delete(health, "no_rx_since")
		}
		status, err := a.ObservationStatus(Object{"include_status": true, "connection_id": "one"})
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range []Object{compactDevice(row), status} {
			view := obj(entry, "serial_health")
			if entry["alive"] != true || has(entry, "serial_health") != silent || silent && (len(view) != 1 || view["no_rx_since"] != 3) {
				t.Fatal("bad compact capture status", entry)
			}
		}
	}
}

func TestWiringObservationDoesNotExposeTerminalCursor(t *testing.T) {
	for _, kind := range []string{"no-output", "reset-silent", "no-response", "garbled", "unknown", ""} {
		health := Object{"status": "ok", "last_success": 1, "wiring_hint": kind, "wiring_off": 5200}
		row := Object{"key": "a", "connection_id": "one", "alive": true, "serial_health": health}
		a := Attachment{Key: "a", Connection: "one", Row: row}
		status, err := a.ObservationStatus(Object{"include_status": true, "connection_id": "one"})
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range []Object{compactDevice(row), status} {
			view := obj(entry, "serial_health")
			want := kind != "" && kind != "unknown"
			if has(entry, "serial_health") != want || want && (len(view) != 1 || view["wiring_hint"] != kind) {
				t.Fatal("invalid advisory field", entry)
			}
		}
		row["alive"] = false
		if has(compactDevice(row), "serial_health") {
			t.Fatal("stale wiring hint for offline port")
		}
	}
}

func TestOptionalDeviceStatusUsesTheSelectedConnection(t *testing.T) {
	row := Object{"key": "b", "serial": "selected", "alive": true, "connection_id": "one", "recent_output": "omit"}
	a, err := Select(Object{"devices": []any{row}, "registry_degraded": true}, "b")
	if err != nil {
		t.Fatal(err)
	}
	args := Object{"include_status": true, "connection_id": "one"}
	s, err := a.ObservationStatus(args)
	if err != nil || s["registry_degraded"] != true || has(s, "recent_output") || has(s, "input_owner") {
		t.Fatalf("missing ownership must remain unknown: %v %v", s, err)
	}
	row["input_owner"] = nil
	s, err = a.ObservationStatus(args)
	if err != nil || !has(s, "input_owner") || s["input_owner"] != nil {
		t.Fatalf("explicit idle receipt lost: %v %v", s, err)
	}
	row["input_owner"] = Object{"generation": 4, "scope": "board", "private": "not public"}
	s, err = a.ObservationStatus(args)
	if err != nil || obj(s, "input_owner")["generation"] != 4 || has(obj(s, "input_owner"), "private") {
		t.Fatal("invalid public owner")
	}
	row["input_owner"] = "invalid"
	if _, err := a.ObservationStatus(args); err == nil {
		t.Fatal("malformed owner accepted")
	}
	delete(row, "input_owner")
	if _, err := (Attachment{}).ObservationStatus(args); err == nil {
		t.Fatal("status accepted without a device")
	}
	args["connection_id"] = "replaced"
	if _, err := a.ObservationStatus(args); err == nil {
		t.Fatal("mismatched connection accepted")
	}
	args["include_status"] = false
	if out, err := a.ObservationStatus(args); err != nil || out != nil {
		t.Fatal("old task filters should not select a live connection")
	}
}

func TestSerialConflictProjection(t *testing.T) {
	for _, kind := range []string{"busy", "reader", "access_denied", "lock"} {
		row := Object{"alive": kind == "reader" || kind == "lock", "serial_conflict": Object{"kind": kind, "process": "local", "pid": 123}}
		a := Attachment{Key: "a", Connection: "one", Row: row}
		status, err := a.ObservationStatus(Object{"include_status": true, "connection_id": "one"})
		if err != nil {
			t.Fatal(err)
		}
		for _, projected := range []Object{compactDevice(row), status} {
			if c := obj(projected, "serial_conflict"); len(c) != 1 || c["kind"] != kind {
				t.Fatal(projected)
			}
		}
	}
}
