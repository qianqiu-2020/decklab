package flashplan

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// Sparse, synthetic GPT disk with the ROM records and two data partitions.
// No board, block node, host partitioning command or external image.
func rawCardFixture(t *testing.T, chip string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sdcard.img")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = f.Truncate(64 << 20); err != nil {
		t.Fatal(err)
	}
	put := func(at int64, b []byte) {
		t.Helper()
		if _, e := f.WriteAt(b, at); e != nil {
			t.Fatal(e)
		}
	}
	start, fsbl := int64(0), int64(128<<10)
	tag := "SDC\x00"
	if chip == "k3" {
		start, fsbl, tag = 1<<20, 1536<<10, "BLCK"
	}
	record := make([]byte, 80)
	copy(record, "\xf0\x14\x07\xb0\x01\x00\x01\x00"+tag)
	cardPut32(record, 16, cardSector)
	cardPut32(record, 32, fsbl)
	parts := []cardPart{{name: "fsbl", start: fsbl, size: 128 << 10}, {name: "bootfs", start: 4 << 20, size: 4 << 20}, {name: "rootfs", start: 8 << 20, size: 8 << 20}}
	headers, err := cardGPT(64<<20, "raw", parts, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range headers {
		off := r.offset
		for _, fragment := range r.data {
			put(off, fragment.data)
			off += fragment.size
		}
	}
	put(start, record)
	put(fsbl, []byte("\xe0\xd1\xde\x06"))
	put(4<<20, testBootVolume(""))
	put(9<<20, []byte("rootfs marker"))
	return path
}

func compressCard(t *testing.T, name, format string) string {
	t.Helper()
	input, e := os.Open(name)
	if e != nil {
		t.Fatal(e)
	}
	defer input.Close()
	path := name + "." + format
	out, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	var w io.Writer
	var c io.Closer
	if format == "zip" {
		z := zip.NewWriter(out)
		c = z
		w, e = z.Create(filepath.Base(name))
		if e != nil {
			t.Fatal(e)
		}
	} else {
		g := gzip.NewWriter(out)
		c, w = g, g
	}
	if _, e = io.Copy(w, input); e != nil {
		t.Fatal(e)
	}
	if c.Close() != nil || out.Close() != nil {
		t.Fatal("cannot seal image")
	}
	return path
}

func TestCardBootImage(t *testing.T) {
	for _, chip := range []string{"k1", "k3"} {
		t.Run(chip, func(t *testing.T) {
			path := rawCardFixture(t, chip)
			format := "zip"
			if chip == "k3" {
				format = "gz"
			}
			req, dev := cardFixture(t, chip, compressCard(t, path, format), "sd", 128<<20)
			r, e := RunRemovable("media-plan", req, dev, nil)
			if e != nil {
				t.Fatal(e)
			}
			plan := r["plan"].(*cardPlan)
			if dev.downloads != 0 || plan.Total != 64<<20 || len(plan.Writes) != 3 {
				t.Fatal("wrong image range")
			}
			if out := os.Getenv("DECKLAB_CARD_PLAN_OUTPUT"); out != "" {
				fd, err := os.OpenFile(filepath.Join(out, chip+"-image-boot-card.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				if err = json.NewEncoder(fd).Encode(plan); err != nil {
					t.Fatal(err)
				}
				if err = fd.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if format == "zip" {
				prepared, err := PrepareImage(req.Request, nil)
				if err != nil {
					t.Fatal(err)
				}
				alternate := req.Request
				alternate.Mode = "full"
				if _, err = preparedImport(alternate, prepared); err == nil {
					t.Fatal("a card archive escaped into ordinary flashing")
				}
			}
			req.CardPlan = plan
			req.TaskID, req.AttemptID = "one", "one"
			res, e := RunRemovable("media-execute", req, dev, nil)
			if e != nil || res["verified_bytes"] != plan.Total || dev.hashes != dev.writes {
				t.Fatal(e, res)
			}
			checkCardGPT(t, dev)
			if g, e := inspectCardImage(dev.medium.Name(), chip); e != nil || g.Size != 128<<20 {
				t.Fatal("invalid expanded GPT", e)
			}
			var got [13]byte
			if _, e = dev.medium.ReadAt(got[:], 9<<20); e != nil || string(got[:]) != "rootfs marker" {
				t.Fatal("body changed", e)
			}
			src, e := os.Open(path)
			if e != nil {
				t.Fatal(e)
			}
			defer src.Close()
			a, b := make([]byte, cardPrimaryBytes), make([]byte, cardPrimaryBytes)
			if _, e = src.ReadAt(a, 0); e != nil {
				t.Fatal(e)
			}
			if _, e = dev.medium.ReadAt(b, 0); e != nil {
				t.Fatal(e)
			}
			if !bytes.Equal(a[:458], b[:458]) || !bytes.Equal(a[1024:], b[1024:]) {
				t.Fatal("boot or partition identifiers changed")
			}
		})
	}
}

func TestCardImageRejections(t *testing.T) {
	path := rawCardFixture(t, "k3")
	req, d := cardFixture(t, "k3", path, "sd", 128<<20)
	req.Mode = cardProduction
	if _, e := RunRemovable("media-plan", req, d, nil); e == nil || d.downloads != 0 {
		t.Fatal("made production card out of boot image")
	}
	req.Mode = cardBoot
	r, e := RunRemovable("media-plan", req, d, nil)
	if e != nil || r["plan"] == nil || d.downloads != 0 {
		t.Fatal("plain boot image", e)
	}
	if _, err := inspectCardImage(path, "k1"); err == nil {
		t.Fatal("accepted other chip")
	}
	if ok, e := importCardArchive(filepath.Dir(path)); e != nil || !ok {
		t.Fatal("single image import failed", e)
	}
	path = filepath.Join(filepath.Dir(path), "image.raw")
	f, e := os.OpenFile(path, os.O_RDWR, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	for _, offset := range []int64{512, 1024, 1 << 20, 1536 << 10, (64 << 20) - 1024, (64 << 20) - 512} {
		var buf [1]byte
		if _, e = f.ReadAt(buf[:], offset); e != nil {
			t.Fatal(e)
		}
		if _, e = f.WriteAt([]byte{buf[0] ^ 1}, offset); e != nil {
			t.Fatal(e)
		}
		if _, e = inspectCardImage(path, "k3"); e == nil {
			t.Errorf("ignored damage at %d", offset)
		}
		if _, e = f.WriteAt(buf[:], offset); e != nil {
			t.Fatal(e)
		}
	}
	if e = os.WriteFile(filepath.Join(filepath.Dir(path), "extra.img"), []byte("not an image"), 0600); e != nil {
		t.Fatal(e)
	}
	if ok, _ := importCardArchive(filepath.Dir(path)); ok {
		t.Fatal("selected from ambiguous archive")
	}
}
