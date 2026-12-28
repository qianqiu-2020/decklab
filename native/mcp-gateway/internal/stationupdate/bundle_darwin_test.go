//go:build arm64

package stationupdate

import (
	"archive/zip"
	"bytes"
	"debug/macho"
	"encoding/binary"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Synthetic Mach-O headers are sufficient here. The fake launchd below never
// executes a fixture or registers a service with the user's login domain.
func macFixture(t *testing.T, version string, customize func(string)) string {
	t.Helper()
	root := t.TempDir()
	var header bytes.Buffer
	for _, word := range []uint32{macho.Magic64, uint32(macho.CpuArm64), 0, uint32(macho.TypeExec), 0, 0, 0, 0} {
		if err := binary.Write(&header, binary.LittleEndian, word); err != nil {
			t.Fatal(err)
		}
	}
	header.Write(make([]byte, 32))
	meta, _ := json.Marshal(object{"version": version, "profile": "macos-complete", "platform": "darwin-arm64", "titanx_worker": false})
	macFile(t, root, "installation.json", meta, 0600)
	for _, name := range []string{"decklab", "decklabctl", "Start-DeckLab.command", "Install-DeckLab.command", "Stop-DeckLab.command", "Rollback-DeckLab.command", "Uninstall-DeckLab.command",
		"terminal-worker/decklab-terminal-worker", "flash/decklab-flash", "platform-tools/adb", "platform-tools/fastboot", "desktop-worker/decklab-mcp-worker", "decklab-visual-runner"} {
		macFile(t, root, name, header.Bytes(), 0700)
	}
	for _, name := range []string{"index.html", "static/app.js", "mcp-catalog.json", "CHANGELOG.md", "flash/libusb-1.0.dylib", "flash-loaders/manifest.json",
		"desktop-worker/runtime-manifest.json", "platform-tools/NOTICE.txt", "platform-tools/source.properties",
		"flash-third-party/PRIVATE-COMPONENT.txt", "flash-third-party/libusb-COPYING.txt",
		"desktop-worker/_internal/desktop-runtime/freerdp/runtime-manifest.json", "资源/测试 文件.txt", "drivers/decklab-esphome-board-driver-" + version + "-darwin-arm64.tar.gz", "drivers/decklab-modbus-driver-" + version + "-darwin-arm64.tar.gz"} {
		macFile(t, root, name, []byte("fixture"), 0600)
	}
	dylib := bytes.Clone(header.Bytes())
	binary.LittleEndian.PutUint32(dylib[12:], uint32(macho.TypeDylib))
	macFile(t, root, "desktop-worker/_internal/desktop-runtime/freerdp/libdecklab-freerdp.dylib", dylib, 0600)
	if customize != nil {
		customize(root)
	}
	files := object{}
	walkMacFiles(t, root, func(name string, info fs.FileInfo, data []byte) {
		files[name] = object{"size": len(data), "sha256": digest(data), "kind": "resource"}
	})
	b, _ := json.Marshal(object{"schema": 1, "scope": "complete-distribution-files", "files": files})
	macFile(t, root, macManifest, b, 0600)
	return root
}

func walkMacFiles(t *testing.T, root string, visit func(string, fs.FileInfo, []byte)) {
	t.Helper()
	err := filepath.Walk(root, func(path string, info fs.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		data, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		visit(strings.TrimPrefix(path, root+"/"), info, data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func macZip(t *testing.T, root string, extra ...string) []byte {
	t.Helper()
	buf := new(bytes.Buffer)
	archive := zip.NewWriter(buf)
	walkMacFiles(t, root, func(name string, info fs.FileInfo, data []byte) {
		h, _ := zip.FileInfoHeader(info)
		h.Name = "DeckLab/" + name
		w, err := archive.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(data); err != nil {
			t.Fatal(err)
		}
	})
	for _, name := range extra {
		if _, err := archive.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMacBundle(t *testing.T) {
	root := macFixture(t, "1.0.0", nil)
	macFile(t, root, ".DS_Store", []byte("Finder"), 0600)
	src, err := macDirectory(root, "")
	if err != nil {
		t.Fatal(err)
	}
	clone, err := macDirectory(root, t.TempDir())
	if err != nil || clone.hash != src.hash {
		t.Fatal(clone, err)
	}
	archive := filepath.Join(t.TempDir(), "full package.zip")
	write := func(extra ...string) string {
		b := macZip(t, root, extra...)
		if err := os.WriteFile(archive, b, 0600); err != nil {
			t.Fatal(err)
		}
		return digest(b)
	}
	sha := write()
	b, err := (macStage{dir: t.TempDir()}).archive(t.Context(), archive, sha)
	if err != nil || b.hash != src.hash {
		t.Fatal(b, err)
	}
	if _, err := os.Lstat(filepath.Join(b.dir, ".DS_Store")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	check, err := macDirectory(b.dir, "")
	if err != nil || b != check {
		t.Fatal(b, check, err)
	}
	if _, err := (macStage{dir: t.TempDir()}).archive(t.Context(), archive, digest(nil)); err == nil {
		t.Fatal("archive digest")
	}
	for _, name := range []string{"DeckLab/../file", "DeckLab/./file", "DeckLab/data/other", "DeckLab/other", "DeckLab/decklab", "DeckLab/DECKLAB", "other"} {
		if _, err := (macStage{dir: t.TempDir()}).archive(t.Context(), archive, write(name)); err == nil {
			t.Fatal("accepted", name)
		}
	}
	cases := map[string]func(string) error{
		"tamper": func(root string) error {
			return os.WriteFile(filepath.Join(root, "index.html"), []byte("changed"), 0600)
		},
		"symlink": func(root string) error { return os.Symlink("index.html", filepath.Join(root, "link")) },
		"missing": func(root string) error { return os.Remove(filepath.Join(root, "flash/decklab-flash")) },
		"nonexec": func(root string) error { return os.Chmod(filepath.Join(root, "decklabctl"), 0600) },
		"extra":   func(root string) error { return os.Mkdir(filepath.Join(root, "unknown"), 0700) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			copy, err := macDirectory(root, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := mutate(copy.dir); err != nil {
				t.Fatal(err)
			}
			if _, err := macDirectory(copy.dir, ""); err == nil {
				t.Fatal("accepted")
			}
			if _, err := macDirectory(copy.dir, t.TempDir()); err == nil {
				t.Fatal("copied")
			}
		})
	}
	for _, file := range []string{"installation.json", "decklab", "data/private.txt", "update-channel.json"} {
		invalid := macFixture(t, "1.0.0", func(path string) { macFile(t, path, file, []byte("unusable"), 0700) })
		if _, err := macDirectory(invalid, ""); err == nil {
			t.Fatal("accepted", file)
		}
	}
}

func macTeamFixture(t *testing.T, version string, customize func(string)) string {
	t.Helper()
	return macFixture(t, version, func(path string) {
		data, err := os.ReadFile(filepath.Join(path, "decklab"))
		if err != nil {
			t.Fatal(err)
		}
		files := object{}
		for _, name := range []string{"edge", "case-cli"} {
			b := append(bytes.Clone(data), name...)
			files[name] = digest(b)
			macFile(t, path, "titanx/"+name, b, 0700)
		}
		doc, _ := json.Marshal(object{"schema": 1, "component": "titanx", "edition": "internal", "platform": "darwin-arm64", "files": files})
		macFile(t, path, "titanx/manifest.json", doc, 0600)
		macFile(t, path, "visual-cases.json", []byte("{}"), 0600)
		meta, _ := json.Marshal(object{"profile": "macos-complete", "version": version, "platform": "darwin-arm64", "titanx_worker": true, "titanx_files": files})
		macFile(t, path, "installation.json", meta, 0600)
		if customize != nil {
			customize(path)
		}
	})
}

func TestMacOptionalImporter(t *testing.T) {
	old, err := macDirectory(macFixture(t, "1.0.0", nil), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"executable", "missing-mode", "wrong-arch"} {
		t.Run(c, func(t *testing.T) {
			dir := macFixture(t, "1.0.1", func(root string) {
				header, err := os.ReadFile(filepath.Join(root, "decklab"))
				if err != nil {
					t.Fatal(err)
				}
				mode := os.FileMode(0700)
				switch c {
				case "missing-mode":
					mode = 0600
				case "wrong-arch":
					binary.LittleEndian.PutUint32(header[4:], uint32(macho.CpuAmd64))
				}
				macFile(t, root, "flash/decklab-import", header, mode)
			})
			b, err := macDirectory(dir, t.TempDir())
			if c == "executable" {
				if err != nil || b.channel != old.channel {
					t.Fatal("optional import changed the distribution channel", err)
				}
			} else if err == nil {
				t.Fatal("accepted invalid optional importer")
			}
		})
	}
}

func TestMacProgramIdentity(t *testing.T) {
	team := macTeamFixture(t, "1.0.0", nil)
	b, err := macDirectory(team, "")
	if err != nil {
		t.Fatal(err)
	}
	s := New(team, team, "")
	if !s.Installed("desktop") || !s.Installed("titanx") {
		t.Fatal("native helpers missing")
	}
	community, err := macDirectory(macFixture(t, "1.0.0", nil), "")
	if err != nil || community.channel == b.channel {
		t.Fatal("lost offline edition distinction", err)
	}
	macFile(t, team, "titanx/edge", []byte("changed"), 0700)
	if s.Installed("titanx") {
		t.Fatal("changed team worker accepted")
	}
	macFile(t, team, "desktop-worker/_internal/desktop-runtime/freerdp/libdecklab-freerdp.dylib", []byte("wrong"), 0600)
	if s.Installed("desktop") {
		t.Fatal("invalid desktop library accepted")
	}
}

func TestMacVerifyExecutable(t *testing.T) {
	gateway := os.Getenv("DECKLAB_TEST_MAC_GATEWAY")
	if gateway == "" {
		t.Skip("set DECKLAB_TEST_MAC_GATEWAY to a test ARM64 DeckLab executable")
	}
	data, err := os.ReadFile(gateway)
	if err != nil {
		t.Fatal(err)
	}
	h := newMacHarness(t)
	root := macFixture(t, "1.0.0", func(root string) { macFile(t, root, "decklab", data, 0700) })
	b, err := macDirectory(root, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	verify := macPaths("", "").verify
	if err = verify(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	macFile(t, b.dir, "index.html", []byte("different"), 0600)
	if err = verify(t.Context(), b); err == nil {
		t.Fatal("tampered installation")
	}
	h.expect("", false)
}
