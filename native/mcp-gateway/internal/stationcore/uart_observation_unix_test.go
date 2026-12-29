//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"strings"
	"testing"
)

func TestUARTWiringOnLiveFixture(t *testing.T) {
	f := apiStation(t, false)
	a := f.a
	warning := func() any {
		t.Helper()
		d := f.call(t, "devices", nil, 200)["devices"].([]any)[0].(object)
		h := child(d, "serial_health")
		if h["wiring_hint"] != nil && h["wiring_off"] != float64(a.stream.cursor()) {
			t.Fatal(h)
		}
		return h["wiring_hint"]
	}
	log := "Linux version 6.12\r\nuser@demo:~$ "
	f.v.feed(t, log)
	awaitBytes(t, a, log)
	send := func(data string) {
		t.Helper()
		f.call(t, "session-send", object{"serial": a.serial(), "sid": "serial", "client_id": "tab", "connection_id": a.id, "data": data}, 200)
		f.expect(t, data)
	}
	send("\r")
	send("uptime")
	if a.uart.action.Load() != nil {
		t.Fatal("a blank return or partial line is not a command")
	}
	send("\r")
	op := a.uart.action.Load()
	if op == nil || op.kind != "command" || a.wiringHint(op.at+9) != "no-response" || warning() != nil {
		t.Fatal(op)
	}
	a.uart.action.Store(&uartAction{kind: op.kind, at: epoch() - 10, rx: op.rx})
	if got := warning(); got != "no-response" {
		t.Fatal(got)
	}
	damage := strings.Repeat("\xff", 192)
	f.v.feed(t, damage)
	awaitBytes(t, a, log+damage)
	if got := warning(); got != "garbled" {
		t.Fatal(got)
	}
	f.v.feed(t, log)
	awaitBytes(t, a, log+damage+log)
	if got := warning(); got != nil {
		t.Fatal(got)
	}
	f.expect(t, "")
}
