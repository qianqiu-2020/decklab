package flashplan

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type scratchCard struct {
	Device
	nativeDevice
	medium                       *os.File
	active                       string
	failWrite, failHash, missing bool
	downloads, writes, hashes    int
	pending                      []byte
	blocks                       int64
}

const testCardID = "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"

func (dev *scratchCard) Download(data []byte, _ func(int, int)) error {
	if len(data) == 0 || len(data) > cardChunk || len(data)%cardSector != 0 || dev.pending != nil {
		panic("bad download")
	}
	dev.pending = data
	dev.downloads++
	return nil
}
func (dev *scratchCard) rangeOf(cmd, op string) (int64, int64) {
	var start, count int64
	prefix := "deckmedia " + op + " " + dev.active + " " + testCardID + " "
	n, err := fmt.Sscanf(cmd, prefix+"%x %x", &start, &count)
	if err != nil || n != 2 || count <= 0 || start < 0 || start+count > dev.blocks || count*cardSector > cardChunk {
		panic("unexpected command: " + cmd)
	}
	return start, count
}
func (dev *scratchCard) NativeCommandQuiet(cmd string) error {
	start, count := dev.rangeOf(cmd, "write")
	if int64(len(dev.pending)) != count*cardSector {
		panic("wrong write length")
	}
	dev.writes++
	if dev.failWrite {
		return io.ErrClosedPipe
	}
	_, err := dev.medium.WriteAt(dev.pending, start*cardSector)
	dev.pending = nil
	return err
}
func (dev *scratchCard) NativeCommand(cmd string) (string, error) {
	if cmd == "deckmedia scan" {
		if dev.missing {
			return "DL_END 1 0\n", nil
		}
		return fmt.Sprintf("DL_MEDIA %s %d %s\nDL_END 1 1\n", dev.active, dev.blocks, testCardID), nil
	}
	if strings.HasPrefix(cmd, "deckmedia ") {
		start, count := dev.rangeOf(cmd, "hash")
		h := sha256.New()
		if _, e := io.CopyN(h, io.NewSectionReader(dev.medium, start*cardSector, count*cardSector), count*cardSector); e != nil {
			return "", e
		}
		dev.hashes++
		if dev.failHash {
			h.Write([]byte{0})
		}
		return fmt.Sprintf("DL_HASH %x %x %x\r\n", start, count, h.Sum(nil)), nil
	}
	return dev.nativeDevice.NativeCommand(cmd)
}

func cardFixture(t *testing.T, family, path, slot string, size int64) (RemovableRequest, *scratchCard) {
	t.Helper()
	req := importRequest(t, path)
	req.Version, req.BoardSerial, req.Endpoint, req.TargetID, req.TargetGeneration = 1, "BOARD-1", "isolated", "target-1", "generation-1"
	req.Verify = "required"
	req.Mode = cardBoot
	req.Device = DeviceSelector{VendorID: 0x361c, PortPath: []int{3, 2}, USBAddress: 14}
	req.Profile = Profile{ID: "auto-spacemit-gpt-v1", ChipFamily: family, Storages: []Storage{{ID: "active", LayoutSource: "spacemit-gpt", SizeGetvar: "disk-size", SectorSize: 512, PackageTables: []string{cardSystemTable}}}}
	req.Artifact.ID = strings.Repeat("b", 24)
	req.MaxCacheBytes, req.MaxExpandedBytes = 128<<30, 128<<30
	req.TargetStorage = "mmc:0"
	if slot != "sd" {
		req.TargetStorage = "usb:" + slot[3:]
	}
	var base Device
	if family == "k1" {
		_, b := diskK1Fixture()
		b.version = k1DiskVersion
		base = b
	} else {
		b := gptProbe(t, 512)
		b.vars["version-bootloader"] = "U-Boot 2022.10" + stockRAMVersion
		b.vars["version-IC"] = "K3"
		b.vars["physical-serial"] = req.BoardSerial
		base = b
	}
	disk, err := os.CreateTemp(t.TempDir(), "card-*.img")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { disk.Close() })
	if err = disk.Truncate(size); err != nil {
		t.Fatal(err)
	}
	return RemovableRequest{Request: req, MediaID: testCardID}, &scratchCard{Device: base, nativeDevice: base.(nativeDevice), medium: disk, blocks: size / cardSector, active: slot}
}

