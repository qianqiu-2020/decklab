//go:build cgo

package main

/*
#cgo linux LDFLAGS: -ldl
#include "bridge.h"
*/
import "C"

import (
	"context"
	"encoding/hex"
	"image"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/cgo"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

type rdp struct {
	driver   *C.desktop_bridge
	callback cgo.Handle
	tunnel   *relay
	paste    bool
}

type options struct {
	host, user, password, domain, pin string
	port, width, height               int
}

func parseRDP(c config) (options, error) {
	var o options
	if c.Engine != "" && c.Engine != "freerdp" && c.Engine != "aardwolf" || len(c.URL) > 16384 || c.USBVNC != nil {
		return o, errConfig
	}
	// Existing configurations may use a literal domain separator.
	u, err := url.Parse(strings.ReplaceAll(c.URL, "\\", "%5C"))
	if err != nil || u.Scheme != "rdp+ntlm-password" || u.Hostname() == "" || u.Path != "" && u.Path != "/" ||
		u.Fragment != "" || u.ForceQuery || u.User == nil {
		return o, errConfig
	}
	// Older xrdp profiles used this switch for aardwolf's extra login
	// confirmation. FreeRDP handles logon itself. Keep its TLS checks intact.
	if u.RawQuery != "" && (c.Engine == "freerdp" || u.RawQuery != "autologon_confirm=0") {
		return o, errConfig
	}
	o.host, o.user = u.Hostname(), u.User.Username()
	o.password, _ = u.User.Password()
	if at := strings.LastIndexByte(o.user, '\\'); at >= 0 {
		o.domain, o.user = o.user[:at], o.user[at+1:]
	}
	if o.user == "" {
		return o, errConfig
	}
	for _, s := range []string{o.host, o.user, o.password, o.domain} {
		if strings.IndexByte(s, 0) >= 0 || !utf8.ValidString(s) || utf8.RuneCountInString(s) > 4096 {
			return o, errConfig
		}
	}
	o.port, o.width, o.height = 3389, 1280, 800
	if u.Port() != "" {
		o.port, err = strconv.Atoi(u.Port())
		if err != nil || o.port < 1 || o.port > 65535 {
			return o, errConfig
		}
	}
	if c.Width != nil {
		o.width = *c.Width
	}
	if c.Height != nil {
		o.height = *c.Height
	}
	if o.width < 64 || o.height < 64 || o.width > 4096 || o.height > 4096 {
		return o, errConfig
	}
	if c.TextInput != "" && c.TextInput != "unicode" && c.TextInput != "clipboard" {
		return o, errConfig
	}
	if c.Pin != "" {
		if len(c.Pin) != 64 || c.Policy != "" {
			return o, errConfig
		}
		if _, err := hex.DecodeString(c.Pin); err != nil {
			return o, errConfig
		}
		o.pin = strings.ToLower(c.Pin)
	} else if c.Policy != "" {
		if c.Policy != "accept" {
			return o, errConfig
		}
		o.pin = "accept-current"
	}
	if c.USBRDP != "" {
		if !transportID(c.USBRDP) || c.Pin == "" || c.Transport != "" && c.Transport != "usb" {
			return o, errConfig
		}
	} else if c.Transport != "" || len(c.Handover) != 0 {
		return o, errConfig
	}
	return o, nil
}

func libraryPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", errRuntime
	}
	name := "libdecklab-freerdp.so"
	switch runtime.GOOS {
	case "windows":
		name = "decklab-freerdp.dll"
	case "darwin":
		name = "libdecklab-freerdp.dylib"
	}
	return filepath.Join(filepath.Dir(exe), "_internal", "desktop-runtime", "freerdp", name), nil
}

func openRDP(c config, f *frames) (transport, error) {
	o, err := parseRDP(c)
	if err != nil {
		return nil, err
	}
	path, err := libraryPath()
	if err != nil {
		return nil, err
	}
	return openBridge(c, o, f, path)
}

