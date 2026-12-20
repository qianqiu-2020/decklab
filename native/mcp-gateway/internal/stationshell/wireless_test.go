package stationshell

import (
	"strings"
	"testing"
)

func TestWirelessPreview(t *testing.T) {
	for _, s := range []string{
		"nmcli device wifi connect \"sample\" password \"two words\"",
		"sudo /usr/bin/nmcli d wifi connect test password 'a'\\''b'",
		"NMCLI con modify test wifi-sec.psk sample",
		"nmcli --show-secrets connection show",
		"nmcli -s connection show", "wpa_cli set_network 0 wep_key0 example",
		"nmcli device wifi connect test \\\n password fixture",
		"\x1b[36mnmcli\x1b[0m connection modify test 802-11-wireless-security.psk example",
		"wpa_passphrase sample fixture", "wpa_cli set_network 0 psk example",
		"nmcli dev status\nwpa_passphrase sample fixture",
		"printf before; nmcli device wifi connect sample password " + strings.Repeat("x", 9000),
	} {
		if WirelessPreview(s) != HiddenWirelessCommand {
			t.Fatal("wireless command visible")
		}
	}
	for _, s := range []string{"nmcli device status", "nmcli radio wifi on", "systemctl start NetworkManager", "echo password", "printf sample"} {
		if WirelessPreview(s) != s {
			t.Fatalf("ordinary command lost: %s", s)
		}
	}
}
