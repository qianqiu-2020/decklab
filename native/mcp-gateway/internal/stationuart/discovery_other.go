//go:build !linux

package stationuart

import "errors"

func linuxUSB(_ string) (linuxUSBInventory, error) {
	return linuxUSBInventory{}, errors.New("USB sysfs discovery requires Linux")
}

func linuxDownloadPorts(_, _ string) ([][]int, error) {
	return nil, errors.New("USB sysfs discovery requires Linux")
}
