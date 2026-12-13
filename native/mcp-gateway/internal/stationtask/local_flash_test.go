//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"testing"
)

func TestLocalFlashSerialAndSelector(t *testing.T) {
	dev := map[string]any{"usb_address": 7, "port_path": []int{2, 4}, "usb_serial": "板<&", "extra": "ignored"}
	c := map[string]any{"device": dev, "usb_link_speed": json.Number("4")}
	observation, e := ObserveUSB(c)
	if e != nil || observation.Selector != `{"port_path":[2,4],"usb_address":7,"usb_serial":"\u677f<&"}` || *observation.LinkSpeed != 4 {
		t.Fatal(observation, e)
	}
	for _, bad := range []any{0, false, 128, "5", nil} {
		dev["usb_address"] = bad
		if _, e := ObserveUSB(c); e == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	c["strong_serial"] = true
	c["serial_source"] = "eeprom"
	for _, serial := range []string{"0123456789ABCDEF", "none", "0000", "a b c", "ABC", "/evil", "S-89123"} {
		c["serial"] = serial
		id := map[string]any{"serialno": serial, "eeprom-serial": serial}
		c["identity"] = id
		if (StrongFlashSerial(c) != "") != (serial == "S-89123") {
			t.Fatal(serial)
		}
		delete(id, "eeprom-serial")
		if StrongFlashSerial(c) != "" {
			t.Fatal("missing eeprom")
		}
	}
}