func loadRDP(path string, f *frames) (*rdp, error) {
	p := C.CString(path)
	defer C.free(unsafe.Pointer(p))
	d := C.bridge_load(p)
	if d == nil {
		return nil, errRuntime
	}
	return &rdp{driver: d, callback: cgo.NewHandle(f)}, nil
}

func openBridge(c config, o options, f *frames, path string) (transport, error) {
	r, err := loadRDP(path, f)
	if err != nil {
		return nil, err
	}
	r.paste = c.TextInput == "clipboard"
	ok := false
	defer func() {
		if !ok {
			r.close()
		}
	}()
	if c.USBRDP != "" {
		tunnel, err := newRelay(c.USBRDP, o.port, c.Handover)
		if err != nil {
			return nil, err
		}
		r.tunnel = tunnel
		o.host = "127.0.0.1"
		o.port = tunnel.listener.Addr().(*net.TCPAddr).Port
	}
	if !r.init(o) {
		return nil, errRuntime
	}
	timeout := time.After(25 * time.Second)
	if C.bridge_start(r.driver, 20000) != 1 {
		return nil, r.failure()
	}
	if err := r.waitFirstFrame(f, timeout); err != nil {
		return nil, err
	}
	ok = true
	return r, nil
}

func (r *rdp) waitFirstFrame(f *frames, timeout <-chan time.Time) error {
	select {
	case <-f.changed:
		if f.bounds().Empty() {
			return r.failure()
		}
		return nil
	case <-timeout:
		// The bridge started successfully but the server hasn't painted.
		// Its last native error does not describe this local deadline.
		return context.DeadlineExceeded
	}
}

func (r *rdp) init(o options) bool {
	v := C.dl_rdp_options{
		size: C.sizeof_dl_rdp_options, abi_version: C.DL_RDP_ABI_VERSION,
		hostname: C.CString(o.host), username: C.CString(o.user), password: C.CString(o.password),
		domain: C.CString(o.domain), certificate_sha256: C.CString(o.pin),
		port: C.uint32_t(o.port), width: C.uint32_t(o.width), height: C.uint32_t(o.height),
	}
	defer C.free(unsafe.Pointer(v.hostname))
	defer C.free(unsafe.Pointer(v.username))
	defer C.free(unsafe.Pointer(v.password))
	defer C.free(unsafe.Pointer(v.domain))
	defer C.free(unsafe.Pointer(v.certificate_sha256))
	ok := C.bridge_init(r.driver, &v, C.uintptr_t(r.callback)) != 0
	clear(unsafe.Slice((*byte)(unsafe.Pointer(v.password)), len(o.password)))
	return ok
}

func (r *rdp) failure() error {
	var reason [2048]C.char
	code := C.bridge_error(r.driver, &reason[0], C.uint32_t(len(reason)))
	message := C.GoString(&reason[0])
	if code == 0 && message == C.DL_RDP_START_TIMEOUT {
		return context.DeadlineExceeded
	}
	return &nativeError{uint32(code), message}
}

//export desktopClosed
func desktopClosed(user C.uintptr_t) { cgo.Handle(user).Value().(*frames).close() }

//export desktopPaint
func desktopPaint(user C.uintptr_t, pixels *C.uint8_t, width, height, stride, x, y, w, h C.uint32_t, generation C.uint64_t) {
	f := cgo.Handle(user).Value().(*frames)
	if pixels == nil || !validSize(int(width), int(height)) || stride < width*4 || stride > width*4+256 ||
		x >= width || y >= height || w == 0 || h == 0 || w > width-x || h > height-y {
		f.close()
		return
	}
	src := unsafe.Slice((*byte)(unsafe.Pointer(pixels)), int(stride)*int(height))
	box := image.Rect(int(x), int(y), int(x+w), int(y+h))
	err := f.paint(int(width), int(height), box, uint64(generation), func(dst *image.RGBA, r image.Rectangle) {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			in := src[y*int(stride)+r.Min.X*4:][:r.Dx()*4]
			out := dst.Pix[dst.PixOffset(r.Min.X, y):][:len(in)]
			for j := 0; j < len(in); j += 4 {
				out[j], out[j+1], out[j+2], out[j+3] = in[j+2], in[j+1], in[j], 255
			}
		}
	})
	if err != nil {
		f.close()
	}
}

