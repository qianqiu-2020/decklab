package flashplan

// The production card is a normal GPT disk with a FAT32 bootfs partition.
// Only its allocated prefix is transferred. Payloads, including large rootfs
// slices, are streamed from the existing prepared image, not copied into a
// second disk-sized temporary file.
import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math"
	"path"
	"sort"
	"strings"
)

const (
	cardSector  = 512
	cardChunk   = 8 << 20
	fatReserved = 32
)

type cardFragment struct {
	data         []byte // nil with no path denotes zero fill
	file         string
	offset, size int64
}

func cardBytes(b []byte) cardFragment    { return cardFragment{data: b, size: int64(len(b))} }
func cardRound(n, unit int64) int64      { return (n + unit - 1) / unit * unit }
func cardPut16(b []byte, i int, v int64) { binary.LittleEndian.PutUint16(b[i:], uint16(v)) }
func cardPut32(b []byte, i int, v int64) { binary.LittleEndian.PutUint32(b[i:], uint32(v)) }

type fatEntry struct {
	name              string
	source            cardFragment
	cluster, clusters int64
	dir               bool
}

// All accepted recipe names are short ASCII paths. Preserve case and names
// longer than 8.3 with VFAT entries. Short aliases must also be unique.
func fatAlias(name string, used map[string]bool) (string, error) {
	base, ext, _ := strings.Cut(strings.ToUpper(name), ".")
	if len(ext) > 3 {
		ext = ext[:3]
	}
	for i := 0; i < 10000; i++ {
		b := base
		if len(b) > 8 || i > 0 {
			tail := fmt.Sprintf("~%d", i+1)
			b = b[:min(len(b), 8-len(tail))] + tail
		}
		key := fmt.Sprintf("%-8s%-3s", b, ext)
		if !used[key] {
			used[key] = true
			return key, nil
		}
	}
	return "", fmt.Errorf("too many production file aliases")
}

func fatShort(e fatEntry, alias string) []byte {
	row := make([]byte, 32)
	copy(row, alias)
	row[11] = 0x20
	if e.dir {
		row[11] = 0x10
	}
	// 2020-01-01, same in previews and in every copy.
	for _, at := range []int{16, 18, 24} {
		cardPut16(row, at, 0x5021)
	}
	cardPut16(row, 20, e.cluster>>16)
	cardPut16(row, 26, e.cluster)
	if !e.dir {
		cardPut32(row, 28, e.source.size)
	}
	return row
}

func fatDirectory(entries []fatEntry, parent int64) ([]byte, error) {
	var result []byte
	if parent > 0 {
		result = append(result, fatShort(fatEntry{dir: true, cluster: parent}, ".          ")...)
		result = append(result, fatShort(fatEntry{dir: true}, "..         ")...)
	}
	used := map[string]bool{}
	for _, entry := range entries {
		alias, err := fatAlias(entry.name, used)
		if err != nil {
			return nil, err
		}
		var checksum byte
		for i := range alias {
			checksum = (checksum>>1 | checksum<<7) + alias[i]
		}
		n := (len(entry.name) + 12) / 13
		for i := n; i >= 1; i-- {
			row := make([]byte, 32)
			row[0] = byte(i)
			if i == n {
				row[0] |= 0x40
			}
			row[11], row[13] = 0xf, checksum
			for j, at := range []int{1, 3, 5, 7, 9, 14, 16, 18, 20, 22, 24, 28, 30} {
				p := (i-1)*13 + j
				v := int64(0xffff)
				switch {
				case p < len(entry.name):
					v = int64(entry.name[p])
				case p == len(entry.name):
					v = 0
				}
				cardPut16(row, at, v)
			}
			result = append(result, row...)
		}
		result = append(result, fatShort(entry, alias)...)
	}
	return append(result, make([]byte, 32)...), nil
}

func fatGeometry(total int64) (spc, fat, clusters int64, err error) {
	// Both FATs must have space for entries 0 and 1. Use arithmetic on
	// sectors, not a rounded-down cluster count or nominal capacity.
	if total < 131072 || total >= math.MaxUint32 {
		return 0, 0, 0, fmt.Errorf("invalid FAT32 partition capacity")
	}
	spc = 1
	for spc < 64 && total > spc*(1<<20) {
		spc *= 2
	}
	fat = (total - fatReserved + 2*spc + 128*spc + 1) / (128*spc + 2)
	clusters = (total - fatReserved - 2*fat) / spc
	if clusters < 65525 || clusters >= 0xffffff5 || fat*128 < clusters+2 {
		return 0, 0, 0, fmt.Errorf("unsupported FAT32 geometry")
	}
	return
}

