//go:build darwin || linux

package macusb

import (
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
)

// Device describes one attachment. Instance is an opaque macOS USB session
// identifier, independent of a potentially reused bus address or board serial.
type Device struct {
	PortPath        []int
	Address         int
	Instance        string
	Vendor, Product uint16
	Serial          string
	Speed           int
}

func (lib *library) inspect(dev uintptr) (Device, byte, pipes, bool) {
	var desc descriptor
	if dev == 0 || lib.describe(dev, &desc) != 0 || desc.vendor == 0 || desc.product == 0 {
		return Device{}, 0, pipes{}, false
	}
	endpoints, ok := lib.fastboot(dev, desc)
	if !ok {
		return Device{}, 0, pipes{}, false
	}
	var ports [7]byte
	n := lib.ports(dev, &ports[0], int32(len(ports)))
	address, session := lib.address(dev), lib.session(dev)
	if n <= 0 || int(n) > len(ports) || address == 0 || address > 127 || session == 0 {
		return Device{}, 0, pipes{}, false
	}
	// IOKit numbers buses from zero. Make only that first component
	// one-based, preserving every hop and all 256 distinct bus numbers.
	path := []int{int(lib.bus(dev)) + 1}
	for _, port := range ports[:n] {
		if port == 0 {
			return Device{}, 0, pipes{}, false
		}
		path = append(path, int(port))
	}
	return Device{PortPath: path, Address: int(address), Instance: fmt.Sprintf("%016x", session),
		Vendor: desc.vendor, Product: desc.product, Speed: int(lib.speed(dev))}, desc.serial, endpoints, true
}

func (lib *library) serial(handle uintptr, index byte) string {
	if index == 0 {
		return ""
	}
	var buf [256]byte
	n := lib.readString(handle, index, &buf[0], int32(len(buf)))
	if n < 1 || int(n) > len(buf) {
		return ""
	}
	return strings.ToLower(strings.TrimRight(string(buf[:n]), "\x00"))
}

