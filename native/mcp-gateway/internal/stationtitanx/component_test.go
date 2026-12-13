package stationtitanx

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, path string, raw []byte) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
}
func bundleFixture(t *testing.T, mode string) (string, string) {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	files := object{}
	names := []string{edge, cli, "shell/usr/bin/sh.exe", "shell/usr/bin/msys-2.0.dll", "shell/usr/bin/ln.exe", "shell/usr/bin/tar.exe", "shell/usr/bin/gzip.exe", "shell/usr/bin/mktemp.exe", "shell/usr/bin/base64.exe"}
	if mode == "escape" {
		names = append(names, "shell/etc/../../../unexpected")
	}
	if mode == "reserved" {
		names = append(names, "shell/etc/CON.txt")
	}
	if mode == "duplicate" {
		names = append(names, "shell/usr/bin/SH.EXE")
	}
	payload := make([]byte, 64)
	copy(payload, "MZ")
	payload[60] = 64
	payload = append(payload, []byte("PE\x00\x00\x64\x86")...)
	if mode == "arch" {
		payload[len(payload)-1] = 0
	}
	for _, name := range names {
		w, e := z.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = w.Write(payload); e != nil {
			t.Fatal(e)
		}
		files[name] = fmt.Sprintf("%x", sha256.Sum256(payload))
	}
	if mode == "digest" {
		files[cli] = strings.Repeat("e", 64)
	}
	w, e := z.Create(manifest)
	if e != nil {
		t.Fatal(e)
	}
	if e = json.NewEncoder(w).Encode(object{"schema": 1, "edition": "internal", "component": "titanx", "platform": "windows-amd64", "version": "1.2.3", "files": files}); e != nil {
		t.Fatal(e)
	}
	if e = z.Close(); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "worker.zip")
	writeFixture(t, path, buf.Bytes())
	return path, fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))
}
func TestTitanXWindowsComponent(t *testing.T) {
	for _, mode := range []string{"ok", "arch", "digest", "escape", "reserved", "duplicate", "other-release"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			archive, digest := bundleFixture(t, mode)
			writeFixture(t, filepath.Join(root, "installation.json"), []byte(`{"profile":"station"}`))
			writeFixture(t, filepath.Join(root, "package-version.txt"), []byte("1.2.3"))
			writeFixture(t, filepath.Join(root, "_internal", "release-edition.txt"), []byte("internal"))
			writeFixture(t, filepath.Join(root, "_internal", "update-channel.json"), []byte(`{"nexus_base":"https://example.test/repository/a/b"}`))
			if mode == "other-release" {
				digest = strings.Repeat("0", 64)
			}
			e := InstallWindows(archive, root, "1.2.3", digest)
			if mode == "ok" {
				if e != nil || WindowsWorker(root, "1.2.3") != filepath.Join(root, "titanx-component", "edge.exe") {
					t.Fatal("install failed", e)
				}
				if InstallWindows(archive, root, "1.2.3", digest) == nil {
					t.Fatal("overwrote existing installation")
				}
			} else if e == nil || WindowsWorker(root, "1.2.3") != "" {
				t.Fatal("accepted invalid bundle")
			}
			if matches, e := filepath.Glob(filepath.Join(root, ".decklab-titanx-*")); e != nil || len(matches) != 0 {
				t.Fatal("stage not cleaned")
			}
		})
	}
}
