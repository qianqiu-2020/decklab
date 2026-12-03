//go:build !windows

package stationuart

import "errors"

const nativeWindowsEnumeration = false

func windowsEnumerate() ([]Port, error) {
	return nil, errors.New("Windows UART discovery requires Windows")
}

func windowsUSB(_ bool) (windowsUSBInventory, error) {
	return windowsUSBInventory{}, errors.New("USB hub discovery requires Windows")
}
