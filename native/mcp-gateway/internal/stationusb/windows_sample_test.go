package stationusb

import (
	"encoding/binary"
	"testing"
	"unicode/utf16"

	"decklab/mcp-gateway/internal/stationuart"
)

func TestWindowsUCX(t *testing.T) {
	s := newUCXSample()
	le := binary.LittleEndian
	rundown := make([]byte, 39)
	le.PutUint64(rundown, 5)
	for _, v := range utf16.Encode([]rune("\\\\?\\PCI#DEMO#{test}\x00")) {
		rundown = le.AppendUint16(rundown, v)
	}
	s.add(3, 0, rundown)
	device := make([]byte, 56)
	le.PutUint64(device, 5)
	le.PutUint64(device[16:], 10)
	le.PutUint32(device[28:], 2)
	le.PutUint32(device[32:], 2)
	le.PutUint32(device[36:], 7)
	s.add(5, 0, device)
	d := make([]byte, 210)
	le.PutUint64(d, 5)
	le.PutUint64(d[8:], 10)
	le.PutUint32(d[76:], 100)
	s.add(21, 0, d)
	le.PutUint32(d[44:], 1)
	s.add(24, 0, d)
	le.PutUint32(d[44:], 0)
	le.PutUint16(d[40:], 2)
	le.PutUint32(d[74:], 1)
	le.PutUint32(d[186:], 40)
	le.PutUint32(d[198:], 50)
	le.PutUint32(d[202:], 1)
	s.add(31, 0, d)
	s.add(31, 0, d[:200])
	s.add(31, 2, d)
	in := stationuart.WindowsUSBInventory{Controllers: map[int]string{1: "PCI\\DEMO"}, Devices: []stationuart.WindowsUSBDevice{{Path: "1-2.7", Instance: "a"}}}
	item := func() node { return s.report(in, in, 2, 3)["devices"].(node)["1-2.7"].(node) }
	if row := item(); row["tx_bytes_per_second"] != int64(50) || row["rx_bytes_per_second"] != int64(20) {
		t.Fatal(row)
	}
	changed := in
	changed.Devices = []stationuart.WindowsUSBDevice{{Path: "1-2.7", Instance: "b"}}
	if len(s.report(in, changed, 1, 0)["devices"].(node)) != 0 {
		t.Fatal("changed enumeration retained")
	}
	changed.Controllers = map[int]string{1: "OTHER"}
	if s.report(in, changed, 1, 0)["dropped"] != uint64(1) {
		t.Fatal("controller changed")
	}
	s.add(15, 0, device)
	if item()["supported"] != false {
		t.Fatal("recycled handle")
	}
}
