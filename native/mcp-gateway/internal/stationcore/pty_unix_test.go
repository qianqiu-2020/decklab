//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationcli"
	"decklab/mcp-gateway/internal/stationpty"
	"golang.org/x/sys/unix"
)

// The Mac execution contract advertises ADB only with both bundled tools.
// Leave the actual connection to the test's fake transport.
func (f *apiFixture) mockADBTools(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		return
	}
	f.s.config.BundleRoot = t.TempDir()
	dir := filepath.Join(f.s.config.BundleRoot, "platform-tools")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"adb", "fastboot"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCLIVirtualPort(t *testing.T) {
	for _, kind := range []string{"serial", "monitor", "adb", "ssh", "local-echo", "new-attachment"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			f.ip()
			remote := f.interactive()
			if kind == "adb" && runtime.GOOS == "darwin" {
				f.s.config.BundleRoot = t.TempDir()
			}
			store, web, _, _ := taskWeb(t, f)
			token, _, err := store.Issue(t.Context(), stationaccess.GrantRequest{Name: "fixture-terminal", Role: "maintainer", Scope: "device", Serial: f.a.serial(), Key: f.a.key(), Connection: f.a.id})
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"--url", web.URL, "--device", f.a.key(), "--token", token}
			run := func(cmd ...string) object {
				t.Helper()
				var out, diag bytes.Buffer
				var result object
				code := stationcli.Run(t.Context(), append(args, cmd...), strings.NewReader(""), &out, &diag)
				if code != 0 || json.Unmarshal(out.Bytes(), &result) != nil {
					t.Fatalf("CLI %s: %s %s", cmd[0], diag.String(), out.String())
				}
				return result
			}
			if kind == "adb" && runtime.GOOS == "darwin" {
				// Mac advertises ADB only with the bundled pair. The fake
				// transport above must never run a tool from this directory.
				var out, diag bytes.Buffer
				code := stationcli.Run(t.Context(), append(args, "adb-open"), strings.NewReader(""), &out, &diag)
				var result object
				if code != 1 || json.Unmarshal(out.Bytes(), &result) != nil || result["code"] != "unsupported-contract" || remote.count.Load() != 0 {
					t.Fatal("missing tools did not block ADB")
				}
				f.mockADBTools(t)
			}
			sid := "serial"
			if kind == "ssh" || kind == "adb" {
				r := run(kind + "-open")
				sid = text(r, "sid")
				if sid == "" {
					sid = text(child(child(r, "task"), "result"), "sid")
				}
				if !strings.HasPrefix(sid, kind) {
					t.Fatalf("missing session ID: %v", r)
				}
			} else {
				f.v.feed(t, "history")
				awaitBytes(t, f.a, "history")
			}
			flags := []string{"pty", "--sid", sid}
			if kind != "monitor" {
				flags = append(flags, "--write")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r, w := io.Pipe()
			defer r.Close()
			done := make(chan int, 1)
			var diag bytes.Buffer
			go func() {
				code := stationcli.Run(ctx, append(args, flags...), strings.NewReader(""), w, &diag)
				w.Close()
				done <- code
			}()
			var ready object
			if err := json.NewDecoder(r).Decode(&ready); err != nil {
				t.Fatal(<-done, diag.String(), err)
			}
			path := text(ready, "path")
			prefix := "/dev/pts/"
			if runtime.GOOS == "darwin" {
				prefix = "/dev/ttys"
			}
			if !strings.HasPrefix(path, prefix) || ready["sid"] != sid || ready["forward_input"] != (kind != "monitor") {
				t.Fatal("invalid path or mode")
			}
			port, err := os.OpenFile(path, os.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer port.Close()
			if meta, err := port.Stat(); err != nil || meta.Mode().Perm() != 0600 {
				t.Fatal("port permission")
			}
			if kind == "local-echo" || kind == "new-attachment" {
				if kind == "local-echo" {
					fd := int(port.Fd())
					tc, err := unix.IoctlGetTermios(fd, stationpty.TCGet)
					if err != nil {
						t.Fatal(err)
					}
					tc.Lflag |= unix.ECHO
					if err := unix.IoctlSetTermios(fd, stationpty.TCSet, tc); err != nil {
						t.Fatal(err)
					}
					f.v.feed(t, "do not echo\r\n")
				} else {
					if err := os.Remove(f.s.config.Directory + "/" + f.v.port.Key); err != nil {
						t.Fatal(err)
					}
					if err := f.s.Scan(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				select {
				case code := <-done:
					if code == 0 || kind == "local-echo" && !strings.Contains(diag.String(), "echo") {
						t.Fatal("unexpected PTY status", code, diag.String())
					}
				case <-time.After(5 * time.Second):
					t.Fatal("PTY continued after terminal became unsafe")
				}
				if kind == "local-echo" {
					f.expect(t, "")
				}
				return
			}
			const out = "next\r\n\x00\xff中文"
			if sid == "serial" {
				f.v.feed(t, out)
			} else {
				remote.out <- out
			}
			if err := port.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len(out))
			if _, err := io.ReadFull(port, got); err != nil || string(got) != out {
				t.Fatalf("bad output %q: %v", got, err)
			}
			const raw = "x\r\x00\xff"
			if _, err = port.WriteString(raw); err != nil {
				t.Fatal(err)
			}
			if sid == "serial" {
				n, err := unix.Poll([]unix.PollFd{{Fd: int32(f.v.fd), Events: unix.POLLIN}}, 500)
				if err != nil || (n > 0) != (kind == "serial") {
					t.Fatal("unexpected serial input", n, err)
				}
				if kind == "serial" {
					f.expect(t, raw)
				}
			} else {
				select {
				case data := <-remote.input:
					if data != raw {
						t.Fatal("raw terminal input changed")
					}
				case <-time.After(3 * time.Second):
					t.Fatal("missing terminal input")
				}
			}
			port.Close()
			cancel()
			select {
			case code := <-done:
				if code != 0 {
					t.Fatal(code, diag.String())
				}
			case <-time.After(4 * time.Second):
				t.Fatal("virtual port did not stop")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("leaked local port")
			}
			if sid != "serial" {
				select {
				case <-remote.closed:
					t.Fatal("closed someone else's shell")
				default:
				}
				run(kind+"-close", "--sid", sid)
			}
		})
	}
}
