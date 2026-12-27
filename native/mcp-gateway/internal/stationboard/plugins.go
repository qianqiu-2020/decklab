package stationboard

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"decklab/mcp-gateway/internal/stationrelease"
	"decklab/mcp-gateway/internal/strictjson"
)

type plugin struct{ id, label, driver string }

var plugins = []plugin{
	{"esphome-board-driver", "ESPHome 串口板控", "esphome-board"},
	{"modbus-driver", "Modbus 继电器", "modbus-relay"},
}

const maxFile = 4 << 20

var errInstall = errors.New("插件下载或校验失败，请检查发布渠道和本机目录")

type pluginState struct{ state, phase, message string }
type Market struct {
	mu     sync.Mutex
	states map[string]pluginState
}

func Supported() bool {
	return runtime.GOARCH == "amd64" && (runtime.GOOS == "linux" || runtime.GOOS == "windows") ||
		runtime.GOARCH == "arm64" && runtime.GOOS == "darwin"
}
func installed(path string) bool { fi, e := os.Lstat(path); return e == nil && fi.Mode().IsRegular() }
func (p plugin) path(base, version string) string {
	return filepath.Join(base, "board-drivers", p.id, version)
}
func (p plugin) binary(target string) string {
	name := "decklab-" + p.id
	if target == "windows" {
		name += ".exe"
	}
	return name
}
func (m *Market) status(p plugin, base, version string) object {
	status := m.states[p.id]
	if status.state == "" {
		status.state = "available"
	}
	manifest := ""
	if stationrelease.ValidVersion(version) {
		root := p.path(base, version)
		if installed(filepath.Join(root, "receipt.json")) && installed(filepath.Join(root, "manifest.json")) {
			if installed(filepath.Join(root, p.binary(runtime.GOOS))) {
				manifest = filepath.Join(root, "manifest.json")
				status = pluginState{state: "installed"}
			} else if status.state == "available" {
				status = pluginState{state: "failed", message: "插件程序缺失或不可用，可尝试重新安装原版本。"}
			}
		}
	}
	return object{"id": p.id, "label": p.label, "state": status.state, "phase": status.phase, "error": status.message, "built_in": p.id == "esphome-board-driver", "manifest": manifest}
}

func (m *Market) List(base, version string) []object {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := []object{}
	if Supported() {
		for _, p := range plugins {
			result = append(result, m.status(p, base, version))
		}
	}
	return result
}

// Queue returns the active request on duplicate submissions. The collector
// owns the worker lifetime even when the browser closes.
func (m *Market) Queue(ctx context.Context, workers *sync.WaitGroup, base, version, id string) (object, error) {
	if !Supported() {
		return nil, invalid
	}
	for _, p := range plugins {
		if p.id != id {
			continue
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		current := m.status(p, base, version)
		if current["state"] == "installed" || current["state"] == "installing" {
			return current, nil
		}
		if m.states == nil {
			m.states = map[string]pluginState{}
		}
		m.states[id] = pluginState{state: "installing", phase: "preparing"}
		workers.Go(func() {
			progress := func(phase string) {
				m.mu.Lock()
				defer m.mu.Unlock()
				m.states[id] = pluginState{state: "installing", phase: phase}
			}
			err := p.install(ctx, base, version, progress)
			m.mu.Lock()
			defer m.mu.Unlock()
			if err != nil {
				m.states[id] = pluginState{state: "failed", message: errInstall.Error()}
			} else {
				delete(m.states, id)
			}
		})
		return m.status(p, base, version), nil
	}
	return nil, invalid
}

func (p plugin) install(ctx context.Context, base, version string, progress func(string)) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	root := filepath.Dir(exe)
	if runtime.GOOS == "darwin" {
		pkg, data, err := p.macArchive(root, version)
		if err != nil {
			return err
		}
		progress("unpacking")
		return p.installArchive(ctx, base, version, "darwin", pkg, data, progress)
	}
	if runtime.GOOS == "windows" && filepath.Base(root) != "_internal" {
		if _, e := os.Stat(filepath.Join(root, "_internal")); e == nil {
			root = filepath.Join(root, "_internal")
		}
	}
	ch, err := stationrelease.Open(root, version)
	if err != nil {
		return err
	}
	target := runtime.GOOS
	suffix := ".tar.gz"
	if target == "windows" {
		suffix = ".zip"
	}
	filename := "decklab-" + p.id + "-" + version + "-" + target + "-amd64" + suffix
	pkg, err := ch.Component(ctx, target+"-"+p.id, filename, maxFile*2)
	if err != nil {
		return err
	}
	progress("downloading")
	var buf bytes.Buffer
	if err = ch.Download(ctx, pkg, &buf); err != nil {
		return err
	}
	progress("unpacking")
	return p.installArchive(ctx, base, version, target, pkg, buf.Bytes(), progress)
}