func TestCardArchive(t *testing.T) {
	path := os.Getenv("DECKLAB_CARD_TEST_ARCHIVE")
	if path == "" {
		t.Skip("optional local archive test")
	}
	family := os.Getenv("DECKLAB_CARD_TEST_CHIP")
	if family != "k1" && family != "k3" {
		t.Fatal("DECKLAB_CARD_TEST_CHIP must identify k1 or k3")
	}
	slot := "sd"
	if family == "k3" {
		slot = "usb0"
	}
	req, d := cardFixture(t, family, path, slot, 32<<30)
	modes := []string{cardBoot, cardProduction}
	if os.Getenv("DECKLAB_CARD_BOOT_IMAGE") == "1" {
		modes = modes[:1]
	}
	for _, mode := range modes {
		if mode == cardProduction {
			var err error
			d.medium, err = os.CreateTemp(t.TempDir(), "production-*.img")
			if err != nil {
				t.Fatal(err)
			}
			defer d.medium.Close()
			if err = d.medium.Truncate(d.blocks * cardSector); err != nil {
				t.Fatal(err)
			}
		}
		t.Run(mode, func(t *testing.T) {
			req.Mode = mode
			req.CardPlan = nil
			result, err := RunRemovable("media-plan", req, d, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.CardPlan = result["plan"].(*cardPlan)
			req.TaskID, req.AttemptID = "attempt-1", "attempt-1"
			result, err = RunRemovable("media-execute", req, d, nil)
			if err != nil || result["verified_bytes"] != req.CardPlan.Total {
				t.Fatal(err)
			}
			checkCardGPT(t, d)
			t.Log("wrote and verified", req.CardPlan.Total, "bytes")
			// Optional export is exclusively a new regular file in a private
			// temporary directory, never an existing disk or block device.
			if out := os.Getenv("DECKLAB_CARD_TEST_OUTPUT"); out != "" {
				if err = d.medium.Sync(); err != nil {
					t.Fatal(err)
				}
				desc, e := json.MarshalIndent(req.CardPlan.Writes, "", "  ")
				if e != nil {
					t.Fatal(e)
				}
				if err = os.Link(d.medium.Name(), filepath.Join(out, mode+".img")); err != nil {
					t.Fatal(err)
				}
				fd, e := os.OpenFile(filepath.Join(out, mode+".json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
				if e != nil {
					t.Fatal(e)
				}
				if _, err = fd.Write(desc); err != nil {
					t.Fatal(err)
				}
				fd.Close()

			}
		})
	}
}

func checkCardGPT(t *testing.T, d *scratchCard) {
	t.Helper()
	for _, at := range []int64{1, d.blocks - 1} {
		header := make([]byte, 512)
		if _, err := d.medium.ReadAt(header, at*cardSector); err != nil {
			t.Fatal(err)
		}
		crc := binary.LittleEndian.Uint32(header[16:])
		clear(header[16:20])
		if string(header[:8]) != "EFI PART" || crc32.ChecksumIEEE(header[:92]) != crc || int64(binary.LittleEndian.Uint64(header[24:])) != at {
			t.Fatal("invalid gpt header")
		}
		table := make([]byte, cardEntries*cardEntryBytes)
		off := int64(binary.LittleEndian.Uint64(header[72:])) * cardSector
		if _, err := d.medium.ReadAt(table, off); err != nil || crc32.ChecksumIEEE(table) != binary.LittleEndian.Uint32(header[88:]) || bytes.Equal(table[:16], make([]byte, 16)) {
			t.Fatal("invalid GPT array")
		}
	}
}
