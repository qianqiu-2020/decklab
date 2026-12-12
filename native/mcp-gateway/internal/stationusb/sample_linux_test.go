package stationusb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"unsafe"
)

func TestUSBHeadersOnly(t *testing.T) {
	if getHeader != 0x40189206 || getStats != 0x80089203 || unsafe.Sizeof(event{}) != 24 {
		t.Fatal("unexpected ioctl layout")
	}
	c := counts{}
	var header [48]byte
	add := func(kind, endpoint, address byte, bus uint16, status int32, size uint32) {
		header[8], header[9], header[10], header[11] = kind, 3, endpoint, address
		binary.NativeEndian.PutUint16(header[12:], bus)
		binary.NativeEndian.PutUint32(header[28:], uint32(status))
		binary.NativeEndian.PutUint32(header[32:], size)
		c.complete(&header)
	}
	add('S', 1, 7, 2, 0, 512)
	add('C', 1, 7, 2, 0, 512)
	add('C', 0x82, 7, 2, 0, 256)
	add('C', 0x82, 7, 2, -32, 1024)
	add('C', 1, 1, 2, 0, 1)
	add('C', 1, 9, 0, 0, 1)
	add('C', 1, 10, 1, 0, 0)
	add('C', 1, 8, 301, 0, 0xffffffff)
	add('C', 1, 8, 301, 0, 1)
	s := c.report(1.25, 2)
	if s.Seconds != 1.25 || s.Dropped != 2 || len(s.Counts) != 2 || s.Counts["2:7"] != [2]uint64{512, 256} || s.Counts["301:8"] != [2]uint64{1 << 32, 0} {
		t.Fatalf("%+v", s)
	}
}

func TestReportsAndUnavailable(t *testing.T) {
	for _, test := range []struct {
		err  error
		want string
	}{
		{nil, `{"seconds":1,"counts":{},"dropped":0}`},
		{errors.New("private detail"), `{"error":"unavailable"}`},
	} {
		var out bytes.Buffer
		if err := respond(&out, func() (sample, error) { return counts{}.report(1, 0), test.err }); err != nil || out.String() != test.want+"\n" {
			t.Fatal(err, out.String())
		}
	}
	if _, err := capture(-1); err == nil {
		t.Fatal("invalid descriptor accepted")
	}
}
