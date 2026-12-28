// Package modbusrtu implements the wire format shared by both relay drivers.
package modbusrtu

import (
	"encoding/binary"
	"time"
)

// WriteCoil encodes function 05. The configured relay slot starts at one.
func WriteCoil(unit, slot int, energized bool) [8]byte {
	frame := [8]byte{byte(unit), 5}
	binary.BigEndian.PutUint16(frame[2:4], uint16(slot-1))
	if energized {
		frame[4] = 0xff
	}
	binary.LittleEndian.PutUint16(frame[6:], CRC16(frame[:6]))
	return frame
}

// CRC16 computes the Modbus RTU checksum. Send the low byte first.
func CRC16(data []byte) uint16 {
	crc := uint16(0xffff)
	for _, value := range data {
		crc ^= uint16(value)
		for range 8 {
			if crc&1 == 1 {
				crc = crc>>1 ^ 0xa001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

func RelayGap(baud int) time.Duration {
	return max(1750*time.Microsecond, 42*time.Second/time.Duration(baud))
}
