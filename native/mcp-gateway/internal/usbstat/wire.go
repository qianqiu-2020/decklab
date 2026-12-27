//go:build darwin || linux

// Package usbstat samples completed USB transfers. This file is shared with
// the Mac executor. The optional counter socket never carries device data.
package usbstat

import (
	"encoding/binary"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const descriptor = "DECKLAB_USB_METER_V1_FD"

type report struct {
	Window, Session uint64
	Path            [8]byte // zero-based bus (0..255), then up to seven one-based ports
	Vendor, Product uint16
	Address, Read   byte
	Bytes, Sequence uint32
}

// Sender is shared by all transports in one executor, including the next
// attachment after BootROM. Nothing is sent outside a measurement window.
type Sender struct {
	mu       sync.Mutex
	fd       int
	window   uint64
	sequence uint32
}

func Inherited() *Sender {
	fd, err := strconv.Atoi(os.Getenv(descriptor))
	if err != nil || fd < 3 {
		return nil
	}
	if kind, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE); err != nil || kind != syscall.SOCK_DGRAM {
		return nil
	}
	if addr, _ := syscall.Getsockname(fd); addr == nil {
		return nil
	} else if _, ok := addr.(*syscall.SockaddrUnix); !ok {
		return nil
	}
	syscall.CloseOnExec(fd)
	return &Sender{fd: fd}
}

// Count never waits for a reader. A full queue or a disconnected collector
// must not block USB progress, including a final read or cancellation.
func (s *Sender) Count(path []int, session string, address int, vendor, product uint16, read bool, n int) {
	if s == nil || n <= 0 || n > 1<<31-1 || len(path) < 2 || len(path) > 8 || path[0] < 1 || path[0] > 256 || address < 1 || address > 127 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var control [9]byte
	for range 8 {
		size, _, err := syscall.Recvfrom(s.fd, control[:], syscall.MSG_DONTWAIT)
		if err == syscall.EAGAIN {
			break
		}
		if err != nil || size != 8 {
			s.window = 0
			return
		}
		s.window, s.sequence = binary.LittleEndian.Uint64(control[:8]), 0
	}
	if s.window == 0 || uint64(time.Now().UnixNano()) >= s.window {
		s.window = 0
		return
	}
	id, err := strconv.ParseUint(session, 16, 64)
	if err != nil || len(session) != 16 || id == 0 {
		return
	}
	r := report{Window: s.window, Session: id, Address: byte(address), Vendor: vendor, Product: product, Bytes: uint32(n)}
	r.Path[0] = byte(path[0] - 1)
	for i, p := range path[1:] {
		if p < 1 || p > 255 {
			return
		}
		r.Path[i+1] = byte(p)
	}
	if read {
		r.Read = 1
	}
	s.sequence++
	r.Sequence = s.sequence
	var buf [48]byte
	if data, err := binary.Append(buf[:0], binary.LittleEndian, r); err == nil {
		_, _ = syscall.SendmsgN(s.fd, data, nil, nil, syscall.MSG_DONTWAIT)
	}
}
