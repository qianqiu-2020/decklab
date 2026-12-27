//go:build cgo

package main

import (
	"encoding/json"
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
		{URL: url + "?autologon_confirm=0", Engine: "freerdp"},
		{URL: url + "?autologon_confirm=0&extra=1", Engine: "aardwolf"},
		{URL: url + "?autologon_confirm=1"},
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

func TestLegacyXrdpURL(t *testing.T) {
	for _, engine := range []string{"", "aardwolf"} {
		c := config{URL: "rdp+ntlm-password://LAB\\operator:demo@example.test:3390?autologon_confirm=0", Engine: engine}
		o, err := parseRDP(c)
		if err != nil || o.host != "example.test" || o.port != 3390 || o.domain != "LAB" || o.user != "operator" || o.pin != "" {
			t.Fatal("legacy xrdp endpoint or trust policy changed")
		}
	}
}

func TestNativeFailureReason(t *testing.T) {
	for _, tc := range []struct{ message, name, code string }{
		{"ERRCONNECT_WRONG_PASSWORD: private-input", "ERRCONNECT_WRONG_PASSWORD", "desktop-authentication-failed"},
		{"FREERDP_ERROR_ERRCONNECT_ACCOUNT_DISABLED: private-input", "ERRCONNECT_ACCOUNT_DISABLED", "desktop-authentication-failed"},
		{"ERRCONNECT_PASSWORD_EXPIRED: private-input", "ERRCONNECT_PASSWORD_EXPIRED", "desktop-authentication-failed"},
		{"certificate: endpoint mismatch; ERRCONNECT_TLS_CONNECT_FAILED: private-input", "certificate: endpoint mismatch", "desktop-certificate-rejected"},
		{"ERRCONNECT_CONNECT_TRANSPORT_FAILED: private-input", "ERRCONNECT_CONNECT_TRANSPORT_FAILED", "desktop-network-failed"},
		{"ERRCONNECT_DNS_ERROR: private-input", "ERRCONNECT_DNS_ERROR", "desktop-dns-failed"},
		{"ERRCONNECT_ACCOUNT_private-input", "", "desktop-authentication-failed"},
		{"private-input", "", "desktop-connection-failed"},
	} {
		d := failure(&config{Provider: "rdp"}, &nativeError{7, tc.message})
		raw, err := json.Marshal(d)
		name, _ := d["native_reason"].(string)
		if err != nil || name != tc.name || d["code"] != tc.code || d["native_code"] != "0x00000007" || strings.Contains(string(raw), "private-input") {
			t.Errorf("failed to preserve the safe diagnostic for %q", tc.name)
		}
	}
}

func TestRDPCallbacksAndClipboard(t *testing.T) {
	link, suffix := "-shared", ".so"
	switch runtime.GOOS {
	case "linux":
	case "darwin":
		link, suffix = "-dynamiclib", ".dylib"
	default:
		t.Skip("test shared object is built on Linux and macOS")
	}
	lib := filepath.Join(t.TempDir(), "fixture"+suffix)
	if b, err := exec.Command("cc", "-fPIC", link, "-o", lib, "testdata/rdp_test_double.c").CombinedOutput(); err != nil {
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
