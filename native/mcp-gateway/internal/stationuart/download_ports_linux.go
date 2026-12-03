package stationuart

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func usbPortNumbers(path string) []int {
	if !usbDeviceName.MatchString(path) {
		return nil
	}
	parts := strings.Split(strings.Replace(path, "-", ".", 1), ".")
	if len(parts) > 16 {
		return nil
	}
	numbers := make([]int, len(parts))
	for index, part := range parts {
		width := 8
		if index == 0 {
			width = 16
		}
		number, err := strconv.ParseUint(part, 10, width)
		if err != nil {
			return nil
		}
		numbers[index] = int(number)
	}
	return numbers
}

// Only a reciprocal sysfs peer links USB 2 and USB 3 addresses for one socket.
func linuxDownloadPorts(directory, usbPort string) ([][]int, error) {
	original := usbPortNumbers(usbPort)
	if !filepath.IsAbs(directory) || original == nil {
		return nil, errors.New("invalid sysfs USB port")
	}
	ports := [][]int{original}
	var hub, portName string
	if index := strings.LastIndexByte(usbPort, '.'); index >= 0 {
		hub = usbPort[:index]
		portName = hub + "-port" + usbPort[index+1:]
	} else {
		bus, rootPort, _ := strings.Cut(usbPort, "-")
		hub, portName = bus+"-0", "usb"+bus+"-port"+rootPort
	}

	interfaces, err := os.ReadDir(directory)
	if err != nil {
		return ports, nil
	}
	var matches []string
	for _, entry := range interfaces {
		match := usbInterfaceName.FindStringSubmatch(entry.Name())
		if match == nil || match[1] != hub {
			continue
		}
		path := filepath.Join(directory, entry.Name(), portName)
		if _, err := os.Lstat(path); err == nil {
			matches = append(matches, path)
		}
	}
	if len(matches) != 1 {
		return ports, nil
	}
	origin, err := filepath.EvalSymlinks(matches[0])
	if err != nil {
		return ports, nil
	}
	peer, err := filepath.EvalSymlinks(filepath.Join(origin, "peer"))
	if err != nil || peer == origin {
		return ports, nil
	}
	back, err := filepath.EvalSymlinks(filepath.Join(peer, "peer"))
	if err != nil || back != origin {
		return ports, nil
	}
	if companion := usbPeerPort(peer); companion != nil && !slices.Equal(original, companion) {
		ports = append(ports, companion)
	}
	return ports, nil
}

func usbPeerPort(peer string) []int {
	parent := usbInterfaceName.FindStringSubmatch(filepath.Base(filepath.Dir(peer)))
	if parent == nil {
		return nil
	}
	bus, hop, _ := strings.Cut(parent[1], "-")
	name := filepath.Base(peer)
	if hop == "0" {
		port, found := strings.CutPrefix(name, "usb"+bus+"-port")
		if found && !strings.Contains(port, ".") {
			return usbPortNumbers(bus + "-" + port)
		}
		return nil
	}
	port, found := strings.CutPrefix(name, parent[1]+"-port")
	if found && usbDeviceName.MatchString(parent[1]) && !strings.Contains(port, ".") {
		return usbPortNumbers(parent[1] + "." + port)
	}
	return nil
}
