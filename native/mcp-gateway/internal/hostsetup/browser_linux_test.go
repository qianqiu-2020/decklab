package hostsetup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestFirstRunWelcome(t *testing.T) {
	for bind, want := range map[string]string{
		"0.0.0.0": "127.0.0.1", "127.0.0.1": "127.0.0.1", "localhost": "127.0.0.1",
		"::": "[::1]", "::1": "[::1]", "192.0.2.4": "",
	} {
		for _, lang := range []string{"zh_CN.UTF-8", "C"} {
			t.Setenv("LC_ALL", lang)
			var buf bytes.Buffer
			local, err := showAddresses(&buf, webConfig{bind, 9123, "https://station.example.test", ""}, func() []netip.Addr {
				t.Fatal("should not enumerate network addresses before setup")
				return nil
			})
			text := buf.String()
			if err != nil || text == "" || local != (want != "") || strings.Contains(text, "example.test") || strings.Contains(text, "LAN:") {
				t.Fatal(bind, text, err)
			}
			if want == "" && strings.Contains(text, "://") || want != "" && (!strings.Contains(text, "http://"+want+":9123/setup") || !strings.Contains(text, "decklab-open")) {
				t.Fatal(bind, text)
			}
		}
	}
}

func testBrowserDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestBrowserPublication(t *testing.T) {
	dir := testBrowserDir(t)
	hint := filepath.Join(dir, "listener")
	t.Setenv("RUNTIME_DIRECTORY", dir)
	defer PublishBrowser("127.0.0.1", 9100)()
	if _, err := os.Stat(hint); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published outside the dedicated service runtime")
	}
	for _, tc := range []struct {
		bind string
		port int
	}{{"192.0.2.10", 8898}, {"127.0.0.2", 8898}, {"127.0.0.1", 0}, {"::", 65536}} {
		if remove, err := publishBrowser(dir, tc.bind, tc.port); err == nil {
			remove()
			t.Fatalf("unexpected publication %+v", tc)
		}
	}
	first, err := publishBrowser(dir, "0.0.0.0", 9123)
	if err != nil {
		t.Fatal(err)
	}
	url, file, err := localListener(dir)
	if err != nil || url != "http://127.0.0.1:9123/" || file.Mode().Perm() != 0644 {
		first()
		t.Fatal(url, file, err)
	}
	second, err := publishBrowser(dir, "::1", 9250)
	first()
	if err != nil {
		t.Fatal(err)
	}
	if url, _, err := localListener(dir); err != nil || url != "http://[::1]:9250/" {
		second()
		t.Fatal("stale cleanup removed a replacement", url, err)
	}
	second()
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

