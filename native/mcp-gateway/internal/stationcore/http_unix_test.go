//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTerminalFrameInput(t *testing.T) {
	f := apiStation(t, false)
	raw := "\x00\xff\xc3"
	encode := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	args := object{"serial": "BOARD-1", "client_id": "first", "connection_id": f.a.id, "sid": "serial", "data_b64": encode(raw)}
	f.call(t, "session-send", args, 200)
	f.expect(t, raw)
	args["data"] = "must not be written"
	f.call(t, "session-send", args, 400)
	delete(args, "data")
	for _, invalid := range []any{nil, true, "", "!", "AB==", "YQ==\n", encode(strings.Repeat("q", 32769))} {
		args["data_b64"] = invalid
		f.call(t, "session-send", args, 400)
	}
	f.expect(t, "")
	args["data_b64"] = encode(raw)
	args["connection_id"] = randomID()
	f.call(t, "session-send", args, 404)
	f.expect(t, "")
	args["connection_id"] = f.a.id
	pty := f.interactive()
	args["sid"] = f.openShell(t, f.openArgs("adb"))
	f.call(t, "session-send", args, 200)
	select {
	case got := <-pty.input:
		if got != raw {
			t.Fatal("binary frame changed")
		}
	case <-time.After(time.Second):
		t.Fatal("missing ADB input")
	}
}

func TestCoreSerialInputAndAudit(t *testing.T) {
	for _, shard := range []bool{false, true} {
		t.Run(fmt.Sprint("perBoard=", shard), func(t *testing.T) {
			f := apiStation(t, shard)
			if f.s.db.WriteAudit != shard {
				t.Fatal("wrong audit mode")
			}
			args := object{"serial": "BOARD-1", "client_id": "first", "connection_id": f.a.id, "scope": "serial"}
			owner := f.call(t, "input-claim", args, 200)["input_owner"].(object)
			args["client_id"] = "second"
			args["data"] = "ls\r"
			f.call(t, "session-send", args, 423)
			f.expect(t, "")
			args["client_id"] = "first"
			for _, data := range []string{"ec", "ho hi\r", " ignore-this\r", "SAMPLE_KEY=1\r", "api_key=example\r"} {
				args["data"] = data
				f.call(t, "send", args, 200)
				f.expect(t, data)
			}
			f.v.feed(t, "Password: ")
			awaitBytes(t, f.a, "Password: ")
			args["data"] = "synthetic-value\r"
			f.call(t, "send", args, 200)
			f.expect(t, args["data"].(string))
			commands := f.call(t, "commands?serial=BOARD-1", nil, 200)["commands"].([]any)
			if len(commands) != 2 || commands[1].(object)["command"] != "echo hi" {
				t.Fatal("input audit incorrect", len(commands))
			}
			args["id"] = owner["id"]
			f.call(t, "input-release", args, 200)
			args["connection_id"] = randomID()
			f.call(t, "send", args, 404)
			f.expect(t, "")
		})
	}
}

func TestDeviceResponseScope(t *testing.T) {
	for _, path := range []string{"task", "tasks", "port-history", "boot-compare", "flash-events", "board-test-cases", "flash-capabilities"} {
		r := request{owner: true, path: path, q: url.Values{"key": {"demo"}, "target_id": {"usb"}}}
		if r.deviceReplyKey() != "" {
			t.Errorf("GET %s echoed an unrelated filter", path)
		}
	}
	for _, path := range []string{"task-start", "image-download", "artifact-create", "flash-plan", "flash-selection", "flash-recovery"} {
		r := request{path: path, data: object{"key": "demo", "target_id": "usb"}}
		if r.deviceReplyKey() != "" {
			t.Errorf("%s labeled a standalone USB target", path)
		}
		delete(r.data, "target_id")
		if r.deviceReplyKey() != "demo" {
			t.Errorf("%s lost the board key", path)
		}
	}
	for _, path := range []string{"identify-batch", "control-slots", "task-cancel", "task-recovery", "usb-download-resolve", "desktop/reserved-close", "device-preferences"} {
		r := request{path: path, data: object{"key": "demo"}}
		if r.deviceReplyKey() != "" {
			t.Errorf("POST %s echoed an unrelated key", path)
		}
	}
}

