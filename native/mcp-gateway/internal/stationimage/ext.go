package stationimage

import (
	"io"
	"path"
	"strings"
)

// ExtFiles reads small named files directly from a raw or sparse ext image.
// Directory traversal and file contents share a single read budget.
func ExtFiles(src io.ReaderAt, size int64, limits map[string]int64) (map[string][]byte, error) {
	d := &device{src, size, &budget{left: 16 << 20}}
	if h := d.load(0, 4); h != nil && u32(h, 0) == 0xed26ff3a {
		expanded, e := expand(d)
		if e != nil {
			return nil, e
		}
		d = expanded
	}
	f := extFilesystem(d)
	if f == nil {
		return nil, errImage
	}
	out := map[string][]byte{}
	for name, limit := range limits {
		if limit <= 0 || limit > SmallFile {
			return nil, errImage
		}
		b := f.read(name, limit)
		if d.budget.err != nil {
			return nil, d.budget.err
		}
		if f.bad || len(b) == 0 {
			return nil, errImage
		}
		out[name] = b
	}
	return out, nil
}

const (
	extInline  = 0x10000000
	extExtents = 0x80000
)

type ext struct {
	*device
	fs                             *filesystem
	block, per, first, isize, desc int64
	tables                         map[int64]int64
	inodes                         map[int64][]byte
	dirs                           map[int64][]node
	entries                        int
	boot                           bool
}

func extFilesystem(d *device) *filesystem {
	if x := openExt(d); x != nil {
		return x.fs
	}
	return nil
}

