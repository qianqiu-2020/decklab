//go:build arm64

package stationupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
)

// Exercise the real install paths, Unix locks, application journal, plist
// parser, Mac filesystem swaps and service callback with an isolated HOME.
// Only simulated endpoints are created. No test calls launchctl.
type macHarness struct {
	*macStation
	t                        *testing.T
	cancel                   context.CancelFunc
	commandTimeout           time.Duration
	done                     chan struct{}
	runErr                   error
	starts, stops            int
	failBoot, refuseBoot     bool
	noDomain                 bool
	noJob                    error
	agentBusy, collectorBusy atomic.Bool
	agentPID                 atomic.Int64
	loseAgent                atomic.Bool
	leases                   atomic.Int64
}

func newMacHarness(t *testing.T) *macHarness {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("user LaunchAgent only")
	}
	for _, pair := range os.Environ() {
		k, v, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(k, "DECKLAB_") || strings.HasPrefix(k, "SERIALD_") {
			t.Setenv(k, v)
			if err := os.Unsetenv(k); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The default per-user macOS TMPDIR plus a synthetic home and the
	// application data suffix can exceed sockaddr_un before installation.
	home, err := os.MkdirTemp("/private/tmp", "decklab-h & ")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	base := filepath.Join(home, "Library", "Application Support", "DeckLab")
	h := &macHarness{macStation: macPaths(home, base), t: t, commandTimeout: 6 * time.Second}
	h.listen = func(_, _ string) (net.Listener, error) { return net.Listen("tcp4", "127.0.0.1:0") }
	h.noJob = exec.Command("/bin/sh", "-c", "exit 113").Run()
	h.launch = h.launchFake
	// The system keychain is not redirected by the synthetic HOME.
	// Exercise a real release archive without reading or modifying it.
	h.security = func(_ context.Context, _ ...string) ([]byte, error) { return nil, os.ErrPermission }
	h.verify = func(ctx context.Context, b macBundle) error {
		verified, err := macDirectory(b.dir, "")
		if err != nil || verified != b {
			return errArchive
		}
		return nil
	}
	t.Cleanup(func() {
		if h.cancel != nil {
			h.cancel()
			<-h.done
		}
	})
	return h
}

func (h *macHarness) launchFake(ctx context.Context, args ...string) error {
	switch strings.Join(args, " ") {
	case "print " + h.domain:
		if h.noDomain {
			return os.ErrNotExist
		}
		return nil
	case "print " + h.domain + "/" + macLabel:
		if h.cancel == nil {
			return h.noJob
		}
		return nil
	case "bootout " + h.domain + " " + h.plist:
		if h.cancel == nil {
			return os.ErrNotExist
		}
		h.cancel()
		<-h.done
		h.cancel = nil
		h.stops++
		return h.runErr
	case "bootstrap " + h.domain + " " + h.plist:
		if h.refuseBoot {
			return os.ErrPermission
		}
		if h.cancel != nil {
			return os.ErrExist
		}
		if data, err := exec.CommandContext(ctx, "/usr/bin/plutil", "-lint", h.plist).CombinedOutput(); err != nil {
			h.t.Errorf("invalid plist: %s", data)
			return err
		}
		h.starts++
		start, cancel := context.WithCancel(h.t.Context())
		h.cancel = cancel
		h.done = make(chan struct{})
		go func() { defer close(h.done); h.runErr = h.run(start, h.serve) }()
		return nil
	}
	h.t.Errorf("unexpected control call %q", args)
	return os.ErrInvalid
}

const macFakeURL = "http://127.0.0.1:8898/"

func (h *macHarness) serve(ctx context.Context, ready func(string, string)) error {
	if h.failBoot {
		return errors.New("test startup failure")
	}
	for _, acquire := range []func(string) (*stationowner.Lock, error){stationowner.Acquire, stationowner.AcquireWeb} {
		lock, err := acquire(h.base)
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	for _, name := range []string{"agent.sock", "decklab.sock"} {
		ln, err := net.Listen("unix", filepath.Join(h.base, name))
		if err != nil {
			return err
		}
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case name == "agent.sock" && r.URL.Path == "/healthz":
				pid := int(h.agentPID.Load())
				if pid == 0 {
					pid = os.Getpid()
				}
				if h.loseAgent.Swap(false) {
					MacAgentPID(0)
				}
				fmt.Fprintf(w, `{"ok":true,"pid":%d,"idle":%t,"role":"agent"}`, pid, !h.agentBusy.Load())
			case name == "decklab.sock" && r.URL.Path == "/api/local-update-lease":
				h.leases.Add(1)
				if !New(h.root, h.base, "").AgentBlocked() {
					h.t.Error("agent admission left open")
				}
				if h.collectorBusy.Load() {
					w.WriteHeader(http.StatusLocked)
					io.WriteString(w, `{"ok":false}`)
				} else {
					io.WriteString(w, `{"ok":true}`)
				}
			default:
				http.NotFound(w, r)
			}
		})}
		go server.Serve(ln)
		defer server.Close()
	}
	if pid := h.agentPID.Load(); pid > 0 {
		MacAgentPID(int(pid))
	}
	ready(macFakeURL, filepath.Join(h.base, "decklab.sock"))
	<-ctx.Done()
	return nil
}

