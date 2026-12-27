//go:build decklab_registry_slice

package stationcore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSerialStatusUSBWarnings(t *testing.T) {
	root, udev := t.TempDir(), t.TempDir()
	for _, item := range []struct{ port, product, driver, dev string }{
		{"1-1.3", "1a86/7523/264", "usbfs", "189:3"},
		{"1-2", "403/6001/0600", "", "189:4"},
		{"1-3", "403/6001/0600", "ftdi_sio", "189:5"},
		{"1-4", "0000/0000/0600", "", "189:6"},
	} {
		iface := filepath.Join(root, item.port+":1.0")
		if os.Mkdir(iface, 0700) != nil || os.Mkdir(filepath.Join(root, item.port), 0700) != nil {
			t.Fatal("USB fixture")
		}
		content := "PRODUCT=" + item.product + "\n"
		if item.driver != "" {
			content += "DRIVER=" + item.driver + "\n"
		}
		if os.WriteFile(filepath.Join(iface, "uevent"), []byte(content), 0600) != nil || os.WriteFile(filepath.Join(root, item.port, "dev"), []byte(item.dev), 0600) != nil {
			t.Fatal("USB fixture")
		}
	}
	if e := os.WriteFile(filepath.Join(udev, "c189:3"), []byte("E:BRLTTY_BRAILLE_DRIVER=example\n"), 0600); e != nil {
		t.Fatal(e)
	}
	warnings := usbSerialWarnings(root, udev)
	if len(warnings) != 2 || warnings[0]["brltty_rule"] != true || warnings[1]["chip"] != "FTDI FT232" {
		t.Fatal(warnings)
	}
}
