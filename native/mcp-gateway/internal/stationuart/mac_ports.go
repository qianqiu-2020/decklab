//go:build linux || darwin

package stationuart

import (
	"regexp"
	"strings"
)

// A USB UART has two BSD names. Only use the callout node, never its
// dial-in twin, a Bluetooth endpoint or the Mac's system debug console.
var macUSBSerial = regexp.MustCompile(`(?i)^cu\.(usbserial|usbmodem|usbuart|wchusbserial|slab_usbto(uart|serial)|silabs_cp210|ch34[0-9]|ch91[0-9]{2})[a-z0-9._+-]*$`)
var macCallout = regexp.MustCompile(`^/dev/cu\.[A-Za-z0-9_.+-]+$`)
var macPTY = regexp.MustCompile(`^/dev/ttys[0-9]+$`)

func macSerialDevice(directory, key, resolved string) bool {
	if directory == "/dev" {
		return macUSBSerial.MatchString(key) && resolved == "/dev/"+key
	}
	// An administrator can select other drivers or a private test PTY
	// by putting links to the desired devices in a separate directory.
	return macPTY.MatchString(resolved) || MacCallout(resolved)
}

// MacCallout also recognises drivers selected through a custom directory.
// Matching this path alone must not open the port.
func MacCallout(resolved string) bool {
	return macCallout.MatchString(resolved) &&
		!strings.HasPrefix(strings.ToLower(resolved), "/dev/cu.bluetooth-") &&
		resolved != "/dev/cu.debug-console" && resolved != "/dev/cu.wlan-debug"
}
