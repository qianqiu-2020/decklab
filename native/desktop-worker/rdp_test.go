//go:build cgo

package main

import (
	"image/color"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRDPConfig(t *testing.T) {
	url := "rdp+ntlm-password://LAB%5Coperator:demo@example.test"
	for _, c := range []config{
		{URL: url + "?extra=1"}, {URL: url, Policy: "accept", Pin: strings.Repeat("0", 64)},
		{URL: url, USBRDP: "19"}, {URL: url, Transport: "usb"},
		{URL: url, Pin: strings.Repeat("0", 63)}, {URL: url, TextInput: "bad"},
		{URL: "rdp+ntlm-password://operator%00:demo@example.test"},
		{URL: url, Policy: "other"}, {URL: url, USBRDP: "a", Pin: strings.Repeat("d", 64)},
	} {
		if _, err := parseRDP(c); err == nil {
			t.Fatal("invalid RDP configuration accepted")
		}
	}
	for _, c := range []config{
		{URL: url}, {URL: url, Engine: "aardwolf"}, {URL: url, Engine: "freerdp", Pin: strings.Repeat("d", 64), Transport: "usb", USBRDP: "21"},
		{URL: url, Policy: "accept"},
	} {
		o, e := parseRDP(c)
		if e != nil || o.port != 3389 || o.host != "example.test" || o.domain != "LAB" || o.user != "operator" {
			t.Fatal("valid config lost")
		}
	}
}

func TestRDPCallbacksAndClipboard(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("test shared object is built on Linux")
	}
	lib := filepath.Join(t.TempDir(), "fixture.so")
	if b, err := exec.Command("cc", "-fPIC", "-shared", "-o", lib, "testdata/rdp_test_double.c").CombinedOutput(); err != nil {
		t.Fatalf("cc: %v %s", err, b)
	}
	c := config{URL: "rdp+ntlm-password://LAB%5Coperator:demo@example.test", TextInput: "clipboard"}
	options, err := parseRDP(c)
	if err != nil {
		t.Fatal(err)
	}
	f := newFrames()
	r, err := openBridge(c, options, f, lib)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.close)
	frame, err := f.screenshot()
	if err != nil {
		t.Fatal(err)
	}
	pixel(t, frame, 2, 2, color.RGBA{48, 144, 224, 255})
	if err := r.pointer(1, 1, 4, -2); err != nil {
		t.Fatal(err)
	}
	if err := r.text("中文", false); err != nil {
		t.Fatal(err)
	}
	if err := r.text("😀", true); err != nil {
		t.Fatal(err)
	}
	if s, ok, err := r.readClipboard(); err != nil || !ok || s != "中文" {
		t.Fatal("secret entered clipboard")
	}
	if k, err := r.liveKey("NumpadEnter", 0xff0d); err != nil || k.value != 0x11c {
		t.Fatal(k, err)
	}
	if k, err := r.liveKey("", 0x01004e2d); err != nil || k.value != 0x4e2d || !k.unicode {
		t.Fatal(k, err)
	}
	if _, err = r.liveKey("", 0x0100dfff); err == nil {
		t.Fatal("unpaired surrogate accepted")
	}
	if err := r.release(); err != nil {
		t.Fatal(err)
	}
}

func TestInstalledKeyboard(t *testing.T) {
	lib := os.Getenv("DECKLAB_TEST_FREERDP")
	if lib == "" {
		t.Skip("set DECKLAB_TEST_FREERDP to the reviewed library")
	}
	r, err := loadRDP(lib, newFrames())
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	for _, name := range []string{"v", "A", "F12", "Control_L", "Return", "Right", "Super_L"} {
		if _, err := r.namedKey(name); err != nil {
			t.Error(name)
		}
	}
	for code := range liveKeys {
		if _, err := r.liveKey(code, 0); err != nil {
			t.Error(code)
		}
	}
	for _, code := range []string{"KeyZ", "Digit0", "F12", "Numpad1", "Numpad9"} {
		if _, err := r.liveKey(code, 0); err != nil {
			t.Error(code)
		}
	}
}
