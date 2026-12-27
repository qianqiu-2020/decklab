//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationuart"
	"golang.org/x/sys/unix"
)

func TestSerialWaitWarningIsConnectionScoped(t *testing.T) {
	a := &attachment{}
	a.roundTrip.finish("ok")
	a.bytes.Store(11)
	if a.serialHealth()["no_rx_since"] != nil {
		t.Fatal("idle capture was treated as a timeout")
	}
	a.commandTimeout(serialCommandWindow{sentAt: 21, start: 11})
	a.health.Store(time.Now().UnixNano())
	a.roundTrip.finish("waiting")
	if a.serialHealth()["no_rx_since"] != float64(21) {
		t.Fatal("host activity cleared silence")
	}
	replacement := &attachment{}
	replacement.bytes.Store(11)
	if replacement.serialHealth()["no_rx_since"] != nil {
		t.Fatal("new connection inherited warning")
	}
	a.stopping.Store(true)
	if a.serialHealth()["no_rx_since"] != nil {
		t.Fatal("closed capture still marked silent")
	}
}

func TestSerialStatusCheckOnVerifiedPrompt(t *testing.T) {
	f := apiStation(t, false)
	a := f.a
	if a.roundTrip.claim(time.Now()) || a.serialHealth()["status"] != "pending" {
		t.Fatal("unexpected startup probe")
	}
	v := view{a, a.board}
	a.newline = "\r"
	f.v.feed(t, "message # ")
	awaitBytes(t, a, "message # ")
	f.s.checkSerialHealth(v)
	if a.serialHealth()["status"] != "waiting" {
		t.Fatal("probe attempted on ordinary output")
	}
	f.expect(t, "")
	f.v.feed(t, "\r\nroot@demo:~# ")
	awaitBytes(t, a, "message # \r\nroot@demo:~# ")
	args := object{"serial": a.serial(), "connection_id": a.id, "client_id": "viewer"}
	holder := f.call(t, "input-claim", args, 200)["input_owner"].(object)
	f.s.checkSerialHealth(v)
	f.expect(t, "")
	args["id"] = holder["id"]
	f.call(t, "input-release", args, 200)
	if !a.roundTrip.claim(time.Now().Add(2*time.Minute)) || a.roundTrip.claim(time.Now().Add(time.Hour)) {
		t.Fatal("overlapping probes")
	}
	finished := make(chan struct{})
	go func() { defer close(finished); f.s.checkSerialHealth(v) }()
	until := time.Now().Add(2 * time.Second)
	var raw string
	for !strings.HasSuffix(raw, "}\r") {
		var data [4096]byte
		n, e := unix.Read(f.v.fd, data[:])
		if n > 0 {
			raw += string(data[:n])
		}
		if e != nil && e != unix.EAGAIN || time.Now().After(until) {
			t.Fatal("no shell no-op", e, a.serialHealth())
		}
		time.Sleep(time.Millisecond)
	}
	match := regexp.MustCompile(`'__SD_B_' '([a-f0-9]{24})__'; :`).FindStringSubmatch(raw)
	if match == nil {
		t.Fatal("non-framed probe")
	}
	nonce := match[1]
	if op := child(f.call(t, "operation?serial="+v.serial(), nil, 200), "operation"); op["kind"] != "health-check" || op["actor"] != "decklab/health" {
		t.Fatal(op)
	}
	f.v.feed(t, "\r\n__SD_B_wrong__\r\n__SD_E_wrong__\r\n")
	select {
	case <-finished:
		t.Fatal("unmatched response accepted")
	case <-time.After(25 * time.Millisecond):
	}
	f.v.feed(t, "\r\n__SD_B_"+nonce+"__\r\n\r\n__SD_E_"+nonce+"__\r\nroot@demo:~# ")
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("probe still running")
	}
	result := a.serialHealth()
	if result["status"] != "ok" || result["last_success"].(float64) < result["last_attempt"].(float64) || result["last_attempt"].(float64) == 0 || result["running"] != false || a.roundTrip.claim(time.Now().Add(59*time.Minute)) {
		t.Fatal(result)
	}
	a.roundTrip.finish("error")
	a.roundTrip.finish("waiting")
	if a.serialHealth()["status"] != "error" {
		t.Fatal("waiting cleared previous failure")
	}
}
func TestSerialStatusOpeningBackoff(t *testing.T) {
	s := newTestStation(t, Options{Base: t.TempDir(), Directory: t.TempDir()})
	port := stationuart.Port{Key: "absent", Device: filepath.Join(s.config.Directory, "absent")}
	var id string
	for i, delay := range []time.Duration{5, 10, 20, 40, 60, 60} {
		now := time.Now()
		if e := s.attach(t.Context(), port, nil, observedCallout{}, portArrival{}); e == nil {
			t.Fatal("opened absent device")
		}
		a := s.failed[port.Key]
		if a == nil || a.failCount != i+1 || a.retryAt.Before(now.Add(delay*time.Second)) || a.retryAt.After(time.Now().Add(delay*time.Second)) {
			t.Fatal("incorrect retry", i)
		}
		if i > 0 && a.id != id {
			t.Fatal("new pseudo-connection during backoff")
		}
		id = a.id
	}
	rows := s.inventory(t.Context(), true, false)["devices"].([]object)
	if len(rows) != 1 || rows[0]["alive"] != false || rows[0]["state"] != "pending" || rows[0]["fail_count"] != 6 || rows[0]["by_path"] != port.Key {
		t.Fatal("missing pending endpoint")
	}
	if _, e := s.selectView("", "", id); e == nil {
		t.Fatal("failed opener accepted for input")
	}
	if e := s.Scan(t.Context()); e != nil || len(s.failed) != 0 {
		t.Fatal("disappeared device retained")
	}
}

func TestSerialStatusHealthTimeoutArchived(t *testing.T) {
	f := apiStation(t, false)
	a := f.a
	a.newline = "\r"
	f.v.feed(t, "root@demo:~# ")
	awaitBytes(t, a, "root@demo:~# ")
	f.s.checkSerialHealth(view{a, a.board})
	status := a.serialHealth()
	if status["status"] != "error" || status["reason"] != healthTimeout || status["last_success"] != float64(0) {
		t.Fatal(status)
	}
	line, err := os.ReadFile(filepath.Join(f.s.config.Base, "logs", a.log.directory, a.log.snapshot().File))
	if err != nil || !strings.Contains(string(line), healthTimeout) || strings.Contains(string(line), "__SD_") {
		t.Fatal("timeout not archived separately from hidden exchange", err)
	}
	if a.bytes.Load() != int64(len("root@demo:~# ")) {
		t.Fatal("local notice inflated UART bytes")
	}
}