func TestDeviceResponseKey(t *testing.T) {
	f := apiStation(t, false)
	key := f.a.key()
	q := "?key=" + url.QueryEscape(key) + "&serial=BOARD-1&connection_id=" + f.a.id
	check := func(path string, data object, status int, want string) {
		t.Helper()
		got, present := f.call(t, path, data, status)["key"]
		if present != (want != "") || present && got != want {
			t.Errorf("%s: got key %v, want %q", path, got, want)
		}
	}
	for _, path := range []string{"hardware", "flash-capabilities", "probe-settings", "sessions", "desktop/sessions", "board-usage-history"} {
		check(path+q, nil, 200, key)
	}
	check("hardware"+q+"0", nil, 404, key)
	check("hardware?serial=BOARD-1", nil, 200, "")
	check("session"+q+"&off=-1", nil, 400, key)
	check("devices"+q, nil, 200, "")
	check("board-test-cases"+q, nil, 200, "")
	// An explicit local disable keeps the test independent of any system catalogue.
	settings := []byte(`{"version":1,"environment":{"TEAM_CATALOGUE_URL":"","TEAM_CATALOGUE_TOKEN":""},"documents":{}}`)
	if err := os.WriteFile(f.s.settingsPath(), settings, 0600); err != nil {
		t.Fatal(err)
	}
	check("team-test-cases"+q+"&view=cases", nil, 200, "")
	check("hardware"+q, nil, 200, key)
	input := object{"key": key, "serial": "BOARD-1", "client_id": "first", "scope": "serial", "connection_id": f.a.id}
	check("input-claim", input, 200, key)
	input["client_id"] = "other"
	input["data"] = "test"
	check("session-send", input, 423, key)
	f.expect(t, "")
}

func TestCoreExecutionLease(t *testing.T) {
	f := apiStation(t, false)
	data := object{"scope": "board", "serial": "BOARD-1", "connection_id": f.a.id, "client_id": "first"}
	proof := f.call(t, "input-claim", data, 200)["execution_lease"].(object)
	devices := f.call(t, "devices", nil, 200)["devices"].([]any)
	if len(devices) != 1 || devices[0].(object)["input_owner"].(object)["client_id"] != "first" {
		t.Fatal("missing lease")
	}
	data["client_id"] = "second"
	data["data"] = "df\r"
	f.call(t, "send", data, 423)
	f.expect(t, "")
	data["client_id"] = "first"
	data["execution_lease"] = proof
	f.call(t, "input-renew", data, 200)
	f.call(t, "send", data, 200)
	f.expect(t, "df\r")
	f.call(t, "input-release", data, 200)
	f.call(t, "send", data, 423)
	f.expect(t, "")
}

func TestTerminalResumeAfterScrollbackRolls(t *testing.T) {
	f := apiStationWithHistory(t, false, 8192)
	read := func(mode string, offset int) object {
		t.Helper()
		return f.call(t, fmt.Sprintf("session?serial=BOARD-1&connection_id=%s&window=%s&off=%d&max_bytes=2048", f.a.id, mode, offset), nil, 200)
	}
	f.a.stream.append([]byte(strings.Repeat("x", 8192)))
	cursor := int(read("tail", 0)["off"].(float64))
	burst := strings.Repeat("串", 1666) + "OK" // 5000 bytes, including a character split at the page boundary.
	f.a.stream.append([]byte(burst))
	tail := read("tail", cursor)
	if tail["truncated_bytes"] != float64(2952) || tail["gap"] != false {
		t.Fatal("tail must report its own skip even when the requested offset is still in the window")
	}
	var received []byte
	for _, end := range []int{10240, 12288, 13192} {
		page := read("page", cursor)
		data, err := base64.StdEncoding.DecodeString(page["data_b64"].(string))
		if err != nil || page["start_off"] != float64(cursor) || page["off"] != float64(end) ||
			page["head_off"] != float64(13192) || page["gap"] != false || page["more"] != (end < 13192) {
			t.Fatalf("unexpected page at %d", cursor)
		}
		received = append(received, data...)
		cursor = end
	}
	if string(received) != burst || read("page", cursor)["off"] != float64(cursor) {
		t.Fatal("lost bytes or advanced while idle")
	}
	f.a.stream.append([]byte(strings.Repeat("x", 8193)))
	for _, off := range []int{0, cursor} {
		lost := read("page", off)
		if lost["start_off"] != float64(cursor+1) || lost["gap"] != (off != 0) || lost["truncated_bytes"] != float64(0) {
			t.Fatalf("wrong start after cache overflow at %d", off)
		}
	}
}