func (h *macHarness) call(from, input string, args ...string) (string, error) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.t.Context(), h.commandTimeout)
	defer cancel()
	addr, _, err := h.command(ctx, from, args, strings.NewReader(input), io.Discard)
	return addr, err
}

func (h *macHarness) commandOK(working bool, from string, args ...string) {
	h.t.Helper()
	addr, err := h.call(from, "y\n", args...)
	if err != nil || working && addr != macFakeURL || !working && addr != "" {
		if h.cancel != nil {
			select {
			case <-h.done:
				h.t.Log("service result", h.runErr)
			default:
			}
		}
		h.t.Fatal(args, addr, err)
	}
}

func (h *macHarness) statusRow() object {
	h.t.Helper()
	var b bytes.Buffer
	if err := h.status(&b); err != nil {
		h.t.Fatal(err)
	}
	return decode(b.Bytes())
}

func (h *macHarness) expect(version string, running bool) object {
	h.t.Helper()
	data := h.statusRow()
	if get(data, "version") != version || data["installed"] != (version != "") || data["running"] != running || version != "" && data["login_item"] != true {
		h.t.Fatal("service state", data, version, running)
	}
	return data
}

func (h *macHarness) writeZip(src string) []string {
	h.t.Helper()
	data := macZip(h.t, src)
	dst := h.t.TempDir()
	macFile(h.t, dst, "new build.zip", data, 0600)
	return []string{"update", "--archive", filepath.Join(dst, "new build.zip"), "--sha256", digest(data)}
}

func TestMacFirstInstallBusyHTTP(t *testing.T) {
	h := newMacHarness(t)
	bundle := macFixture(t, "1.0.0", nil)
	if _, err := h.call(bundle, "", "service", "stop"); err == nil || !strings.Contains(err.Error(), "Control-C") {
		t.Fatal("portable stop guidance", err)
	}
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	h.listen = func(network, addr string) (net.Listener, error) {
		if addr != busy.Addr().String() {
			return nil, errors.New("unexpected setup address")
		}
		return net.Listen(network, addr)
	}
	port := busy.Addr().(*net.TCPAddr).Port
	// With a retained LAN bind, the installer must still check the port
	// the setup listener will actually use, without changing the settings.
	for _, raw := range [][]byte{
		fmt.Appendf(nil, `{"version":1,"environment":{"PORT":"%d"}}`, port),
		fmt.Appendf(nil, `{"version":1,"environment":{"BIND":"192.0.2.1","PORT":"%d"}}`, port),
	} {
		macFile(t, h.base, "web-settings.json", raw, 0600)
		if _, err = h.call(bundle, "y\n", "install", "--open", "--confirm"); err == nil || !strings.Contains(err.Error(), busy.Addr().String()) {
			t.Fatal("missing occupied HTTP address", err)
		}
		for _, path := range []string{h.root, h.plist, h.statePath()} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("installed %s despite occupied port", filepath.Base(path))
			}
		}
		if data, err := os.ReadFile(filepath.Join(h.base, "web-settings.json")); err != nil || !bytes.Equal(data, raw) {
			t.Fatal("preview settings changed", err)
		}
		h.expect("", false)
	}
	if err = busy.Close(); err != nil {
		t.Fatal(err)
	}
	h.commandOK(true, bundle, "install", "--open", "--confirm")
	h.expect("1.0.0", true)
}