func (p plugin) installArchive(ctx context.Context, base, version, target string, pkg stationrelease.Package, data []byte, progress func(string)) error {
	binary := p.binary(target)
	entries, e := unpack(data, binary, target)
	if e != nil || target == "darwin" && !macDriverBinary(entries[binary]) {
		return errInstall
	}
	root := p.path(base, version)
	raw, e := strictjson.Decode(entries["manifest.example.json"])
	manifest, _ := raw.(object)
	platforms, _ := manifest["platforms"].([]any)
	args, _ := manifest["argv"].([]any)
	if e != nil || manifest["id"] != p.driver || len(platforms) != 1 || platforms[0] != target || len(args) == 0 {
		return errInstall
	}
	args[0] = filepath.Join(root, binary)
	config, e := json.MarshalIndent(manifest, "", "  ")
	if e != nil {
		return e
	}
	if _, e = ParseManifest(config, target); e != nil {
		return e
	}
	entries["manifest.json"] = append(config, '\n')
	entries["receipt.json"], e = json.Marshal(object{"version": version, "archive": pkg.Name, "sha256": pkg.SHA256})
	if e != nil {
		return e
	}
	progress("installing")
	for _, dir := range []string{filepath.Join(base, "board-drivers"), filepath.Dir(root)} {
		if e = os.Mkdir(dir, 0700); e != nil && !errors.Is(e, os.ErrExist) {
			return e
		}
		fi, e := os.Lstat(dir)
		if e != nil || !fi.IsDir() {
			return errInstall
		}
	}
	if fi, err := os.Lstat(root); err == nil {
		if !fi.IsDir() {
			return errInstall
		}
		return repairMissingBinary(ctx, root, fi, binary, entries)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Create a private sibling on the same volume and publish only the
	// complete, validated tree. Archive names never select destination paths.
	tmp, e := os.MkdirTemp(filepath.Dir(root), ".install-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	if e = os.Mkdir(filepath.Join(tmp, "licenses"), 0700); e != nil {
		return e
	}
	for filename, b := range entries {
		mode := os.FileMode(0600)
		if filename == binary {
			mode = 0755
		}
		if e = os.WriteFile(filepath.Join(tmp, filename), b, mode); e != nil {
			return e
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return os.Rename(tmp, root)
}

func repairMissingBinary(ctx context.Context, root string, original os.FileInfo, binary string, entries map[string][]byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	if fi, err := dir.Stat("."); err != nil || !os.SameFile(original, fi) {
		return errInstall
	}
	if _, err := dir.Lstat(binary); !errors.Is(err, os.ErrNotExist) {
		return errInstall
	}
	for _, name := range []string{"manifest.json", "receipt.json"} {
		expected := entries[name]
		existing, err := bundleFile(dir, name, int64(len(expected)))
		if err != nil || !bytes.Equal(expected, existing) {
			return errInstall
		}
	}
	tmp := ".repair-" + rand.Text()
	f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0755)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	_, writeErr := f.Write(entries[binary])
	if closeErr := f.Close(); writeErr != nil || closeErr != nil {
		return errors.Join(writeErr, closeErr)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Publish atomically without replacing a program restored by another process.
	return dir.Link(tmp, binary)
}

func unpack(data []byte, binary, target string) (map[string][]byte, error) {
	expected := map[string]bool{binary: true, "README.md": true, "LICENSE": true, "NOTICE": true, "licenses/Go-LICENSE": true, "licenses/golang-x-sys-LICENSE": true, "manifest.example.json": true}
	entries := map[string][]byte{}
	add := func(name string, n int64, r io.Reader) error {
		if !expected[name] || n <= 0 || n > maxFile || name == "manifest.example.json" && n > 16384 {
			return errInstall
		}
		content, err := io.ReadAll(io.LimitReader(r, n+1))
		if err != nil || int64(len(content)) != n {
			return errInstall
		}
		entries[name] = content
		delete(expected, name)
		return nil
	}
	if target == "windows" {
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil || len(z.File) != len(expected) {
			return nil, errInstall
		}
		for _, f := range z.File {
			if f.ExternalAttrs>>16&0170000 != 0100000 || !f.Mode().IsRegular() {
				return nil, errInstall
			}
			r, e := f.Open()
			if e != nil {
				return nil, e
			}
			e = add(f.Name, int64(f.UncompressedSize64), r)
			r.Close()
			if e != nil {
				return nil, e
			}
		}
	} else {
		stream, e := gzip.NewReader(bytes.NewReader(data))
		if e != nil {
			return nil, e
		}
		defer stream.Close()
		bounded := &io.LimitedReader{R: stream, N: lenBudget}
		t := tar.NewReader(bounded)
		for {
			hdr, e := t.Next()
			if e == io.EOF {
				break
			}
			if e != nil || hdr.Typeflag != tar.TypeReg || !hdr.FileInfo().Mode().IsRegular() || add(hdr.Name, hdr.Size, t) != nil {
				return nil, errInstall
			}
		}
		tail, e := io.ReadAll(bounded)
		if e != nil || bounded.N <= 0 || strings.Trim(string(tail), "\x00") != "" {
			return nil, errInstall
		}
	}
	if len(expected) != 0 {
		return nil, errInstall
	}
	return entries, nil
}

const lenBudget = 8 * maxFile
