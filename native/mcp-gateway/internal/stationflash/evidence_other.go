//go:build !linux

package stationflash

func observeUSB(_ string, start Document) usbMonitor {
	start["usb_observation"], start["watched_usb_ports"] = "unavailable-on-host", []string{}
	return usbMonitor{}
}
