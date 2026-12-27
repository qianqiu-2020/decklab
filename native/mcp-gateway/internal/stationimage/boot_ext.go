package stationimage

import "io"

// BootExt is a bounded, read-only view of an extracted, raw boot or root
// partition. It has its own limits, independent of the browser's smaller
// metadata budget. A malformed directory must never select a partial boot set.
type BootExt struct{ x *ext }

func OpenBootExt(src io.ReaderAt, size int64) (*BootExt, error) {
	x := openExt(&device{src, size, &budget{left: 2 << 30}})
	if x == nil {
		return nil, errImage
	}
	x.boot = true
	return &BootExt{x}, nil
}

func (b *BootExt) check() error {
	if b.x.budget.err != nil {
		return b.x.budget.err
	}
	if b.x.fs.bad || b.x.fs.incompleteDirectory {
		return errImage
	}
	return nil
}

// RegularFiles skips symbolic links (for example versionless kernel aliases).
// A missing optional DTB directory contributes no candidates.
func (b *BootExt) RegularFiles(dir string) (map[string]int64, error) {
	out := map[string]int64{}
	for _, n := range b.x.fs.list(dir) {
		inode := b.x.inode(n.number)
		if inode == nil {
			return nil, errImage
		}
		if u16(inode, 0)&0xf000 == 0x8000 {
			out[n.name] = inodeSize(inode)
		}
	}
	return out, b.check()
}

func (b *BootExt) Read(name string, limit int64) ([]byte, error) {
	if limit <= 0 || limit > 256<<20 {
		return nil, errImage
	}
	data := b.x.fs.read(name, limit)
	if err := b.check(); err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errImage
	}
	return data, nil
}
