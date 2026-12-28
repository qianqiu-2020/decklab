package stationboard

import (
	"testing"

	"decklab/mcp-gateway/internal/stationconfig"
)

func TestSerialDriverMacCallout(t *testing.T) {
	const dialin, callout = "/dev/tty.usbserial-fixture-7", "/dev/cu.usbserial-fixture-7"
	row := fixtureDriver("BOARD", dialin, "power", "reset", 1, 2)
	doc := object{"serial_drivers": []any{row}}
	revision := stationconfig.Digest(row)
	book, err := Compile(doc)
	if err != nil {
		t.Fatal(err)
	}
	c := book.Routes["BOARD"]["reset"]
	if c.Port != callout || c.Framing.Path != callout || len(book.Ports) != 1 || book.Ports[0] != callout ||
		c.Bus() != PortKey(dialin) || c.ProfileRevision != revision || row["port"] != dialin {
		t.Fatal("driver, framing, port reservation and unchanged saved binding must agree")
	}
	if CheckSerialDrivers(doc, dialin) == nil || CheckSerialDrivers(doc, callout) == nil {
		t.Fatal("driver and exclusions must agree on both Mac serial names")
	}
	doc["serial_drivers"] = []any{row, fixtureDriver("OTHER", callout, "power", "reset", 1, 2)}
	if CheckSerialDrivers(doc) == nil {
		t.Fatal("dial-in and callout names reserved the same slot twice")
	}
	doc["serial_drivers"] = []any{row}
	for _, prefix := range []string{"/dev/tty.", "/dev/cu."} {
		for _, name := range []string{"Bluetooth-Incoming-Port", "debug-console", "wlan-debug", "DEBUG-CONSOLE"} {
			row["port"] = prefix + name
			if CheckSerialDrivers(doc) == nil {
				t.Errorf("accepted reserved Mac endpoint %s", row["port"])
			}
		}
	}
}

func TestMacPortKeyMergesDialinAndCallout(t *testing.T) {
	if PortKey("/dev/cu.fixture-1") != PortKey("/dev/tty.fixture-1") ||
		PortKey("/dev/cu.fixture-1") == PortKey("/dev/cu.fixture-2") {
		t.Fatal("dial-in and callout ports must have the same control and exclusion key")
	}
}
