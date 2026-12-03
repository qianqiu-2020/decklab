package stationuart

import (
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

func windowsUSBTestExtended(supported, flags uint32) []byte {
	data := make([]byte, 16)
	binary.LittleEndian.PutUint32(data[0:4], 1)
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(data)))
	binary.LittleEndian.PutUint32(data[8:12], supported)
	binary.LittleEndian.PutUint32(data[12:16], flags)
	return data
}

func TestDecodeWindowsUSBConnection(t *testing.T) {
	data := make([]byte, 35)
	binary.LittleEndian.PutUint32(data[0:4], 1)
	data[4], data[5], data[8], data[20], data[24] = 18, 1, 0x11, 4, 1
	binary.LittleEndian.PutUint16(data[12:14], 0x361c)
	binary.LittleEndian.PutUint16(data[14:16], 0x0001)
	binary.LittleEndian.PutUint16(data[16:18], 0x0130)
	binary.LittleEndian.PutUint16(data[25:27], 17)
	binary.LittleEndian.PutUint32(data[31:35], 1)

	for _, test := range []struct {
		name  string
		speed byte
		ext   []byte
		rate  float64
		label string
	}{
		{name: "low", speed: 0, rate: 1.5},
		{name: "full", speed: 1, rate: 12},
		{name: "high on USB 3 port", speed: 2, ext: windowsUSBTestExtended(4, 2), rate: 480},
		{name: "legacy super", speed: 3, rate: 5000},
		{name: "super", speed: 2, ext: windowsUSBTestExtended(4, 1), rate: 5000},
		{name: "super plus", speed: 2, ext: windowsUSBTestExtended(4, 5), rate: 10000, label: "≥10 Gb/s"},
		{name: "truncated extended", speed: 2, ext: windowsUSBTestExtended(4, 5)[:15], rate: 480},
		{name: "unknown legacy", speed: 255},
	} {
		t.Run(test.name, func(t *testing.T) {
			data[23] = test.speed
			got, attached := decodeWindowsUSBConnection(data, test.ext)
			if !attached || got.Vendor != 0x361c || got.Product != 1 || got.Revision != 0x0130 ||
				got.Address != 17 || got.SerialIndex != 4 || got.USBClass != 0x11 || !got.Hub {
				t.Fatalf("unexpected attached wire fields: %+v, %t", got, attached)
			}
			var rate float64
			if got.SpeedMbps != nil {
				rate = *got.SpeedMbps
			}
			if rate != test.rate || got.SpeedLabel != test.label || (got.SpeedMbps == nil) != (test.rate == 0) {
				t.Errorf("speed = %g %q, want %g %q", rate, got.SpeedLabel, test.rate, test.label)
			}
		})
	}
	for length := 0; length < len(data); length++ {
		if _, attached := decodeWindowsUSBConnection(data[:length], nil); attached {
			t.Errorf("accepted truncated connection of %d bytes", length)
		}
	}
	binary.LittleEndian.PutUint32(data[31:35], 2)
	if _, attached := decodeWindowsUSBConnection(data, nil); attached {
		t.Error("treated an unsuccessful connection as attached")
	}
}

func TestDecodeWindowsUSBProtocol(t *testing.T) {
	for _, test := range []struct {
		bits uint32
		rate int
	}{{0, 0}, {1, 12}, {3, 480}, {7, 5000}, {8, 0}} {
		ext := windowsUSBTestExtended(test.bits, 5)
		if got := decodeWindowsUSBProtocol(ext); got != test.rate {
			t.Errorf("supported mask %d: %d, want %d", test.bits, got, test.rate)
		}
	}
	ext := windowsUSBTestExtended(4, 5)
	if got := decodeWindowsUSBProtocol(ext[:15]); got != 0 {
		t.Errorf("reported speed %d for a truncated response", got)
	}
	binary.LittleEndian.PutUint32(ext[4:8], 17)
	if got := decodeWindowsUSBProtocol(ext); got != 0 {
		t.Errorf("reported speed %d for an invalid declared length", got)
	}
}

func windowsUSBTestName(name string, offset int) []byte {
	units := utf16.Encode([]rune(name + "\x00"))
	data := make([]byte, offset+len(units)*2)
	for i, unit := range units {
		binary.LittleEndian.PutUint16(data[offset+i*2:], unit)
	}
	return data
}

func TestWindowsUSBNamesAndCompanion(t *testing.T) {
	const path = `\??\USB#Root_Hub30#A`
	const key = `usb#root_hub30#a`
	data := windowsUSBTestName(path, 16)
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(data)))
	binary.LittleEndian.PutUint16(data[14:16], 3)
	if name, port := decodeWindowsUSBCompanion(data); name != key || port != 3 {
		t.Errorf("companion = %q port %d, want %q port 3", name, port, key)
	}
	if got := windowsUSBHubKey(`\\?\USB#ROOT_HUB30#A`); got != key {
		t.Errorf("interface path key = %q, want %q", got, key)
	}
	for length := 0; length < len(data); length++ {
		if name, port := decodeWindowsUSBCompanion(data[:length]); name != "" || port != 0 {
			t.Errorf("accepted truncated companion of %d bytes", length)
		}
	}
	if got := windowsUSBName(windowsUSBTestName("Hüb 🔌", 8), 8); got != "Hüb 🔌" {
		t.Errorf("decoded Unicode name %q", got)
	}
	for _, test := range []struct {
		data   []byte
		offset int
	}{
		{[]byte{'A', 0}, 0},
		{[]byte{0, 0xd8, 0, 0}, 0},
		{[]byte{0, 0xdc, 0, 0}, 0},
		{[]byte{0}, 0},
		{data, -2},
		{data, 17},
		{data, len(data) + 2},
	} {
		if got := windowsUSBName(test.data, test.offset); got != "" {
			t.Errorf("accepted malformed name at offset %d", test.offset)
		}
	}
}
