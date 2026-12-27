package stationadb

import (
	"sync/atomic"

	"decklab/mcp-gateway/internal/stationusb"
)

// Count completed stdin/stdout/stderr payloads only while an owner requests
// a sample. Do not retain data, identities or long-lived per-device counters.
type USBTraffic struct {
	counters map[usbEndpoint]*usbCounts
}

type usbCounts struct{ sent, received atomic.Uint64 }
type usbEndpoint struct {
	port       string
	generation stationusb.Instance
}

var activeTraffic atomic.Pointer[USBTraffic]

func StartUSBTraffic(ports map[string]stationusb.Instance) *USBTraffic {
	window := &USBTraffic{counters: make(map[usbEndpoint]*usbCounts, len(ports))}
	for path, gen := range ports {
		if gen.Known() && stationusb.ValidPath(path) {
			window.counters[usbEndpoint{path, gen}] = new(usbCounts)
		}
	}
	if !activeTraffic.CompareAndSwap(nil, window) {
		return nil
	}
	return window
}

func (w *USBTraffic) Close() { activeTraffic.CompareAndSwap(w, nil) }

func (w *USBTraffic) Bytes(port string, generation stationusb.Instance) (sent, received uint64, ok bool) {
	if c := w.counters[usbEndpoint{port, generation}]; c != nil {
		return c.sent.Load(), c.received.Load(), true
	}
	return 0, 0, false
}

func (e usbEndpoint) count(sent, received int) {
	if w := activeTraffic.Load(); w != nil {
		if c := w.counters[e]; c != nil {
			if sent > 0 {
				c.sent.Add(uint64(sent))
			}
			if received > 0 {
				c.received.Add(uint64(received))
			}
		}
	}
}