func fatBoot(start, total, spc, fat, clusters, next int64, seed string) []byte {
	buf := make([]byte, fatReserved*cardSector)
	b := buf[:cardSector]
	copy(b, "\xeb\x58\x90MSWIN4.1")
	cardPut16(b, 11, cardSector)
	b[13] = byte(spc)
	cardPut16(b, 14, fatReserved)
	b[16], b[21] = 2, 0xf8
	cardPut16(b, 24, 63)
	cardPut16(b, 26, 255)
	cardPut32(b, 28, start)
	cardPut32(b, 32, total)
	cardPut32(b, 36, fat)
	cardPut32(b, 44, 2)
	cardPut16(b, 48, 1)
	cardPut16(b, 50, 6)
	b[64], b[66] = 0x80, 0x29
	cardPut32(b, 67, int64(crc32.ChecksumIEEE([]byte(seed))))
	copy(b[71:], "NO NAME    FAT32   ")
	b[510], b[511] = 0x55, 0xaa
	fs := buf[512:1024]
	cardPut32(fs, 0, 0x41615252)
	cardPut32(fs, 484, 0x61417272)
	cardPut32(fs, 488, clusters+2-next)
	if next >= clusters+2 {
		next = math.MaxUint32
	}
	cardPut32(fs, 492, next)
	cardPut32(fs, 508, 0xaa550000)
	copy(buf[6*cardSector:], buf[:2*cardSector])
	return buf
}

func fatFiles(files map[string]cardFragment) ([]fatEntry, []fatEntry, error) {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var root, factory []fatEntry
	used := map[string]bool{}
	add := func(name string, file cardFragment) error {
		key := strings.ToLower(name)
		if !cardFileName.MatchString(name) || key == "factory" || used[key] || file.size <= 0 || file.size > math.MaxUint32 {
			return fmt.Errorf("invalid, oversized or duplicate production file %q", name)
		}
		used[key] = true
		entry := fatEntry{name: path.Base(name), source: file}
		if strings.HasPrefix(name, "factory/") {
			factory = append(factory, entry)
		} else {
			root = append(root, entry)
		}
		return nil
	}
	for _, name := range names {
		file := files[name]
		if file.size > math.MaxUint32 && name == "rootfs.ext4" {
			// The board loader starts at 1, not 0, and reassembles in order.
			for i := 1; file.size > 0; i++ {
				part := file
				part.size = min(file.size, int64(2<<30))
				if err := add(fmt.Sprintf("rootfs_%d.ext4", i), part); err != nil {
					return nil, nil, err
				}
				file.offset += part.size
				file.size -= part.size
			}
		} else if err := add(name, file); err != nil {
			return nil, nil, err
		}
	}
	if len(factory) == 0 {
		return nil, nil, fmt.Errorf("production files missing factory directory")
	}
	root = append(root, fatEntry{name: "factory", dir: true})
	return root, factory, nil
}

func cardFAT(start, size int64, seed string, files map[string]cardFragment) ([]cardFragment, error) {
	spc, fat, clusters, err := fatGeometry(size / cardSector)
	if err != nil {
		return nil, err
	}
	root, factory, err := fatFiles(files)
	if err != nil {
		return nil, err
	}
	r, err := fatDirectory(root, 0)
	if err != nil {
		return nil, err
	}
	f, err := fatDirectory(factory, 1)
	if err != nil {
		return nil, err
	}
	unit := spc * cardSector
	next := int64(2)
	alloc := func(entry *fatEntry, n int64) {
		entry.cluster = next
		entry.clusters = cardRound(n, unit) / unit
		next += entry.clusters
	}
	rootDir := fatEntry{dir: true}
	alloc(&rootDir, int64(len(r)))
	subdir := &root[len(root)-1]
	alloc(subdir, int64(len(f)))
	for _, entries := range [][]fatEntry{root, factory} {
		for i := range entries {
			e := &entries[i]
			if !e.dir {
				alloc(e, e.source.size)
			}
		}
	}
	if next > clusters+2 {
		return nil, fmt.Errorf("production files exceed FAT32 capacity")
	}
	r, err = fatDirectory(root, 0)
	if err != nil {
		return nil, err
	}
	f, err = fatDirectory(factory, subdir.cluster)
	if err != nil {
		return nil, err
	}
	rootDir.source, subdir.source = cardBytes(r), cardBytes(f)
	boot := fatBoot(start/cardSector, size/cardSector, spc, fat, clusters, next, seed)
	// Only the allocated chains need to be kept in memory. The free tail
	// of both tables is streamed as zeros, including on reused cards.
	table := make([]byte, next*4)
	cardPut32(table, 0, 0xffffff8)
	cardPut32(table, 4, 0xfffffff)
	buf := []cardFragment{cardBytes(boot)}
	for i := 0; i < 2; i++ {
		buf = append(buf, cardBytes(table), cardFragment{size: fat*cardSector - int64(len(table))})
	}
	for _, entries := range [][]fatEntry{{rootDir, *subdir}, root[:len(root)-1], factory} {
		for _, e := range entries {
			for i := e.cluster; i < e.cluster+e.clusters; i++ {
				link := i + 1
				if link == e.cluster+e.clusters {
					link = 0xfffffff
				}
				cardPut32(table, int(i*4), link)
			}
			buf = append(buf, e.source)
			if pad := e.clusters*unit - e.source.size; pad > 0 {
				buf = append(buf, cardFragment{size: pad})
			}
		}
	}
	return buf, nil
}
