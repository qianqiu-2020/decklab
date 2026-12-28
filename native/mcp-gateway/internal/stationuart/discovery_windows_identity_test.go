package stationuart

import (
	"errors"
	"testing"
)

func TestSetupAPIPortFingerprintsKeepPreviousWindowsAttachments(t *testing.T) {
	usbPath := `PCIROOT(0)#PCI(1400)#USBROOT(0)#USB(4)#USB(2)`
	legacyInterface := ""
	for _, tc := range []struct {
		id       string
		location *string
		parents  []string
		want     WindowsPort
	}{
		{`USB\VID_1A86&PID_7523\USB42`, &usbPath, nil, WindowsPort{Device: "COM3", Vendor: "6790", Product: "29987", Serial: "USB42", Location: "1-4.2", HardwareID: "USB VID:PID=1A86:7523 SER=USB42 LOCATION=1-4.2"}},
		{`USB\VID_0403&PID_6011&MI_02\6&3AA&0&0002`, &usbPath, []string{`USB\VID_0403&PID_6011\FT01`}, WindowsPort{Device: "COM3", Vendor: "1027", Product: "24593", Serial: "FT01", Location: "1-4.2:x.2", HardwareID: "USB VID:PID=0403:6011 SER=FT01 LOCATION=1-4.2:x.2"}},
		{`USB\VID_1A86&PID_7523\7&AA&0&3`, &usbPath, []string{`USB\VID_05E3&PID_0608\HUB`}, WindowsPort{Device: "COM3", Vendor: "6790", Product: "29987", Location: "1-4.2:x.2", HardwareID: "USB VID:PID=1A86:7523 SER= LOCATION=1-4.2:x.2"}},
		{`FTDIBUS\VID_0403+PID_6001+FT67A\0000`, nil, nil, WindowsPort{Device: "COM3", Vendor: "1027", Product: "24577", Serial: "FT67A", HardwareID: "USB VID:PID=0403:6001 SER=FT67A"}},
		{`ACPI\PNP0501\1`, nil, nil, WindowsPort{Device: "COM3", HardwareID: `ACPI\PNP0501\1`}},
	} {
		port, err := windowsPortIdentity("COM3", tc.id, tc.location, &legacyInterface, func() (string, error) {
			if len(tc.parents) == 0 {
				return "", nil
			}
			parent := tc.parents[0]
			tc.parents = tc.parents[1:]
			return parent, nil
		})
		if err != nil || port != tc.want {
			t.Errorf("%s: got %#v / %v, want %#v", tc.id, port, err, tc.want)
		}
	}
}

func TestSetupAPIParentTraversalPropagatesAnIncompleteSnapshot(t *testing.T) {
	disconnect := errors.New("device removed")
	var suffix string
	_, err := windowsPortIdentity("COM3", `USB\VID_0403&PID_6011&MI_00\7&AA&0&0`, nil, &suffix,
		func() (string, error) { return "", disconnect })
	if !errors.Is(err, disconnect) {
		t.Fatal(err)
	}
}

func TestWindowsDriverIdentityFollowsLiveCOMOwner(t *testing.T) {
	original := WindowsPort{Device: "COM11", HardwareID: "USB\\VID_1234&PID_5678\\A", Location: "USBROOT(0)#USB(2)"}
	rows := []WindowsPort{original}
	var lookupErr error
	lookup := func(name string) ([]WindowsPort, error) {
		if name != "COM11" && name != "com11" {
			t.Fatalf("invalid COM name reached SetupAPI: %q", name)
		}
		return rows, lookupErr
	}
	id, ok := windowsDriverIdentity("com11", lookup)
	if !ok || id == ([3]uint64{}) {
		t.Fatal("live COM instance not recognized")
	}
	if same, ok := windowsDriverIdentity("COM11", lookup); !ok || same != id {
		t.Fatal("case alias changed identity")
	}
	replaced, moved := original, original
	replaced.HardwareID = "USB\\VID_1234&PID_5678\\B"
	moved.Location = "USBROOT(0)#USB(4)"
	for _, other := range []WindowsPort{replaced, moved} {
		rows = []WindowsPort{other}
		if next, ok := windowsDriverIdentity("COM11", lookup); !ok || next == id {
			t.Fatal("replaced or moved COM adapter inherited the previous driver revision")
		}
	}
	for _, rows = range [][]WindowsPort{nil, {original, replaced}, {original, original}, {{Device: "COM11"}}, {{Device: "COM12", HardwareID: original.HardwareID}}} {
		if _, ok := windowsDriverIdentity("COM11", lookup); ok {
			t.Fatal("absent, ambiguous or incomplete COM mapping accepted")
		}
	}
	rows, lookupErr = []WindowsPort{original}, errors.New("enumeration interrupted")
	for _, name := range []string{"COM11", "", "COM0", "COM01", "COM123456789", "/dev/ttyUSB0"} {
		if _, ok := windowsDriverIdentity(name, lookup); ok {
			t.Fatalf("invalid name or interrupted lookup accepted for %q", name)
		}
	}
}