func TestInvalidBrowserHint(t *testing.T) {
	dir := testBrowserDir(t)
	path := filepath.Join(dir, "listener")
	reject := func(reason string) {
		t.Helper()
		if url, _, err := localListener(dir); err == nil || url != "" {
			t.Fatalf("accepted %s", reason)
		}
	}
	if err := os.Symlink("unused", path); err != nil {
		t.Fatal(err)
	}
	reject("symlink")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Chmod(0644); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{"https://example.test/", "127.0.0.1:123/setup", "192.0.2.1:8080",
		"127.0.0.2:1", "localhost:80", "[::]:1", "127.0.0.1:0", "127.0.0.1:65536",
		"127.0.0.1:8888\nextra", strings.Repeat("1", 42)} {
		if err := os.WriteFile(path, []byte(entry+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		reject(entry)
	}
	if err := os.WriteFile(path, []byte("127.0.0.1:8898\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := f.Chmod(0664); err != nil {
		t.Fatal(err)
	}
	reject("writable file")
	if err := f.Chmod(0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0775); err != nil {
		t.Fatal(err)
	}
	reject("writable directory")
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	reject("crashed server")
}

func TestBrowserLaunch(t *testing.T) {
	t.Setenv("DECKLAB_AUTH_TOKEN", "fixture-only")
	t.Setenv("DECKLAB_PORT", "1")
	t.Setenv("DECKLAB_PUBLIC_ORIGIN", "https://example.test")
	for _, tc := range []struct {
		mode      string
		status    int
		body      string
		setupOnly bool
		want      string
		wantError bool
	}{
		{"fresh", 428, `{"code":"setup-required"}`, true, "/setup", false},
		{"freshManual", 428, `{"code":"setup-required"}`, false, "/setup", false},
		{"configured", 401, `{"code":"unauthorized"}`, false, "/", false},
		{"configuredAuto", 401, `{"code":"unauthorized"}`, true, "", false},
		{"invalid", 428, `{"code":"other"}`, false, "", true},
		{"redirect", 302, `{"code":"unauthorized"}`, false, "", true},
		{"unrelated", 200, `<html></html>`, false, "", true},
		{"oversize", 401, `{"code":"unauthorized"}` + strings.Repeat(" ", 2048), false, "", true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) != 1 || r.Method != "GET" || r.URL.RequestURI() != "/api/access" ||
					r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
					t.Error("unexpected credential, request or retry")
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			dir := testBrowserDir(t)
			remove, err := publishBrowser(dir, "localhost", server.Listener.Addr().(*net.TCPAddr).Port)
			if err != nil {
				t.Fatal(err)
			}
			defer remove()
			var buf bytes.Buffer
			var opened []string
			err = openLocal(t.Context(), dir, tc.setupOnly, &buf, func(url string) error {
				opened = append(opened, url)
				return nil
			})
			if (err != nil) != tc.wantError || calls.Load() != 1 {
				t.Fatal(err, calls.Load())
			}
			if tc.want == "" {
				if len(opened) != 0 || buf.Len() != 0 {
					t.Fatal(opened, buf.String())
				}
			} else if !slices.Equal(opened, []string{server.URL + tc.want + "#decklab-open"}) || buf.String() != server.URL+tc.want+"\n" {
				t.Fatal(opened, buf.String())
			}
		})
	}
}

func TestBrowserRestartAndHeadless(t *testing.T) {
	dir := testBrowserDir(t)
	var replaced atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !replaced.Swap(true) {
			cleanup, err := publishBrowser(dir, "127.0.0.1", int(netip.MustParseAddrPort(r.Host).Port()))
			if err != nil {
				t.Error(err)
			} else {
				t.Cleanup(cleanup)
			}
		}
		w.WriteHeader(428)
		io.WriteString(w, `{"code":"setup-required"}`)
	}))
	defer server.Close()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	remove, err := publishBrowser(dir, "127.0.0.1", port)
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	if url, _, err := browserTarget(t.Context(), dir); !errors.Is(err, errUnavailable) || url != "" {
		t.Fatal("used a stale listener reply", url, err)
	}
	var out bytes.Buffer
	if err := openLocal(t.Context(), dir, true, &out, nil); err != nil || out.String() != server.URL+"/setup\n" {
		t.Fatal(out.String(), err)
	}
	err = openLocal(t.Context(), dir, false, io.Discard, func(string) error { return errors.New("no browser") })
	if err == nil || !strings.Contains(err.Error(), server.URL+"/setup") {
		t.Fatal("manual fallback missing", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = openLocal(ctx, t.TempDir(), false, io.Discard, func(string) error { t.Fatal("unexpected launch"); return nil })
	if err == nil || !strings.Contains(err.Error(), "systemctl status decklab") {
		t.Fatal("missing service guidance", err)
	}
	if err := Open([]string{"https://example.test/"}, io.Discard); err == nil {
		t.Fatal("user-supplied address accepted")
	}
}

func TestTrayAddressDoesNotLaunchOrCache(t *testing.T) {
	dir := testBrowserDir(t)
	var setup atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/access" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected tray request")
		}
		if setup.Load() {
			w.WriteHeader(http.StatusPreconditionRequired)
			io.WriteString(w, `{"code":"setup-required"}`)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"code":"unauthorized"}`)
	}))
	defer server.Close()
	remove, err := publishBrowser(dir, "localhost", server.Listener.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	launch := func(string) error { t.Fatal("tray check opened a browser"); return nil }
	for _, first := range []bool{true, false} {
		setup.Store(first)
		want := server.URL + "/"
		if first {
			want += "setup"
		}
		var out bytes.Buffer
		if err := openCommand([]string{"--print-url"}, dir, &out, launch); err != nil || out.String() != want+"\n" {
			t.Fatal(err, out.String())
		}
	}
	for _, args := range [][]string{{"--print-url", "--setup-only"}, {"--print-url", "http://example.test/"}} {
		if openCommand(args, dir, io.Discard, launch) == nil {
			t.Fatal("unexpected arguments accepted", args)
		}
	}
}

func TestInstallingDesktop(t *testing.T) {
	const original = "Id=s1\nRemote=no\nActive=yes\nName=operator\nUser=1234\nType=x11\nDisplay=:0\n"
	wayland := strings.ReplaceAll(original, "x11", "wayland")
	if !desktopSession("operator", "1234", "s1", ":0.0", "", original) || !desktopSession("operator", "1234", "", "", "wayland-0", wayland) {
		t.Fatal("local graphical desktop missing")
	}
	for old, next := range map[string]string{"Remote=no": "Remote=yes", "Active=yes": "Active=no", "Id=s1": "Id=s2", "User=1234": "User=2345", "Name=operator": "Name=other", "Type=x11": "Type=tty", "Display=:0": "Display=:1"} {
		if desktopSession("operator", "1234", "s1", ":0", "", strings.ReplaceAll(original, old, next)) {
			t.Fatal("accepted", next)
		}
	}
	if desktopSession("operator", "1234", "", "", "", wayland) || desktopSession("operator", "1234", "", "localhost:10.0", "", wayland) ||
		desktopSession("root", "0", "s1", ":0", "", strings.NewReplacer("1234", "0", "operator", "root").Replace(original)) {
		t.Fatal("accepted non-desktop, forwarded display or root login")
	}
	t.Setenv("DECKLAB_AUTH_TOKEN", "fixture-only")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	cmd := desktopCommand(ctx, "operator", "1234", false)
	if !slices.Equal(cmd.Args, []string{"/usr/sbin/runuser", "--user", "operator", "--", "/usr/bin/env", "XDG_RUNTIME_DIR=/run/user/1234",
		"DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1234/bus", "/usr/bin/systemd-run", "--user", "--quiet", "--collect",
		"--", "/usr/bin/decklab-open", "--setup-only"}) || !slices.Equal(cmd.Env, []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}) {
		t.Fatal("unexpected first-run command or environment")
	}
	tray := desktopCommand(ctx, "operator", "1234", true)
	if !slices.Equal(tray.Args, append(cmd.Args[:len(cmd.Args)-3:len(cmd.Args)-3],
		"--property=PartOf=graphical-session.target", "--", "/usr/bin/decklab-tray")) || !slices.Equal(tray.Env, cmd.Env) {
		t.Fatal("tray must run in the desktop user session", tray.Args)
	}
}

func TestLocalDesktop(t *testing.T) {
	for _, key := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY", "WAYLAND_DISPLAY", "DISPLAY"} {
		t.Setenv(key, "")
	}
	if localDesktop(1000) {
		t.Fatal("headless")
	}
	t.Setenv("DISPLAY", "localhost:10")
	if localDesktop(1000) {
		t.Fatal("forwarded X11")
	}
	t.Setenv("DISPLAY", ":0")
	if !localDesktop(1000) || localDesktop(0) {
		t.Fatal("expected local non-root desktop only")
	}
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	if !localDesktop(1000) {
		t.Fatal("Wayland")
	}
	t.Setenv("SSH_TTY", "/dev/pts/1")
	if localDesktop(1000) {
		t.Fatal("SSH terminal")
	}
	t.Setenv("LC_ALL", "zh_CN.UTF-8")
	var out bytes.Buffer
	if err := Open([]string{"--help"}, &out); err != nil || !strings.Contains(out.String(), "本机") {
		t.Fatal(out.String(), err)
	}
}
