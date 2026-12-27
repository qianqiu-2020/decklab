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

func TestMacUSBInstanceChangesAttachmentWithReusedAddress(t *testing.T) {
	ctx := t.Context()
	db, _ := flashProbeFixture(t)
	dev := map[string]any{"port_path": []int{1, 2, 3}, "vendor_id": 13852, "product_id": 1, "usb_address": 7, "usb_serial": "SAME-BOARD"}
	scan := func(instance string) flashObservationRow {
		t.Helper()
		dev["usb_instance"] = instance
		observation, err := ObserveUSB(map[string]any{"device": dev})
		if err != nil {
			t.Fatal(err)
		}
		result, err := commitFlashSnapshot(ctx, db, []flashObservation{observation})
		if err != nil || result.Seen == nil || len(*result.Seen) != 1 {
			t.Fatal(result, err)
		}
		q := flashObservationRequest{Action: "get", TargetID: (*result.Seen)[0], RequirePresent: true}
		reply, err := observeFlashRegistry(ctx, db, q)
		if err != nil || reply.Target == nil {
			t.Fatal(reply, err)
		}
		return *reply.Target
	}
	first := scan("0000000000000001")
	again := scan("0000000000000001")
	next := scan("0000000000000002")
	if first.ID != again.ID || first.Generation != again.Generation || first.Generation == next.Generation {
		t.Fatal(first, again, next)
	}
	if _, err := observeFlashRegistry(ctx, db, flashObservationRequest{Action: "get", TargetID: first.ID, Generation: &first.Generation, RequirePresent: true}); err == nil {
		t.Fatal("old preview accepted after USB reconnect")
	}
	for _, bad := range []any{nil, "", 7, true, "0000000000000000", "000000000000000A", "    001122334455", "123456789abcdef", "00000000000000010"} {
		dev["usb_instance"] = bad
		if _, err := ObserveUSB(map[string]any{"device": dev}); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}
