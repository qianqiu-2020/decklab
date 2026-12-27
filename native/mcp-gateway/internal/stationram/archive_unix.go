//go:build linux || darwin

// Package stationram prepares a RAM-only boot payload. It never opens device
// nodes, mounts images, executes their contents or writes into the input file.
package stationram

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"hash/crc32"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ulikunitz/xz"
	"golang.org/x/sys/unix"
)

const (
	gib      = 1 << 30
	maxAsset = 256 << 20
)

type checkedReader struct {
	ctx context.Context
	io.Reader
}

func (r checkedReader) Read(b []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	return r.Reader.Read(b)
}
func digest(ctx context.Context, r io.Reader) (string, error) {
	h := sha256.New()
	if _, e := io.Copy(h, checkedReader{ctx, r}); e != nil {
		return "", e
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func space(dir string) int64 {
	var fs syscall.Statfs_t
	if syscall.Statfs(dir, &fs) != nil {
		return 0
	}
	return max(0, int64(fs.Bavail)*int64(fs.Bsize)-(256<<20))
}

type archive struct {
	ctx       context.Context
	dir       string
	remaining int64
	roots     map[string]string
	rootCRC   hash.Hash32
}

func (a *archive) partition(name string, size int64, regular bool, source io.Reader) error {
	base := path.Base(name)
	switch base {
	case "rootfs.ext4", "bootfs.img", "bootfs.ext4":
	default:
		return nil
	}
	_, dup := a.roots[base]
	if dup || strings.HasPrefix(name, "/") || strings.Contains("/"+name+"/", "/../") || !regular || size <= 0 {
		return errors.New("unsafe, empty or ambiguous partition member")
	}
	if size > a.remaining || size > space(a.dir) {
		return errors.New("partition images exceed available RAM or disk space")
	}
	a.roots[base] = path.Dir(name)
	a.remaining -= size
	// Only the three constant basenames can reach the host filesystem.
	f, e := os.OpenFile(filepath.Join(a.dir, base), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	// Check the compressor's gzip trailer without rereading the partition.
	var dst io.Writer = f
	if base == "rootfs.ext4" {
		a.rootCRC = crc32.NewIEEE()
		dst = io.MultiWriter(f, a.rootCRC)
	}
	n, e := io.Copy(dst, checkedReader{a.ctx, io.LimitReader(source, size+1)})
	closeErr := f.Close()
	if e != nil || closeErr != nil || n != size {
		return errors.New("incomplete or corrupt partition image")
	}
	return nil
}
func (a *archive) extract(file *os.File, size int64) error {
	if z, e := zip.NewReader(file, size); e == nil {
		if len(z.File) > 65536 {
			return errors.New("too many archive members")
		}
		for _, item := range z.File {
			switch path.Base(item.Name) {
			case "rootfs.ext4", "bootfs.ext4", "bootfs.img":
			default:
				continue
			}
			f, e := item.Open()
			if e != nil {
				return errors.New("unreadable archive member")
			}
			e = a.partition(item.Name, int64(item.UncompressedSize64), item.Mode().IsRegular(), f)
			_ = f.Close()
			if e != nil {
				return e
			}
		}
	} else {
		raw := bufio.NewReader(checkedReader{a.ctx, io.NewSectionReader(file, 0, size)})
		h, _ := raw.Peek(6)
		var src io.Reader = raw
		switch {
		case bytes.HasPrefix(h, []byte{0x1f, 0x8b}):
			g, e := gzip.NewReader(raw)
			if e != nil {
				return e
			}
			defer g.Close()
			src = g
		case bytes.HasPrefix(h, []byte("BZh")):
			src = bzip2.NewReader(raw)
		case bytes.Equal(h, []byte("\xfd7zXZ\x00")):
			x, e := (xz.ReaderConfig{DictCap: 64 << 20}).NewReader(raw)
			if e != nil {
				return e
			}
			src = x
		}
		tr := tar.NewReader(checkedReader{a.ctx, src})
		for count := 0; ; count++ {
			h, e := tr.Next()
			if e == io.EOF {
				break
			}
			if e != nil || count >= 65536 {
				return errors.New("invalid OS partition archive")
			}
			if e = a.partition(h.Name, h.Size, h.Typeflag == tar.TypeReg, tr); e != nil {
				return e
			}
		}
	}
	root, ok := a.roots["rootfs.ext4"]
	if !ok {
		return errors.New("archive must contain a single rootfs.ext4 partition")
	}
	if boot, ok := a.roots["bootfs.ext4"]; ok && boot != root {
		return errors.New("root and boot partitions are from different archive directories")
	}
	return nil
}

func unpack(ctx context.Context, file *os.File, dir, want string, ram int64) (*archive, error) {
	var before, after unix.Stat_t
	if unix.Fstat(int(file.Fd()), &before) != nil || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Size <= 0 {
		return nil, errors.New("input archive unavailable")
	}
	sum, e := digest(ctx, io.NewSectionReader(file, 0, before.Size))
	if e != nil {
		return nil, e
	}
	if sum != want {
		return nil, errors.New("input does not match the sealed image digest")
	}
	a := archive{ctx: ctx, dir: dir, remaining: ram - 2*gib, roots: map[string]string{}}
	if e = a.extract(file, before.Size); e != nil {
		return nil, e
	}
	if unix.Fstat(int(file.Fd()), &after) != nil || before.Size != after.Size || before.Mtim != after.Mtim || before.Ctim != after.Ctim {
		return nil, errors.New("input changed during preparation")
	}
	return &a, nil
}
