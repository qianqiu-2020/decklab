package flashplan

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"

	"goflash/internal/stationimage"
)

// Existing SD-card downloads may contain just one .img instead of a flash
// recipe. Only expose new archive shapes to the removable-media operation.
// Do not reinterpret a failed system bundle or pick a file from a collection.
const archivedCard = "card.img"

func importCardArchive(root string) (bool, error) {
	list, err := os.ReadDir(root)
	if err != nil {
		return false, err
	}
	if len(list) != 1 || list[0].IsDir() || !strings.HasSuffix(strings.ToLower(list[0].Name()), ".img") {
		return false, nil
	}
	path := filepath.Join(root, list[0].Name())
	if err = safeRegular(path); err != nil {
		return false, err
	}
	if _, err = inspectCardImage(path, ""); err != nil {
		return false, err
	}
	return true, os.Rename(path, filepath.Join(root, "image.raw"))
}

const (
	cardPrimaryBytes = (1 + cardGPTSectors) * cardSector
	cardBackupBytes  = cardGPTSectors * cardSector
)

// The chip's ROM consumes the boot record before U-Boot can interpret
// a GPT. The two supported layouts select different devices and offsets.
// Check the same record for raw images and for files in a package.
const cardFSBLMagic = "\xe0\xd1\xde\x06"

func cardBootAddress(chip string) int64 {
	if chip == "k1" {
		return 128 << 10
	}
	if chip == "k3" {
		return 1536 << 10
	}
	return -1
}

func validCardBootRecord(b []byte, chip string) bool {
	if len(b) < 80 || string(b[:8]) != "\xf0\x14\x07\xb0\x01\x00\x01\x00" ||
		binary.LittleEndian.Uint32(b[16:]) != cardSector ||
		int64(binary.LittleEndian.Uint32(b[32:])) != cardBootAddress(chip) {
		return false
	}
	tag := string(b[8:12])
	return chip == "k1" && tag == "SDC\x00" || chip == "k3" && tag == "BLCK"
}

// Before a normal boot, SpacemiT U-Boot can launch an installer from
// bootfs. Check the actual directory, not the archive or partition names.
// Even an image with a valid rootfs can carry these triggers.
func checkBootVolume(file io.ReaderAt, offset, size int64) error {
	names, err := stationimage.BootVolumeEntries(io.NewSectionReader(file, offset, size), size)
	if err != nil {
		return fmt.Errorf("bootfs directory unavailable: %w", err)
	}
	for _, name := range names {
		if strings.EqualFold(name, cardFactoryTable) || strings.EqualFold(name, cardSystemTable) {
			return fmt.Errorf("bootfs contains an installer marker")
		}
	}
	return nil
}

func inspectCardImage(path, chip string) (RawDiskInfo, error) {
	g, err := InspectRawDisk(path, cardSector)
	if err != nil {
		return g, err
	}
	invalid := fmt.Errorf("expected a complete matching K1/K3 GPT boot card image")
	if g.TableType != "gpt" || g.Size < 64<<20 || g.Size >= 0xffffffff*cardSector {
		return g, invalid
	}
	f, err := os.Open(path)
	if err != nil {
		return g, err
	}
	defer f.Close()
	primary, err := readGPTHeader(f, g.Size, cardSector, 1)
	if err != nil || primary.entries != 2 || primary.count != cardEntries || primary.entrySize != cardEntryBytes {
		return g, invalid
	}
	backup, err := readGPTHeader(f, g.Size, cardSector, g.Size/cardSector-1)
	if err != nil || backup.entries != uint64(g.Size/cardSector-cardGPTSectors) {
		return g, invalid
	}

	parts := map[string]RawPartition{}
	for _, p := range g.Partitions {
		if _, ok := parts[p.Name]; ok {
			return g, invalid
		}
		parts[p.Name] = p
	}
	if parts["bootfs"].Offset < 4<<20 || parts["rootfs"].Offset < parts["bootfs"].Offset+parts["bootfs"].Size {
		return g, invalid
	}
	// Require the chipset's block boot record at the correct ROM offset
	// and the FSBL at its indicated location. Names and extensions are not
	// evidence of chip compatibility.
	record := func(offset int64, family string) bool {
		var b [80]byte
		if _, e := f.ReadAt(b[:], offset); e != nil || !validCardBootRecord(b[:], family) {
			return false
		}
		var marker [len(cardFSBLMagic)]byte
		_, e := f.ReadAt(marker[:], cardBootAddress(family))
		return e == nil && string(marker[:]) == cardFSBLMagic
	}
	k1, k3 := record(0, "k1"), record(1<<20, "k3")
	if k1 == k3 || k1 && (chip != "" && chip != "k1" || parts["fsbl"].Offset != cardBootAddress("k1")) || k3 && chip != "" && chip != "k3" {
		return g, invalid
	}
	boot := parts["bootfs"]
	if err = checkBootVolume(f, boot.Offset, boot.Size); err != nil {
		return g, err
	}
	return g, nil
}

