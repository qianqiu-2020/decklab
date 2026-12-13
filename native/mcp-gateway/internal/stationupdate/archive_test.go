package stationupdate

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesktopArchiveValidation(t *testing.T) {
	const worker = desktopPrefix + desktopExe
	for _, name := range []string{"sdk.dll", "../outside", "COM1.dll", strings.ToUpper(worker)} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			var data bytes.Buffer
			z := zip.NewWriter(&data)
			add := func(path string, content []byte) {
				entry, err := z.Create(path)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = entry.Write(content); err != nil {
					t.Fatal(err)
				}
			}
			content := []byte("fixture")
			add(worker, content)
			add(name, content)
			manifest, err := json.Marshal(object{"files": object{worker: digest(content), name: digest(content)}})
			if err != nil {
				t.Fatal(err)
			}
			add(desktopManifest, manifest)
			if err = z.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "desktop.zip")
			if err = os.WriteFile(path, data.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			if f, err := verified(path, digest(nil), dir, 4096); err == nil {
				discard(f)
				t.Fatal("accepted incorrect checksum")
			}
			f, err := verified(path, digest(data.Bytes()), dir, 4096)
			if err != nil {
				t.Fatal(err)
			}
			defer discard(f)
			_, err = openBundle(f, desktopManifest, 3, 4096, 2048)
			if (err == nil) != (name == "sdk.dll") {
				t.Fatal("unexpected archive result", err)
			}
		})
	}
}