func TestMacInstallPackagePrompt(t *testing.T) {
	h := newMacHarness(t)
	for _, tc := range []struct {
		edition string
		team    bool
		want    string
	}{
		{"community", false, "社区完整包（不含团队用例和 TitanX 配套工具）"},
		{"internal", true, "内部完整包（含团队用例和 TitanX 配套工具）"},
		{"", true, "（含团队用例和 TitanX 配套工具）"}, // Older local builds omitted release-edition.txt.
	} {
		root := filepath.Join(t.TempDir(), "下载 目录", "DeckLab")
		record := object{"profile": "macos-complete", "platform": "darwin-arm64", "version": "1.0.0", "titanx_worker": tc.team}
		if tc.edition != "" {
			record["offline_updates"] = true
			macFile(t, root, "release-edition.txt", []byte(tc.edition+"\n"), 0600)
		}
		meta, _ := json.Marshal(record)
		macFile(t, root, "installation.json", meta, 0600)
		for _, args := range [][]string{{"install", "--open", "--confirm"}, {"install", "--confirm"}} {
			var out bytes.Buffer
			addr, open, err := h.command(t.Context(), root, args, strings.NewReader("\n"), &out)
			if err != nil || addr != "" || open || !strings.Contains(out.String(), tc.want) ||
				!strings.Contains(out.String(), "自定义目录") || !strings.HasSuffix(out.String(), "[y/N] ") {
				t.Errorf("%q: %v %q", tc.edition, err, out.String())
			}
		}
	}
	for _, profile := range []string{"macos-preview", "macos-usb-preview"} {
		root := t.TempDir()
		meta, _ := json.Marshal(object{"profile": profile, "version": "1.0.0", "platform": "darwin-arm64"})
		macFile(t, root, "installation.json", meta, 0600)
		for _, args := range [][]string{{"install"}, {"install", "--open", "--confirm"}} {
			var out bytes.Buffer
			_, _, err := h.command(t.Context(), root, args, strings.NewReader("n\n"), &out)
			if err == nil || !strings.Contains(err.Error(), "预览包") || !strings.Contains(err.Error(), "DMG") || out.Len() != 0 {
				t.Errorf("%s: %v %q", profile, err, out.String())
			}
		}
	}
	if entries, err := os.ReadDir(filepath.Dir(h.apps)); err != nil || len(entries) != 0 {
		t.Fatal("cancelled or unsupported installation changed home", entries, err)
	}
}

