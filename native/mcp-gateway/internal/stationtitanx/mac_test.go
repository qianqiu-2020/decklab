package stationtitanx

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestMacComponentPair(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
	for _, change := range []string{"complete", "preview", "missing", "mixed", "missing-command", "extra", "stale-metadata", "new-command", "symlink", "not-executable", "intel", "dylib", "short"} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "titanx")
			if e := os.Mkdir(dir, 0700); e != nil {
				t.Fatal(e)
			}
			if MacWorker(root, "1.2.3") != "" {
				t.Fatal("selected empty component")
			}
			write := func(name string, data []byte) {
				t.Helper()
				if e := os.WriteFile(filepath.Join(root, name), data, 0700); e != nil {
					t.Fatal(e)
				}
			}
			var image [64]byte
			binary.LittleEndian.PutUint32(image[:], 0xfeedfacf)
			binary.LittleEndian.PutUint32(image[4:], 0x0100000c)
			binary.LittleEndian.PutUint32(image[12:], 2)
			paths := object{}
			for _, name := range []string{"edge", "case-cli"} {
				data := append(image[:], name...)
				if name == "case-cli" {
					switch change {
					case "short":
						data = data[:12]
					case "intel":
						binary.LittleEndian.PutUint32(data[4:], 0x01000007)
					case "dylib":
						binary.LittleEndian.PutUint32(data[12:], 6)
					}
				}
				write("titanx/"+name, data)
				paths[name] = fmt.Sprintf("%x", sha256.Sum256(data))
			}
			metadata := object{"profile": "macos-complete", "platform": "darwin-arm64", "version": "1.2.3", "titanx_worker": true, "titanx_files": paths}
			manifest := object{"schema": 1, "component": "titanx", "edition": "internal", "platform": "darwin-arm64", "files": paths}
			cliPath := filepath.Join(dir, "case-cli")
			var e error
			switch change {
			case "preview":
				metadata["profile"] = "macos-usb-preview"
			case "missing":
				metadata["titanx_worker"] = false
			case "mixed":
				manifest["platform"] = "windows-amd64"
			case "missing-command":
				e = os.Remove(cliPath)
			case "extra":
				manifest["unknown"] = true
			case "new-command":
				write("titanx/case-cli", append(image[:], "new"...))
			case "symlink":
				dest := filepath.Join(root, "moved")
				if err := os.Rename(cliPath, dest); err != nil {
					t.Fatal(err)
				}
				e = os.Symlink(dest, cliPath)
			case "not-executable":
				e = os.Chmod(cliPath, 0600)
			}
			if e != nil {
				t.Fatal(e)
			}
			record, _ := json.Marshal(metadata)
			write("installation.json", record)
			if change == "stale-metadata" {
				paths["edge"] = paths["case-cli"]
			}
			record, _ = json.Marshal(manifest)
			write("titanx/manifest.json", record)
			path := MacWorker(root, "1.2.3")
			if change == "complete" {
				if path != filepath.Join(dir, "edge") || MacWorker(root, "1.2.4") != "" {
					t.Fatal("station version or location mismatch")
				}
			} else if path != "" {
				t.Fatal("unsafe worker accepted", change)
			}
		})
	}
}
