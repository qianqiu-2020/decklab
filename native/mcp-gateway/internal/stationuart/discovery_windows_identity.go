package stationuart

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	usbInstanceID  = regexp.MustCompile(`(?i)VID_([0-9a-f]{4})(?:&PID_([0-9a-f]{4}))?(?:&MI_([0-9]{2}))?(?:\\(.*))?`)
	ftdiInstanceID = regexp.MustCompile(`(?i)VID_([0-9a-f]{4})\+PID_([0-9a-f]{4})(?:\+([\p{L}\p{N}_]+))?`)
	usbLocation    = regexp.MustCompile(`USBROOT\(([0-9]+)\)|#USB\(([\p{L}\p{N}_]+)\)`)
	usbSerial      = regexp.MustCompile(`^[\p{L}\p{N}_]+$`)
)

func decimalUSBID(hex string) string {
	if value, err := strconv.ParseUint(hex, 16, 16); err == nil && value != 0 {
		return strconv.FormatUint(value, 10)
	}
	return ""
}

func windowsDriverIdentity(device string, lookup func(string) ([]WindowsPort, error)) ([3]uint64, bool) {
	if !comName.MatchString(device) {
		return [3]uint64{}, false
	}
	rows, err := lookup(device)
	if err != nil || len(rows) != 1 || !strings.EqualFold(device, rows[0].Device) || rows[0].HardwareID == "" {
		return [3]uint64{}, false
	}
	ports, err := windowsSnapshot(rows)
	if err != nil || len(ports) != 1 {
		return [3]uint64{}, false
	}
	return ports[0].Identity, true
}

// usbParentSerial follows at most six parent nodes in the same USB device. A
// generated instance ID can be retained as a fallback, but a hub's serial never
// identifies the attached adapter.
func usbParentSerial(vendor, product string, next func() (string, error)) (string, error) {
	fallback := ""
	for range 6 {
		instance, err := next()
		if err != nil {
			return "", err
		}
		parent := usbInstanceID.FindStringSubmatch(instance)
		if parent == nil {
			break
		}
		vid, pid := decimalUSBID(parent[1]), decimalUSBID(parent[2])
		if vid != "" && pid != "" {
			if vid != vendor || pid != product {
				break
			}
			if usbSerial.MatchString(parent[4]) {
				return parent[4], nil
			}
		}
		fallback = parent[4]
	}
	return fallback, nil
}

// A saved Windows attachment hashes the previous collector's textual USB
// descriptor, including the presence of an empty SER field. Keep that
// representation while moving retrieval of the fields to SetupAPI in Go.
func windowsPortIdentity(device, id string, location *string, interfaceSuffix *string, nextParent func() (string, error)) (WindowsPort, error) {
	port := WindowsPort{Device: device, HardwareID: id}
	var vid, pid, suffix string
	var hasLocation, hasSerial bool
	switch {
	case strings.HasPrefix(id, "USB"):
		if parts := usbInstanceID.FindStringSubmatch(id); parts != nil {
			vid, pid = parts[1], parts[2]
			if parts[3] != "" {
				*interfaceSuffix = strings.TrimLeft(parts[3], "0")
				if *interfaceSuffix == "" {
					*interfaceSuffix = "0"
				}
			}
			port.Serial, hasSerial = parts[4], true
			if !usbSerial.MatchString(port.Serial) {
				var err error
				port.Serial, err = usbParentSerial(decimalUSBID(vid), decimalUSBID(pid), nextParent)
				if err != nil {
					return WindowsPort{}, err
				}
			}
		}
		if location != nil {
			if *interfaceSuffix != "" {
				suffix = ":x." + *interfaceSuffix
			}
			port.Location = legacyUSBLocation(*location) + suffix
			hasLocation = port.Location != ""
		}
	case strings.HasPrefix(id, "FTDIBUS"):
		if parts := ftdiInstanceID.FindStringSubmatch(id); parts != nil {
			vid, pid, port.Serial = parts[1], parts[2], parts[3]
			hasSerial = port.Serial != ""
		}
	default:
		return port, nil
	}
	port.Vendor, port.Product = decimalUSBID(vid), decimalUSBID(pid)
	v, _ := strconv.ParseUint(vid, 16, 16)
	p, _ := strconv.ParseUint(pid, 16, 16)
	port.HardwareID = fmt.Sprintf("USB VID:PID=%04X:%04X", v, p)
	if hasSerial {
		port.HardwareID += " SER=" + port.Serial
	}
	if hasLocation {
		port.HardwareID += " LOCATION=" + port.Location
	}
	return port, nil
}

func legacyUSBLocation(path string) string {
	var result strings.Builder
	segments := 0
	for _, match := range usbLocation.FindAllStringSubmatch(path, -1) {
		if match[1] != "" {
			if root, err := strconv.ParseUint(match[1], 10, 32); err == nil {
				result.WriteString(strconv.FormatUint(root+1, 10))
			}
		} else {
			if segments < 2 {
				result.WriteByte('-')
			} else {
				result.WriteByte('.')
			}
			result.WriteString(match[2])
		}
		segments++
	}
	return result.String()
}
