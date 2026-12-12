package stationflash

import "strings"

// CommandWrites classifies a normalized command, independently of its execution outcome.
func CommandWrites(wire string) string {
	verb, _, _ := strings.Cut(strings.ToLower(wire), ":")
	verb, _, _ = strings.Cut(verb, " ")
	switch verb {
	case "flash", "erase", "format", "wipe", "resize", "create-logical-partition", "delete-logical-partition", "set_active", "set-active", "oem":
		return "possible"
	case "stage", "continue", "getvar", "wait-usb", "download", "reboot", "reboot-bootloader":
		return "none"
	}
	return "unknown"
}

// SequenceStorageWrites covers the entire plan, including commands beyond the receipt preview.
func SequenceStorageWrites(script string) string {
	verdict := "none"
	for _, line := range strings.Split(script, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		switch CommandWrites(strings.TrimPrefix(line, "fastboot ")) {
		case "possible":
			return "possible"
		case "unknown":
			verdict = "unknown"
		}
	}
	return verdict
}
