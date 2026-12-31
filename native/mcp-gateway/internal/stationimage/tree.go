package stationimage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationpath"
)

const MaxDescriptor = 8 << 20

var ErrDirectory = errors.New("目录不存在或包含符号链接")
var ErrMember = errors.New("镜像文件不存在或已变化")
var ErrChanged = errors.New("目录已变化，请刷新文件列表后重试")
var ErrCapacity = errors.New("镜像目录文件过多或超过展开容量限制")
var ErrNotText = errors.New("文件不是可预览的 UTF-8 文本")

type Member struct {
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	ModifiedNS int64  `json:"modified_ns"`
}
type Tree struct {
	Root     string
	Files    []Member
	Bytes    int64
	Revision string
}

func Archive(name string) bool {
	lower := strings.ToLower(name)
	for _, suffix := range []string{".tar.gz", ".tgz", ".zip", ".tar"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}
func directoryRoot(path string) (*os.Root, error) {
	path = stationpath.StoragePath(path)
	if !stationpath.Physical(path) {
		return nil, ErrDirectory
	}
	root, e := os.OpenRoot(path)
	if errors.Is(e, fs.ErrPermission) {
		return nil, fs.ErrPermission
	}
	if e != nil {
		return nil, ErrDirectory
	}
	return root, nil
}
func Browse(ctx context.Context, path string) (Doc, error) {
	root, e := directoryRoot(path)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	path = root.Name()
	listing, e := fs.ReadDir(root.FS(), ".")
	if e != nil {
		return nil, ErrDirectory
	}
	slices.SortStableFunc(listing, func(a, b fs.DirEntry) int {
		return strings.Compare(strings.ToLower(a.Name()), strings.ToLower(b.Name()))
	})
	dirs, archives, files := []Doc{}, []Doc{}, []Doc{}
	for _, d := range listing {
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		if d.Type()&os.ModeSymlink != 0 || !utf8.ValidString(d.Name()) {
			continue
		}
		m := Doc{"name": d.Name()}
		if d.IsDir() {
			m["path"] = filepath.Join(path, d.Name())
			dirs = append(dirs, m)
		} else if d.Type().IsRegular() {
			f, e := root.Lstat(d.Name())
			if e != nil || !f.Mode().IsRegular() {
				continue
			}
			m["size"] = f.Size()
			if Archive(d.Name()) {
				m["path"] = filepath.Join(path, d.Name())
				archives = append(archives, m)
			} else {
				files = append(files, m)
			}
		}
		if len(dirs)+len(archives)+len(files) >= 1000 {
			break
		}
	}
	return Doc{"directory": path, "parent": filepath.Dir(path), "directories": dirs, "archives": archives, "files": files}, nil
}

func ScanTree(ctx context.Context, path string) (*Tree, error) {
	root, e := directoryRoot(path)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	tree := &Tree{Root: root.Name(), Files: []Member{}}
	e = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrPermission) {
			return fs.ErrPermission
		}
		if err != nil || d.Type()&os.ModeSymlink != 0 || !utf8.ValidString(name) || strings.Contains(name, "\\") {
			return ErrMember
		}
		if e := ctx.Err(); e != nil {
			return e
		}
		if d.IsDir() {
			return nil
		}
		f, e := root.Lstat(filepath.FromSlash(name))
		if errors.Is(e, fs.ErrPermission) {
			return fs.ErrPermission
		}
		if e != nil || !f.Mode().IsRegular() {
			return ErrMember
		}
		if len(tree.Files) >= 32768 || f.Size() < 0 || f.Size() > 32<<30-tree.Bytes {
			return ErrCapacity
		}
		tree.Bytes += f.Size()
		tree.Files = append(tree.Files, Member{name, f.Size(), f.ModTime().UnixNano()})
		return nil
	})
	if e != nil {
		return nil, e
	}
	slices.SortFunc(tree.Files, func(a, b Member) int { return strings.Compare(a.Name, b.Name) })
	sum := sha256.Sum256([]byte(stationconfig.ASCIIJSON(tree.Files)))
	tree.Revision = hex.EncodeToString(sum[:])
	return tree, nil
}

// The JSON seal is intentionally compatible with the collector's older
// descriptor. The separately stored sidecar proves it came from a host import.
func (t *Tree) Descriptor(choice Doc) ([]byte, error) {
	found := false
	for _, f := range t.Files {
		if filepath.Base(f.Name) == "fastboot.yaml" {
			found = true
			break
		}
	}
	if !found {
		return nil, errors.New("镜像目录缺少 fastboot.yaml")
	}
	doc := Doc{"version": 1, "directory": t.Root, "files": t.Files}
	if len(choice) > 0 {
		doc["table_choice"] = choice
	}
	data := stationconfig.CompactASCII(doc)
	if data == "" || len(data) > MaxDescriptor {
		return nil, ErrCapacity
	}
	return []byte(data), nil
}
func (t *Tree) Match(ctx context.Context) error {
	fresh, e := ScanTree(ctx, t.Root)
	if e != nil {
		return e
	}
	if fresh.Revision != t.Revision {
		return ErrChanged
	}
	return nil
}
func (t *Tree) Select(name string) (Member, error) {
	if name == "." || !fs.ValidPath(name) || strings.Contains(name, "\\") || !filepath.IsLocal(filepath.FromSlash(name)) {
		return Member{}, ErrMember
	}
	i, ok := slices.BinarySearchFunc(t.Files, name, func(m Member, s string) int { return strings.Compare(m.Name, s) })
	if !ok {
		return Member{}, ErrMember
	}
	return t.Files[i], nil
}
func (m Member) Matches(info os.FileInfo) bool {
	return info != nil && info.Mode().IsRegular() && info.Size() == m.Size && info.ModTime().UnixNano() == m.ModifiedNS
}
func (t *Tree) Open(m Member) (*os.File, error) {
	name := filepath.FromSlash(m.Name)
	if !filepath.IsLocal(name) || !stationpath.Physical(filepath.Join(t.Root, name)) {
		return nil, ErrMember
	}
	root, e := directoryRoot(t.Root)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	before, e := root.Lstat(name)
	if e != nil || !m.Matches(before) {
		return nil, ErrChanged
	}
	f, e := root.Open(name)
	if errors.Is(e, fs.ErrPermission) {
		return nil, fs.ErrPermission
	}
	if e != nil {
		return nil, ErrMember
	}
	after, e := f.Stat()
	if e != nil || !os.SameFile(before, after) || !m.Matches(after) {
		f.Close()
		return nil, ErrChanged
	}
	return f, nil
}
func (t *Tree) ReadText(m Member) (string, error) {
	if m.Size > 1<<20 {
		return "", ErrCapacity
	}
	f, e := t.Open(m)
	if e != nil {
		return "", e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, m.Size+1))
	if e != nil || int64(len(b)) != m.Size {
		return "", ErrMember
	}
	after, e := f.Stat()
	if e != nil || !m.Matches(after) {
		return "", ErrChanged
	}
	// Binary members can be valid UTF-8 (for example, zero-filled payloads).
	if !utf8.Valid(b) {
		return "", ErrNotText
	}
	for _, c := range b {
		if c == 0x7f || c < ' ' && c != '\t' && c != '\n' && c != '\f' && c != '\r' {
			return "", ErrNotText
		}
	}
	return string(b), nil
}
