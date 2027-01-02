//go:build decklab_registry_slice

package stationartifact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/stationpath"
)

// Only a controller import creates this private reference. Neither an uploaded
// JSON document nor a filename can give a generic transfer access to a path.
type archiveRef struct {
	ID         string `json:"id"`
	Path       string `json:"path"`
	SHA256     string `json:"sha256"`
	ModifiedNS int64  `json:"modified_ns"`
	Revision   string `json:"revision"`
}

const archiveRefLimit = 256 << 10

func archiveChanged() error {
	return problem(409, "控制机镜像包已移动、修改或不可读，请重新选择原文件导入")
}

func (s *Store) CreateArchive(ctx context.Context, name string, size int64, task string) (*Record, error) {
	return s.create(ctx, Owner{Actor: "web", Serial: new(string)}, "upload", name, size, &task, 0600, true)
}

// Recheck both the open file and the path a child process will open. Checking
// the revision also catches a replacement with the same size and mtime.
func (a *archiveRef) check(f *os.File, size int64) error {
	fi, e := f.Stat()
	if e != nil || !fi.Mode().IsRegular() || fi.Size() != size || fi.ModTime().UnixNano() != a.ModifiedNS ||
		a.Revision == "" || archiveRevision(f, fi) != a.Revision || !stationpath.Physical(a.Path) {
		return archiveChanged()
	}
	current, e := os.Lstat(a.Path)
	if e != nil || !os.SameFile(fi, current) {
		return archiveChanged()
	}
	return nil
}

func (s *Store) FinishArchive(ctx context.Context, id, task string, f *os.File, initial os.FileInfo, progress func(int64) error) (*Record, error) {
	source := archiveRef{ID: id, Path: f.Name(), ModifiedNS: initial.ModTime().UnixNano(), Revision: archiveRevision(f, initial)}
	if e := source.check(f, initial.Size()); e != nil {
		return nil, e
	}
	info, e := f.Stat()
	if e != nil || !os.SameFile(initial, info) {
		return nil, archiveChanged()
	}
	h := sha256.New()
	buf := make([]byte, 1<<20)
	for off := int64(0); off < initial.Size(); {
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		n, e := io.ReadFull(f, buf[:min(int64(len(buf)), initial.Size()-off)])
		if e != nil {
			return nil, archiveChanged()
		}
		h.Write(buf[:n])
		off += int64(n)
		if e = progress(off); e != nil {
			return nil, e
		}
	}
	if e = source.check(f, initial.Size()); e != nil {
		return nil, e
	}
	source.SHA256 = hex.EncodeToString(h.Sum(nil))
	data, e := json.Marshal(source)
	if e != nil || len(data) > archiveRefLimit {
		return nil, problem(400, "控制机镜像包路径无效")
	}
	l := s.lock(id)
	defer s.unlock(id, l)
	r, e := s.get(ctx, id, Owner{Actor: "web"})
	if e != nil {
		return nil, e
	}
	if task == "" || !matches(r, task) || r.State != "writing" || r.Direction != "upload" || r.Serial != "" ||
		r.Received != r.Size || r.Size != initial.Size() || r.Name != filepath.Base(source.Path) || !stationimage.Archive(r.Name) {
		return nil, problem(409, "invalid controller archive")
	}
	sealing, e := s.state(ctx, r, "sealing")
	if e != nil {
		return nil, e
	}
	if e = s.writeOrigin(id+".archive.json", data); e != nil {
		return nil, e
	}
	state, empty := "ready", ""
	ready, e := s.change(ctx, sealing, changes{State: &state, SHA256: &source.SHA256})
	if e != nil {
		return nil, e
	}
	return s.change(ctx, ready, changes{TaskID: &empty})
}

func (s *Store) archive(r *Record) (*archiveRef, error) {
	if r.Actor != "web" || r.Serial != "" || r.Direction != "upload" || !stationimage.Archive(r.Name) {
		return nil, nil
	}
	data, e := s.readOrigin(r.ID+".archive.json", archiveRefLimit)
	if e != nil || data == nil {
		return nil, e
	}
	var a archiveRef
	if json.Unmarshal(data, &a) != nil || a.ID != r.ID || a.SHA256 != r.SHA256 || !checksum.MatchString(a.SHA256) ||
		!filepath.IsAbs(a.Path) || filepath.Clean(a.Path) != a.Path || filepath.Base(a.Path) != r.Name || a.Revision == "" {
		return nil, archiveChanged()
	}
	return &a, nil
}

// StoredImage returns a sealed upload suitable for unattended preparation.
// Check both source markers even if a stray blob exists. Never resolve an
// external path here. Ready sources cannot be converted into references.
func (s *Store) StoredImage(ctx context.Context, id string, o Owner) (*Record, error) {
	l := s.lock(id)
	defer s.unlock(id, l)
	r, err := s.get(ctx, id, o)
	if err != nil {
		return nil, err
	}
	if r.Direction != "upload" || r.State != "ready" || r.TaskID != nil {
		return nil, problem(409, "artifact is unavailable")
	}
	for _, suffix := range []string{".directory.json", ".archive.json"} {
		if _, err := s.root.Lstat(id + suffix); !errors.Is(err, os.ErrNotExist) {
			return nil, problem(409, "image source is not a stored upload")
		}
	}
	f, err := s.file(id+".bin", r.Size, false)
	if err != nil {
		return nil, err
	}
	return r, f.Close()
}

// ReadImage is deliberately separate from Read. Only image preparation,
// planning and RAM boot may resolve a local archive.
func (s *Store) ReadImage(ctx context.Context, id string, o Owner, task string) (*Record, *Reader, error) {
	return s.read(ctx, id, o, task, true)
}

func (a *archiveRef) open(r *Record) (*os.File, error) {
	tree := stationimage.Tree{Root: filepath.Dir(a.Path)}
	f, e := tree.Open(stationimage.Member{Name: r.Name, Size: r.Size, ModifiedNS: a.ModifiedNS})
	if e != nil {
		return nil, archiveChanged()
	}
	if e = a.check(f, r.Size); e != nil {
		f.Close()
		return nil, e
	}
	return f, nil
}

func (r *Reader) LocalArchive() bool { return r.checkArchive != nil }

func (r *Reader) CheckSource() error {
	if r.LocalArchive() {
		return r.checkArchive()
	}
	return nil
}
