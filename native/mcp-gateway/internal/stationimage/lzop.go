package stationimage

import (
	"bytes"
	"encoding/binary"
	"hash/adler32"
	"hash/crc32"
)

// LZO1X as used inside an lzop-compressed FIT image. Expand into the
// declared block only. A back-reference may overlap the bytes being copied.
func lzoBlock(in, out []byte) bool {
	ip, op, state := 0, 0, 0
	literal := func(n int) bool {
		if n < 0 || n > len(in)-ip || n > len(out)-op {
			return false
		}
		copy(out[op:op+n], in[ip:ip+n])
		ip += n
		op += n
		return true
	}
	extended := func(mask, t int) int {
		if t&mask != 0 {
			return t & mask
		}
		n := mask
		for ip < len(in) {
			v := int(in[ip])
			ip++
			if v != 0 {
				return n + v
			}
			n += 255
			if n > len(out) {
				return -1
			}
		}
		return -1
	}
	if len(in) > 0 && in[0] > 17 {
		ip = 1
		n := int(in[0]) - 17
		if !literal(n) {
			return false
		}
		state = min(n, 4)
	}
	for ip < len(in) {
		t := int(in[ip])
		ip++
		if t < 16 && state == 0 {
			n := extended(15, t)
			if n < 0 || !literal(n+3) {
				return false
			}
			state = 4
			continue
		}
		var dist, length int
		if t < 16 || t >= 64 {
			if ip >= len(in) {
				return false
			}
			v := int(in[ip])
			ip++
			if t < 16 {
				dist, length = 1+(t>>2)+(v<<2), 2
				if state == 4 {
					dist += 0x800
					length++
				}
			} else {
				dist, length = 1+((t>>2)&7)+(v<<3), (t>>5)+1
			}
			state = t & 3
		} else {
			mask := 31
			if t < 32 {
				mask = 7
			}
			n := extended(mask, t)
			if n < 0 || len(in)-ip < 2 {
				return false
			}
			length = n + 2
			v := int(binary.LittleEndian.Uint16(in[ip:]))
			ip += 2
			state = v & 3
			dist = 1 + (v >> 2)
			if t < 32 {
				dist = (t&8)<<11 + (v >> 2)
				if dist == 0 {
					return op == len(out)
				}
				dist += 0x4000
			}
		}
		if dist <= 0 || dist > op || length > len(out)-op {
			return false
		}
		for length > 0 {
			n := min(dist, length)
			copy(out[op:op+n], out[op-dist:op-dist+n])
			op += n
			length -= n
		}
		if !literal(state) {
			return false
		}
	}
	return false
}
func lzop(b []byte, limit int64) ([]byte, error) {
	if len(b) < 33 || !bytes.HasPrefix(b, []byte("\x89LZO\x00\r\n\x1a\n")) {
		return nil, errImage
	}
	newer := binary.BigEndian.Uint16(b[9:]) >= 0x940
	pos := 13
	if newer {
		pos += 2
	}
	if b[pos] < 1 || b[pos] > 3 {
		return nil, errImage
	}
	pos++
	if newer {
		pos++
	}
	flags := be(b, pos)
	if flags&0x800 != 0 {
		return nil, errImage
	}
	pos += 12
	if newer {
		pos += 4
	}
	if pos >= len(b) {
		return nil, errImage
	}
	pos += 5 + int(b[pos])
	var out []byte
	for pos+4 <= len(b) {
		dst := be(b, pos)
		pos += 4
		if dst == 0 {
			return out, nil
		}
		if pos+4 > len(b) || int64(len(out))+int64(dst) > limit {
			return nil, errImage
		}
		n := be(b, pos)
		pos += 4
		if n == 0 || n > dst {
			return nil, errImage
		}
		var adler, crc uint32
		if flags&1 != 0 {
			if pos+4 > len(b) {
				return nil, errImage
			}
			adler = uint32(be(b, pos))
			pos += 4
		}
		if flags&0x100 != 0 {
			if pos+4 > len(b) {
				return nil, errImage
			}
			crc = uint32(be(b, pos))
			pos += 4
		}
		if n < dst {
			if flags&2 != 0 {
				pos += 4
			}
			if flags&0x200 != 0 {
				pos += 4
			}
		}
		if n > len(b)-pos {
			return nil, errImage
		}
		data := b[pos : pos+n]
		pos += n
		if n < dst {
			result := make([]byte, dst)
			if !lzoBlock(data, result) {
				return nil, errImage
			}
			data = result
		}
		if flags&1 != 0 && adler32.Checksum(data) != adler || flags&0x100 != 0 && crc32.ChecksumIEEE(data) != crc {
			return nil, errImage
		}
		out = append(out, data...)
	}
	return nil, errImage
}
