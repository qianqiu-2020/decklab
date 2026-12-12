package stationusb

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var usbPath = regexp.MustCompile(`^[1-9][0-9]*-[1-9][0-9]*(?:\.[1-9][0-9]*)*$`)

func ValidPath(p string) bool { return len(p) < 128 && usbPath.MatchString(p) }

// Instance is an enumeration, not a remembered port or a board identity.
type Instance struct {
	Node    uint64
	Address uint64
	Vendor  uint64
	Product uint64
}

func (id Instance) Known() bool { return id.Node != 0 && id.Address != 0 }
func (id Instance) Key() string {
	if !id.Known() {
		return ""
	}
	return fmt.Sprintf("%d:%d", id.Node, id.Address)
}
func Device(path string) (Instance, float64) {
	return instance("/sys/bus/usb/devices", path)
}
func instance(root, path string) (Instance, float64) {
	if !ValidPath(path) {
		return Instance{}, 0
	}
	dir := filepath.Join(root, path)
	before, e := os.Stat(dir)
	if e != nil || !before.IsDir() {
		return Instance{}, 0
	}
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		return strings.TrimSpace(string(b))
	}
	var id Instance
	id.Node = nodeID(before)
	id.Address, e = strconv.ParseUint(read("devnum"), 10, 32)
	if e != nil {
		return Instance{}, 0
	}
	id.Vendor, e = strconv.ParseUint(read("idVendor"), 16, 16)
	if e != nil {
		return Instance{}, 0
	}
	id.Product, e = strconv.ParseUint(read("idProduct"), 16, 16)
	if e != nil {
		return Instance{}, 0
	}
	speed, e := strconv.ParseFloat(read("speed"), 64)
	if e != nil || !(speed > 0 && speed < 1e6) {
		return Instance{}, 0
	}
	after, e := os.Stat(dir)
	if e != nil || !os.SameFile(before, after) || !id.Known() {
		return Instance{}, 0
	}
	return id, speed
}

func ADBInterface(path string) bool {
	if !ValidPath(path) {
		return false
	}
	paths, _ := filepath.Glob(filepath.Join("/sys/bus/usb/devices", path+":*"))
	for _, dir := range paths {
		match := true
		for k, v := range map[string]string{"bInterfaceClass": "ff", "bInterfaceSubClass": "42", "bInterfaceProtocol": "01"} {
			field, e := os.ReadFile(filepath.Join(dir, k))
			if e != nil || !strings.EqualFold(strings.TrimSpace(string(field)), v) {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
