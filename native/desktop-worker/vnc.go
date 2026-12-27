package main

import (
	"image"
	"io"
	"net"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type vnc struct {
	conn   io.ReadWriteCloser
	frames *frames
	done   chan struct{}
	// Only the reader owns screen. Commands read a committed copy in frames.
	screen        *image.RGBA
	mu            sync.Mutex
	size          image.Rectangle
	live          bool
	next          chan struct{}
	clipboard     string
	hasClipboard  bool
	out           sync.Mutex
	writeFailed   bool
	x, y, buttons int
	held          map[uint32]bool
}

func openVNC(c config, frames *frames) (transport, error) {
	if c.USBRDP != "" || len(c.Handover) > 0 || c.Engine != "" {
		return nil, errConfig
	}
	var conn io.ReadWriteCloser
	var password string
	var err error
	if c.SSHVNC != nil {
		if c.URL != "" || c.Transport != "" || c.USBVNC != nil {
			return nil, errConfig
		}
		conn, err = inheritedVNC(c.SSHVNC)
	} else if c.USBVNC != nil {
		if c.URL != "" || c.Transport != "" && c.Transport != "usb" {
			return nil, errConfig
		}
		conn, err = adbPipe(c.USBVNC, "")
	} else {
		u, e := url.Parse(c.URL)
		if e != nil || u.Scheme != "vnc+plain" || u.Hostname() == "" || c.Transport != "" {
			return nil, errConfig
		}
		password, _ = u.User.Password()
		if password == "" {
			password = u.User.Username()
		}
		port := u.Port()
		if port == "" {
			port = "5900"
		}
		conn, err = net.DialTimeout("tcp", net.JoinHostPort(u.Hostname(), port), 12*time.Second)
	}
	if err != nil {
		return nil, err
	}
	timeout := time.AfterFunc(15*time.Second, func() { conn.Close() })
	screen, err := handshake(conn, password)
	if !timeout.Stop() || err != nil {
		conn.Close()
		if err == nil {
			err = errClosed
		}
		return nil, err
	}
	v := &vnc{conn: conn, frames: frames, screen: screen, done: make(chan struct{}),
		size: screen.Bounds(), held: make(map[uint32]bool)}
	go func() {
		defer close(v.done)
		defer frames.close()
		for v.message() == nil {
		}
	}()
	if err = v.snapshot(); err != nil {
		v.close()
		return nil, err
	}
	return v, nil
}

// The collector owns the verified SSH session. This worker only handles
// RFB, with no address, login information or command on this path.
type vncPipes struct {
	io.ReadCloser
	io.WriteCloser
}

func (p vncPipes) Close() error {
	_ = p.WriteCloser.Close()
	return p.ReadCloser.Close()
}

func inheritedVNC(handles []uintptr) (io.ReadWriteCloser, error) {
	if len(handles) != 2 || handles[0] < 3 || handles[1] < 3 || handles[0] == handles[1] ||
		runtime.GOOS != "windows" && (handles[0] != 3 || handles[1] != 4) {
		return nil, errConfig
	}
	screen, actions := os.NewFile(handles[0], "desktop-screen"), os.NewFile(handles[1], "desktop-actions")
	for _, f := range []*os.File{screen, actions} {
		if info, err := f.Stat(); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			screen.Close()
			actions.Close()
			return nil, errConfig
		}
	}
	return vncPipes{screen, actions}, nil
}

// The reader and command loop share a socket but never interleave messages.
func (v *vnc) send(data []byte) error {
	v.out.Lock()
	defer v.out.Unlock()
	if v.writeFailed {
		return errClosed
	}
	if c, ok := v.conn.(net.Conn); ok {
		_ = c.SetWriteDeadline(time.Now().Add(3 * time.Second))
	}
	err := write(v.conn, data)
	// A short write can leave a partial RFB packet. Never append new
	// commands (even a release) or retry on this stream.
	v.writeFailed = err != nil
	return err
}

func (v *vnc) request(size image.Rectangle, incremental bool) error {
	packet := make([]byte, 10)
	packet[0] = 3
	if incremental {
		packet[1] = 1
	}
	order.PutUint16(packet[6:], uint16(size.Dx()))
	order.PutUint16(packet[8:], uint16(size.Dy()))
	return v.send(packet)
}

func (v *vnc) updated(size image.Rectangle, changed bool) error {
	v.mu.Lock()
	v.size = size
	if changed && v.next != nil {
		close(v.next)
		v.next = nil
	}
	live, waiting := v.live, v.next != nil
	v.mu.Unlock()
	if live || waiting {
		return v.request(size, live && !waiting)
	}
	return nil
}