func TestMacInstallOverPreview(t *testing.T) {
	h := newMacHarness(t)
	bundle := macFixture(t, "1.0.0", nil)
	const filename = "web-settings.json"
	save := func(env object) []byte {
		t.Helper()
		raw, err := json.Marshal(object{"version": 1, "environment": env})
		if err != nil {
			t.Fatal(err)
		}
		macFile(t, h.base, filename, raw, 0600)
		return raw
	}
	check := func(want []byte) {
		t.Helper()
		if data, err := os.ReadFile(filepath.Join(h.base, filename)); err != nil || !bytes.Equal(data, want) {
			t.Fatal("preview settings changed", err)
		}
	}
	// The login item must never be registered for settings the background
	// station cannot use, even if the original foreground station stopped.
	alias := filepath.Join(filepath.Dir(h.apps), "alias")
	if err := os.Symlink(h.base, alias); err != nil {
		t.Fatal(err)
	}
	for _, env := range []object{
		{"BASE": filepath.Join(filepath.Dir(h.apps), "other")},
		{"BASE": alias},
		{"SOCKET": filepath.Join(alias, "agent.sock")},
	} {
		raw := save(env)
		_, err := h.call(bundle, "y\n", "install", "--open", "--confirm")
		if err == nil || !strings.Contains(err.Error(), "前台") {
			t.Error("expected a foreground recovery instruction", err)
		}
		check(raw)
		for _, path := range []string{h.root, h.plist, h.statePath()} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("installed %s before checking preview paths", filepath.Base(path))
			}
		}
		h.expect("", false)
	}
	raw := save(object{"BASE": h.base, "SOCKET": filepath.Join(h.base, "decklab.sock")})
	h.commandOK(true, bundle, "install", "--open", "--confirm")
	status := h.expect("1.0.0", true)
	installed, err := macDirectory(h.root, "")
	if err != nil {
		t.Fatal(err)
	}
	if get(status, "manifest_sha256") != installed.hash || get(status, "url") != macFakeURL || status["previous_manifest_sha256"] != nil {
		t.Fatal("unexpected first background installation", status)
	}
	if _, err := h.call(h.root, "y\n", "rollback", "--confirm"); err == nil || !strings.Contains(err.Error(), "没有可回退") {
		t.Fatal("portable preview is not a rollback target", err)
	}
	if h.expect("1.0.0", true)["manifest_sha256"] != status["manifest_sha256"] || h.stops != 0 {
		t.Fatal("missing rollback target interrupted the first installation")
	}
	check(raw)
}

func TestMacInstalledStartOptions(t *testing.T) {
	h := newMacHarness(t)
	src := macFixture(t, "1.0.0", nil)
	h.commandOK(true, src, "install")
	h.commandOK(false, h.root, "service", "stop")
	alias := filepath.Join(t.TempDir(), "程序 目录")
	if err := os.Symlink(h.root, alias); err != nil {
		t.Fatal(err)
	}
	// The installed start must reach the service lock. Hold it here so
	// MacCommand cannot bootstrap a real job or open the browser.
	lock, err := h.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	start := func(root string, options ...string) (bool, error) {
		return MacCommand(t.Context(), root, h.base, append([]string{"start"}, options...), io.Discard, nil)
	}
	for _, root := range []string{h.root, alias} {
		for _, opts := range [][]string{nil, {"--open"}} {
			if handled, err := start(root, opts...); !handled || !errors.Is(err, errBusy) {
				t.Fatalf("service start %q %q: %t %v", root, opts, handled, err)
			}
			if handled, err := start(src, opts...); handled || err != nil {
				t.Fatalf("portable start %q: %t %v", opts, handled, err)
			}
		}
		for _, help := range [][]string{{"--help"}, {"-h"}, {"--open", "--help"}} {
			if handled, err := start(root, help...); handled || err != nil {
				t.Fatalf("start help %q: %t %v", help, handled, err)
			}
		}
		for _, opts := range [][]string{{"--base", t.TempDir()}, {"--open", "--port", "0"}, {"--base=" + t.TempDir(), "--port=0"}} {
			if handled, err := start(root, opts...); !handled || err == nil || !strings.Contains(err.Error(), "解压目录") {
				t.Fatalf("installed foreground %q %q: %t %v", root, opts, handled, err)
			}
			if handled, err := start(src, opts...); handled || err != nil {
				t.Fatalf("portable foreground %q: %t %v", opts, handled, err)
			}
		}
	}
	h.expect("1.0.0", false)
}

