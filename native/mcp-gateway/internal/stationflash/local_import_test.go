package stationflash

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestImporterOnlyInterceptsLocalTar(t *testing.T) {
	var attempts, normal int
	fallback := func(ctx context.Context, op string, q Document, sink EventSink) (Document, error) {
		normal++
		return Document{"normal": true}, nil
	}
	slot := make(chan struct{})
	release := make(chan struct{})
	run := localImporter(fallback, func() Execute {
		attempts++
		return func(_ context.Context, _ string, _ Document, _ EventSink) (Document, error) {
			if attempts == 1 {
				close(slot)
				<-release
				return nil, &Failure{Status: 502, Code: "host-process-start-failed"}
			}
			if attempts == 2 {
				return nil, &Failure{notStarted: true}
			}
			return Document{"local": true}, nil
		}
	})
	invoke := func(op, name string) (Document, error) {
		return run(t.Context(), op, Document{"artifact": Document{"name": name}}, nil)
	}
	for _, test := range [][2]string{{"stream-flash", "bundle.tar.gz"}, {"execute", "bundle.tar.gz"}, {"prepare-directory", "bundle.tar.gz"}, {"prepare-image", "disk.img.gz"}, {"prepare-image", "archive.zip"}} {
		if got, err := invoke(test[0], test[1]); err != nil || got["normal"] != true {
			t.Fatal(test, got, err)
		}
	}
	if attempts != 0 {
		t.Fatal("accelerator accessed for another operation")
	}
	done := make(chan error, 1)
	go func() { _, err := invoke("prepare-image", "one.TAR.GZ"); done <- err }()
	<-slot
	busy, e := invoke("prepare-image", "two.tar.gz")
	close(release)
	if err := <-done; err == nil || e != nil || busy["normal"] != true || attempts != 1 || normal != 6 {
		t.Fatal("busy fallback or failure was replayed", err)
	}
	if got, err := invoke("prepare-image", "three.tar.gz"); err != nil || got["normal"] != true || normal != 7 {
		t.Fatal("not started", got, err)
	}
	if got, err := invoke("prepare-image", "four.tar.gz"); err != nil || got["local"] != true || attempts != 3 {
		t.Fatal("slot not released", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := run(ctx, "prepare-image", Document{"artifact": Document{"name": "one.tar.gz"}}, nil); !errors.Is(err, context.Canceled) || attempts != 3 {
		t.Fatal("cancelled before start", err)
	}
	run = localImporter(fallback, func() Execute { return nil })
	if got, err := invoke("prepare-image", "low-memory.tar.gz"); err != nil || got["normal"] != true || normal != 8 {
		t.Fatal("unavailable helper did not use ordinary preparation", got, err)
	}
}

func TestPinnedMacImporter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "decklab-import")
	data := []byte("fixture")
	pin := fmt.Sprintf("%x  darwin-arm64/decklab-import\n", sha256.Sum256(data))
	if err := os.WriteFile(path, data, 0700); err != nil {
		t.Fatal(err)
	}
	if pinnedImporter(dir, "darwin-arm64", pin) != path {
		t.Fatal("standalone Apple silicon importer not found")
	}
	linuxPin := fmt.Sprintf("%x  linux-amd64/decklab-import\n", sha256.Sum256(data))
	if pinnedImporter(dir, "darwin-arm64", linuxPin) != "" || pinnedImporter(dir, "linux-amd64", linuxPin) != "" {
		t.Fatal("accepted another platform or a missing x64 filter")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0600); err != nil || pinnedImporter(dir, "darwin-arm64", pin) != "" {
			t.Fatal("missing execute permission", err)
		}
		if err := os.Chmod(path, 0700); err != nil {
			t.Fatal(err)
		}
		alias := t.TempDir()
		if err := os.Symlink(path, filepath.Join(alias, "decklab-import")); err != nil || pinnedImporter(alias, "darwin-arm64", pin) != "" {
			t.Fatal("symlinked importer", err)
		}
	}
	if err := os.WriteFile(path, []byte("changed"), 0700); err != nil || pinnedImporter(dir, "darwin-arm64", pin) != "" {
		t.Fatal("replaced importer", err)
	}
}

func TestLocalImporterRejectsReplacedComponent(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "decklab-flash")
	if SupportsRapidGzip("") || SupportsRapidGzip(missing) || SupportsImportPipeline("") || SupportsImportPipeline(missing) {
		t.Fatal("offered acceleration without the installed components")
	}
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "linux" && runtime.GOOS != "windows") {
		t.Skip("x64 package")
	}
	dir, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "packaging", "image-import", runtime.GOOS+"-amd64"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		t.Skip("standalone module")
	}
	if !SupportsRapidGzip(filepath.Join(dir, "decklab-flash")) {
		t.Fatal("bundled import programs do not match their digests")
	}
	work := t.TempDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		b, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(work, entry.Name()), append(b, 0), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if SupportsRapidGzip(filepath.Join(work, "decklab-flash")) {
		t.Fatal("unexpected importer digest accepted")
	}
}
