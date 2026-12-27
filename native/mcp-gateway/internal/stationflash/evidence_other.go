//go:build !linux && !darwin

package stationflash

import "context"

func observeUSB(_ context.Context, _, _ string, start Document) usbMonitor {
	start["usb_observation"], start["watched_usb_ports"] = "unavailable-on-host", []string{}
	return usbMonitor{}
}
