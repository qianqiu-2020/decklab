//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSerialStatusPromptGeometry(t *testing.T) {
	var d serialDisplay
	var off int64
	feed := func(data string) { off += int64(len(data)); d.observe([]byte(data), off, 4096) }
	feed("debug # ")
	if d.ready() {
		t.Fatal("ordinary output is not a shell prompt")
	}
	feed("\r\nroot@demo:~# ")
	if !d.ready() || d.configured() {
		t.Fatal("initial prompt")
	}
	d.inputPending = true
	if d.ready() {
		t.Fatal("input in progress")
	}
	feed("pwd\n/root\nroot@demo:~# ")
	initial := off
	feed("\r\n\x1b[8;33;1")
	feed("20troot@demo:~# ")
	if !d.ready() || d.at(initial) != nil || d.cols != 120 || d.rows != 33 || d.configured() {
		t.Fatal("geometry marker split across reads")
	}
	d.attempted = true
	if !d.configured() {
		t.Fatal("verified geometry")
	}
	feed("\nU-Boot 2026.01\n")
	if d.ready() || d.configured() || d.cols != 0 || d.at(off) != nil {
		t.Fatal("boot reset")
	}
}
func TestSerialStatusInputStartup(t *testing.T) {
	f := demoTestStation(t)
	page := func() object { return f.call(t, "session?key=demo-k1&sid=serial&wait=0&screen=1", nil, 200) }
	args := object{"key": "demo-k1", "sid": "serial", "connection_id": f.a.id, "client_id": "browser", "automatic": true, "cols": 121, "rows": 33}
	for step := 0; step <= 2; step++ {
		m := page()
		state := child(m, "terminal_state")
		if state["serial_ready"] != true || state["serial_configured"] != (step == 2) {
			t.Fatal("shell state", step, state["serial_ready"], state["serial_configured"])
		}
		if step > 0 && child(m, "terminal_geometry")["cols"] != float64(121) {
			t.Fatal("missing remote geometry", m["terminal_geometry"])
		}
		if step == 2 && os.Getenv("DECKLAB_TEST_TERMINAL_WORKER") != "" && (state["managed"] != true || child(state, "geometry")["cols"] != float64(121)) {
			t.Fatal("terminal grid", state["geometry"])
		}
		args["observed_off"] = m["off"]
		result := f.call(t, "session-resize", args, 200)
		if step < 2 && result["pending"] != true || step == 2 && result["skipped"] != true {
			t.Fatal("setup stage", step, result)
		}
	}
	args["cols"], args["rows"] = 97, 29
	args["client_id"] = "viewer"
	if f.call(t, "session-resize", args, 200)["skipped"] != true {
		t.Fatal("observer resized the shared shell")
	}
	args["client_id"] = "browser"
	if f.call(t, "session-resize", args, 200)["pending"] != true {
		t.Fatal("same browser could not change its configured grid")
	}
	current := page()
	if child(current, "terminal_geometry")["cols"] != float64(97) || child(current, "terminal_state")["serial_configured"] != true {
		t.Fatal("follow-up resize lost its grid or restarted shell setup")
	}
	if f.call(t, "session-resize", args, 409)["code"] != "not-idle" {
		t.Fatal("stale cursor accepted")
	}
	f.call(t, "session-send", object{"key": "demo-k1", "client_id": "browser", "sid": "serial", "data": "uname -a"}, 200)
	until := time.Now().Add(2 * time.Second)
	for !strings.HasSuffix(string(f.a.stream.read(t.Context(), 0, "tail", 128, 0).Data), "uname -a") {
		if time.Now().After(until) {
			t.Fatal("no echo")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if child(page(), "terminal_state")["serial_ready"] != false {
		t.Fatal("partial command marked idle")
	}
	args["observed_off"] = f.a.stream.cursor()
	if f.call(t, "session-resize", args, 409)["code"] != "not-idle" {
		t.Fatal("typed command overwritten")
	}
}
func TestSerialStatusOperationAndProbe(t *testing.T) {
	f := apiStation(t, false)
	args := object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": "browser"}
	holder := f.call(t, "input-claim", args, 200)["input_owner"].(object)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := f.a.begin(ctx, cancel, "identify", "web", time.Minute)
	status := f.call(t, "operation?serial="+f.a.serial(), nil, 200)
	done()
	if child(status, "operation")["kind"] != "identify" || child(status, "input_owner")["id"] != holder["id"] {
		t.Fatal(status)
	}
	args["client_id"] = "other"
	f.call(t, "probe", args, 423)
	f.expect(t, "")
	args["client_id"], args["data"] = "browser", "arbitrary"
	f.call(t, "probe", args, 200)
	f.expect(t, "\r")
	if f.a.probes.Load() != 1 {
		t.Fatal("manual probes")
	}
	args["connection_id"] = randomID()
	f.call(t, "probe", args, 404)
	f.expect(t, "")
}

func TestSerialStatusPTYBurst(t *testing.T) {
	f := apiStation(t, false)
	var data strings.Builder
	for i := range 2048 {
		data.WriteString(strconv.Itoa(i))
		data.WriteString(": 0123456789abcdef\r\n")
	}
	f.v.feed(t, data.String())
	awaitBytes(t, f.a, data.String())
}
