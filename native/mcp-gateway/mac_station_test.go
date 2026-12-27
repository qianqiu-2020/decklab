//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
)

// The portable test binary doubles as the launcher for its own two
// subprocesses, including on Linux where the Darwin CLI isn't built.
func init() {
	if len(os.Args) == 3 && os.Args[1] == "station-child" {
		os.Exit(macWorkerMain(os.Args[2]))
	}
}

func macStationFixture(t *testing.T) (string, string) {
	t.Helper()
	// Avoid the host's settings and serial ports. Use short socket paths on Darwin.
	for _, pair := range os.Environ() {
		k, v, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(k, "DECKLAB_") || strings.HasPrefix(k, "SERIALD_") {
			t.Setenv(k, v)
			if err := os.Unsetenv(k); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("DECKLAB_BY_PATH", t.TempDir())
	t.Setenv("DECKLAB_HTTPS_PORT", "0")
	root, err := os.MkdirTemp("/tmp", "decklab-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = canonical
	base := filepath.Join(root, "Station Data")
	catalog, err := os.ReadFile("mcp-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "terminal-worker"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"mcp-catalog.json": catalog, "index.html": []byte("DeckLab"),
		"terminal-worker/decklab-terminal-worker": []byte("unused")} {
		if err := os.WriteFile(filepath.Join(root, name), data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return root, base
}

func TestMacStationLifecycle(t *testing.T) {
	root, base := macStationFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// A long path can exceed sun_path even with a short character count.
	tooLong := filepath.Join(root, strings.Repeat("串", 30))
	err := serveMacStation(ctx, root, tooLong, nil, false, func(string, string) { t.Error("unexpected readiness") })
	if err == nil || !strings.Contains(err.Error(), "103 字节") {
		t.Fatal("long socket paths should fail before starting the station", err)
	}
	if _, err = os.Stat(filepath.Join(tooLong, "registry.sqlite3")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the collector must not run when preflight fails", err)
	}
	worker := filepath.Join(root, "terminal-worker", "decklab-terminal-worker")
	if err = os.Chmod(worker, 0600); err != nil {
		t.Fatal(err)
	}
	err = serveMacStation(ctx, root, base, nil, false, func(string, string) { t.Error("unexpected readiness") })
	if err == nil || !strings.Contains(err.Error(), "not executable") {
		t.Fatal("expected a missing execute bit to prevent startup", err)
	}
	if err = os.Chmod(worker, 0700); err != nil {
		t.Fatal(err)
	}

	checkReleased := func() {
		t.Helper()
		for _, name := range []string{"agent.sock", "decklab.sock"} {
			if _, e := os.Lstat(filepath.Join(base, name)); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("stale socket", name, e)
			}
		}
		for _, acquire := range []func(string) (*stationowner.Lock, error){stationowner.Acquire, stationowner.AcquireWeb, stationowner.AcquireMac} {
			lock, e := acquire(base)
			if e != nil {
				t.Fatal(e)
			}
			if e = lock.Close(); e != nil {
				t.Fatal(e)
			}
		}
	}
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := strconv.Itoa(busy.Addr().(*net.TCPAddr).Port)
	err = serveMacStation(ctx, root, base, []string{"--port", port}, false, func(string, string) {
		t.Error("unexpected readiness after failed bind")
	})
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatal("expected occupied listener", err)
	}
	checkReleased()
	var url string
	err = serveMacStation(ctx, root, base, []string{"--port", "0"}, false, func(value, _ string) {
		url = value
		cancel()
	})
	if err != nil || !strings.HasPrefix(url, "http://127.0.0.1:") || url == "http://127.0.0.1:0/" {
		t.Fatal(url, err)
	}
	checkReleased()
}

func TestMacFlashRequiresCompleteBundle(t *testing.T) {
	root := t.TempDir()
	if macFlashProgram(root) != "" {
		t.Fatal("serial bundle enabled flashing")
	}
	exe := filepath.Join(root, "flash", "decklab-flash")
	lib := filepath.Join(root, "flash", "libusb-1.0.dylib")
	manifest := filepath.Join(root, "flash-loaders", "manifest.json")
	for _, path := range []string{exe, lib, manifest} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		if macFlashProgram(root) != "" {
			t.Fatal("unexpected executable", path)
		}
	}
	if err := os.Chmod(exe, 0700); err != nil {
		t.Fatal(err)
	}
	if macFlashProgram(root) != exe {
		t.Fatal("missing bundled executable")
	}
	loaders := filepath.Dir(manifest)
	if err := os.Rename(loaders, loaders+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loaders+".old", loaders); err != nil {
		t.Fatal(err)
	}
	if macFlashProgram(root) != "" {
		t.Fatal("followed loader directory symlink")
	}
	if err := os.Remove(loaders); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(loaders+".old", loaders); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lib); err != nil {
		t.Fatal(err)
	}
	if macFlashProgram(root) != "" {
		t.Fatal("enabled without USB library")
	}
	if err := os.Symlink(exe, lib); err != nil {
		t.Fatal(err)
	}
	if macFlashProgram(root) != "" {
		t.Fatal("followed library symlink")
	}
}
