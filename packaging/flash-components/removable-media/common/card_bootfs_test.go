package flashplan

import (
	"os"
	"strings"
	"testing"
)

// A small FAT12 volume with the same root long-name encoding as production
// media. An ordinary launch script and an installer marker may coexist.
func testBootVolume(marker string) []byte {
	b := make([]byte, 4096)
	copy(b, "\xeb\x3c\x90MSDOS5.0")
	cardPut16(b, 11, 512)
	b[13] = 1
	cardPut16(b, 14, 1)
	b[16] = 1
	cardPut16(b, 17, 16)
	cardPut16(b, 19, 8)
	b[21] = 0xf8
	cardPut16(b, 22, 1)
	copy(b[54:], "FAT12   ")
	cardPut16(b, 510, 0xaa55)
	copy(b[512:], "\xf8\xff\xff\xff\xff\xff")
	entries := []fatEntry{{name: "env_k3.txt", cluster: 2, source: cardBytes([]byte("env"))}}
	if marker != "" {
		entries = append(entries, fatEntry{name: marker, cluster: 3, source: cardBytes([]byte("{}"))})
	}
	dir, err := fatDirectory(entries, 0)
	if err != nil {
		panic(err)
	}
	copy(b[1024:], dir)
	copy(b[1536:], "env")
	copy(b[2048:], "{}")
	return b
}

func TestRejectInstallerAsBootCard(t *testing.T) {
	for _, chip := range []string{"k1", "k3"} {
		for _, marker := range []string{"partition_flash.json", "PARTITION_UNIVERSAL.JSON", "invalid-bootfs"} {
			b := testBootVolume(marker)
			if marker == "invalid-bootfs" {
				clear(b)
			}
			t.Run(chip+"-disk-"+marker, func(t *testing.T) {
				p := rawCardFixture(t, chip)
				f, e := os.OpenFile(p, os.O_WRONLY, 0600)
				if e != nil {
					t.Fatal(e)
				}
				_, e = f.WriteAt(b, 4<<20)
				if f.Close() != nil || e != nil {
					t.Fatal("bad disk fixture")
				}
				if _, e = inspectCardImage(p, chip); e == nil || !strings.Contains(e.Error(), "bootfs") {
					t.Fatal("did not reject wrong bootfs", e)
				}
			})
			t.Run(chip+"-package-"+marker, func(t *testing.T) {
				files := cardSample(chip)
				files["bundle/bootfs.img"] = b
				req, d := cardFixture(t, chip, makeTar(t, files, true), "sd", 128<<20)
				req.Mode = cardBoot
				if _, e := RunRemovable("media-plan", req, d, nil); e == nil || !strings.Contains(e.Error(), "bootfs") || d.downloads != 0 {
					t.Fatal("did not reject wrong bootfs before transfer", e)
				}
			})
		}
	}
}
