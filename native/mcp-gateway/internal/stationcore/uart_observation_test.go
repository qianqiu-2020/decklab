//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationuart"
)

func TestUARTSilenceEvidence(t *testing.T) {
	a := &attachment{started: 1, stream: newWindow(4096)}
	check := func(now float64, want string) {
		t.Helper()
		if got := a.wiringHint(now); got != want {
			t.Fatalf("at %.1f: got %q, want %q", now, got, want)
		}
	}
	// History and collector notes do not prove that the current UART received data.
	a.stream.append([]byte("earlier log"))
	check(10.9, "")
	check(11, "no-output")
	row := object{"serial_health": a.serialHealth()}
	a.addWiringHint(row)
	h := child(row, "serial_health")
	if h["wiring_off"] != a.stream.cursor() || h["wiring_hint"] != "no-output" || h["status"] != "pending" {
		t.Fatal(h)
	}
	a.uart.action.Store(&uartAction{kind: "reset", at: 15})
	check(24.9, "")
	check(25, "reset-silent")
	check(135, "no-output")
	for _, kind := range []string{"power-off", "enter-download"} {
		a.uart.action.Store(&uartAction{kind: kind, at: 15})
		check(26, "")
	}
	// Data can arrive before the hardware acknowledgement or command receipt.
	a.bytes.Add(1)
	a.uart.action.Store(&uartAction{kind: "reset", at: 16})
	check(26, "")
	a.uart.action.Store(&uartAction{kind: "command", at: 16, rx: 1})
	check(26, "")
	a.uart.observe([]byte("Booting Linux...\r\n"))
	check(23.9, "")
	check(24, "no-response")
	check(136, "")
	a.commandTimeout(serialCommandWindow{sentAt: 120, start: 1})
	check(137, "no-response")
	a.bytes.Add(1)
	check(137, "")
	if a.noRXSince() != 0 {
		t.Fatal("stale timeout")
	}
}

func TestUARTNoiseRequiresPersistentDamage(t *testing.T) {
	a := &attachment{started: 1}
	a.bytes.Store(1)
	for _, input := range []string{strings.Repeat("\x1b[32m启动正常🚀\t\a\b\r\n\x1b[0m\x11\x13", 32), strings.Repeat("Hello world", 20)} {
		for _, b := range []byte(input) {
			a.uart.observe([]byte{b})
			if hint := a.wiringHint(200); hint != "" {
				t.Fatal("split UTF-8 or controls", hint)
			}
		}
		if !a.uart.text.Load() {
			t.Fatal("no text observed")
		}
	}
	for _, sample := range [][]byte{bytes.Repeat([]byte{0xff}, 64), bytes.Repeat([]byte{0}, 64), bytes.Repeat([]byte{0xf0, 0x90, 'X', 'Y'}, 16)} {
		a.uart.resetSample()
		a.uart.observe(sample)
		if got := a.wiringHint(200); got != "" {
			t.Fatal("one window", got)
		}
		a.uart.observe(bytes.Repeat([]byte("x"), 64))
		a.uart.observe(sample)
		if got := a.wiringHint(200); got != "" {
			t.Fatal("nonconsecutive damage", got)
		}
		for _, b := range sample {
			a.uart.observe([]byte{b})
		}
		if got := a.wiringHint(200); got != "garbled" {
			t.Fatal("did not detect sustained noise", got)
		}
		a.uart.observe([]byte("Linux version 6.12"))
		if got := a.wiringHint(200); got != "" {
			t.Fatal("clean output did not clear noise", got)
		}
	}
}

func TestUARTSuppressUnrelatedActivity(t *testing.T) {
	a := &attachment{started: 1, stream: newWindow(4096)}
	suppressed := func() {
		t.Helper()
		if got := a.wiringHint(100); got != "" {
			t.Fatal(got)
		}
	}
	a.conflict.Store(&stationuart.Conflict{})
	suppressed()
	a.conflict.Store(nil)
	a.pause.request = &serialHandoff{}
	suppressed()
	a.pause.request = nil
	a.operation.Store(&operation{})
	suppressed()
	a.operation.Store(nil)
	a.transfer.Store(&directTransfer{})
	suppressed()
	a.transfer.Store(nil)
	for _, row := range []object{{"flash_connected": true}, {"probe_mode": "custom"}} {
		row["serial_health"] = a.serialHealth()
		a.addWiringHint(row)
		if child(row, "serial_health")["wiring_hint"] != nil {
			t.Fatal(row)
		}
	}
	a.controller = &controllerProbe{}
	a.controller.seen.Store(true)
	suppressed()
	a.controller = nil
	a.stopping.Store(true)
	suppressed()
}
