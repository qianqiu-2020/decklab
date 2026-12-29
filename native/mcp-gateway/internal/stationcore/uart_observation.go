//go:build decklab_registry_slice

package stationcore

import (
	"sync/atomic"
	"unicode/utf8"
)

// One attachment only. The reader owns the sample under dispatch. The
// directory only needs the published flags and the last confirmed action.
// No extra reads, writes, probes, timers or retained command text.
type uartObservation struct {
	action atomic.Pointer[uartAction]
	noise  atomic.Bool
	text   atomic.Bool
	sample uartSample
}

type uartAction struct {
	kind string
	at   float64
	rx   int64
}

type uartSample struct {
	partial                   [utf8.UTFMax]byte
	n, symbols, bad, readable int
	previousBad               bool
}

func (u *uartObservation) resetSample() {
	u.sample = uartSample{}
	u.noise.Store(false)
}

// Count symbols, not read calls. One USB transfer can contain many lines,
// and even one UTF-8 character may span several reads.
func (u *uartObservation) observe(data []byte) {
	s := &u.sample
	for s.n > 0 {
		for !utf8.FullRune(s.partial[:s.n]) {
			if len(data) == 0 {
				return
			}
			s.partial[s.n] = data[0]
			s.n++
			data = data[1:]
		}
		r, size := utf8.DecodeRune(s.partial[:s.n])
		s.n = copy(s.partial[:], s.partial[size:s.n])
		u.symbol(r)
	}
	for len(data) > 0 {
		r, size := rune(data[0]), 1
		if r >= utf8.RuneSelf {
			if !utf8.FullRune(data) {
				s.n = copy(s.partial[:], data)
				return
			}
			r, size = utf8.DecodeRune(data)
		}
		u.symbol(r)
		data = data[size:]
	}
}

func (u *uartObservation) symbol(r rune) {
	s := &u.sample
	s.symbols++
	switch {
	// Allow common terminal controls (BEL through CR, XON/XOFF and ESC).
	case r == utf8.RuneError || r < 7 || r >= 14 && r < 27 && r != 17 && r != 19 || r == 127:
		s.bad++
		s.readable = 0
	case r >= ' ' && s.readable < 12:
		s.readable++
		if s.readable == 12 {
			u.text.Store(true)
			if u.noise.Load() {
				u.noise.Store(false)
				s.previousBad = false
				s.symbols, s.bad = 0, 0
			}
		}
	}
	// Ignore isolated damage. Require two consecutive 64-symbol windows
	// with at least a quarter invalid or unexpected control codes.
	if s.symbols == 64 {
		bad := s.bad >= 16
		u.noise.Store(bad && s.previousBad)
		s.previousBad = bad
		s.symbols, s.bad = 0, 0
	}
}

// A controller acknowledgement is evidence about a request, not proof of
// boot. Compare with RX from before the write: output can precede its receipt.
func (a *attachment) wiringHint(now float64) string {
	if a == nil || a.stopping.Load() || a.controllerReady() || a.conflict.Load() != nil ||
		a.operation.Load() != nil || a.transfer.Load() != nil || a.capturePaused() {
		return ""
	}
	rx := a.bytes.Load()
	if op := a.uart.action.Load(); op != nil && rx == op.rx {
		elapsed := now - op.at
		switch op.kind {
		case "power-off", "enter-download":
			return ""
		case "reset":
			if elapsed < 10 {
				return ""
			}
			if elapsed < 120 {
				return "reset-silent"
			}
		case "command":
			if elapsed >= 8 && elapsed < 120 && a.uart.text.Load() && !a.uart.noise.Load() {
				return "no-response"
			}
		}
	}
	if rx == 0 && a.started > 0 && now-a.started >= 10 {
		return "no-output"
	}
	if a.uart.noise.Load() {
		return "garbled"
	}
	if a.uart.text.Load() && a.noRXSince() > 0 {
		return "no-response"
	}
	return ""
}

// Link silence to the current terminal offset. Collector messages and restored
// scrollback also advance this cursor, but are not bytes received on the wire.
func (a *attachment) addWiringHint(row object) {
	if a == nil || a.stream == nil || row["flash_connected"] == true || row["probe_mode"] == "custom" {
		return
	}
	off := a.stream.cursor()
	if hint := a.wiringHint(epoch()); hint != "" {
		health := child(row, "serial_health")
		health["wiring_hint"] = hint
		health["wiring_off"] = off
	}
}
