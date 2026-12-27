package stationpath

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ArchiveComponent follows the existing store's URL component encoding. Never
// permit a serial or its source label to become an arbitrary filesystem path.
func ArchiveComponent(serial, source string) (string, error) {
	if len(serial) > 100 || strings.TrimSpace(serial) == "" || strings.IndexFunc(serial, func(r rune) bool { return r < 32 }) >= 0 {
		return "", errors.New("invalid board serial")
	}
	var encoded strings.Builder
	for _, b := range []byte(strings.TrimSpace(serial)) {
		if b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || strings.IndexByte("-_.~", b) >= 0 {
			encoded.WriteByte(b)
		} else {
			fmt.Fprintf(&encoded, "%%%02X", b)
		}
	}
	name := encoded.String()
	if name == "." || name == ".." {
		name = strings.ReplaceAll(name, ".", "%2E")
	}
	switch source {
	case "eeprom-onie", "device-tree", "uboot-injected", "usb-link", "verified-correction", "verified-manual", "redfish":
		return name, nil
	case "soc-sysfs", "boot-marker":
	default:
		source = "unknown"
	}
	return filepath.Join("_provisional", source, name), nil
}