func TestMacStartRequiresDesktopLogin(t *testing.T) {
	h := newMacHarness(t)
	h.commandOK(true, macFixture(t, "1.0.0", nil), "install")
	h.commandOK(false, h.root, "service", "stop")
	before := h.expect("1.0.0", false)
	h.noDomain = true
	bootstraps := 0
	h.launch = func(ctx context.Context, args ...string) error {
		if args[0] == "bootstrap" {
			bootstraps++
			return os.ErrNotExist
		}
		return h.launchFake(ctx, args...)
	}
	_, err := h.call(h.root, "", "service", "start")
	if !errors.Is(err, errMacSession) || !strings.Contains(err.Error(), "SSH") || bootstraps != 0 {
		t.Fatal("must report the missing desktop login without attempting to load the job", err, bootstraps)
	}
	if after := h.expect("1.0.0", false); after["manifest_sha256"] != before["manifest_sha256"] {
		t.Fatal("startup changed the installed package", before, after)
	}
	h.noDomain = false
	h.launch = h.launchFake
	h.commandOK(true, h.root, "service", "start")
}

func TestMacLifecycle(t *testing.T) {
	h := newMacHarness(t)
	first := macFixture(t, "1.0.0", nil)
	second := macFixture(t, "1.0.1", nil)
	h.expect("", false)
	if _, err := h.call(first, "n\n", "install", "--open", "--confirm"); err != nil {
		t.Fatal(err)
	}
	h.expect("", false)
	if entries, err := os.ReadDir(filepath.Dir(h.apps)); err != nil || len(entries) != 0 {
		t.Fatal("cancelled installation changed home", entries, err)
	}
	h.noDomain = true
	if _, err := h.call(first, "", "install"); !errors.Is(err, errMacSession) {
		t.Fatal(err)
	}
	h.noDomain = false
	macFile(t, h.base, "saved.txt", []byte("persist"), 0600)
	for _, acquire := range []func(string) (*stationowner.Lock, error){stationowner.Acquire, stationowner.AcquireWeb} {
		owner, err := acquire(h.base)
		if err != nil {
			t.Fatal(err)
		}
		_, err = h.call(first, "", "install")
		owner.Close()
		if !errors.Is(err, errMacRunning) {
			t.Fatal("must not take over foreground station", err)
		}
		h.expect("", false)
	}
	h.commandOK(true, first, "install", "--open", "--confirm")
	old := get(h.expect("1.0.0", true), "manifest_sha256")
	h.commandOK(true, first, "install")
	h.commandOK(true, h.root, "service", "start")
	if h.starts != 1 || h.stops != 0 {
		t.Fatal("duplicate start")
	}
	h.commandOK(false, h.root, "update")
	lock, err := h.lock()
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.call(h.root, "", "service", "stop")
	lock.Close()
	if !errors.Is(err, errBusy) {
		t.Fatal("concurrent stop", err)
	}
	upgrade := h.writeZip(second)
	h.agentBusy.Store(true)
	if _, err := h.call(h.root, "", upgrade...); err == nil {
		t.Fatal("active agent")
	}
	h.agentBusy.Store(false)
	h.collectorBusy.Store(true)
	if _, err := h.call(h.root, "", "service", "stop"); err == nil {
		t.Fatal("active collector")
	}
	h.collectorBusy.Store(false)
	if h.stops != 0 || h.leases.Load() != 2 || New(h.root, h.base, "").AgentBlocked() {
		t.Fatal("admission or stop", h.stops, h.leases.Load())
	}
	h.expect("1.0.0", true)
	h.commandOK(true, h.root, upgrade...)
	r := h.expect("1.0.1", true)
	if r["previous_manifest_sha256"] != old || child(r, "update_install_status")["state"] != "installed" {
		t.Fatal(r)
	}
	h.commandOK(true, h.root, upgrade...)
	if h.starts != 2 || h.stops != 1 {
		t.Fatal("repeated update")
	}
	if _, err := h.call(h.root, "", h.writeZip(first)...); err == nil || !strings.Contains(err.Error(), "Rollback-DeckLab.command") {
		t.Fatal("need instructions for installing an older archive", err)
	}
	var prompt strings.Builder
	if _, _, err := h.command(t.Context(), h.root, []string{"rollback", "--confirm"}, strings.NewReader("n\n"), &prompt); err != nil || !strings.Contains(prompt.String(), "由 1.0.1 回退至 1.0.0") {
		t.Fatal(prompt.String(), err)
	}
	h.expect("1.0.1", true)
	h.commandOK(true, h.root, "rollback", "--to", old)
	h.expect("1.0.0", true)
	if _, err := h.call(h.root, "", "rollback", "--to", old); err == nil {
		t.Fatal("replayed rollback")
	}
	h.commandOK(false, h.root, "service", "stop")
	h.commandOK(false, h.root, "service", "stop")
	h.expect("1.0.0", false)
	owner, err := stationowner.Acquire(h.base)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.call(h.root, "", "service", "start")
	owner.Close()
	if !errors.Is(err, errMacRunning) || h.cancel != nil {
		t.Fatal("must not launch alongside a portable station", err)
	}
	h.commandOK(true, h.root, "service", "start")
	if _, err := h.call(h.root, "", "uninstall", "--confirm"); err != nil {
		t.Fatal(err)
	}
	h.expect("1.0.0", true)
	macFile(t, h.root, "unexpected", []byte("user file"), 0600)
	if _, err := h.call(h.root, "", "uninstall", "--yes"); err == nil {
		t.Fatal("unexpected file")
	}
	if err := os.Remove(filepath.Join(h.root, "unexpected")); err != nil {
		t.Fatal(err)
	}
	h.expect("1.0.0", true)
	h.commandOK(false, h.root, "uninstall", "--confirm")
	h.expect("", false)
	if line(filepath.Join(h.base, "saved.txt")) != "persist" {
		t.Fatal("lost data")
	}
	for _, dir := range []string{h.apps, filepath.Dir(h.plist)} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
			t.Fatal("residual files", entries, err)
		}
	}
	for _, root := range []string{first, second} {
		if _, err := macDirectory(root, ""); err != nil {
			t.Fatal("modified portable bundle", err)
		}
	}
}