func rdpResult(v C.int) error {
	if v != 1 {
		return errClosed
	}
	return nil
}
func boolFlag(v bool) C.uint32_t {
	if v {
		return 1
	}
	return 0
}
func (r *rdp) snapshot() error      { return nil }
func (r *rdp) subscribe(bool) error { return nil }
func (r *rdp) pointer(x, y, buttons, wheel int) error {
	return rdpResult(C.bridge_pointer(r.driver, C.uint32_t(x), C.uint32_t(y), C.uint32_t(buttons), C.int32_t(wheel)))
}
func (r *rdp) sendKey(k key, down bool) error {
	return rdpResult(C.bridge_key(r.driver, C.uint32_t(k.value), boolFlag(k.unicode), boolFlag(down)))
}
func (r *rdp) scanCode(name string) (key, error) {
	if len(name) < 4 || len(name) > 48 || strings.IndexByte(name, 0) >= 0 {
		return key{}, errInput
	}
	p := C.CString(name)
	defer C.free(unsafe.Pointer(p))
	code := uint32(C.bridge_keycode(r.driver, p))
	if code == 0 || code > 0x1ff {
		return key{}, errInput
	}
	return key{value: code}, nil
}
func (r *rdp) writeText(s string, clipboard bool) error {
	if !validClipboard(s) {
		return errInput
	}
	units := utf16.Encode([]rune(s))
	defer clear(units)
	n := len(units)
	if n > C.DL_RDP_MAX_CLIPBOARD_UNITS || !clipboard && n > C.DL_RDP_MAX_TEXT_UNITS {
		return errInput
	}
	if n == 0 {
		units = []uint16{0}
	}
	return rdpResult(C.bridge_text(r.driver, (*C.uint16_t)(&units[0]), C.uint32_t(n), C.int(boolFlag(clipboard))))
}
func (r *rdp) text(s string, secret bool) error {
	if r.paste && !secret {
		if err := r.writeClipboard(s); err != nil {
			return err
		}
		return chord(r, []string{"Control_L", "v"})
	}
	return r.writeText(s, false)
}
func (r *rdp) writeClipboard(s string) error { return r.writeText(s, true) }
func (r *rdp) readClipboard() (string, bool, error) {
	units := make([]uint16, C.DL_RDP_MAX_CLIPBOARD_UNITS)
	var n, available C.uint32_t
	if C.bridge_read(r.driver, (*C.uint16_t)(&units[0]), &n, &available) != 1 ||
		n > C.DL_RDP_MAX_CLIPBOARD_UNITS || available > 1 {
		return "", false, errClosed
	}
	if available == 0 {
		return "", false, nil
	}
	units = units[:n]
	for i := 0; i < len(units); i++ {
		v := units[i]
		if v >= 0xd800 && v <= 0xdfff {
			if v > 0xdbff || i+1 >= len(units) || units[i+1] < 0xdc00 || units[i+1] > 0xdfff {
				return "", false, errInput
			}
			i++
		}
	}
	s := string(utf16.Decode(units))
	if !validClipboard(s) {
		return "", false, errInput
	}
	return s, true, nil
}
func (r *rdp) release() error { return rdpResult(C.bridge_release(r.driver)) }
func (r *rdp) close() {
	C.bridge_free(r.driver)
	r.callback.Delete()
	if r.tunnel != nil {
		r.tunnel.close()
	}
}
