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
