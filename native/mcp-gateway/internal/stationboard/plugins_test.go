package stationboard

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

func TestBoardPluginRepairsMissingBinary(t *testing.T) {
	if !Supported() {
		t.Skip("unsupported station architecture")
	}
	const version = "1.2.3"
	p := plugins[1]
	for _, target := range []string{"linux", "windows", "darwin"} {
		t.Run(target, func(t *testing.T) {
			base := t.TempDir()
			data, binary := pluginArchive(t, target, "valid")
			sum := sha256.Sum256(data)
			pkg := stationrelease.Package{Name: "fixture", SHA256: hex.EncodeToString(sum[:])}
			install := func(ctx context.Context, pkg stationrelease.Package) error {
				t.Helper()
				return p.installArchive(ctx, base, version, target, pkg, data, func(string) {})
			}
			if err := install(t.Context(), pkg); err != nil {
				t.Fatal(err)
			}
			root := p.path(base, version)
			path := filepath.Join(root, binary)
			read := func(path string) []byte {
				t.Helper()
				value, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return value
			}
			original := read(path)
			manifestPath := filepath.Join(root, "manifest.json")
			manifest := read(manifestPath)
			receiptPath := filepath.Join(root, "receipt.json")
			receipt := read(receiptPath)
			other := filepath.Join(root, "user-note.txt")
			if err := os.WriteFile(other, []byte("preserve me"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			var market Market
			if target == runtime.GOOS {
				state := market.List(base, version)[1]
				if state["state"] != "failed" || state["manifest"] != "" || state["error"] == "" {
					t.Fatalf("removed executable still treated as installed: %v", state)
				}
			}
			wrong := pkg
			wrong.SHA256 = strings.Repeat("a", 64)
			if err := install(t.Context(), wrong); err == nil {
				t.Fatal("repaired using a different package than the saved receipt")
			}
			changed := append(bytes.Clone(manifest), '\n')
			if err := os.WriteFile(manifestPath, changed, 0600); err != nil {
				t.Fatal(err)
			}
			if err := install(t.Context(), pkg); err == nil || !bytes.Equal(read(manifestPath), changed) {
				t.Fatal("accepted or overwrote a locally changed manifest")
			}
			if err := os.WriteFile(manifestPath, manifest, 0600); err != nil {
				t.Fatal(err)
			}
			canceled, cancel := context.WithCancel(t.Context())
			cancel()
			if err := install(canceled, pkg); !errors.Is(err, context.Canceled) {
				t.Fatalf("repair ignored cancellation: %v", err)
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("rejected repair modified the missing path")
			}
			if err := install(t.Context(), pkg); err != nil || !bytes.Equal(read(path), original) {
				t.Fatalf("could not restore the original program: %v", err)
			}
			if !bytes.Equal(read(receiptPath), receipt) || !bytes.Equal(read(manifestPath), manifest) || string(read(other)) != "preserve me" {
				t.Fatal("repair modified existing files")
			}
			if target == runtime.GOOS && market.List(base, version)[1]["state"] != "installed" {
				t.Fatal("market did not recognize restored driver")
			}
			if err := os.WriteFile(path, []byte("local replacement"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := install(t.Context(), pkg); err == nil || string(read(path)) != "local replacement" {
				t.Fatal("overwrote existing driver")
			}
			matches, _ := filepath.Glob(filepath.Join(root, ".repair-*"))
			if len(matches) != 0 {
				t.Fatal("left repair staging files")
			}
		})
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
