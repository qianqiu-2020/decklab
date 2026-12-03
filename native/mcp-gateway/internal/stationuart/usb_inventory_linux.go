package stationuart

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

var (
	usbBusName       = regexp.MustCompile(`^usb([1-9][0-9]*)$`)
	usbDeviceName    = regexp.MustCompile(`^[1-9][0-9]*-[1-9][0-9]*(?:\.[1-9][0-9]*)*$`)
	usbInterfaceName = regexp.MustCompile(`^(.+):[0-9]+\.[0-9]+$`)
	usbTypeCName     = regexp.MustCompile(`^port[0-9]+$`)
)

func usbAttribute(path, name string) string {
	file, err := os.Open(filepath.Join(path, name))
	if err != nil {
		return ""
	}
	defer file.Close()
	value, err := io.ReadAll(io.LimitReader(file, 256))
	if err != nil {
		return ""
	}
	return strings.Join(strings.Fields(strings.ToValidUTF8(string(value), "\uFFFD")), " ")
}

func usbDriver(path string) string {
	link, err := os.Readlink(filepath.Join(path, "driver"))
	if err != nil {
		return ""
	}
	return filepath.Base(link)
}

func usbPortCount(path string) uint {
	value, _ := strconv.ParseUint(usbAttribute(path, "maxchild"), 10, 16)
	return uint(value)
}

func usbSpeed(path string) *float64 {
	speed, err := strconv.ParseFloat(usbAttribute(path, "speed"), 64)
	if err != nil || math.IsInf(speed, 0) || math.IsNaN(speed) {
		return nil
	}
	return &speed
}

// Capture the identity on both sides of the read. A re-used USB path must
// not acquire the old enumeration's display metadata or board bindings.
func usbGeneration(path string) ([4]uint64, bool) {
	var before, after syscall.Stat_t
	var generation [4]uint64
	if syscall.Stat(path, &before) != nil {
		return generation, false
	}
	generation[0] = before.Ino
	for index, attribute := range []struct {
		name string
		base int
	}{{"devnum", 10}, {"idVendor", 16}, {"idProduct", 16}} {
		value, err := strconv.ParseUint(usbAttribute(path, attribute.name), attribute.base, 16)
		if err != nil {
			return generation, false
		}
		generation[index+1] = value
	}
	return generation, syscall.Stat(path, &after) == nil && before.Ino == after.Ino
}

type linuxUSBInterface struct {
	drivers map[string]bool
	network map[string]bool
	adb     bool
}

func (combined *linuxUSBInterface) add(path string) {
	if driver := usbDriver(path); driver != "" {
		combined.drivers[driver] = true
	}
	entries, _ := os.ReadDir(filepath.Join(path, "net"))
	for _, entry := range entries {
		combined.network[entry.Name()] = true
	}
	combined.adb = combined.adb || (strings.EqualFold(usbAttribute(path, "bInterfaceClass"), "ff") &&
		strings.EqualFold(usbAttribute(path, "bInterfaceSubClass"), "42") &&
		strings.EqualFold(usbAttribute(path, "bInterfaceProtocol"), "01"))
}

func rootUSBConnector(directory, device string) string {
	bus, port, found := strings.Cut(device, "-")
	if !found || strings.Contains(port, ".") {
		return ""
	}
	path := filepath.Join(directory, bus+"-0:1.0", fmt.Sprintf("usb%s-port%s", bus, port), "connector")
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	if connector := filepath.Base(resolved); usbTypeCName.MatchString(connector) {
		return connector
	}
	return ""
}

func readUSBDevice(directory, name string, interfacePaths []string) (linuxUSBDevice, bool) {
	path := filepath.Join(directory, name)
	generation, ok := usbGeneration(path)
	if !ok {
		return linuxUSBDevice{}, false
	}
	speed := usbSpeed(path)
	if speed == nil {
		return linuxUSBDevice{}, false
	}
	device := linuxUSBDevice{Path: name, Generation: generation, SpeedMbps: *speed,
		Connector: rootUSBConnector(directory, name), HubPorts: usbPortCount(path),
		Product: usbAttribute(path, "product"), Revision: usbAttribute(path, "bcdDevice"),
		Billboard: usbAttribute(path, "bDeviceClass") == "11", Drivers: []string{}, Network: []string{}}
	if len(interfacePaths) != 0 {
		combined := linuxUSBInterface{drivers: make(map[string]bool), network: make(map[string]bool)}
		for _, path := range interfacePaths {
			combined.add(path)
		}
		device.Drivers = append(device.Drivers, slices.Sorted(maps.Keys(combined.drivers))...)
		device.Network = append(device.Network, slices.Sorted(maps.Keys(combined.network))...)
		device.ADB = combined.adb
	}
	current, ok := usbGeneration(path)
	return device, ok && current == generation
}

func linuxUSB(directory string) (linuxUSBInventory, error) {
	inventory := linuxUSBInventory{Buses: []linuxUSBBus{}, Devices: []linuxUSBDevice{}}
	if !filepath.IsAbs(directory) {
		return inventory, errors.New("USB discovery requires an absolute directory")
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return inventory, err
	}
	interfaces := make(map[string][]string)
	var devices []string
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(directory, name)
		switch {
		case usbBusName.MatchString(name):
			bus, err := strconv.ParseUint(name[3:], 10, 32)
			if err != nil {
				continue
			}
			resolved, err := filepath.EvalSymlinks(path)
			if err == nil {
				inventory.Buses = append(inventory.Buses, linuxUSBBus{Bus: uint(bus),
					Driver: usbDriver(filepath.Dir(resolved)), SpeedMbps: usbSpeed(path), Ports: usbPortCount(path)})
			}
		case usbDeviceName.MatchString(name):
			devices = append(devices, name)
		default:
			if match := usbInterfaceName.FindStringSubmatch(name); match != nil && usbDeviceName.MatchString(match[1]) {
				interfaces[match[1]] = append(interfaces[match[1]], path)
			}
		}
	}
	for _, device := range devices {
		if row, ok := readUSBDevice(directory, device, interfaces[device]); ok {
			inventory.Devices = append(inventory.Devices, row)
		}
	}
	return inventory, nil
}
