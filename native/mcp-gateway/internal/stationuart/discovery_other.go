//go:build !linux

package stationuart

import "errors"

func linuxSnapshot(_ string, _ []string) ([]Port, error) {
	return nil, errors.New("Linux UART discovery requires Linux")
}

func linuxMatch(_, _ string, _ [3]uint64) (bool, error) {
	return false, errors.New("Linux UART discovery requires Linux")
}

func linuxUSB(_ string) (linuxUSBInventory, error) {
	return linuxUSBInventory{}, errors.New("USB sysfs discovery requires Linux")
}

func linuxDownloadPorts(_, _ string) ([][]int, error) {
	return nil, errors.New("USB sysfs discovery requires Linux")
}
