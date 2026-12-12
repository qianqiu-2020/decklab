package main

import (
	"bytes"
	"crypto/des"
	"encoding/binary"
	"errors"
	"image"
	"image/draw"
	"io"
	"math/bits"
	"slices"
	"strings"
)

var order = binary.BigEndian
var errProtocol = errors.New("invalid RFB message")

func read(r io.Reader, n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return b, err
}

func write(w io.Writer, p []byte) error {
	n, err := w.Write(p)
	if err == nil && n != len(p) {
		return io.ErrShortWrite
	}
	return err
}

func word(b []byte) int { return int(order.Uint16(b)) }

func discard(r io.Reader, n uint32) error {
	if n > 1<<20 {
		return errProtocol
	}
	_, err := io.CopyN(io.Discard, r, int64(n))
	return err
}

// The VNC authentication option in RFB uses an eight-byte key with the
// bits of each password byte reversed. Credentials never enter diagnostics.
func vncAuth(rw io.ReadWriter, password string) error {
	challenge, err := read(rw, 16)
	if err != nil {
		return err
	}
	var k [8]byte
	copy(k[:], password)
	for i, b := range k {
		k[i] = bits.Reverse8(b)
	}
	block, err := des.NewCipher(k[:])
	clear(k[:])
	if err != nil {
		return errAuth
	}
	block.Encrypt(challenge[:8], challenge[:8])
	block.Encrypt(challenge[8:], challenge[8:])
	return write(rw, challenge)
}

func handshake(rw io.ReadWriter, password string) (*image.RGBA, error) {
	version, err := read(rw, 12)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(version, []byte("RFB 003.")) || version[11] != '\n' {
		return nil, errProtocol
	}
	minor := 0
	for _, v := range version[8:11] {
		if v < '0' || v > '9' {
			return nil, errProtocol
		}
		minor = minor*10 + int(v-'0')
	}
	switch {
	case minor >= 8:
		minor = 8
	case minor == 7:
	case minor >= 3:
		minor = 3
	default:
		return nil, errProtocol
	}
	copy(version[8:11], "000")
	version[10] = byte('0' + minor)
	if err := write(rw, version); err != nil {
		return nil, err
	}
	var auth uint32
	if minor == 3 {
		b, err := read(rw, 4)
		if err != nil {
			return nil, err
		}
		auth = order.Uint32(b)
	} else {
		first, err := read(rw, 1)
		if err != nil {
			return nil, err
		}
		methods, err := read(rw, int(first[0]))
		if err != nil {
			return nil, err
		}
		switch {
		case password != "" && slices.Contains(methods, 2):
			auth = 2
		case slices.Contains(methods, 1):
			auth = 1
		case slices.Contains(methods, 2):
			auth = 2
		default:
			return nil, errAuth
		}
		if err := write(rw, []byte{byte(auth)}); err != nil {
			return nil, err
		}
	}
	switch auth {
	case 1:
	case 2:
		if err := vncAuth(rw, password); err != nil {
			return nil, err
		}
	default:
		return nil, errAuth
	}
	if minor == 8 || auth == 2 {
		b, err := read(rw, 4)
		if err != nil {
			return nil, err
		}
		if order.Uint32(b) != 0 {
			return nil, errAuth
		}
	}
	// Shared attachment: never evict an existing viewer.
	if err := write(rw, []byte{1}); err != nil {
		return nil, err
	}
	server, err := read(rw, 24)
	if err != nil {
		return nil, err
	}
	w, h := word(server), word(server[2:])
	if !validSize(w, h) {
		return nil, errFrame
	}
	if err := discard(rw, order.Uint32(server[20:])); err != nil {
		return nil, err
	}
	// Request 32-bit little endian RGBX, then raw/copy, desktop size and last rect.
	setup := []byte{0, 0, 0, 0, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 0, 8, 16, 0, 0, 0, 2, 0, 0, 4}
	for _, encoding := range []int32{0, 1, -223, -224} {
		setup = order.AppendUint32(setup, uint32(encoding))
	}
	if err := write(rw, setup); err != nil {
		return nil, err
	}
	return screen(w, h), nil
}

func screen(w, h int) *image.RGBA {
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	for n := 3; n < len(im.Pix); n += 4 {
		im.Pix[n] = 255
	}
	return im
}

func (v *vnc) update() error {
	head, err := read(v.conn, 3)
	if err != nil {
		return err
	}
	total := word(head[1:])
	var dirty image.Rectangle
	var pixels int64
	for j := 0; j < total; j++ {
		buf, err := read(v.conn, 12)
		if err != nil {
			return err
		}
		kind := int32(order.Uint32(buf[8:]))
		if kind == -224 {
			break
		}
		if j >= 8192 {
			return errProtocol
		}
		x, y, w, h := word(buf), word(buf[2:]), word(buf[4:]), word(buf[6:])
		box := image.Rect(x, y, x+w, y+h)
		if !validSize(w, h) {
			return errFrame
		}
		pixels += int64(w) * int64(h)
		if pixels > 128<<20 {
			return errFrame
		}
		if kind == -223 {
			if x != 0 || y != 0 {
				return errFrame
			}
			v.screen = screen(w, h)
			dirty = box
			continue
		}
		if !box.In(v.screen.Bounds()) {
			return errFrame
		}
		switch kind {
		case 0:
			for dy := y; dy < y+h; dy++ {
				at := v.screen.PixOffset(x, dy)
				line := v.screen.Pix[at : at+4*w]
				if _, err := io.ReadFull(v.conn, line); err != nil {
					return err
				}
				for n := 3; n < len(line); n += 4 {
					line[n] = 255
				}
			}
		case 1:
			from, err := read(v.conn, 4)
			if err != nil {
				return err
			}
			src := image.Pt(word(from), word(from[2:]))
			if !box.Sub(box.Min).Add(src).In(v.screen.Bounds()) {
				return errFrame
			}
			draw.Draw(v.screen, box, v.screen, src, draw.Src)
		default:
			return errProtocol
		}
		dirty = dirty.Union(box)
	}
	bounds := v.screen.Bounds()
	if !dirty.Empty() {
		err = v.frames.paint(bounds.Dx(), bounds.Dy(), dirty, 0, func(dst *image.RGBA, r image.Rectangle) {
			draw.Draw(dst, r, v.screen, r.Min, draw.Src)
		})
		if err != nil {
			return err
		}
	}
	return v.updated(bounds, !dirty.Empty())
}

func (v *vnc) message() error {
	b, err := read(v.conn, 1)
	if err != nil {
		return err
	}
	switch b[0] {
	case 0:
		return v.update()
	case 1:
		header, err := read(v.conn, 5)
		if err != nil {
			return err
		}
		return discard(v.conn, uint32(word(header[3:]))*6)
	case 2:
		return nil
	case 3:
		h, err := read(v.conn, 7)
		if err != nil {
			return err
		}
		n := order.Uint32(h[3:])
		if n > 65536 {
			return discard(v.conn, n)
		}
		buf, err := read(v.conn, int(n))
		if err != nil {
			return err
		}
		var text strings.Builder
		for _, c := range buf {
			text.WriteRune(rune(c))
		}
		v.mu.Lock()
		v.clipboard = text.String()
		v.hasClipboard = validClipboard(v.clipboard)
		v.mu.Unlock()
		return nil
	default:
		return errProtocol
	}
}
