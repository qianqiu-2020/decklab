//go:build linux || darwin

package stationram

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"slices"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/pierrec/lz4/v4"
	"github.com/ulikunitz/xz"
)

func fixtureCPIO(t *testing.T, names ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	for i, name := range names {
		if err := newc(&buf, i+1, name, 0100755, 3, bytes.NewReader([]byte("abc"))); err != nil {
			t.Fatal(err)
		}
	}
	if err := newc(&buf, 0, "TRAILER!!!", 0, 0, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func fixtureCompress(t *testing.T, data []byte, codec string) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w io.WriteCloser
	var err error
	switch codec {
	case "gzip":
		w = gzip.NewWriter(&buf)
	case "zstd":
		w, err = zstd.NewWriter(&buf, zstd.WithEncoderConcurrency(1))
	case "xz":
		w, err = xz.NewWriter(&buf)
	case "lz4", "legacy":
		writer := lz4.NewWriter(&buf)
		err = writer.Apply(lz4.LegacyOption(codec == "legacy"))
		w = writer
	case "bzip2":
		tool, err := exec.LookPath("bzip2")
		if err != nil {
			t.Skip("no bzip2 encoder")
		}
		command := exec.CommandContext(t.Context(), tool, "-c")
		command.Stdin = bytes.NewReader(data)
		out, err := command.Output()
		if err != nil {
			t.Fatal(err)
		}
		return out
	default:
		t.Fatal(codec)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestNativeInitramfsCodecs(t *testing.T) {
	b := builder{ctx: t.Context(), native: &nativeImages{}}
	early := append(fixtureCPIO(t, "early"), make([]byte, 8192)...)
	original := fixtureCPIO(t, "./init", "scripts/local")
	if err := b.validateInitrd(original, false); err != nil {
		t.Fatal(err)
	}
	for _, codec := range []string{"gzip", "xz", "zstd", "lz4", "legacy", "bzip2"} {
		t.Run(codec, func(t *testing.T) {
			compressed := fixtureCompress(t, original, codec)
			data := slices.Concat(early, compressed)
			entries, err := initrdFiles(b.ctx, data)
			if err != nil || !slices.Equal(entries, []string{"early", "init", "scripts/local"}) {
				t.Fatal(entries, err)
			}
			if err := b.validateInitrd(data, false); err != nil {
				t.Fatal(err)
			}
			if err := b.validateInitrd(data[:len(early)+len(compressed)/2], false); err == nil {
				t.Fatal("accepted truncated compressed archive")
			}
			if codec == "zstd" || codec == "xz" || codec == "gzip" {
				got, err := unpackModule(t.Context(), compressed, codec)
				if err != nil || !bytes.Equal(got, original) {
					t.Fatal(err)
				}
				if _, err = unpackModule(t.Context(), compressed[:len(compressed)/2], codec); err == nil {
					t.Fatal("accepted truncated overlay module")
				}
			}
		})
	}
}

func TestNativeInitramfsPaddedGzip(t *testing.T) {
	b := builder{ctx: t.Context(), native: &nativeImages{}}
	base := fixtureCompress(t, fixtureCPIO(t, "init", "scripts/local"), "gzip")
	pad := make([]byte, 512)
	next := fixtureCompress(t, fixtureCPIO(t, "extra"), "gzip")
	for _, data := range [][]byte{slices.Concat(base, pad), slices.Concat(base, pad, next, pad)} {
		if err := b.validateInitrd(data, false); err != nil {
			t.Fatal("rejected padded original initramfs", err)
		}
	}
	for name, suffix := range map[string][]byte{
		"junk":       {1, 2, 3},
		"short-gzip": next[:len(next)-1],
		"modified":   fixtureCompress(t, fixtureCPIO(t, "scripts/ramroot"), "gzip"),
	} {
		if err := b.validateInitrd(slices.Concat(base, pad, suffix), false); err == nil {
			t.Errorf("ignored content after padding: %s", name)
		}
	}
}

func TestNativeInitramfsRejection(t *testing.T) {
	b := builder{ctx: t.Context(), native: &nativeImages{}}
	original := fixtureCPIO(t, "init", "scripts/local")
	crc := bytes.Clone(original)
	copy(crc, "070702")
	copy(crc[102:110], fmt.Sprintf("%08x", 'a'+'b'+'c'))
	if err := b.validateInitrd(crc, false); err != nil {
		t.Fatal(err)
	}
	crc[109] ^= 1
	invalid := map[string][]byte{
		"unknown": []byte("unsupported compression"), "bad-checksum": crc,
		"missing-trailer": original[:len(original)-4], "trailing-data": slices.Concat(original, []byte("bad")),
		"no-local": fixtureCPIO(t, "init"), "no-init": fixtureCPIO(t, "scripts/local"),
	}
	for _, name := range []string{"scripts/ramroot", "x/../y", "/absolute", "with\x00null", "with\nnewline"} {
		invalid[name] = fixtureCPIO(t, "init", "scripts/local", name)
	}
	for name, data := range invalid {
		if err := b.validateInitrd(data, false); err == nil {
			t.Errorf("accepted invalid initramfs: %q", name)
		}
	}
	if err := b.validateInitrd(original, true); err == nil {
		t.Error("accepted Debian initramfs in place of Buildroot")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	b.ctx = ctx
	if err := b.validateInitrd(original, false); err == nil {
		t.Error("accepted cancelled archive")
	}
}

func TestNativeRootCompression(t *testing.T) {
	b := builder{ctx: t.Context(), dir: t.TempDir(), native: &nativeImages{}}
	root, file := b.p("rootfs.ext4"), b.p("rootfs.gz")
	data := bytes.Repeat([]byte("disk"), 16384)
	size, sum := int64(len(data)), crc32.ChecksumIEEE(data)
	if err := os.WriteFile(root, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		limit int64
		crc   uint32
	}{{10, sum}, {size, sum + 1}} {
		if _, err := b.compressRoot(root, size, tc.crc, tc.limit); err == nil {
			t.Error("invalid compressed root")
		}
		if _, err := os.Lstat(file); !os.IsNotExist(err) {
			t.Fatal("invalid compression left a partial file", err)
		}
	}
	if name, err := b.compressRoot(root, size, sum, size); err != nil || name != "gzip" {
		t.Fatal(name, err)
	}
	compressed, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if contents, err := gunzip(compressed, size); err != nil || !bytes.Equal(contents, data) {
		t.Fatal("root contents changed", err)
	}
}
