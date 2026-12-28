//go:build darwin || linux

// Package macusb binds the 64-bit libusb ABI for the portable macOS flash
// executor. Linux builds exercise the same code with an isolated test library.
package macusb

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Only fields read from libusb.h are named. The strides of the interface,
// alternate setting and endpoint arrays include their trailing fields.
type descriptor struct {
	_                      [8]byte
	vendor, product        uint16
	_                      [4]byte
	serial, configurations uint8
}
type configuration struct {
	_            [4]byte
	count, value uint8
	_            [3]byte
	interfaces   *usbInterface
	_            uintptr
	_            int32
}
type usbInterface struct {
	settings *setting
	count    int32
}
type setting struct {
	_                                                   [2]byte
	number, alternate, count, class, subclass, protocol uint8
	_                                                   uint8
	endpoints                                           *endpoint
	_                                                   uintptr
	_                                                   int32
}
type endpoint struct {
	_                   [2]byte
	address, attributes uint8
	_                   [5]byte
	_                   uintptr
	_                   int32
}

type library struct {
	init       func(*uintptr) int32
	exit       func(uintptr)
	devices    func(uintptr, **uintptr) int64
	freeList   func(*uintptr, int32)
	describe   func(uintptr, *descriptor) int32
	config     func(uintptr, **configuration) int32
	configAt   func(uintptr, uint8, **configuration) int32
	freeConfig func(*configuration)
	bus        func(uintptr) uint8
	ports      func(uintptr, *byte, int32) int32
	address    func(uintptr) uint8
	session    func(uintptr) uint64
	speed      func(uintptr) int32
	open       func(uintptr, *uintptr) int32
	device     func(uintptr) uintptr
	close      func(uintptr)
	readString func(uintptr, uint8, *byte, int32) int32
	claim      func(uintptr, int32) int32
	release    func(uintptr, int32) int32
	bulk       func(uintptr, uint8, *byte, int32, *int32, uint32) int32
}

// The ZIP supplies a replaceable LGPL library next to the executable.
// Never extract to shared temporary storage or search other installations.
var bundled = sync.OnceValues(func() (*library, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return nil, err
	}
	return load(filepath.Join(filepath.Dir(exe), "libusb-1.0.dylib"))
})

func load(path string) (*library, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || !filepath.IsAbs(path) {
		return nil, fmt.Errorf("missing bundled libusb-1.0.dylib")
	}
	handle, err := purego.Dlopen(path, purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		return nil, fmt.Errorf("cannot load bundled libusb-1.0.dylib: %w", err)
	}
	var api library
	for name, dst := range map[string]any{
		"init": &api.init, "exit": &api.exit,
		"get_device_list": &api.devices, "free_device_list": &api.freeList,
		"get_device_descriptor": &api.describe, "get_active_config_descriptor": &api.config,
		"get_config_descriptor": &api.configAt, "free_config_descriptor": &api.freeConfig, "get_bus_number": &api.bus,
		"get_port_numbers": &api.ports, "get_device_address": &api.address,
		"get_session_data": &api.session, "get_device_speed": &api.speed,
		"open": &api.open, "get_device": &api.device, "close": &api.close,
		"get_string_descriptor_ascii": &api.readString,
		"claim_interface":             &api.claim, "release_interface": &api.release,
		"bulk_transfer": &api.bulk,
	} {
		addr, err := purego.Dlsym(handle, "libusb_"+name)
		if err != nil || addr == 0 {
			_ = purego.Dlclose(handle)
			return nil, fmt.Errorf("bundled libusb lacks libusb_%s", name)
		}
		purego.RegisterFunc(dst, addr)
	}
	return &api, nil
}

// withDevices holds the device list references until the callback returns.
// Handles opened in the callback have their own device references.
func (lib *library) withDevices(ctx uintptr, visit func([]uintptr) error) error {
	var list *uintptr
	count := lib.devices(ctx, &list)
	if count < 0 || list == nil {
		return fmt.Errorf("libusb_get_device_list failed: %d", count)
	}
	defer lib.freeList(list, 1)
	return visit(unsafe.Slice(list, count))
}

type pipes struct {
	number   int32
	in, out  uint8
	config   uint8
	inactive bool
}

// A BootROM can enumerate without an active configuration. Reading its
// sole descriptor does not select it. Never guess between configurations,
// treat an I/O failure as absence, or change a setting during discovery.
func (lib *library) fastboot(dev uintptr, desc descriptor) (pipes, bool) {
	var conf *configuration
	const notFound = -5 // LIBUSB_ERROR_NOT_FOUND
	rc := lib.config(dev, &conf)
	inactive := rc == notFound && desc.vendor == 0x361c && desc.configurations == 1
	if inactive {
		conf = nil
		rc = lib.configAt(dev, 0, &conf)
	}
	if rc != 0 || conf == nil {
		return pipes{}, false
	}
	defer lib.freeConfig(conf)
	if conf.interfaces == nil || conf.value == 0 {
		return pipes{}, false
	}
	result := pipes{config: conf.value, inactive: inactive}
	for _, iface := range unsafe.Slice(conf.interfaces, conf.count) {
		if iface.count < 1 || iface.settings == nil {
			continue
		}
		alt := iface.settings
		if alt.alternate != 0 || alt.class != 0xff || alt.subclass != 0x42 || alt.protocol != 3 {
			continue
		}
		if result.in != 0 || alt.endpoints == nil {
			return pipes{}, false
		}
		result.number = int32(alt.number)
		for _, ep := range unsafe.Slice(alt.endpoints, alt.count) {
			if ep.attributes&3 != 2 {
				continue
			}
			slot := &result.out
			if ep.address&0x80 != 0 {
				slot = &result.in
			}
			if *slot != 0 || ep.address&0x0f == 0 || ep.address&0x70 != 0 {
				return pipes{}, false
			}
			*slot = ep.address
		}
		if result.in == 0 || result.out == 0 {
			return pipes{}, false
		}
	}
	return result, result.in != 0
}
