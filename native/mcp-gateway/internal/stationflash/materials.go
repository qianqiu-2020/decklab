package stationflash

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"decklab/mcp-gateway/internal/strictjson"
)

const (
	K3RAM       = "spacemit-ram-v1"
	K1NOR       = "spacemit-k1-nor-v1"
	K1Boot      = "spacemit-k1-ramboot-v1"
	K3Boot      = "spacemit-k3-ramboot-v1"
	loaderLimit = 16 << 20
)

var (
	digestRE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	badLoader   = &Failure{Status: 503, Message: "invalid or missing RAM loader materials"}
	staleLoader = &Failure{Status: 409, Message: "RAM loader checksum or workspace changed"}
	planName    = regexp.MustCompile(`^plan-[A-Za-z0-9_-]{8}$`)
)

// Only an installed manifest may supply executable RAM materials. Neither
// USB replies nor callers supply host filenames.
type Materials struct {
	directory string
	digest    string
	families  Document
}

func checksum(b []byte) string          { x := sha256.Sum256(b); return hex.EncodeToString(x[:]) }
func sub(m Document, k string) Document { v, _ := m[k].(Document); return v }
func str(m Document, k string) string   { v, _ := m[k].(string); return v }
func regular(root *os.Root, name string, limit int64) ([]byte, error) {
	st, e := root.Lstat(name)
	if e != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > limit {
		return nil, badLoader
	}
	file, e := root.Open(name)
	if e != nil {
		return nil, badLoader
	}
	defer file.Close()
	info, e := file.Stat()
	if e != nil || !os.SameFile(st, info) {
		return nil, badLoader
	}
	raw, e := io.ReadAll(io.LimitReader(file, limit+1))
	if e != nil || int64(len(raw)) != st.Size() {
		return nil, badLoader
	}
	return raw, nil
}
func LoadMaterials(path string) (*Materials, error) {
	if !filepath.IsAbs(path) {
		return nil, badLoader
	}
	root, e := os.OpenRoot(filepath.Dir(path))
	if e != nil {
		return nil, badLoader
	}
	defer root.Close()
	b, e := regular(root, filepath.Base(path), 65536)
	if e != nil {
		return nil, e
	}
	doc, e := strictjson.Decode(b)
	v, _ := doc.(Document)
	if e != nil || v["version"] != json.Number("1") || sub(v, "families") == nil {
		return nil, badLoader
	}
	return &Materials{filepath.Dir(path), checksum(b), sub(v, "families")}, nil
}
func (m *Materials) group(family, mode string) Document {
	if m == nil || family != "k1" && family != "k3" {
		return nil
	}
	d := sub(m.families, family)
	protocol := str(d, "protocol")
	switch mode {
	case "ram-boot":
		d = sub(d, "ram_boot")
		if family == "k1" && d["protocol"] == K1Boot || family == "k3" && d["protocol"] == K3Boot {
			return d
		}
	case "nor", "identity":
		if family == "k1" {
			d = sub(d, "nor")
			if d["protocol"] == K1NOR {
				return d
			}
		} else if protocol == K3RAM {
			return d
		}
	case "flash":
		if protocol == "stock" || protocol == K3RAM {
			return d
		}
	}
	return nil
}
func validEntry(d Document, fsbl bool) bool {
	for k := range d {
		if k != "file" && k != "sha256" && !(fsbl && k == "training_slots") {
			return false
		}
	}
	return filepath.IsLocal(str(d, "file")) && digestRE.MatchString(str(d, "sha256"))
}
func (m *Materials) Installed(family, mode string, usb2 bool) bool {
	d := m.group(family, mode)
	if d == nil {
		return false
	}
	root, e := os.OpenRoot(m.directory)
	if e != nil {
		return false
	}
	defer root.Close()
	for _, k := range []string{"fsbl", imageKey(family, mode, usb2)} {
		ent := sub(d, k)
		if !validEntry(ent, k == "fsbl") {
			return false
		}
		f, e := root.Lstat(str(ent, "file"))
		if e != nil || !f.Mode().IsRegular() || f.Size() <= 0 || f.Size() > loaderLimit {
			return false
		}
	}
	return true
}
func imageKey(family, mode string, usb2 bool) string {
	if family == "k3" && mode != "ram-boot" && (mode == "identity" || usb2) {
		return "usb2_uboot"
	}
	return "uboot"
}
func OwnedWorkspace(base, path string) bool {
	if filepath.Clean(path) != path || !filepath.IsAbs(path) {
		return false
	}
	parent, name := filepath.Dir(path), filepath.Base(path)
	if !(parent == filepath.Join(base, "cache") && planName.MatchString(name) || parent == filepath.Join(base, "images") && digestRE.MatchString(name)) {
		return false
	}
	resolved, e := filepath.EvalSymlinks(path)
	if e != nil || resolved != path {
		return false
	}
	st, e := os.Lstat(path)
	return e == nil && st.IsDir()
}
func materialFile(ctx context.Context, root *os.Root, ent Document, fsbl bool) ([]byte, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if !validEntry(ent, fsbl) {
		return nil, badLoader
	}
	b, e := regular(root, str(ent, "file"), loaderLimit)
	if e != nil {
		return nil, e
	}
	if checksum(b) != ent["sha256"] {
		return nil, staleLoader
	}
	return b, ctx.Err()
}
func publish(root *os.Root, name string, b []byte) error {
	dir := filepath.Dir(name)
	if e := root.MkdirAll(dir, 0700); e != nil {
		return staleLoader
	}
	for d := dir; d != "."; d = filepath.Dir(d) {
		st, e := root.Lstat(d)
		if e != nil || !st.IsDir() {
			return staleLoader
		}
	}
	if _, e := root.Lstat(name); errors.Is(e, os.ErrNotExist) {
		tmp := name + "." + rand.Text()
		f, e := root.OpenFile(tmp, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
		if e != nil {
			return staleLoader
		}
		defer root.Remove(tmp)
		_, e = f.Write(b)
		if e == nil {
			e = f.Sync()
		}
		if err := f.Close(); err != nil || e != nil {
			return staleLoader
		}
		if e = root.Rename(tmp, name); e != nil && !errors.Is(e, os.ErrExist) {
			return staleLoader
		}
	}
	saved, e := regular(root, name, loaderLimit)
	if e != nil || checksum(saved) != checksum(b) {
		return staleLoader
	}
	return nil
}
func (m *Materials) Stage(ctx context.Context, base, workspace, family, mode string, usb2 bool, training *Training) (Document, error) {
	d := m.group(family, mode)
	if d == nil || !OwnedWorkspace(base, workspace) {
		return nil, badLoader
	}
	src, e := os.OpenRoot(m.directory)
	if e != nil {
		return nil, badLoader
	}
	defer src.Close()
	dst, e := os.OpenRoot(workspace)
	if e != nil {
		return nil, staleLoader
	}
	defer dst.Close()
	dir := "ram-loaders"
	if filepath.Dir(workspace) == filepath.Join(base, "images") {
		dir = filepath.Join(dir, m.digest, family)
	}
	key := imageKey(family, mode, usb2)
	if key == "usb2_uboot" {
		dir = filepath.Join(dir, "usb2")
	}
	out := Document{"protocol": d["protocol"], "chip_family": family}
	for _, k := range []string{"fsbl", key} {
		entry := sub(d, k)
		b, e := materialFile(ctx, src, entry, k == "fsbl")
		if e != nil {
			return nil, e
		}
		file, id := "u-boot.itb", "uboot"
		if k == "fsbl" {
			id, file = "fsbl", filepath.Join("factory", "FSBL.bin")
			if training != nil && family == "k3" && mode != "identity" && entry["sha256"] == training.FSBL && entry["training_slots"] != nil {
				if e = training.embed(b, sub(entry, "training_slots")); e != nil {
					return nil, e
				}
				dir = filepath.Join(dir, "trained-"+checksum(b)[:16])
				out["trained_for"] = training.Serial
			}
		}
		rel := filepath.Join(dir, file)
		if e = publish(dst, rel, b); e != nil {
			return nil, e
		}
		out[id] = Document{"path": filepath.Join(workspace, rel), "size": len(b), "sha256": checksum(b), "id": id, "name": filepath.Base(file)}
	}
	return out, ctx.Err()
}
func (m *Materials) FSBLDigest() string {
	if m == nil {
		return ""
	}
	return str(sub(sub(m.families, "k3"), "fsbl"), "sha256")
}
func PhysicalPort(d Document) string {
	data, _ := json.Marshal(d["port_path"])
	var parts []int
	if json.Unmarshal(data, &parts) != nil || len(parts) == 0 {
		return ""
	}
	return strings.ReplaceAll(strings.Trim(string(data), "[]"), ",", "-")
}