func TestMacSameVersionRollback(t *testing.T) {
	h := newMacHarness(t)
	const version = "1.0.1"
	first := macFixture(t, version, nil)
	next := macFixture(t, version, func(dir string) { macFile(t, dir, "index.html", []byte("revision 2"), 0600) })
	h.commandOK(true, first, "install")
	old := get(h.expect(version, true), "manifest_sha256")
	if _, err := h.call(macFixture(t, "1.0.0", nil), "", "install"); err == nil || !strings.Contains(err.Error(), "没有可回退") {
		t.Fatal("do not suggest a missing backup", err)
	}
	h.commandOK(true, next, "install")
	info := h.expect(version, true)
	current := get(info, "manifest_sha256")
	if len(old) != 64 || len(current) != 64 || old == current || info["previous_manifest_sha256"] != old {
		t.Fatal(info)
	}
	var prompt strings.Builder
	_, _, err := h.command(t.Context(), h.root, []string{"rollback", "--confirm"}, strings.NewReader("n\n"), &prompt)
	from, to := strings.Index(prompt.String(), current[:12]), strings.Index(prompt.String(), old[:12])
	if err != nil || from < 0 || to <= from {
		t.Fatal("ambiguous rollback", prompt.String(), err)
	}
	if _, err = h.call(h.root, "", "rollback", "--to", old[:12]); !errors.Is(err, errMacConflict) {
		t.Fatal("accepted a truncated manifest", err)
	}
	if h.expect(version, true)["manifest_sha256"] != current || h.stops != 1 {
		t.Fatal("cancelled or stale rollback changed the running package")
	}
	h.commandOK(true, h.root, "rollback", "--to", old)
	if h.expect(version, true)["manifest_sha256"] != old {
		t.Fatal("wrong rollback target")
	}
}

