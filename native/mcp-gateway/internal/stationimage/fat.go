package stationimage

import (
	"fmt"
	"io"
	"strings"
)

type fat struct {
	*device
	fs                                                                               *filesystem
	first, cluster, table, tableSize, clusters, rootSize, rootStart, root, bits, eof int64
	dirs                                                                             map[int64][]node
	entries                                                                          int
}

func fatFilesystem(d *device) *filesystem {
	b := d.load(0, 512)
	if b == nil || u16(b, 510) != 0xaa55 {
		return nil
	}
	sector, blocks, reserved, fats, roots := u16(b, 11), int64(b[13]), u16(b, 14), int64(b[16]), u16(b, 17)
	if sector < 512 || sector > 4096 || sector&(sector-1) != 0 || blocks == 0 || blocks&(blocks-1) != 0 || reserved == 0 || fats < 1 || fats > 2 {
		return nil
	}
	total, fatSize := u16(b, 19), u16(b, 22)
	if total == 0 {
		total = u32(b, 32)
	}
	if fatSize == 0 {
		fatSize = u32(b, 36)
	}
	f := &filesystem{}
	x := &fat{device: d, fs: f, cluster: blocks * sector, table: reserved * sector, tableSize: fatSize * sector,
		rootStart: (reserved + fats*fatSize) * sector, rootSize: roots * 32, dirs: map[int64][]node{}}
	x.first = x.rootStart + (x.rootSize+sector-1)/sector*sector
	x.clusters = (total*sector - x.first) / x.cluster
	if total*sector > d.size+sector || fatSize == 0 || x.clusters < 1 {
		return nil
	}
	pos := 43
	switch {
	case x.clusters < 4085:
		x.bits, x.eof = 12, 0xff8
	case x.clusters < 65525:
		x.bits, x.eof = 16, 0xfff8
	default:
		x.bits, x.eof, x.root = 32, 0xffffff8, u32(b, 44)
		pos = 71
		if x.root < 2 {
			return nil
		}
	}
	f.kind = fmt.Sprintf("fat%d", x.bits)
	f.label = text(b[pos : pos+11])
	f.uuid = fmt.Sprintf("%04X-%04X", u16(b, pos-2), u16(b, pos-4))
	f.lookup = x.lookup
	f.data = x.data
	f.children = x.children
	return f
}
func (x *fat) next(c int64) int64 {
	off := c * x.bits / 8
	n := int64(2)
	if x.bits == 32 {
		n = 4
	}
	if off > x.tableSize-n {
		return -1
	}
	buf := x.load(x.table+off, n)
	if buf == nil {
		return -1
	}
	if x.bits == 32 {
		return u32(buf, 0) & 0xfffffff
	}
	v := u16(buf, 0)
	if x.bits == 16 {
		return v
	}
	if c&1 == 1 {
		return v >> 4
	}
	return v & 0xfff
}
func (x *fat) data(n node, limit int64) []byte {
	if !n.dir {
		if n.size <= 0 || n.size > limit {
			return nil
		}
		limit = n.size
	}
	if n.number == 0 && n.dir && x.bits != 32 {
		return x.load(x.rootStart, x.rootSize)
	}
	seen := map[int64]bool{}
	var b []byte
	for c := n.number; c < x.eof && int64(len(b)) < limit; c = x.next(c) {
		if c < 2 || c >= x.clusters+2 || seen[c] {
			x.fs.bad = true
			return nil
		}
		seen[c] = true
		data := x.load(x.first+(c-2)*x.cluster, min(limit-int64(len(b)), x.cluster))
		if data == nil {
			x.fs.bad = true
			return nil
		}
		b = append(b, data...)
		if int64(len(b)) == limit {
			if n.dir && x.next(c) < x.eof {
				x.fs.incompleteDirectory = true
			}
			break
		}
	}
	if !n.dir && int64(len(b)) != n.size {
		x.fs.bad = true
		return nil
	}
	return b
}
func (x *fat) children(n node) []node {
	if rows, ok := x.dirs[n.number]; ok {
		return rows
	}
	var rows []node
	var long [32]string
	data := x.data(n, maxDir)
	if len(data) < 32 {
		x.fs.incompleteDirectory = true
	}
	for b := data; len(b) >= 32 && b[0] != 0; b = b[32:] {
		flags := b[11]
		if b[0] == 0xe5 {
			long = [32]string{}
			continue
		}
		if flags == 15 {
			data := append([]byte{}, b[1:11]...)
			data = append(data, b[14:26]...)
			data = append(data, b[28:32]...)
			long[b[0]&31] = wide(data)
			continue
		}
		name := strings.Join(long[:], "")
		long = [32]string{}
		if flags&8 != 0 {
			continue
		}
		if name == "" {
			base, ext := strings.TrimRight(string(b[:8]), " "), strings.TrimRight(string(b[8:11]), " ")
			if b[12]&8 != 0 {
				base = strings.ToLower(base)
			}
			if b[12]&16 != 0 {
				ext = strings.ToLower(ext)
			}
			name = base
			if ext != "" {
				name += "." + ext
			}
		}
		if name == "." || name == ".." || name == "" || strings.Contains(name, "/") {
			if n.number == x.root {
				x.fs.incompleteDirectory = true
			}
			continue
		}
		if x.entries >= maxEntries {
			x.fs.bad = true
			break
		}
		x.entries++
		rows = append(rows, node{name, u16(b, 20)<<16 | u16(b, 26), u32(b, 28), flags&16 != 0})
	}
	x.dirs[n.number] = rows
	return rows
}
func (x *fat) lookup(p string) (node, bool) {
	n := node{dir: true, number: x.root}
	for _, name := range strings.Split(p, "/") {
		if name == "" {
			continue
		}
		if !n.dir {
			return node{}, false
		}
		found := false
		for _, item := range x.children(n) {
			if strings.EqualFold(item.name, name) {
				n = item
				found = true
				break
			}
		}
		if !found || n.dir && n.number < 2 {
			return node{}, false
		}
	}
	return n, true
}

// FATFiles reads only explicitly requested files under their individual limits.
func FATFiles(src io.ReaderAt, size int64, limits map[string]int64) (map[string][]byte, error) {
	d := &device{src, size, &budget{left: 576 << 20}}
	f := fatFilesystem(d)
	if f == nil {
		return nil, errImage
	}
	out := map[string][]byte{}
	for name, limit := range limits {
		if limit <= 0 || limit > 256<<20 {
			return nil, errImage
		}
		b := f.read(name, limit)
		if d.budget.err != nil {
			return nil, d.budget.err
		}
		if f.bad || len(b) == 0 {
			return nil, fmt.Errorf("missing, oversized or incomplete FAT file: %s", name)
		}
		out[name] = b
	}
	return out, nil
}
