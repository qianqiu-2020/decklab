package stationadb

import (
	"decklab/mcp-gateway/internal/stationusb"
	"testing"
)

func testUSBTraffic(t *testing.T, id string) (Device, *USBTraffic) {
	t.Helper()
	d := Device{Port: "1-2.3", Serial: "BOARD-1", Transport: id, BootID: testBoot, Generation: stationusb.Instance{Node: 9, Address: 1}}
	w := StartUSBTraffic(map[string]stationusb.Instance{d.Port: d.Generation})
	if w == nil {
		t.Fatal("sample already active")
	}
	t.Cleanup(w.Close)
	return d, w
}

func TestUSBTrafficLifetime(t *testing.T) {
	d, w := testUSBTraffic(t, "7")
	if StartUSBTraffic(nil) != nil {
		t.Fatal("overlapping samples")
	}
	endpoint := usbEndpoint{d.Port, d.Generation}
	stale := endpoint
	stale.generation.Node++
	if _, _, ok := w.Bytes(d.Port, stale.generation); ok {
		t.Fatal("stale counter available")
	}
	stale.count(3, 2)
	usbEndpoint{"1-2", d.Generation}.count(4, 3)
	endpoint.count(5, 4)
	w.Close()
	endpoint.count(6, 5)
	_, newer := testUSBTraffic(t, "8")
	w.Close()
	endpoint.count(7, 6)
	if tx, rx, ok := w.Bytes(d.Port, d.Generation); !ok || tx != 5 || rx != 4 {
		t.Fatal("first sample", tx, rx, ok)
	}
	if tx, rx, ok := newer.Bytes(d.Port, d.Generation); !ok || tx != 7 || rx != 6 {
		t.Fatal("second sample", tx, rx, ok)
	}
}
