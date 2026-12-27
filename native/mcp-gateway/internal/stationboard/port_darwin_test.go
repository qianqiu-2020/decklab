package stationboard

import "testing"

func TestMacPortKeyMergesDialinAndCallout(t *testing.T) {
	if PortKey("/dev/cu.fixture-1") != PortKey("/dev/tty.fixture-1") ||
		PortKey("/dev/cu.fixture-1") == PortKey("/dev/cu.fixture-2") {
		t.Fatal("dial-in and callout ports must have the same control and exclusion key")
	}
}
