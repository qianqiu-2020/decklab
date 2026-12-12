package stationuart

import (
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"reflect"
	"strings"
	"testing"
)

func testTLV(serials ...string) string {
	b := []byte("TlvInfo\x00\x01\x00\x00")
	for _, v := range serials {
		b = append(append(b, 0x23, byte(len(v))), v...)
	}
	b = append(b, 0xfe, 4)
	binary.BigEndian.PutUint16(b[9:11], uint16(len(b)+4-11))
	b = binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
	return hex.EncodeToString(b)
}
func TestProbeEEPROM(t *testing.T) {
	for _, v := range []struct {
		raw, want string
		present   bool
	}{
		{testTLV("fixture-123"), "fixture-123", true}, {testTLV("A", "B"), "", true}, {testTLV(), "", true},
		{testTLV("a b"), "", true}, {testTLV("板号"), "", true}, {testTLV(strings.Repeat("x", 33)), "", true},
		{testTLV("A")[:34], "", false}, {strings.Replace(testTLV("X"), "58", "59", 1), "", false}, {"12f", "", false},
	} {
		if s, p := ONIESerial(v.raw); s != v.want || p != v.present {
			t.Fatal("unexpected EEPROM result")
		}
	}
}
func TestProbeIdentity(t *testing.T) {
	tag := testTLV("fixture-123")
	msg := "HOST=demo\nSERIAL=original\nMODEL=sample\nSSHD=inactive\nEEPROM_HEX=" + tag + "\nIP=eth0 192.0.2.1/24\nIP=br0 192.0.2.1/24\nIP=lo 127.0.0.1/8\nOS_ID=\"Debian\"\n"
	info, e, err := ParseProbe(msg, false)
	if err != nil || e.EEPROM != "fixture-123" || strings.Contains(info["raw"].(string), tag) || info["os_id"] != "debian" || !reflect.DeepEqual(info["ips"], []string{"eth0 192.0.2.1/24"}) || SelectIdentity(e).Source != "eeprom-onie" {
		t.Fatal("identity error", err)
	}
	for _, p := range []string{"", msg + "HOST=other", msg + "EEPROM_HEX=xx", "SERIAL=BAD"} {
		if _, _, err := ParseProbe(p, false); err == nil {
			t.Fatal("accepted invalid standard probe")
		}
	}
	if info, _, err := ParseProbe("HOST=guest\n__SD_PROBE_EXIT=0\n", true); err != nil || info["identified"] != false {
		t.Fatal("metadata only rejected")
	}
	for _, p := range []string{"SERIAL=example", "SERIAL=example\n__SD_PROBE_EXIT=1", "__SD_PROBE_EXIT=0\n__SD_PROBE_EXIT=0"} {
		if _, _, err := ParseProbe(p, true); err == nil {
			t.Fatal("accepted unverified probe")
		}
	}
	for _, id := range []string{"unknown", "0xF00f", "FFFFFFFF", "0123456789abcdef", "bad\x00serial", strings.Repeat("x", 101)} {
		if UsableSerial(id) {
			t.Fatal("placeholder identity")
		}
	}
	for v, want := range map[string]string{"000000000000000a": "000000000000000A", "0000000000000000": "", "007FFFFFFFFFFFFF": "", "0080000000000000": "", "1": ""} {
		if NormalizeSoC(v, "spacemit socs", "K1-6370") != want {
			t.Fatal("invalid chip identity")
		}
	}
}
