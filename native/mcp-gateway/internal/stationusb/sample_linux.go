// Package stationusb samples completed USB transfer sizes. It never requests
// or publishes the bytes transferred by the device.
package stationusb

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Linux usbmon binary ABI on the supported 64-bit Linux architectures.
// The buffer address and length are always zero: only the 48-byte header is read.
type event struct {
	header  *[48]byte
	payload uintptr
	length  uintptr
}

const (
	ringSize  = 0x9204
	getHeader = 1<<30 | unsafe.Sizeof(event{})<<16 | 0x9206
	getStats  = 2<<30 | 8<<16 | 0x9203
)

type address struct {
	bus    uint16
	device byte
}
type counts map[address][2]uint64

func (c counts) complete(header *[48]byte) {
	bus := binary.NativeEndian.Uint16(header[12:14])
	size := binary.NativeEndian.Uint32(header[32:36])
	if header[8] != 'C' || binary.NativeEndian.Uint32(header[28:32]) != 0 || size == 0 || bus == 0 || header[11] <= 1 {
		return
	}
	key := address{bus, header[11]}
	total := c[key]
	total[header[10]>>7] += uint64(size)
	c[key] = total
}

type sample struct {
	Seconds float64              `json:"seconds"`
	Counts  map[string][2]uint64 `json:"counts"`
	Dropped uint32               `json:"dropped"`
}

func (c counts) report(seconds float64, dropped uint32) sample {
	result := sample{seconds, make(map[string][2]uint64, len(c)), dropped}
	for k, v := range c {
		result.Counts[fmt.Sprintf("%d:%d", k.bus, k.device)] = v
	}
	return result
}

func capture(fd int) (sample, error) {
	if err := unix.IoctlSetInt(fd, ringSize, 512<<10); err != nil {
		return sample{}, err
	}
	ready := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	var header [48]byte
	arg := event{header: &header}
	c := counts{}
	start := time.Now()
	end := start.Add(time.Second)
	for time.Now().Before(end) {
		// Poll takes milliseconds. Round up, never pass a negative timeout.
		n, err := unix.Poll(ready, max(0, int((time.Until(end)+time.Millisecond-1)/time.Millisecond)))
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return sample{}, err
		}
		if n == 0 {
			break
		}
		if ready[0].Revents&unix.POLLIN == 0 {
			return sample{}, unix.EIO
		}
		for time.Now().Before(end) {
			_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), getHeader, uintptr(unsafe.Pointer(&arg)))
			runtime.KeepAlive(&header)
			if e == unix.EAGAIN {
				break
			}
			if e == unix.EINTR {
				continue
			}
			if e != 0 {
				return sample{}, e
			}
			c.complete(&header)
		}
	}
	seconds := time.Since(start).Seconds()
	var stats [2]uint32
	_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), getStats, uintptr(unsafe.Pointer(&stats)))
	if e != 0 {
		return sample{}, e
	}
	return c.report(seconds, stats[1]), nil
}

func collect() (sample, error) {
	fd, err := unix.Open("/dev/usbmon0", unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return sample{}, err
	}
	defer unix.Close(fd)
	return capture(fd)
}

func respond(out io.Writer, read func() (sample, error)) error {
	result, err := read()
	if err != nil {
		return json.NewEncoder(out).Encode(map[string]string{"error": "unavailable"})
	}
	return json.NewEncoder(out).Encode(result)
}

func Run(out io.Writer) error { return respond(out, collect) }
