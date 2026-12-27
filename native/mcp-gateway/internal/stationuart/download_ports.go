package stationuart

import (
	"errors"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

var usbDeviceName = regexp.MustCompile(`^[1-9][0-9]*-[1-9][0-9]*(?:\.[1-9][0-9]*)*$`)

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

// DownloadPorts preserves the physical path and accepts only reciprocal
// companion-port links reported by the host.
func DownloadPorts(port string) ([][]int, error) {
	if runtime.GOOS == "darwin" {
		return macDownloadPorts(port)
	}
	return linuxDownloadPorts("/sys/bus/usb/devices", port)
}

// The executor and USB inventory represent Apple's zero-based bus as 1..256.
// Only the verified address can select a download endpoint. A Type-C sibling
// may help find it later, but it cannot extend this list of trusted ports.
func macDownloadPorts(port string) ([][]int, error) {
	p := usbPortNumbers(port)
	if len(p) < 2 || len(p) > 8 || p[0] > 256 {
		return nil, errors.New("invalid macOS USB port")
	}
	return [][]int{p}, nil
}