func TestCoreTerminalReadAndEvents(t *testing.T) {
	f := apiStation(t, false)
	f.v.feed(t, "one\r\ntwo")
	awaitBytes(t, f.a, "one\r\ntwo")
	arg := "?serial=BOARD-1&connection_id=" + f.a.id
	page := f.call(t, "session"+arg+"&window=page&max_bytes=3", nil, 200)
	if page["data"] != "one" || page["off"] != float64(3) || page["more"] != true {
		t.Fatal("incorrect page")
	}
	tail := f.call(t, "session"+arg+"&window=tail&max_bytes=3", nil, 200)
	if tail["data"] != "two" || tail["start_off"] != float64(5) {
		t.Fatal("incorrect tail")
	}
	for _, q := range []string{"&window=tail", "&window=other&max_bytes=2", "&off=-1", "&window=page&max_bytes=2&screen=1", "&wait_seconds=0"} {
		f.call(t, "session"+arg+q, nil, 400)
	}
	f.call(t, "session?serial=BOARD-1&window=tail&wait_seconds=1&max_bytes=3", nil, 400)
	req, _ := http.NewRequest("GET", f.server.URL+"/api/session-events"+arg+"&off=0", nil)
	req.Header.Set("Last-Event-ID", "5")
	resp, e := f.client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	input := bufio.NewScanner(resp.Body)
	read := func() object {
		t.Helper()
		for input.Scan() {
			if line := input.Text(); strings.HasPrefix(line, "data: ") {
				var m object
				if json.Unmarshal([]byte(line[6:]), &m) != nil {
					t.Fatal("invalid SSE")
				}
				return m
			}
		}
		t.Fatalf("missing event %v", input.Err())
		return nil
	}
	if first := read(); first["data_b64"] != "dHdv" || first["off"] != float64(8) {
		t.Fatal("SSE reconnect cursor")
	}
	f.s.degraded.Store(true)
	f.call(t, "send", object{"serial": "BOARD-1", "data": "x"}, 503)
	f.expect(t, "")
	f.v.feed(t, "aa")
	if degraded := read(); degraded["data_b64"] != "YWE=" || degraded["registry_degraded"] != true {
		t.Fatal("degraded stream")
	} else if _, exists := degraded["input_owner"]; exists {
		t.Fatal("false release")
	}
	f.s.degraded.Store(false)
	f.v.feed(t, "bb")
	if restored := read(); restored["data_b64"] != "YmI=" {
		t.Fatal("stream did not resume")
	} else if _, exists := restored["input_owner"]; !exists {
		t.Fatal("owner was not resent")
	}
	if e := os.Remove(filepath.Join(f.s.config.Directory, "demo")); e != nil {
		t.Fatal(e)
	}
	next := virtualPort(t, f.s.config.Directory, "demo")
	if e = f.s.Scan(t.Context()); e != nil {
		t.Fatal(e)
	}
	next.feed(t, "unrelated")
	for input.Scan() {
		if strings.HasPrefix(input.Text(), "data:") {
			t.Fatal("old stream survived replacement")
		}
	}
	if input.Err() != nil {
		t.Fatal(input.Err())
	}
	f.call(t, "session"+arg, nil, 404)
}

func TestCollectorIdentityHeaders(t *testing.T) {
	for _, key := range []string{"Actor", "Connection", "Grant-Generation", "Desktop-Origin", "Owner"} {
		for _, other := range []string{"X-DeckLab-", "X-Seriald-"} {
			r := httptest.NewRequest("GET", "/api/devices", nil)
			r.Header.Set("X-DeckLab-"+key, "1")
			r.Header.Add(other+key, "1")
			if _, err := parseRequest(r); err == nil {
				t.Fatalf("unexpected duplicate %s header", key)
			}
		}
		r := httptest.NewRequest("GET", "/api/devices", nil)
		r.Header.Set("X-Seriald-"+key, "1")
		if _, err := parseRequest(r); err == nil {
			t.Fatalf("unexpected legacy %s header", key)
		}
	}
}

