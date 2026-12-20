package stationshell

import (
	"slices"
	"strings"
)

// Hide the whole command. Splitting shell words on whitespace or matching a
// quoted password alone can disclose part of a passphrase or an expanded echo.
const HiddenWirelessCommand = "[已隐藏含无线凭据的命令及输出]"

// WirelessCredentials covers network preparation commands and their echoed
// forms in logs. It must never change the script sent to a board.
func WirelessCredentials(s string) bool {
	if strings.ContainsAny(s, "\x1b\r") {
		s = Clean([]byte(s))
	}
	s = strings.ToLower(s)
	if strings.Contains(s, "nmcli") &&
		(strings.Contains(s, "password") || strings.Contains(s, "passwd") ||
			strings.Contains(s, "psk") || strings.Contains(s, "wep-key") ||
			strings.Contains(s, "--show-secrets") || slices.Contains(strings.Fields(s), "-s")) {
		return true
	}
	return strings.Contains(s, "wpa_passphrase") ||
		strings.Contains(s, "wpa_cli") && strings.Contains(s, "set_network") &&
			(strings.Contains(s, "psk") || strings.Contains(s, "password") || strings.Contains(s, "wep_key"))
}

// WirelessPreview takes one complete record before truncation, so that a
// credential flag beyond the preview limit still protects the entire record.
func WirelessPreview(s string) string {
	if WirelessCredentials(s) {
		return HiddenWirelessCommand
	}
	return s
}