func TestMacFailureRecovery(t *testing.T) {
	h := newMacHarness(t)
	first := macFixture(t, "1.0.0", nil)
	second := macFixture(t, "1.0.1", nil)
	h.commandOK(true, first, "install")
	old := h.expect("1.0.0", true)
	wrong := macFixture(t, "1.0.1", func(path string) { macFile(t, path, "release-edition.txt", []byte("community"), 0600) })
	if _, err := h.call(wrong, "", "install"); !errors.Is(err, errVersion) {
		t.Fatal("changed edition", err)
	}
	h.refuseBoot = true
	if _, err := h.call(second, "", "install"); !errors.Is(err, errMacSession) || !errors.Is(err, errMacRollback) {
		t.Fatal("failed registration left a pending replacement", err)
	}
	if status := h.expect("1.0.0", false); status["pending_version"] != nil || child(status, "update_install_failure")["version"] != "1.0.1" {
		t.Fatal(status)
	}
	h.refuseBoot = false
	h.commandOK(true, h.root, "service", "start")
	h.failBoot = true
	if _, err := h.call(second, "", "install"); !errors.Is(err, errMacRollback) {
		t.Fatal("rollback", err)
	}
	<-h.done
	h.cancel = nil
	h.failBoot = false
	h.commandOK(true, h.root, "service", "start")
	status := h.expect("1.0.0", true)
	if status["manifest_sha256"] != old["manifest_sha256"] || child(status, "update_install_failure")["version"] != "1.0.1" {
		t.Fatal(status)
	}
	h.commandOK(false, h.root, "service", "stop")
	for _, afterSwap := range []bool{false, true} {
		state, err := h.load()
		if err != nil {
			t.Fatal(err)
		}
		var pending string
		if err = h.stage(t.Context(), second, "", false, func(b macBundle) (bool, error) {
			pending = b.hash
			state.Pending = b.ref()
			state.Starting = afterSwap
			if afterSwap {
				state.Pending = macCopy{}
				return h.swap(state, b)
			}
			return true, h.save(state)
		}); err != nil {
			t.Fatal(err)
		}
		if r := h.statusRow(); r["pending_manifest_sha256"] != pending || pending == "" {
			t.Fatal("missing staged manifest", r)
		}
		err = h.run(t.Context(), func(context.Context, func(string, string)) error {
			t.Fatal("did not reject interrupted install")
			return nil
		})
		if !errors.Is(err, errMacRollback) {
			t.Fatal(err)
		}
		if r := h.expect("1.0.0", false); r["pending_manifest_sha256"] != nil {
			t.Fatal("stale pending manifest", r)
		}
	}
	h.commandOK(true, h.root, "service", "start")
	h.commandOK(false, h.root, "uninstall", "--yes")
}

func TestMacVerificationInterrupted(t *testing.T) {
	verify := macPaths("", "").verify
	// No executable should start when the verification budget has run out.
	b := macBundle{dir: t.TempDir()}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, done := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer done()
	for _, ctx := range []context.Context{canceled, expired} {
		if err := verify(ctx, b); !errors.Is(err, ctx.Err()) || errors.Is(err, errArchive) {
			t.Errorf("interruption %v returned %v", ctx.Err(), err)
		}
	}
	if err := verify(t.Context(), b); !errors.Is(err, errArchive) {
		t.Fatalf("missing executable returned %v", err)
	}
}

