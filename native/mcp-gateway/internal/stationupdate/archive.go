package stationupdate

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

var (
	errArchive = errors.New("组件归档、文件路径或 SHA-256 校验无效")
	reserved   = regexp.MustCompile("(?i)^(CON|PRN|AUX|NUL|CONIN\\$|CONOUT\\$|COM[0-9¹²³]|LPT[0-9¹²³])$")
)

type bundle struct {
	manifest object
	entries  map[string]*zip.File
}

func validPath(name string) bool {
	if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:<>\"|?*") {
		return false
	}
	for _, r := range name {
		if r < 32 {
			return false
		}
	}
	for part := range strings.SplitSeq(name, "/") {
		base, _, _ := strings.Cut(part, ".")
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || reserved.MatchString(base) {
			return false
		}
	}
	return true
}

// Snapshot an offline artifact before opening the archive. The source may be
// replaced or written concurrently by the local user.
func verified(path, expected, dir string, limit int64) (*os.File, error) {
	dst, e := os.CreateTemp(dir, ".verified-")
	if e != nil {
		return nil, e
	}
	// Darwin reads the verified copy only through this descriptor.
	// An interrupted archive check must not strand a second copy of the ZIP.
	if runtime.GOOS == "darwin" {
		if e = os.Remove(dst.Name()); e != nil {
			dst.Close()
			return nil, e
		}
	}
	if e = copyVerified(path, expected, dst, limit); e != nil {
		discard(dst)
		return nil, e
	}
	if _, e = dst.Seek(0, io.SeekStart); e != nil {
		discard(dst)
		return nil, e
	}
	return dst, nil
}

func copyVerified(path, expected string, dst *os.File, limit int64) error {
	if !digestPattern.MatchString(expected) || !regular(path) {
		return errArchive
	}
	src, e := os.Open(path)
	if e != nil {
		return e
	}
	defer src.Close()
	fi, e := src.Stat()
	if e != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > limit {
		return errArchive
	}
	h := sha256.New()
	n, e := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, limit+1))
	if e != nil || n != fi.Size() || hex.EncodeToString(h.Sum(nil)) != expected {
		return errArchive
	}
	return nil
}
func discard(f *os.File) {
	f.Close()
	if runtime.GOOS != "darwin" {
		os.Remove(f.Name())
	}
}
func openBundle(f *os.File, manifest string, count int, maxBytes, maxManifest uint64) (bundle, error) {
	fi, e := f.Stat()
	if e != nil {
		return bundle{}, e
	}
	z, e := zip.NewReader(f, fi.Size())
	if e != nil || len(z.File) < 2 || len(z.File) > count {
		return bundle{}, errArchive
	}
	b := bundle{entries: map[string]*zip.File{}}
	seen := map[string]bool{}
	for _, file := range z.File {
		name := file.Name
		norm := strings.ToLower(name)
		if seen[norm] || !validPath(name) || !file.Mode().IsRegular() || file.UncompressedSize64 > maxBytes {
			return bundle{}, errArchive
		}
		maxBytes -= file.UncompressedSize64
		seen[norm] = true
		if name == manifest {
			if file.UncompressedSize64 > maxManifest {
				return bundle{}, errArchive
			}
			reader, e := file.Open()
			if e != nil {
				return bundle{}, errArchive
			}
			raw, e := io.ReadAll(io.LimitReader(reader, int64(maxManifest)+1))
			reader.Close()
			if e != nil || uint64(len(raw)) != file.UncompressedSize64 {
				return bundle{}, errArchive
			}
			b.manifest = decode(raw)
		} else {
			b.entries[name] = file
		}
	}
	files := child(b.manifest, "files")
	if len(files) != len(b.entries) {
		return bundle{}, errArchive
	}
	for name := range b.entries {
		if !digestPattern.MatchString(get(files, name)) {
			return bundle{}, errArchive
		}
	}
	return b, nil
}
func (b bundle) extract(dir string) error {
	for name, file := range b.entries {
		target := filepath.Join(dir, filepath.FromSlash(name))
		if e := os.MkdirAll(filepath.Dir(target), 0755); e != nil {
			return e
		}
		source, e := file.Open()
		if e != nil {
			return errArchive
		}
		dest, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if e != nil {
			source.Close()
			return e
		}
		h := sha256.New()
		n, e := io.Copy(io.MultiWriter(dest, h), io.LimitReader(source, int64(file.UncompressedSize64)+1))
		source.Close()
		closeErr := dest.Close()
		if e != nil || closeErr != nil || uint64(n) != file.UncompressedSize64 || hex.EncodeToString(h.Sum(nil)) != child(b.manifest, "files")[name] {
			return errArchive
		}
	}
	return nil
}
