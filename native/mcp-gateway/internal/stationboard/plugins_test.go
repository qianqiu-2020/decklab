package stationboard

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"decklab/mcp-gateway/internal/stationrelease"
)

func pluginArchive(t *testing.T, target, kind string) ([]byte, string) {
	t.Helper()
	binary := "decklab-modbus-driver"
	if target == "windows" {
		binary += ".exe"
	}
	var buf bytes.Buffer
	var z *zip.Writer
	var g *gzip.Writer
	var a *tar.Writer
	if target == "windows" {
		z = zip.NewWriter(&buf)
	} else {
		g = gzip.NewWriter(&buf)
		a = tar.NewWriter(g)
	}
	names := []string{binary, "README.md", "LICENSE", "NOTICE", "licenses/Go-LICENSE", "licenses/golang-x-sys-LICENSE", "manifest.example.json"}
	switch kind {
	case "missing":
		names = names[1:]
	case "traversal":
		names[0] = "../elsewhere"
	case "duplicate":
		names[0] = names[1]
	}
	for i, name := range names {
		data := []byte("fixture")
		if target == "darwin" && name == binary && kind != "wrong-cpu" {
			data = make([]byte, 32)
			copy(data, []byte{0xcf, 0xfa, 0xed, 0xfe, 12, 0, 0, 1, 0, 0, 0, 0, 2})
		}
		if name == "manifest.example.json" {
			id := "modbus-relay"
			if kind == "mismatch" {
				id = "other"
			}
			data, _ = json.Marshal(object{"id": id, "protocol": 1, "argv": []string{"example"}, "actions": []string{"reset"}, "platforms": []string{target}})
		}
		if z != nil {
			h := &zip.FileHeader{Name: name}
			h.SetMode(0644)
			if kind == "link" && i == 0 {
				h.SetMode(os.ModeSymlink | 0777)
			}
			f, e := z.CreateHeader(h)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = f.Write(data); e != nil {
				t.Fatal(e)
			}
		} else {
			h := &tar.Header{Name: name, Size: int64(len(data)), Mode: 0644}
			if kind == "link" && i == 0 {
				h.Typeflag = tar.TypeSymlink
				h.Size = 0
				data = nil
				h.Linkname = "LICENSE"
			}
			if e := a.WriteHeader(h); e != nil {
				t.Fatal(e)
			}
			if _, e := a.Write(data); e != nil {
				t.Fatal(e)
			}
		}
	}
	if z != nil {
		if e := z.Close(); e != nil {
			t.Fatal(e)
		}
	} else {
		if e := a.Close(); e != nil {
			t.Fatal(e)
		}
		if e := g.Close(); e != nil {
			t.Fatal(e)
		}
	}
	return buf.Bytes(), binary
}

func TestBoardPluginArchive(t *testing.T) {
	for _, target := range []string{"linux", "windows", "darwin"} {
		for _, kind := range []string{"valid", "missing", "duplicate", "link", "traversal"} {
			data, binary := pluginArchive(t, target, kind)
			_, err := unpack(data, binary, target)
			if (err == nil) != (kind == "valid") {
				t.Fatalf("archive %s %s: %v", target, kind, err)
			}
		}
	}
}

func TestBoardPluginInstallsAtomically(t *testing.T) {
	if !Supported() {
		t.Skip("unsupported station architecture")
	}
	const version = "1.2.3"
	root := t.TempDir()
	p := plugins[1]
	var m Market
	for _, kind := range []string{"mismatch", "valid"} {
		data, binary := pluginArchive(t, runtime.GOOS, kind)
		err := p.installArchive(t.Context(), root, version, runtime.GOOS, stationrelease.Package{Name: "fixture"}, data, func(string) {})
		status := m.List(root, version)[1]
		if kind == "mismatch" {
			if err == nil || status["state"] != "available" {
				t.Fatal("published a different driver")
			}
			continue
		}
		if err != nil || status["state"] != "installed" {
			t.Fatalf("install: %v", err)
		}
		d, e := readDriver(str(status, "manifest"))
		if e != nil || d.Argv[0] != filepath.Join(p.path(root, version), binary) {
			t.Fatal("manifest did not bind installed driver")
		}
		matches, _ := filepath.Glob(filepath.Join(filepath.Dir(p.path(root, version)), ".install-*"))
		if len(matches) != 0 {
			t.Fatal("left staging files")
		}
	}
}

func TestBundledAppleBoardDriver(t *testing.T) {
	const v = "1.2.3"
	p := plugins[1]
	root, base := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "drivers"), 0700); err != nil {
		t.Fatal(err)
	}
	path := "drivers/" + p.macName(v)
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	archive := func(data []byte) {
		t.Helper()
		sum := sha256.Sum256(data)
		doc, err := json.Marshal(object{"schema": 1, "scope": "complete-distribution-files", "files": object{
			path: object{"size": len(data), "sha256": hex.EncodeToString(sum[:])},
		}})
		if err != nil {
			t.Fatal(err)
		}
		write("bundle-manifest.json", doc)
		write(path, data)
	}
	data, _ := pluginArchive(t, "darwin", "valid")
	write(path, data)
	if _, _, err := p.macArchive(root, v); err == nil {
		t.Fatal("accepted missing inventory")
	}
	archive(data)
	for _, bad := range []string{"", "2.3.4", "../" + v} {
		if _, _, err := p.macArchive(root, bad); err == nil {
			t.Fatal("accepted wrong version")
		}
	}
	altered := bytes.Clone(data)
	altered[len(altered)-1] ^= 1
	for _, modified := range [][]byte{altered, data[1:], append(bytes.Clone(data), 0)} {
		write(path, modified)
		if _, _, err := p.macArchive(root, v); err == nil {
			t.Fatal("accepted modified archive")
		}
	}
	for _, kind := range []string{"wrong-cpu", "mismatch", "valid"} {
		data, _ := pluginArchive(t, "darwin", kind)
		archive(data)
		pkg, got, err := p.macArchive(root, v)
		if err != nil || !bytes.Equal(got, data) || pkg.Name != p.macName(v) {
			t.Fatalf("archive %q: %v", kind, err)
		}
		if runtime.GOOS == "windows" {
			continue
		} // Darwin manifests require absolute POSIX paths.
		err = p.installArchive(t.Context(), base, v, "darwin", pkg, got, func(string) {})
		if (err == nil) != (kind == "valid") {
			t.Fatalf("install %q: %v", kind, err)
		}
	}
}
