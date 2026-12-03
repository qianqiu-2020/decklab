package stationuart

import (
	"encoding/binary"
	"strings"
	"unicode/utf16"
)

type windowsUSBWireConnection struct {
	Vendor, Product, Revision, Address uint16
	SerialIndex, USBClass              byte
	Hub                                bool
	SpeedMbps                          *float64
	SpeedLabel                         string
}

// The hub connection IOCTL uses packed fields. ConnectionStatus starts at
// byte 31, before the optional pipe data.
func decodeWindowsUSBConnection(data, ext []byte) (windowsUSBWireConnection, bool) {
	if len(data) < 35 || binary.LittleEndian.Uint32(data[31:35]) != 1 {
		return windowsUSBWireConnection{}, false
	}
	result := windowsUSBWireConnection{
		Vendor:      binary.LittleEndian.Uint16(data[12:14]),
		Product:     binary.LittleEndian.Uint16(data[14:16]),
		Revision:    binary.LittleEndian.Uint16(data[16:18]),
		Address:     binary.LittleEndian.Uint16(data[25:27]),
		SerialIndex: data[20],
		USBClass:    data[8],
		Hub:         data[24] != 0,
	}
	_, flags := windowsUSBExtendedFields(ext)
	speeds := [...]float64{1.5, 12, 480, 5000}
	var rate float64
	switch {
	case flags&4 != 0:
		rate, result.SpeedLabel = 10000, "≥10 Gb/s"
	case flags&1 != 0:
		rate = 5000
	case int(data[23]) < len(speeds):
		rate = speeds[data[23]]
	default:
		return result, true
	}
	result.SpeedMbps = &rate
	return result, true
}

func windowsUSBExtendedFields(ext []byte) (supported, flags uint32) {
	if len(ext) < 16 {
		return 0, 0
	}
	if length := binary.LittleEndian.Uint32(ext[4:8]); length < 16 || uint64(length) > uint64(len(ext)) {
		return 0, 0
	}
	return binary.LittleEndian.Uint32(ext[8:12]), binary.LittleEndian.Uint32(ext[12:16])
}

func decodeWindowsUSBProtocol(ext []byte) int {
	supported, _ := windowsUSBExtendedFields(ext)
	switch {
	case supported&4 != 0:
		return 5000
	case supported&2 != 0:
		return 480
	case supported&1 != 0:
		return 12
	default:
		return 0
	}
}

func decodeWindowsUSBCompanion(data []byte) (string, uint16) {
	if len(data) < 18 {
		return "", 0
	}
	length := binary.LittleEndian.Uint32(data[4:8])
	if length < 18 || uint64(length) > uint64(len(data)) {
		return "", 0
	}
	port := binary.LittleEndian.Uint16(data[14:16])
	name := windowsUSBHubKey(windowsUSBName(data[:length], 16))
	if name == "" || port == 0 {
		return "", 0
	}
	return name, port
}

func windowsUSBName(data []byte, offset int) string {
	if offset < 0 || offset > len(data) || offset%2 != 0 {
		return ""
	}
	var name strings.Builder
	for data := data[offset:]; len(data) >= 2; {
		unit := rune(binary.LittleEndian.Uint16(data[:2]))
		data = data[2:]
		if unit == 0 {
			return name.String()
		}
		if utf16.IsSurrogate(unit) {
			if len(data) < 2 {
				return ""
			}
			unit = utf16.DecodeRune(unit, rune(binary.LittleEndian.Uint16(data[:2])))
			if unit == '\uFFFD' {
				return ""
			}
			data = data[2:]
		}
		name.WriteRune(unit)
	}
	return ""
}

func windowsUSBHubKey(path string) string {
	if rest, ok := strings.CutPrefix(path, `\\?\`); ok {
		path = rest
	} else {
		path = strings.TrimPrefix(path, `\??\`)
	}
	return strings.ToLower(path)
}
