//go:build linux || darwin

package stationram

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKernel(t *testing.T) {
	kernel := make([]byte, 96)
	copy(kernel[48:], imageMagic)
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write(kernel)
	w.Close()
	uki := make([]byte, 4096)
	copy(uki, "MZ")
	binary.LittleEndian.PutUint32(uki[60:], 256)
	copy(uki[256:], "PE\x00\x00\x64\x50")
	binary.LittleEndian.PutUint16(uki[262:], 1)
	s := uki[280:]
	copy(s, ".linux")
	for off, value := range map[int]uint32{8: 96, 16: 128, 20: 1024} {
		binary.LittleEndian.PutUint32(s[off:], value)
	}
	copy(uki[1024:], kernel)
	for _, file := range [][]byte{kernel, gz.Bytes(), uki} {
		got, e := kernelImage(file)
		if e != nil || !bytes.Equal(got, kernel) {
			t.Fatal(e)
		}
	}
	for _, part := range []int{256, 260, 262, 280, 288, 300, 1072} {
		v := bytes.Clone(uki)
		v[part] ^= 255
		if _, e := kernelImage(v); e == nil {
			t.Errorf("accepted changed EFI field %d", part)
		}
	}
	for _, v := range [][]byte{uki[:64], nil, gz.Bytes()[:12], kernel[:50]} {
		if _, e := kernelImage(v); e == nil {
			t.Error("accepted truncated kernel")
		}
	}
}
func TestInitramfsLayout(t *testing.T) {
	dir := t.TempDir()
	root, e := filepath.Abs("../../../..")
	if e != nil {
		t.Fatal(e)
	}
	b := builder{ctx: t.Context(), dir: dir, assets: root}
	packed, e := os.CreateTemp(dir, "packed")
	if e != nil {
		t.Fatal(e)
	}
	defer packed.Close()
	payload := []byte("verified-root")
	packed.Write(payload)
	orig := []byte("early")
	for _, br := range []bool{false, true} {
		var v bytes.Buffer
		if e = b.appendRoot(&v, orig, []byte("overlay"), packed, br); e != nil {
			t.Fatal(e)
		}
		out := v.String()
		if strings.HasPrefix(out, string(orig)) != br || strings.HasSuffix(out, string(orig)) == br || strings.Count(out, "TRAILER!!!") != 1 || !strings.Contains(out, "ramroot/rootfs.0000") || !strings.Contains(out, string(payload)) || strings.Contains(out, "ramroot/checksum\x00") != br {
			t.Fatal("initramfs order")
		}
	}
	for i := 0; i < 12; i++ {
		var out bytes.Buffer
		if e = newc(&out, 1, "abc", 0100600, int64(i), bytes.NewReader(payload)); e != nil || out.Len()%4 != 0 {
			t.Fatal(e)
		}
	}
	if e = newc(io.Discard, 1, "short", 0100600, 15, bytes.NewReader(payload)); e == nil {
		t.Fatal("short entry")
	}
}
func TestArchiveMembership(t *testing.T) {
	for _, format := range []string{"zip", "tar"} {
		for _, kind := range []string{"ok", "outside", "absolute", "duplicate", "empty", "symlink", "budget", "mixed", "wrong-hash"} {
			t.Run(format+"-"+kind, func(t *testing.T) {
				dir := t.TempDir()
				f, e := os.CreateTemp(dir, "archive")
				if e != nil {
					t.Fatal(e)
				}
				defer f.Close()
				root := map[string]string{"absolute": "/rootfs.ext4", "outside": "../rootfs.ext4"}[kind]
				if root == "" {
					root = "os/rootfs.ext4"
				}
				names := []string{root}
				if kind == "mixed" {
					names = append(names, "other/bootfs.ext4")
				}
				if kind == "duplicate" {
					names = append(names, "other/rootfs.ext4")
				}
				data := []byte("payload")
				if kind == "empty" {
					data = nil
				}
				if format == "zip" {
					z := zip.NewWriter(f)
					for _, name := range names {
						h := &zip.FileHeader{Name: name}
						if kind == "symlink" {
							h.SetMode(os.ModeSymlink | 0600)
						}
						w, e := z.CreateHeader(h)
						if e != nil {
							t.Fatal(e)
						}
						w.Write(data)
					}
					if e = z.Close(); e != nil {
						t.Fatal(e)
					}
				} else {
					tw := tar.NewWriter(f)
					for _, name := range names {
						h := &tar.Header{Name: name, Size: int64(len(data)), Mode: 0600}
						if kind == "symlink" {
							h.Typeflag = tar.TypeSymlink
							h.Linkname = "other"
							h.Size = 0
							data = nil
						}
						if e = tw.WriteHeader(h); e != nil {
							t.Fatal(e)
						}
						if _, e = tw.Write(data); e != nil {
							t.Fatal(e)
						}
					}
					if e = tw.Close(); e != nil {
						t.Fatal(e)
					}
				}
				f.Seek(0, 0)
				sum, e := digest(t.Context(), f)
				if e != nil {
					t.Fatal(e)
				}
				if kind == "wrong-hash" {
					sum = ""
				}
				ram := int64(4 * gib)
				if kind == "budget" {
					ram = 2 * gib
				}
				if _, e := unpack(t.Context(), f, dir, sum, ram); (e == nil) != (kind == "ok") {
					t.Fatalf("unexpected result %v", e)
				}
			})
		}
	}
}