// Keep partition GUIDs, filesystems and the hidden boot areas byte-exact.
// Rehome only the backup GPT and patch both headers and the protective MBR.
// Filesystem growth, when supported, remains the image's first-boot job.
func cardImageLayout(req Request, media cardDisk, prep *ImagePreparation) ([]cardRegion, error) {
	if req.Mode != cardBoot || len(prep.Files) != 1 || prep.Files[0].Name != "image.raw" || len(prep.Expanded) != 0 {
		return nil, fmt.Errorf("a raw boot image cannot be used to make a production card")
	}
	file, err := Payload(prep.Root, "image.raw", prep)
	if err != nil {
		return nil, err
	}
	if file.Size > media.Size {
		return nil, fmt.Errorf("boot card image exceeds medium capacity")
	}
	src, err := inspectCardImage(file.Path, req.Profile.ChipFamily)
	if err != nil {
		return nil, err
	}
	if sum, n, err := HashFile(file.Path); err != nil || n != src.Size || n != file.Size || sum != file.SHA256 {
		return nil, fmt.Errorf("boot card image changed")
	}
	f, err := os.Open(file.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	front, back := make([]byte, cardPrimaryBytes), make([]byte, cardBackupBytes)
	if _, err = f.ReadAt(front, 0); err != nil {
		return nil, err
	}
	if _, err = f.ReadAt(back, src.Size-cardBackupBytes); err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	if front[450] != 0xee || le.Uint32(front[454:]) != 1 || le.Uint32(front[458:]) != uint32(src.Size/cardSector-1) ||
		!bytes.Equal(front[462:510], make([]byte, 48)) || le.Uint16(front[510:]) != 0xaa55 {
		return nil, fmt.Errorf("invalid boot card protective MBR")
	}
	end := media.Size/cardSector - 1
	le.PutUint32(front[458:], uint32(end))
	fix := func(header []byte, at, other, table int64) error {
		if le.Uint32(header[12:]) != 92 {
			return fmt.Errorf("unrecognized card header")
		}
		cardPut64(header, 24, at)
		cardPut64(header, 32, other)
		cardPut64(header, 48, end-cardGPTSectors)
		cardPut64(header, 72, table)
		clear(header[16:20])
		le.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
		return nil
	}
	if err = fix(front[cardSector:], 1, end, 2); err != nil {
		return nil, err
	}
	if err = fix(back[len(back)-cardSector:], end, 1, end-cardGPTSectors+1); err != nil {
		return nil, err
	}
	n := src.Size - cardPrimaryBytes - cardBackupBytes
	return []cardRegion{
		{name: "boot-image", kind: "card-image", offset: cardPrimaryBytes, capacity: n, data: []cardFragment{{file: file.Path, offset: cardPrimaryBytes, size: n}}},
		{name: "backup-gpt", kind: "layout", offset: media.Size - cardBackupBytes, capacity: cardBackupBytes, data: []cardFragment{cardBytes(back)}},
		{name: "primary-gpt", kind: "layout", offset: 0, capacity: cardPrimaryBytes, data: []cardFragment{cardBytes(front)}},
	}, nil
}
