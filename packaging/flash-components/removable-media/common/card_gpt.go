package flashplan

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"strings"
)

// Card recipes include boot firmware at fixed offsets outside user-visible
// partitions. The standard system flasher intentionally skips those entries.
// Keep primary/backup headers and the K1 SD boot record in separate extents.
const (
	cardEntries    = 128
	cardEntryBytes = 128
	cardGPTSectors = 1 + cardEntries*cardEntryBytes/cardSector
)

type cardPart struct {
	name, image string
	start, size int64
	hidden, fat bool
	files       []string
}

type cardRegion struct {
	name, kind       string
	offset, capacity int64
	data             []cardFragment
	chunks           [][sha256.Size]byte
}

func (r *cardRegion) length() int64 {
	var size int64
	for _, p := range r.data {
		size += p.size
	}
	return size
}

func cardGUID(seed string) []byte {
	// GUID fields 1..3 are little-endian in GPT. The same preview can be
	// reconstructed without consulting the machine clock or random state.
	s := sha256.Sum256([]byte(seed))
	s[7] = (s[7] & 15) | 0x40
	s[8] = (s[8] & 63) | 0x80
	return s[:16]
}

func cardPut64(b []byte, i int, v int64) { binary.LittleEndian.PutUint64(b[i:], uint64(v)) }

func cardGPT(size int64, seed string, parts []cardPart, bootinfo []byte) ([]cardRegion, error) {
	const first = (1 + cardGPTSectors) * cardSector
	end := size - cardGPTSectors*cardSector
	if size < 64<<20 || size >= 0xffffffff*cardSector || size%cardSector != 0 ||
		(len(bootinfo) != 0 && len(bootinfo) != 80) || len(parts) == 0 || len(parts) > cardEntries {
		return nil, fmt.Errorf("invalid card GPT geometry")
	}
	entries := make([]byte, cardEntries*cardEntryBytes)
	n := 0
	last := int64(first)
	for _, p := range parts {
		if p.start == 0 && p.name == "bootinfo" && p.hidden && len(bootinfo) == 80 {
			continue
		}
		if p.start < last || p.start%cardSector != 0 || p.size <= 0 || p.size%cardSector != 0 ||
			p.size > end-p.start || len(p.name) > 36 {
			return nil, fmt.Errorf("card partition %s overlaps or exceeds the disk", p.name)
		}
		last = p.start + p.size
		if p.hidden {
			continue
		}
		row := entries[n*cardEntryBytes:][:cardEntryBytes]
		n++
		// Linux filesystem, EFI System Partition, or Microsoft Basic Data (FAT).
		kind := "af3dc60f838472478e793d69d8477de4"
		if strings.EqualFold(p.name, "esp") {
			kind = "28732ac11ff8d211ba4b00a0c93ec93b"
		}
		if p.fat {
			kind = "a2a0d0ebe5b9334487c068b6b72699c7"
		}
		t, _ := hex.DecodeString(kind)
		copy(row, t)
		copy(row[16:], cardGUID(seed+"/"+p.name))
		cardPut64(row, 32, p.start/cardSector)
		cardPut64(row, 40, last/cardSector-1)
		for j := 0; j < len(p.name); j++ {
			row[56+j*2] = p.name[j]
		}
	}
	if n == 0 {
		return nil, fmt.Errorf("card GPT has no visible partition")
	}
	final := size/cardSector - 1
	header := func(at, other, table int64) []byte {
		h := make([]byte, cardSector)
		copy(h, "EFI PART")
		cardPut32(h, 8, 1<<16)
		cardPut32(h, 12, 92)
		cardPut64(h, 24, at)
		cardPut64(h, 32, other)
		cardPut64(h, 40, first/cardSector)
		cardPut64(h, 48, end/cardSector-1)
		copy(h[56:], cardGUID(seed))
		cardPut64(h, 72, table)
		cardPut32(h, 80, cardEntries)
		cardPut32(h, 84, cardEntryBytes)
		cardPut32(h, 88, int64(crc32.ChecksumIEEE(entries)))
		cardPut32(h, 16, int64(crc32.ChecksumIEEE(h[:92])))
		return h
	}
	mbr := make([]byte, cardSector)
	copy(mbr, bootinfo)
	copy(mbr[446:], []byte{0, 0, 2, 0, 0xee, 0xff, 0xff, 0xff})
	cardPut32(mbr, 454, 1)
	cardPut32(mbr, 458, final)
	mbr[510], mbr[511] = 0x55, 0xaa
	return []cardRegion{
		{name: "backup-gpt", kind: "layout", offset: end, capacity: size - end,
			data: []cardFragment{cardBytes(entries), cardBytes(header(final, 1, end/cardSector))}},
		{name: "primary-gpt", kind: "layout", offset: 0, capacity: first,
			data: []cardFragment{cardBytes(mbr), cardBytes(header(1, final, 2)), cardBytes(entries)}},
	}, nil
}