func (v *vnc) snapshot() error {
	v.mu.Lock()
	next := make(chan struct{})
	v.next = next
	size := v.size
	v.mu.Unlock()
	if err := v.request(size, false); err != nil {
		return err
	}
	select {
	case <-next:
		return nil
	case <-v.done:
		return errClosed
	case <-time.After(14 * time.Second):
		return errClosed
	}
}
func (v *vnc) subscribe(on bool) error {
	v.mu.Lock()
	was, size := v.live, v.size
	v.live = on
	v.mu.Unlock()
	if on && !was {
		return v.request(size, false)
	}
	return nil
}

func (v *vnc) pointer(x, y, buttons, wheel int) error {
	v.x, v.y, v.buttons = x, y, buttons
	send := func(mask int) error {
		buf := []byte{5, byte(mask)}
		buf = order.AppendUint16(buf, uint16(x))
		return v.send(order.AppendUint16(buf, uint16(y)))
	}
	if wheel == 0 {
		return send(buttons)
	}
	bit := 16
	if wheel < 0 {
		wheel = -wheel
		bit = 8
	}
	for range wheel {
		if err := send(buttons | bit); err != nil {
			return err
		}
		if err := send(buttons); err != nil {
			return err
		}
	}
	return nil
}

func vncRune(r rune) key {
	switch r {
	case '\n', '\r':
		return key{value: 0xff0d}
	case '\t':
		return key{value: 0xff09}
	}
	if r > 255 {
		r |= 0x01000000
	}
	return key{value: uint32(r)}
}

func (v *vnc) namedKey(name string) (key, error) {
	if utf8.RuneCountInString(name) == 1 {
		r, _ := utf8.DecodeRuneInString(strings.ToLower(name))
		return vncRune(r), nil
	}
	name = strings.ToLower(name)
	if symbol := map[string]uint32{
		"enter": 0xff0d, "return": 0xff0d, "esc": 0xff1b, "escape": 0xff1b,
		"control_l": 0xffe3, "ctrl": 0xffe3, "alt_l": 0xffe9, "alt": 0xffe9, "shift_l": 0xffe1, "shift": 0xffe1,
		"super_l": 0xffeb, "super": 0xffeb, "backspace": 0xff08, "bsp": 0xff08, "tab": 0xff09, "space": 32,
		"left": 0xff51, "up": 0xff52, "right": 0xff53, "down": 0xff54, "delete": 0xffff, "del": 0xffff,
		"home": 0xff50, "end": 0xff57, "pageup": 0xff55, "pagedown": 0xff56, "insert": 0xff63,
	}[name]; symbol != 0 {
		return key{value: symbol}, nil
	}
	if strings.HasPrefix(name, "f") {
		n, err := strconv.Atoi(name[1:])
		if err == nil && n >= 1 && n <= 24 {
			return key{value: uint32(0xffbd + n)}, nil
		}
	}
	return key{}, errInput
}
func (v *vnc) liveKey(_ string, sym uint32) (key, error) { return key{value: sym}, nil }
func (v *vnc) sendKey(k key, down bool) error {
	if !down && !v.held[k.value] {
		return nil
	}
	msg := []byte{4, 0, 0, 0}
	if down {
		msg[1] = 1
		v.held[k.value] = true
	}
	if err := v.send(order.AppendUint32(msg, k.value)); err != nil {
		return err
	}
	if !down {
		delete(v.held, k.value)
	}
	return nil
}
func (v *vnc) text(text string, _ bool) error {
	for _, r := range text {
		k := vncRune(r)
		if err := v.sendKey(k, true); err != nil {
			return err
		}
		if err := v.sendKey(k, false); err != nil {
			return err
		}
	}
	return nil
}
func (v *vnc) readClipboard() (string, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.clipboard, v.hasClipboard, nil
}
func (v *vnc) writeClipboard(s string) error {
	msg := make([]byte, 8, 8+len(s))
	msg[0] = 6
	for _, r := range s {
		if r > 255 {
			return errInput
		}
		msg = append(msg, byte(r))
	}
	order.PutUint32(msg[4:], uint32(len(msg)-8))
	return v.send(msg)
}
func (v *vnc) release() error {
	select {
	case <-v.done:
		if len(v.held) > 0 || v.buttons != 0 {
			return errClosed
		}
	default:
	}
	for k := range v.held {
		if err := v.sendKey(key{value: k}, false); err != nil {
			return err
		}
	}
	if v.buttons != 0 {
		return v.pointer(v.x, v.y, 0, 0)
	}
	return nil
}
func (v *vnc) close() {
	_ = v.subscribe(false)
	_ = v.release()
	// Closing TCP with an unread framebuffer update can reset the
	// connection. End our input first and give the existing reader a
	// bounded chance to drain the last reply. Pipes have their own EOF.
	if c, ok := v.conn.(*net.TCPConn); ok && c.CloseWrite() == nil {
		select {
		case <-v.done:
		case <-time.After(250 * time.Millisecond):
		}
	}
	v.conn.Close()
	<-v.done
}
