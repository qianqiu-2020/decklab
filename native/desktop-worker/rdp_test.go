//go:build cgo

package main

import (
	"context"
	"encoding/json"
	"image/color"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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

func TestFirstFrameTimeout(t *testing.T) {
	timeout := make(chan time.Time)
	close(timeout)
	err := new(rdp).waitFirstFrame(newFrames(), timeout)
	d := failure(&config{Provider: "rdp"}, err)
	if d["code"] != "desktop-connection-timeout" || d["stage"] != "connect" || d["native_reason"] != nil {
		t.Fatal("a first-frame timeout is not a native rejection")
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

func buildRDPFixture(t *testing.T, root string, trace bool) string {
	t.Helper()
	cc, link, name := "cc", "-shared", "libdecklab-freerdp.so"
	switch runtime.GOOS {
	case "linux":
	case "darwin":
		link, name = "-dynamiclib", "libdecklab-freerdp.dylib"
	case "windows":
		cc, name = os.Getenv("CC"), "decklab-freerdp.dll"
		if cc == "" {
			cc = "gcc"
		}
	default:
		t.Skip("no test library for this platform")
	}
	lib := filepath.Join(root, "_internal", "desktop-runtime", "freerdp", name)
	if err := os.MkdirAll(filepath.Dir(lib), 0700); err != nil {
		t.Fatal(err)
	}
	args := []string{"-fPIC", link, "-DDECKLAB_RDP_BUILD", "-o", lib, "testdata/rdp_test_double.c"}
	if trace {
		args = append(args, "-DTRACE_LIVE")
	}
	if b, err := exec.Command(cc, args...).CombinedOutput(); err != nil {
		t.Fatalf("cc: %v %s", err, b)
	}
	return lib
}

func TestRDPLiveUnicodeKeysyms(t *testing.T) {
	r := new(rdp)
	// noVNC tags Unicode characters from keyboards without a physical key code.
	for _, value := range []uint32{'中', '，', '－', '！', 'Ａ'} {
		k, err := r.liveKey("Unidentified", 0x01000000|value)
		if err != nil || k.value != value || !k.unicode {
			t.Fatalf("U+%04X: %+v %v", value, k, err)
		}
	}
	for _, sym := range []uint32{0xff0d, 0xffe1, 0x01000000, 0x0100d800, 0x01010000, 0x0200ff0c} {
		if _, err := r.liveKey("Unidentified", sym); err == nil {
			t.Fatalf("accepted unsupported keysym %#x", sym)
		}
	}
}

func TestRDPStartTimeout(t *testing.T) {
	lib := buildRDPFixture(t, t.TempDir(), false)
	c := config{Provider: "rdp", URL: "rdp+ntlm-password://LAB%5Coperator:demo@timeout.test"}
	opts, err := parseRDP(c)
	if err != nil {
		t.Fatal(err)
	}
	_, err = openBridge(c, opts, newFrames(), lib)
	d := failure(&c, err)
	if d["code"] != "desktop-connection-timeout" || d["stage"] != "connect" || d["native_code"] != nil {
		t.Fatal("bridge wait expired before the server gave a native response")
	}
}

func TestRDPCallbacksAndClipboard(t *testing.T) {
	lib := buildRDPFixture(t, t.TempDir(), false)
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
	// The ABI fixture echoes UTF-16 code units, including the peer's line endings.
	for _, text := range []string{"中文 🐧\n第二行\n", "中文 🐧\r\n第二行\r\n"} {
		if err := r.writeClipboard(text); err != nil {
			t.Fatal(err)
		}
		if got, ok, err := r.readClipboard(); err != nil || !ok || got != text {
			t.Fatalf("clipboard: got %q, available=%t, err=%v, want %q", got, ok, err, text)
		}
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

// Exercise stdin EOF in the real command loop. Only the native SDK is a
// fixture, which reports the calls it saw before the worker unloaded it.
func TestRDPLostCollector(t *testing.T) {
	root := t.TempDir()
	buildRDPFixture(t, root, true)
	worker := filepath.Join(root, "worker")
	if runtime.GOOS == "windows" {
		worker += ".exe"
	}
	if b, err := exec.Command("go", "build", "-buildvcs=false", "-o", worker, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, b)
	}
	const held = `{"id":1,"config":{"provider":"rdp","secret_url":"rdp+ntlm-password://LAB%5Coperator:demo@example.test"}}
{"id":2,"action":"start_live"}
{"id":3,"action":"live_input","input":{"type":"key","code":"ShiftLeft","keysym":65505,"down":true}}
{"id":4,"action":"live_input","input":{"type":"pointer","x":1,"y":1,"buttons":1}}
`
	for _, phase := range []string{"eof", "stop_live"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, worker, "--desktop-worker")
			requests := held
			if phase == "stop_live" {
				requests += `{"id":5,"action":"stop_live"}` + "\n"
			}
			cmd.Stdin = strings.NewReader(requests)
			var trace strings.Builder
			cmd.Stderr = &trace
			replies, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(replies), `"release_confirmed":true`) != (phase == "stop_live") {
				t.Fatal("unexpected live release receipt")
			}
			if got := trace.String(); got != "shift left release close" {
				t.Fatalf("expected one release before disconnect, got %q", got)
			}
		})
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
