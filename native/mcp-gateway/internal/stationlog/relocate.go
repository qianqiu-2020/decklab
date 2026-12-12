package stationlog

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Relocation stages log copies across an identity transition. The caller holds
// the writers paused until the registry returns a definite outcome. Unknown
// commits keep both versions, since either could be authoritative on recovery.
type Relocation struct {
	root, dest *os.Root
	path       string
	entries    []staged
	sources    []string
}
type staged struct {
	source, target string
	old, new       os.FileInfo
	made           bool
}
type Outcome uint8

const (
	Uncertain Outcome = iota
	Committed
	RolledBack
)

var errArchiveConflict = errors.New("log archive collision or changed file")

func EnsureDirectory(base *os.Root, path string) (*os.Root, error) {
	if path == "" || path == "." || !filepath.IsLocal(path) || filepath.Clean(path) != path {
		return nil, errArchiveConflict
	}
	parent := base
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		err := parent.Mkdir(part, 0750)
		if err != nil && !errors.Is(err, os.ErrExist) {
			if parent != base {
				parent.Close()
			}
			return nil, err
		}
		next, err := Directory(parent, part)
		if parent != base {
			parent.Close()
		}
		if err != nil {
			return nil, err
		}
		parent = next
	}
	return parent, nil
}
func Prepare(base *os.Root, target string) (*Relocation, error) {
	dest, e := EnsureDirectory(base, target)
	if e != nil {
		return nil, e
	}
	return &Relocation{root: base, dest: dest, path: target}, nil
}
func unchanged(root *os.Root, name string, original os.FileInfo) bool {
	info, e := root.Lstat(name)
	return e == nil && original != nil && info.Mode().IsRegular() && os.SameFile(info, original) && info.Size() == original.Size() && info.ModTime() == original.ModTime()
}
func (r *Relocation) Finish(outcome Outcome) error {
	if r.dest == nil {
		return nil
	}
	defer func() { r.dest.Close(); r.dest = nil }()
	var first error
	for _, v := range r.entries {
		if outcome == Uncertain || outcome == RolledBack && !v.made {
			continue
		}
		if !unchanged(r.root, v.source, v.old) || !unchanged(r.dest, v.target, v.new) {
			if first == nil {
				first = errArchiveConflict
			}
			continue
		}
		root, path := r.root, v.source
		if outcome == RolledBack {
			root, path = r.dest, v.target
		}
		if e := root.Remove(path); e != nil && first == nil {
			first = e
		}
	}
	if outcome == Committed {
		for _, d := range r.sources {
			// Remove only an empty source directory. Other files can remain there.
			if fi, e := r.root.Lstat(d); e == nil && fi.IsDir() {
				_ = r.root.Remove(d)
			}
		}
	}
	return first
}
func (r *Relocation) Stage(ctx context.Context, path, prefix string) error {
	if path == "" || path == r.path {
		return nil
	}
	for _, v := range r.sources {
		if v == path {
			return nil
		}
	}
	dir, e := Directory(r.root, path)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	defer dir.Close()
	files, e := Files(dir)
	if e != nil {
		return e
	}
	for _, f := range files {
		if e := ctx.Err(); e != nil {
			return e
		}
		if e := r.copy(ctx, dir, path, prefix, f); e != nil {
			return e
		}
	}
	r.sources = append(r.sources, path)
	return nil
}
func copyDigest(ctx context.Context, in *os.File, out io.Writer) (string, error) {
	h := sha256.New()
	w := io.MultiWriter(out, h)
	for {
		if e := ctx.Err(); e != nil {
			return "", e
		}
		_, e := io.CopyN(w, in, 1<<20)
		if errors.Is(e, io.EOF) {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if e != nil {
			return "", e
		}
	}
}
func (r *Relocation) copy(ctx context.Context, src *os.Root, path, prefix string, f File) error {
	in, e := f.Open(src)
	if e != nil {
		return e
	}
	defer in.Close()
	source := filepath.Join(path, f.Name)
	tmp := ".relocate-" + rand.Text()
	out, e := r.dest.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0640)
	if e != nil {
		return e
	}
	defer r.dest.Remove(tmp)
	digest, e := copyDigest(ctx, in, out)
	if e == nil {
		e = out.Sync()
	}
	closeErr := out.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	if !unchanged(r.root, source, f.info) {
		return errArchiveConflict
	}
	pathHash := sha256.Sum256([]byte(filepath.Join(r.root.Name(), source)))
	for _, extra := range []string{"", hex.EncodeToString(pathHash[:6]) + "-", digest[:24] + "-"} {
		name := prefix + extra + f.Name
		if prefix+extra != "" && !strings.HasPrefix(name, f.Kind+"-") {
			if _, err := r.dest.Lstat(name); errors.Is(err, os.ErrNotExist) {
				name = f.Kind + "-" + name
			}
		}
		fi, e := r.dest.Lstat(name)
		made := false
		if errors.Is(e, os.ErrNotExist) {
			// Publish atomically, without overwriting existing history.
			if e = r.dest.Link(tmp, name); e != nil {
				return e
			}
			fi, e = r.dest.Lstat(name)
			made = true
		}
		if e != nil || !fi.Mode().IsRegular() {
			return errArchiveConflict
		}
		if !made {
			if fi.Size() != f.Size {
				continue
			}
			v := File{Name: name, Size: fi.Size(), info: fi}
			existing, e := v.Open(r.dest)
			if e != nil {
				return e
			}
			hash, e := copyDigest(ctx, existing, io.Discard)
			existing.Close()
			if e != nil {
				return e
			}
			if hash != digest {
				continue
			}
		}
		r.entries = append(r.entries, staged{source, name, f.info, fi, made})
		return nil
	}
	return errArchiveConflict
}