// Optional packaged test. Run only a reviewed archive and its independently
// supplied digest. All launchd requests and station endpoints are simulated.
// The actual packaged verifier runs in a separate temporary home.
func TestMacReleaseArchive(t *testing.T) {
	archive, sha := os.Getenv("DECKLAB_TEST_MAC_ARCHIVE"), os.Getenv("DECKLAB_TEST_MAC_SHA256")
	if archive == "" && sha == "" {
		t.Skip("set DECKLAB_TEST_MAC_ARCHIVE and DECKLAB_TEST_MAC_SHA256 for a complete Apple silicon package")
	}
	if !filepath.IsAbs(archive) || !digestPattern.MatchString(sha) {
		t.Fatal("supply an absolute archive path and its SHA-256")
	}
	h := newMacHarness(t)
	// Unlike the small fixtures, each command may unpack and hash a complete
	// distribution under the race detector before launching the verifier.
	h.commandTimeout = time.Minute
	h.verify = macPaths("", "").verify
	root := t.TempDir()
	b, err := (macStage{dir: root}).archive(t.Context(), archive, sha)
	if err != nil {
		t.Fatal("verify package", err)
	}
	t.Logf("version=%s manifest=%s", b.version, b.hash)
	if err = h.verify(t.Context(), b); err != nil {
		t.Fatal("packaged CLI refused its own bundle", err)
	}
	// An earlier foreground ZIP is a separate program sharing the same
	// user data directory. No serial port is opened for this test.
	preview := filepath.Join(h.apps, "DeckLab")
	macFile(t, preview, "installation.json", []byte(`{"profile":"macos-usb-preview","platform":"darwin-arm64"}`), 0600)
	saved := []string{"registry.sqlite3", "terminal-logs/old.log", "images/cache", "settings/saved.json"}
	for _, name := range saved {
		macFile(t, h.base, name, []byte("preview"), 0600)
	}
	check := func() {
		t.Helper()
		for _, name := range saved {
			if raw, e := os.ReadFile(filepath.Join(h.base, name)); e != nil || string(raw) != "preview" {
				t.Fatal(name, e)
			}
		}
		if get(installationRecord(preview), "profile") != "macos-usb-preview" {
			t.Fatal("old foreground ZIP replaced")
		}
	}
	foreground, err := stationowner.Acquire(h.base)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.call(root, "y\n", "install", "--confirm")
	foreground.Close()
	if !errors.Is(err, errMacRunning) {
		t.Fatal("active preview should prevent install", err)
	}
	check()
	h.commandOK(true, root, "install", "--open", "--confirm")
	status := h.expect(b.version, true)
	if status["manifest_sha256"] != b.hash {
		t.Fatal("wrong package:", status)
	}
	if _, err := os.Stat(filepath.Join(h.root, macCAFile)); err == nil {
		if status["https_root_ca"] != "unconfirmed" {
			t.Fatal("installer did not report a denied keychain check")
		}
	} else if !errors.Is(err, os.ErrNotExist) || status["https_root_ca"] != nil {
		t.Fatal("unexpected CA in legacy or community installer")
	}
	installed, err := macDirectory(h.root, "")
	if err != nil || installed.hash != b.hash || h.verify(t.Context(), installed) != nil {
		t.Fatal("installed verification", err)
	}
	check()
	h.commandOK(true, h.root, "update", "--archive", archive, "--sha256", sha)
	if h.starts != 1 || h.leases.Load() != 0 {
		t.Fatal("same package triggered another launch or update lease")
	}
	h.commandOK(false, h.root, "service", "stop")
	h.commandOK(true, h.root, "service", "start")
	h.commandOK(false, h.root, "uninstall", "--confirm")
	h.expect("", false)
	check()
}

func TestMacBootoutWaitsForJobRemoval(t *testing.T) {
	h := newMacHarness(t)
	h.commandOK(true, macFixture(t, "1.0.0", nil), "install")
	remaining := 0
	h.launch = func(ctx context.Context, args ...string) error {
		if remaining > 0 && strings.Join(args, " ") == "print "+h.domain+"/"+macLabel {
			remaining--
			return nil
		}
		err := h.launchFake(ctx, args...)
		if err == nil && args[0] == "bootout" {
			remaining = 2
		}
		return err
	}
	h.commandOK(false, h.root, "service", "stop")
	if remaining != 0 {
		t.Fatal("returned before launchd removed the job")
	}
	h.expect("1.0.0", false)
}

func TestMacCancelledPrompt(t *testing.T) {
	h := newMacHarness(t)
	reader, writer := io.Pipe()
	defer writer.Close()
	defer reader.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := h.command(ctx, "", []string{"install", "--confirm"}, reader, io.Discard)
		done <- err
	}()
	if _, err := writer.Write([]byte("y")); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("cancelled command", err)
		}
	case <-time.After(time.Second):
		t.Fatal("prompt did not respond to cancellation")
	}
	h.expect("", false)
}