func List() ([]Device, error) {
	lib, err := bundled()
	if err != nil {
		return nil, err
	}
	var ctx uintptr
	if rc := lib.init(&ctx); rc != 0 {
		return nil, fmt.Errorf("libusb_init failed: %d", rc)
	}
	defer lib.exit(ctx)
	var result []Device
	err = lib.withDevices(ctx, func(devices []uintptr) error {
		for _, dev := range devices {
			d, index, _, ok := lib.inspect(dev)
			if !ok {
				continue
			}
			var handle uintptr
			if index != 0 && lib.open(dev, &handle) == 0 && handle != 0 {
				if lib.device(handle) != dev {
					lib.close(handle)
					return errors.New("USB device changed during enumeration")
				}
				d.Serial = lib.serial(handle, index)
				lib.close(handle)
			}
			result = append(result, d)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

type Backend struct {
	lib         *library
	ctx, handle uintptr
	expected    Device
	opened      Device
	// Count is optional. Only completed transfers on the claimed device reach it.
	Count   func(Device, bool, int)
	pipes   pipes
	timeout uint32
}

func New(timeout uint32) *Backend { return &Backend{timeout: timeout} }

func (b *Backend) SetExpectedDevice(address int, vendor, product uint16, serial string) {
	b.expected.Address, b.expected.Vendor, b.expected.Product, b.expected.Serial = address, vendor, product, serial
}
func (b *Backend) SetExpectedInstance(instance string) { b.expected.Instance = instance }

func (*Backend) Open(string) error {
	return errors.New("macOS requires an explicit USB port and attachment")
}

var changed = errors.New("target USB connection identity changed before opening")

func (b *Backend) matches(device Device) bool {
	want := b.expected
	return want.Instance == device.Instance && want.Address == device.Address && want.Vendor == device.Vendor &&
		want.Product == device.Product && slices.Equal(want.PortPath, device.PortPath)
}

func (b *Backend) OpenByPortPath(path []int) error {
	if b.IsOpen() || len(path) < 2 || b.expected.Instance == "" {
		return errors.New("one exact current macOS USB attachment required")
	}
	b.expected.PortPath = slices.Clone(path)
	lib, err := bundled()
	if err != nil {
		return err
	}
	var ctx uintptr
	if rc := lib.init(&ctx); rc != 0 {
		return fmt.Errorf("libusb_init failed: %d", rc)
	}
	b.lib, b.ctx = lib, ctx
	err = lib.withDevices(ctx, func(devices []uintptr) error {
		// Reject a duplicate physical path before opening either candidate.
		var target uintptr
		for _, dev := range devices {
			d, _, _, ok := lib.inspect(dev)
			if !ok || !slices.Equal(path, d.PortPath) {
				continue
			}
			if target != 0 || !b.matches(d) {
				return changed
			}
			target = dev
		}
		if target == 0 {
			return errors.New("no fastboot device at selected macOS USB port")
		}
		var handle uintptr
		if rc := lib.open(target, &handle); rc != 0 || handle == 0 {
			return fmt.Errorf("libusb_open failed: %d", rc)
		}
		defer func() {
			if b.handle != handle {
				lib.close(handle)
			}
		}()
		if lib.device(handle) != target {
			return changed
		}
		actual, index, endpoints, ok := lib.inspect(target)
		if !ok || !b.matches(actual) || (b.expected.Serial != "" && b.expected.Serial != lib.serial(handle, index)) {
			return changed
		}
		if rc := lib.claim(handle, endpoints.number); rc != 0 {
			return fmt.Errorf("libusb_claim_interface(%d) failed: %d", endpoints.number, rc)
		}
		// On Darwin the claim can activate the first configuration. Before
		// any transfer, verify that the same attachment now exposes exactly
		// the interface and endpoints selected from the inactive descriptor.
		if endpoints.inactive {
			endpoints.inactive = false
			current, _, active, ok := lib.inspect(target)
			if !ok || lib.device(handle) != target || !b.matches(current) || active != endpoints {
				lib.release(handle, endpoints.number)
				return changed
			}
		}
		b.handle, b.pipes, b.opened = handle, endpoints, actual
		return nil
	})
	if err != nil {
		b.Close()
	}
	return err
}

func (b *Backend) Close() {
	if b.handle != 0 {
		b.lib.release(b.handle, b.pipes.number)
		b.lib.close(b.handle)
		b.handle = 0
		b.opened = Device{}
	}
	if b.ctx != 0 {
		b.lib.exit(b.ctx)
		b.ctx = 0
	}
	b.pipes = pipes{}
}

func (b *Backend) Destroy()     { b.Close() }
func (b *Backend) IsOpen() bool { return b.handle != 0 }
func (b *Backend) SetTimeout(ms int) error {
	if ms < 1 || uint64(ms) > math.MaxUint32 {
		return errors.New("invalid USB timeout")
	}
	b.timeout = uint32(ms)
	return nil
}

func (b *Backend) transfer(endpoint byte, data []byte, timeout uint32) (int, error) {
	if !b.IsOpen() {
		return 0, errors.New("USB device not open")
	}
	if len(data) == 0 {
		return 0, nil
	}
	if len(data) > math.MaxInt32 || timeout == 0 {
		return 0, errors.New("invalid USB transfer")
	}
	var n int32
	rc := b.lib.bulk(b.handle, endpoint, &data[0], int32(len(data)), &n, timeout)
	if rc != 0 {
		return 0, fmt.Errorf("libusb_bulk_transfer endpoint %02x failed: %d (%d bytes)", endpoint, rc, n)
	}
	if n < 0 || int(n) > len(data) {
		return 0, errors.New("invalid USB transfer length")
	}
	if b.Count != nil && n > 0 {
		b.Count(b.opened, endpoint&0x80 != 0, int(n))
	}
	return int(n), nil
}

func (b *Backend) Write(data []byte) error {
	n, err := b.transfer(b.pipes.out, data, b.timeout)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}
func (b *Backend) Read(buf []byte) (int, error) { return b.transfer(b.pipes.in, buf, b.timeout) }

func (b *Backend) FlushBuffers() error {
	if !b.IsOpen() {
		return errors.New("USB device not open")
	}
	var buf [1024]byte
	for range 64 {
		var n int32
		rc := b.lib.bulk(b.handle, b.pipes.in, &buf[0], int32(len(buf)), &n, 10)
		if rc == -7 && n == 0 { // LIBUSB_ERROR_TIMEOUT
			return nil
		}
		if rc != 0 {
			return fmt.Errorf("USB drain failed: %d", rc)
		}
		if b.Count != nil && n > 0 && n <= int32(len(buf)) {
			b.Count(b.opened, true, int(n))
		}
	}
	return errors.New("USB endpoint did not become idle")
}