func TestTerminalInputAuditRejection(t *testing.T) {
	for _, kind := range []string{"serial", "ssh", "adb"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, true)
			sid := "serial"
			var input <-chan string
			if kind != sid {
				f.ip()
				input = f.interactive().input
				sid = f.openShell(t, f.openArgs(kind))
			}
			expect := func(data string) {
				t.Helper()
				if input == nil {
					f.expect(t, data)
					return
				}
				select {
				case got := <-input:
					if got != data || data == "" {
						t.Fatalf("unexpected PTY input %q", got)
					}
				default:
					if data != "" {
						t.Fatal("no PTY input")
					}
				}
			}
			health := func(want any) {
				t.Helper()
				h := f.call(t, "health", nil, 200)
				if h["logging_ok"] != true || h["input_audit_issue"] != want {
					t.Fatalf("serial logging %v, input audit %v, want %v", h["logging_ok"], h["input_audit_issue"], want)
				}
			}
			dir := filepath.Join(f.s.config.Base, "terminal-input-audits")
			health(nil) // First use creates the private directory.
			args := object{"serial": "BOARD-1", "client_id": "first", "connection_id": f.a.id,
				"sid": sid, "data": "date\r", "request_id": "previous-send"}
			f.call(t, "session-send", args, 200)
			expect("date\r")
			if err := os.Chmod(dir, os.ModeSetgid|0770); err != nil {
				t.Fatal(err)
			}
			health("directory-permissions")
			// Losing the previous receipt must not make a retry look safe.
			if got := f.call(t, "session-send", args, 409); got["outcome"] != "unknown" {
				t.Fatal(got)
			}
			args["request_id"], args["data"] = "blocked-send", "whoami\r"
			got := f.call(t, "session-send", args, 503)
			if got["code"] != "input-audit-unavailable" || got["outcome"] != "not-issued" || got["written"] != nil {
				t.Fatal(got)
			}
			expect("")
			if err := os.Chmod(dir, os.ModeSetgid|0700); err != nil {
				t.Fatal(err)
			}
			health(nil)
			args["request_id"], args["data"] = "after-repair", "uptime\r"
			f.call(t, "session-send", args, 200)
			expect("uptime\r")
			expect("")
		})
	}
}

func TestTerminalInputLostReply(t *testing.T) {
	for _, kind := range []string{"serial", "ssh", "adb"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			sid := "serial"
			var input <-chan string
			if kind != sid {
				f.ip()
				input = f.interactive().input
				sid = f.openShell(t, f.openArgs(kind))
			}
			args := object{"serial": "BOARD-1", "client_id": "first", "connection_id": f.a.id, "sid": sid, "data": "A", "request_id": "same-browser-send"}
			f.call(t, "session-send", args, 200)
			// A dropped HTTP response can cause a transport retry. Never
			// report the retry as a successful write of the submitted bytes.
			checkRetry := func() {
				t.Helper()
				got := f.call(t, "session-send", args, 409)
				if got["outcome"] != "unknown" || got["written"] != nil {
					t.Fatalf("duplicate input receipt: %v", got)
				}
			}
			checkRetry()
			args["request_id"] = "different-send-1"
			f.call(t, "session-send", args, 200)
			args["request_id"], args["data"] = "same-browser-send", "\r"
			checkRetry()
			for _, invalid := range []any{"", nil, false, "x"} {
				args["request_id"] = invalid
				f.call(t, "session-send", args, 400)
			}
			if input == nil {
				f.expect(t, "AA")
				f.expect(t, "")
				return
			}
			for range 2 {
				select {
				case got := <-input:
					if got != "A" {
						t.Fatal("unexpected PTY input")
					}
				case <-time.After(time.Second):
					t.Fatal("missing PTY input")
				}
			}
			select {
			case <-input:
				t.Fatal("duplicate PTY input")
			default:
			}
		})
	}
}
