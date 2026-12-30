//go:build linux || darwin

package stationram

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationimage"
)

var (
	releaseBanner = regexp.MustCompile(`Linux version ([0-9][A-Za-z0-9._+~-]{0,100}) \(`)
	imageMagic    = []byte("RISCV\x00\x00\x00RSC\x05")
)

func gunzip(in []byte, limit int64) ([]byte, error) {
	r, e := gzip.NewReader(bytes.NewReader(in))
	if e != nil {
		return nil, e
	}
	defer r.Close()
	data, e := io.ReadAll(io.LimitReader(r, limit+1))
	if e != nil || len(data) == 0 || int64(len(data)) > limit {
		return nil, errors.New("invalid or oversized gzip boot data")
	}
	return data, nil
}
func (b *builder) buildroot() (a *assets, e error) {
	f, e := os.Open(b.p("bootfs.img"))
	if e != nil {
		return nil, errors.New("Buildroot archive requires a FAT bootfs.img")
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return nil, e
	}
	files, e := stationimage.FATFiles(f, st.Size(), map[string]int64{"Image": maxAsset, "initramfs-generic.img": maxAsset, "k3-pico-itx.dtb": 1 << 20})
	if e != nil {
		return nil, e
	}
	kernel := files["Image"]
	banner := releaseBanner.FindSubmatch(kernel)
	start := bytes.Index(kernel, []byte("IKCFG_ST\x1f\x8b"))
	if start < 0 || banner == nil {
		return nil, errors.New("Buildroot kernel has no embedded config or version")
	}
	raw, _, ok := bytes.Cut(kernel[start+8:], []byte("IKCFG_ED"))
	if !ok {
		return nil, errors.New("invalid Buildroot kernel configuration")
	}
	config, e := gunzip(raw, 1<<20)
	if e != nil {
		return nil, e
	}
	return &assets{kernel, files["initramfs-generic.img"], config, files["k3-pico-itx.dtb"], string(banner[1])}, nil
}
func isKernel(data []byte) bool { return len(data) >= 60 && bytes.Equal(data[48:60], imageMagic) }
func kernelImage(data []byte) ([]byte, error) {
	if bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		var e error
		data, e = gunzip(data, maxAsset)
		if e != nil {
			return nil, e
		}
	}
	if isKernel(data) {
		return data, nil
	}
	bad := errors.New("kernel must be a RISC-V Image or a RISC-V 64-bit EFI kernel containing one Linux section")
	if len(data) < 64 || string(data[:2]) != "MZ" {
		return nil, bad
	}
	u16 := binary.LittleEndian.Uint16
	u32 := binary.LittleEndian.Uint32
	offset := int64(u32(data[60:]))
	size := int64(len(data))
	if offset > size-24 || string(data[offset:offset+6]) != "PE\x00\x00\x64\x50" {
		return nil, bad
	}
	n := int64(u16(data[offset+6:]))
	pos := offset + 24 + int64(u16(data[offset+20:]))
	if n == 0 || pos+n*40 > size {
		return nil, bad
	}
	var linux []byte
	for range n {
		s := data[pos : pos+40]
		pos += 40
		if string(s[:8]) != ".linux\x00\x00" {
			continue
		}
		length, count, start := int64(u32(s[8:])), int64(u32(s[16:])), int64(u32(s[20:]))
		if linux != nil || length > count || start+count > size || length == 0 {
			return nil, bad
		}
		linux = data[start : start+length]
	}
	if !isKernel(linux) {
		return nil, bad
	}
	return linux, nil
}
func (b *builder) validateInitrd(original []byte, buildroot bool) error {
	var files []string
	// Distributions such as Arch don't ship Debian's initramfs-tools.
	// Choose the reader before parsing. A tool failure is still fatal.
	if b.native != nil || findTool(b.toolPath, "lsinitramfs") == "" {
		var err error
		files, err = initrdFiles(b.ctx, original)
		if err != nil {
			return err
		}
	} else {
		path := b.p("initrd.original")
		if e := os.WriteFile(path, original, 0600); e != nil {
			return e
		}
		data, e := b.read(32<<20, "lsinitramfs", path)
		if e != nil {
			return e
		}
		files = strings.Split(string(data), "\n")
	}
	need := []string{"init", "scripts/local"}
	if buildroot {
		need = []string{"init", "usr/bin/busybox", "bin/sh", "bin/mount", "bin/cat", "bin/gzip", "bin/mkdir", "bin/rm", "bin/sleep", "sbin/insmod", "sbin/switch_root"}
	}
	if slices.Contains(files, "scripts/ramroot") {
		return errors.New("expected an unmodified initramfs")
	}
	for _, key := range need {
		if !slices.Contains(files, key) {
			return errors.New("missing original initramfs tool " + key)
		}
	}
	return nil
}
func pad(w io.Writer, n int64) error {
	_, e := w.Write([]byte{0, 0, 0}[:(-n)&3])
	return e
}
func newc(w io.Writer, inode int, name string, mode int, n int64, src io.Reader) error {
	links := 1
	if mode&0170000 == 0040000 {
		links = 2
	}
	if n < 0 || n > gib {
		return errors.New("invalid archive entry size")
	}
	header := fmt.Sprintf("070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%s\x00", inode, mode, 0, 0, links, 0, n, 0, 0, 0, 0, len(name)+1, 0, name)
	if _, e := io.WriteString(w, header); e != nil {
		return e
	}
	if e := pad(w, int64(len(header))); e != nil {
		return e
	}
	if n > 0 {
		if _, e := io.CopyN(w, src, n); e != nil {
			return e
		}
	}
	return pad(w, n)
}
func (b *builder) appendRoot(w io.Writer, original, module []byte, packed *os.File, buildroot bool) error {
	script := func(index int, name, asset string, mode int) error {
		data, e := os.ReadFile(filepath.Join(b.assets, "ramboot", asset))
		if e != nil || len(data) == 0 || len(data) > 1<<20 {
			return errors.New("missing RAM root script")
		}
		return newc(w, index, name, mode, int64(len(data)), bytes.NewReader(data))
	}
	if buildroot {
		if _, e := w.Write(original); e != nil {
			return e
		}
		if e := pad(w, int64(len(original))); e != nil {
			return e
		}
		if e := script(1, "init", "ramboot-buildroot-init.sh", 0100755); e != nil {
			return e
		}
	}
	if e := newc(w, 1, "scripts", 0040755, 0, nil); e != nil {
		return e
	}
	if e := newc(w, 2, "ramroot", 0040700, 0, nil); e != nil {
		return e
	}
	if e := script(3, "scripts/ramroot", "ramboot-root.sh", 0100644); e != nil {
		return e
	}
	if len(module) > 0 {
		if e := newc(w, 4, "ramroot/overlay.ko", 0100600, int64(len(module)), bytes.NewReader(module)); e != nil {
			return e
		}
	}
	stat, e := packed.Stat()
	if e != nil {
		return e
	}
	i := 0
	for off := int64(0); off < stat.Size(); off += gib {
		size := min(gib, stat.Size()-off)
		if e = newc(w, 5+i, fmt.Sprintf("ramroot/rootfs.%04d", i), 0100600, size, checkedReader{b.ctx, io.NewSectionReader(packed, off, size)}); e != nil {
			return e
		}
		i++
	}
	if buildroot {
		sum, e := digest(b.ctx, packed)
		if e != nil {
			return e
		}
		if e = newc(w, 5+i, "ramroot/checksum", 0100400, int64(len(sum)+1), strings.NewReader(sum+"\n")); e != nil {
			return e
		}
	}
	if e = newc(w, 0, "TRAILER!!!", 0, 0, nil); e != nil {
		return e
	}
	if !buildroot {
		_, e = w.Write(original)
	}
	return e
}