func openExt(d *device) *ext {
	sb := d.load(1024, 1024)
	if sb == nil || u16(sb, 56) != 0xef53 || u32(sb, 24) > 6 {
		return nil
	}
	f := &filesystem{kind: "ext2", label: text(sb[120:136]), uuid: guid(sb[104:120], false)}
	x := &ext{device: d, fs: f, block: 1024 << u32(sb, 24), per: u32(sb, 40), first: u32(sb, 20), isize: 128, desc: 32, tables: map[int64]int64{}, inodes: map[int64][]byte{}, dirs: map[int64][]node{}}
	flags := u32(sb, 96)
	if u32(sb, 76) != 0 {
		x.isize = u16(sb, 88)
	}
	if flags&0x80 != 0 {
		x.desc = u16(sb, 254)
	}
	if x.per == 0 || x.isize < 128 || x.isize > x.block || flags&0x10 != 0 || x.desc < 32 || x.desc > 1024 {
		return nil
	}
	if flags&0x2c0 != 0 {
		f.kind = "ext4"
	} else if u32(sb, 92)&4 != 0 {
		f.kind = "ext3"
	}
	f.lookup = x.lookup
	f.children = x.children
	f.data = x.data
	return x
}
func (x *ext) inode(num int64) []byte {
	if b := x.inodes[num]; b != nil {
		return b
	}
	if num < 1 || len(x.inodes) >= maxEntries {
		return nil
	}
	g := (num - 1) / x.per
	table, ok := x.tables[g]
	if !ok {
		raw := x.load((x.first+1)*x.block+g*x.desc, x.desc)
		if raw == nil {
			return nil
		}
		table = u32(raw, 8)
		if x.desc >= 64 {
			table |= u32(raw, 40) << 32
		}
		if table < 1 || table > x.size/x.block {
			return nil
		}
		x.tables[g] = table
	}
	raw := x.load(table*x.block+(num-1)%x.per*x.isize, 128)
	x.inodes[num] = raw
	return raw
}
func inodeSize(n []byte) int64 { return u32(n, 4) | u32(n, 108)<<32 }
func (x *ext) data(n node, limit int64) []byte {
	b := x.inode(n.number)
	if b == nil {
		return nil
	}
	size, flags, ptr := inodeSize(b), u32(b, 32), b[40:100]
	if size <= 0 || size > limit {
		return nil
	}
	if flags&extInline != 0 || u16(b, 0)&0xf000 == 0xa000 && size < 60 && flags&extExtents == 0 && u32(b, 28) == 0 {
		if size > 60 {
			return nil
		}
		return ptr[:size]
	}
	out := make([]byte, size)
	copyBlocks := func(logical, length, block int64) bool {
		start := logical * x.block
		if start >= size || block == 0 {
			return true
		}
		if block < 0 || block > x.size/x.block {
			return false
		}
		count := min(length*x.block, size-start)
		// A single initialized extent can be larger than the preview
		// reader's per-read limit. Keep allocations small for boot assets.
		for offset := block * x.block; count > 0; {
			n := min(count, 4<<20)
			payload := x.load(offset, n)
			if payload == nil {
				return false
			}
			copy(out[start:], payload)
			start, offset, count = start+n, offset+n, count-n
		}
		return true
	}
	if flags&extExtents != 0 {
		var walk func([]byte, int64) bool
		walk = func(buf []byte, depth int64) bool {
			if len(buf) < 12 || u16(buf, 0) != 0xf30a || depth > 5 || u16(buf, 6) != depth || u16(buf, 2) > int64(len(buf)/12-1) {
				return false
			}
			for i := int64(0); i < u16(buf, 2); i++ {
				ent := buf[12+i*12:]
				start := u32(ent, 0)
				if start*x.block >= size {
					continue
				}
				if depth == 0 {
					count := u16(ent, 4)
					if count > 32768 {
						continue
					}
					if !copyBlocks(start, count, u32(ent, 8)|u16(ent, 6)<<32) {
						return false
					}
				} else {
					next := u32(ent, 4) | u16(ent, 8)<<32
					if next == 0 || next > x.size/x.block || !walk(x.load(next*x.block, x.block), depth-1) {
						return false
					}
				}
			}
			return true
		}
		if !walk(ptr, u16(ptr, 6)) {
			x.fs.bad = true
			return nil
		}
	} else {
		var indirect func(int64, int64, int64) bool
		per := x.block / 4
		indirect = func(block, logical, stride int64) bool {
			if block == 0 || logical*x.block >= size {
				return true
			}
			if stride == 1 {
				return copyBlocks(logical, 1, block)
			}
			table := x.load(block*x.block, x.block)
			if table == nil {
				return false
			}
			for k := int64(0); k < per && logical*x.block < size; k++ {
				if !indirect(u32(table, int(k*4)), logical, stride/per) {
					return false
				}
				logical += stride / per
			}
			return true
		}
		logical, stride := int64(0), int64(1)
		for i := 0; i < 15 && logical*x.block < size; i++ {
			if i >= 12 {
				stride *= per
			}
			if !indirect(u32(ptr, 4*i), logical, stride) {
				x.fs.bad = true
				return nil
			}
			logical += stride
		}
	}
	return out
}
func (x *ext) children(n node) []node {
	if rows, ok := x.dirs[n.number]; ok {
		return rows
	}
	var rows []node
	b := x.data(n, maxDir)
	var seen map[string]bool
	if x.boot {
		if len(b) == 0 {
			x.fs.bad = true
			return nil
		}
		seen = map[string]bool{}
	}
	for len(b) >= 8 {
		num, length, k := u32(b, 0), int(u16(b, 4)), int(b[6])
		if length < 8 || length > len(b) || k > length-8 {
			break
		}
		if num != 0 && k > 0 {
			name := strings.ToValidUTF8(string(b[8:8+k]), "�")
			if name != "." && name != ".." {
				if x.boot {
					if seen[name] || strings.ContainsAny(name, "/\x00") {
						x.fs.bad = true
						return nil
					}
					seen[name] = true
				}
				if x.entries >= maxEntries {
					x.fs.bad = true
					break
				}
				isDir := b[7] == 2
				if b[7] == 0 {
					inode := x.inode(num)
					isDir = inode != nil && u16(inode, 0)&0xf000 == 0x4000
				}
				rows = append(rows, node{name: name, number: num, dir: isDir})
				x.entries++
			}
		}
		b = b[length:]
	}
	if len(b) > 0 {
		x.fs.incompleteDirectory = true
	}
	x.dirs[n.number] = rows
	return rows
}
func (x *ext) lookup(p string) (node, bool) {
	// Resolve only against the image root, never against the host filesystem.
	for depth := 0; depth <= 8; depth++ {
		if len(p) > 8192 {
			break
		}
		p = strings.TrimPrefix(path.Clean("/"+p), "/")
		current := node{number: 2, dir: true}
		if p == "" {
			return current, true
		}
		parts := strings.Split(p, "/")
		redirected := false
		for i, name := range parts {
			if i > 64 || !current.dir {
				return node{}, false
			}
			var child node
			for _, entry := range x.children(current) {
				if entry.name == name {
					child = entry
					break
				}
			}
			if child.number == 0 {
				return node{}, false
			}
			b := x.inode(child.number)
			if b == nil {
				x.fs.bad = true
				return node{}, false
			}
			kind := u16(b, 0) & 0xf000
			child.size = inodeSize(b)
			child.dir = kind == 0x4000
			if kind == 0xa000 {
				link := string(x.data(child, 4096))
				if link == "" {
					return node{}, false
				}
				if !strings.HasPrefix(link, "/") {
					link = path.Join(strings.Join(parts[:i], "/"), link)
				}
				p = path.Join(link, strings.Join(parts[i+1:], "/"))
				redirected = true
				break
			}
			if !child.dir && kind != 0x8000 {
				return node{}, false
			}
			current = child
		}
		if !redirected {
			return current, true
		}
	}
	x.fs.bad = true
	return node{}, false
}
