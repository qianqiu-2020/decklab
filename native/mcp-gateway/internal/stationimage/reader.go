// Package stationimage reads bounded image metadata without mounting images,
// opening paths from the media on the host or executing any image content.
package stationimage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type Doc = map[string]any

const (
	SmallFile  = 256 << 10
	maxDir     = 4 << 20
	maxKernel  = 96 << 20
	maxEntries = 65536
)

var ErrBudget = errors.New("image metadata read budget exhausted")
var errImage = errors.New("invalid image metadata")

type budget struct {
	left int64
	err  error
}
type device struct {
	raw    io.ReaderAt
	size   int64
	budget *budget
}

func (d *device) load(off, n int64) []byte {
	if off < 0 || n < 0 || n > maxKernel || off > d.size-n || d.budget.err != nil {
		return nil
	}
	if d.budget.left < n {
		d.budget.err = ErrBudget
		return nil
	}
	d.budget.left -= n
	data := make([]byte, int(n))
	if got, e := d.raw.ReadAt(data, off); got != len(data) || e != nil && !errors.Is(e, io.EOF) {
		if e == nil {
			e = io.ErrUnexpectedEOF
		}
		d.budget.err = e
		return nil
	}
	return data
}
func u16(b []byte, i int) int64 { return int64(binary.LittleEndian.Uint16(b[i:])) }
func u32(b []byte, i int) int64 { return int64(binary.LittleEndian.Uint32(b[i:])) }
func u64(b []byte, i int) int64 { return int64(binary.LittleEndian.Uint64(b[i:])) }
func guid(b []byte, le bool) string {
	if le {
		return fmt.Sprintf("%08x-%04x-%04x-%x-%x", u32(b, 0), u16(b, 4), u16(b, 6), b[8:10], b[10:16])
	}
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
func text(b []byte) string {
	value, _, _ := bytes.Cut(b, []byte{0})
	s := strings.TrimSpace(strings.ToValidUTF8(string(value), "�"))
	if utf8.RuneCountInString(s) > 160 || strings.IndexFunc(s, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return ""
	}
	return s
}
func wide(b []byte) string {
	s := []uint16{}
	for len(b) >= 2 {
		u := binary.LittleEndian.Uint16(b)
		if u == 0 {
			break
		}
		if u != 0xffff {
			s = append(s, u)
		}
		b = b[2:]
	}
	return string(utf16.Decode(s))
}

type run struct {
	start, end, source int64
	fill               []byte
}
type sparse struct {
	r    io.ReaderAt
	runs []run
}

func expand(d *device) (*device, error) {
	h := d.load(0, 28)
	if h == nil || u16(h, 4) != 1 {
		return nil, errImage
	}
	pos, ch, bs, n := u16(h, 8), u16(h, 10), u32(h, 12), u32(h, 20)
	if pos < 28 || ch < 12 || bs%4 != 0 || bs == 0 || bs > 1<<20 || n > 1<<18 {
		return nil, errImage
	}
	size := u32(h, 16) * bs
	m := &sparse{r: d.raw}
	var end int64
	for range n {
		b := d.load(pos, 12)
		if b == nil {
			return nil, errImage
		}
		cnt, total := u32(b, 4)*bs, u32(b, 8)
		if total < ch || total > d.size-pos || cnt > size-end {
			return nil, errImage
		}
		r := run{start: end, end: end + cnt, source: -1}
		switch u16(b, 0) {
		case 0xcac1:
			if total-ch != cnt {
				return nil, errImage
			}
			r.source = pos + ch
		case 0xcac2:
			if total-ch != 4 {
				return nil, errImage
			}
			r.fill = d.load(pos+ch, 4)
			if r.fill == nil {
				return nil, errImage
			}
		case 0xcac3:
			if total != ch {
				return nil, errImage
			}
		case 0xcac4:
			if cnt != 0 || total != ch+4 {
				return nil, errImage
			}
		default:
			return nil, errImage
		}
		if cnt > 0 {
			m.runs = append(m.runs, r)
		}
		end += cnt
		pos += total
	}
	if end != size {
		return nil, errImage
	}
	return &device{m, size, d.budget}, nil
}
func (s *sparse) ReadAt(p []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, errImage
	}
	done := 0
	for i := sort.Search(len(s.runs), func(i int) bool { return s.runs[i].end > offset }); done < len(p); i++ {
		if i >= len(s.runs) {
			return done, io.EOF
		}
		r := s.runs[i]
		delta, n := offset-r.start, int(min(int64(len(p)-done), r.end-offset))
		buf := p[done : done+n]
		switch {
		case r.source >= 0:
			if k, e := s.r.ReadAt(buf, r.source+delta); k != n || e != nil && e != io.EOF {
				if e == nil {
					e = io.ErrUnexpectedEOF
				}
				return done + k, e
			}
		case r.fill != nil:
			for k := range buf {
				buf[k] = r.fill[(int64(k)+delta)%4]
			}
		default:
			clear(buf)
		}
		done += n
		offset += int64(n)
	}
	return done, nil
}

type node struct {
	name         string
	number, size int64
	dir          bool
}
type filesystem struct {
	kind, label, uuid   string
	lookup              func(string) (node, bool)
	children            func(node) []node
	data                func(node, int64) []byte
	bad                 bool
	incompleteDirectory bool
}

func (f *filesystem) list(dir string) []node {
	n, ok := f.lookup(dir)
	if !ok || !n.dir {
		return nil
	}
	return f.children(n)
}
func (f *filesystem) read(name string, limit int64) []byte {
	n, ok := f.lookup(name)
	if !ok || n.dir || n.size <= 0 || n.size > limit {
		return nil
	}
	return f.data(n, limit)
}
func detect(d *device) *filesystem {
	if f := extFilesystem(d); f != nil {
		return f
	}
	return fatFilesystem(d)
}
