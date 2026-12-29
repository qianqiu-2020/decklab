package flashplan

import "testing"

func TestUSBReaderHasNoWritePath(t *testing.T) {
	_, k1 := diskK1Fixture()
	k3 := gptProbe(t, 512)
	k3.vars["version-bootloader"] = "U-Boot 2022.10" + stockRAMVersion
	k3.vars["version-IC"] = "K3"
	k3.vars["physical-serial"] = "BOARD-2"
	request := USBIdentityRequest{Version: 1, Device: DeviceSelector{VendorID: 0x361c, USBAddress: 7, PortPath: []int{2, 1}}}
	for _, probe := range []struct {
		dev  Device
		want string
	}{{k1, "BOARD-1"}, {k3, "BOARD-2"}} {
		closed := false
		got, err := ReadUSBIdentity(request, func(s DeviceSelector) (*Session, error) {
			return &Session{Device: probe.dev, Close: func() { closed = true }}, nil
		})
		if err != nil || !closed || got["serial"] != probe.want || len(got["digest"].(string)) != 64 || got["mac"] == nil {
			t.Fatalf("read: %v %v", got, err)
		}
	}
	for _, selector := range []DeviceSelector{{}, {VendorID: 0x361c, PortPath: []int{1}}, {VendorID: 1, PortPath: []int{1}, USBAddress: 7}} {
		request.Device = selector
		if _, err := ReadUSBIdentity(request, func(s DeviceSelector) (*Session, error) { t.Fatal("opened invalid selector"); return nil, nil }); err == nil {
			t.Fatal("invalid selector")
		}
	}
}

func TestUSBIdentityReportsK3EEPROMPriority(t *testing.T) {
	for _, tc := range []struct{ field, want string }{
		{"SSD", "eeprom:SSD"}, {"USB", "eeprom:USB"}, {"UFS", "eeprom:UFS"}, {"MMC", "eeprom:MMC"},
		{"", "eeprom-unset"}, {"OTHER", "eeprom-unrecognized"},
	} {
		d := gptProbe(t, 512)
		d.vars["version-bootloader"] = "U-Boot 2022.10" + stockRAMVersion
		d.vars["version-IC"], d.vars["physical-serial"], d.vars["test-priority"] = "K3", "BOARD-2", tc.field
		request := USBIdentityRequest{Version: 1, Device: DeviceSelector{VendorID: 0x361c, USBAddress: 7, PortPath: []int{2, 1}}}
		got, err := ReadUSBIdentity(request, func(DeviceSelector) (*Session, error) {
			return &Session{Device: d, Close: func() {}}, nil
		})
		if err != nil || got["priority_source"] != tc.want || got["serial"] != "BOARD-2" || got["mac"] != "00:01:02:03:04:05" {
			t.Errorf("field %q: got %v, err %v", tc.field, got, err)
		}
	}
}
