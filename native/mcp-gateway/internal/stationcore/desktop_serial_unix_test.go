//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
)

func autoDesktopRequest(t *testing.T, f *apiFixture, base object) object {
	t.Helper()
	setup := child(f.call(t, "desktop/sessions?serial="+f.a.serial(), nil, 200), "setup")
	if setup["auto_detect"] != true {
		t.Fatal("missing desktop detection")
	}
	m := maps.Clone(base)
	m["auto_detect"], m["revision"] = true, setup["revision"]
	return m
}

func TestDesktopAutoOwnerOnlyAndUSBFirst(t *testing.T) {
	f, channel, base := desktopUSBFixture(t, "login")
	m := autoDesktopRequest(t, f, base)
	cfg := maps.Clone(base)
	cfg["transport"], cfg["provider"], cfg["revision"], cfg["allow_agent"] = "auto", "rdp", m["revision"], false
	setup := child(f.call(t, "desktop/configure", cfg, 200), "setup")
	if setup["quick_connect"] != true || child(setup, "connection")["transport"] != "auto" {
		t.Fatal("automatic option not saved")
	}
	f.call(t, "desktop/quick-open", m, 409)
	m = autoDesktopRequest(t, f, base)
	for k, value := range (object{"auto_detect": "yes", "auto_usb": true, "system_login": true, "host": "192.0.2.90"}) {
		bad := maps.Clone(m)
		bad[k] = value
		f.call(t, "desktop/quick-open", bad, 400)
	}
	for _, k := range []string{"connection_id", "revision", "serial"} {
		bad := maps.Clone(m)
		bad["key"] = f.a.key()
		delete(bad, k)
		f.call(t, "desktop/quick-open", bad, 409)
	}
	other := maps.Clone(m)
	other["actor"], other["key"] = "fixture-agent", f.a.key()
	f.call(t, "desktop/quick-open", other, 403)
	f.call(t, "desktop/open", m, 400)
	if channel.probes.Load() != 0 {
		t.Fatal("invalid request reached ADB")
	}
	got := child(f.call(t, "desktop/quick-open", m, 200), "session")
	if got["auto_detect"] != true || got["identified_via"] != "adb" || got["transport"] != "usb" || got["auto_usb"] != nil {
		t.Fatal("did not prefer ADB")
	}
	if again := child(f.call(t, "desktop/quick-open", m, 200), "session"); again["id"] != got["id"] || channel.count.Load() != 1 {
		t.Fatal("replayed open")
	}
	f.expect(t, "")
	f.call(t, "desktop/close", object{"serial": f.a.serial(), "client_id": "panel", "sid": got["id"]}, 200)
}

func TestDesktopAutoIdleShellOnly(t *testing.T) {
	f, ch, base := desktopUSBFixture(t, "login")
	f.s.config.ADB.Listing = func(context.Context) (string, error) { return "", nil }
	m := autoDesktopRequest(t, f, base)
	f.a.write.Lock()
	f.a.newline = "\r"
	f.a.write.Unlock()
	var screen string
	for _, tail := range []string{"debian login: ", "Password: ", "=> ", "root@fixture:~# echo ", "root@fixture:~# "} {
		f.v.feed(t, "\r\n"+tail)
		screen += "\r\n" + tail
		awaitBytes(t, f.a, screen)
		if tail == "root@fixture:~# " {
			f.a.write.Lock()
			f.a.lastTerminalInput = time.Now()
			f.a.write.Unlock()
		}
		got := f.call(t, "desktop/quick-open", m, 409)
		if got["code"] != "desktop-serial-not-ready" || tail == "root@fixture:~# " && got["error"] != errDesktopSerialBusy.Error() {
			t.Fatalf("unsafe fallback at %q: %v", tail, got)
		}
		f.expect(t, "")
	}
	f.a.write.Lock()
	f.a.lastTerminalInput = time.Time{}
	f.a.write.Unlock()
	prev := f.a.profile.Load()
	for _, mode := range []string{"manual", "custom"} {
		changed := *prev
		changed.probe = mode
		f.a.profile.Store(&changed)
		got := f.call(t, "desktop/quick-open", m, 409)
		if got["code"] != "desktop-serial-not-ready" || !strings.Contains(text(got, "error"), "探测设置") {
			t.Fatal("missing profile guidance", mode)
		}
		f.expect(t, "")
	}
	f.a.profile.Store(prev)
	only := maps.Clone(base)
	only["auto_usb"] = true
	if f.call(t, "desktop/quick-open", only, 409)["code"] != "desktop-usb-unavailable" {
		t.Fatal("USB-only request fell back")
	}
	f.s.config.ADB = ch.client()
	f.s.config.ADB.Identify = func(context.Context, string) (stationadb.Device, error) {
		return stationadb.Device{}, stationadb.ErrUnknown
	}
	f.call(t, "desktop/quick-open", m, 409)
	f.expect(t, "")
	if ch.workers.Load() != 0 {
		t.Fatal("started a worker without proof")
	}
}

// K1's alternating UART cannot consume an ordinary paste. Exercise the full
// identity command in a narrow interactive shell, with only fixture data.
func TestDesktopAutoK1SerialTurns(t *testing.T) {
	peer, dir := inputShell(t, 40, true)
	for _, name := range []string{"stty", "dd", "sha256sum", "awk", "tr", "sed"} {
		bin, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(bin, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for name, code := range map[string]string{
		"cat": `case "$1" in
 /sys/class/dmi/id/product_serial) echo BOARD-1 ;;
 /proc/sys/kernel/random/boot_id) echo ` + sampleBoot + ` ;;
 /sys/class/tty/console/active) echo ttyS0 ;;
 /etc/ssh/ssh_host_*_key.pub) echo '` + strings.TrimSpace(testHostKey()) + `' ;;
 *) exit 1 ;;
esac`,
		"id": "echo 0",
		"ip": "echo '2: end0 inet 192.0.2.42/24'",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+code+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	f, ch, base := desktopUSBFixture(t, "login")
	f.s.config.ADB.Listing = func(context.Context) (string, error) { return "", nil }
	f.s.mu.Lock()
	f.a.board.info["model"] = "spacemit k1-x MUSE-Pi-Pro board"
	f.s.mu.Unlock()
	// No automatic probe ran after (re)opening the port. A manual login
	// followed by a fresh prompt must be sufficient even with NEWLINE=auto.
	f.v.feed(t, "Password: ")
	awaitBytes(t, f.a, "Password: ")
	submitForDesktop(t, f, "panel", "\r")
	f.v.feed(t, "\r\ntest@fixture# ")
	awaitBytes(t, f.a, "Password: \r\ntest@fixture# ")
	m := autoDesktopRequest(t, f, base)
	w := turnWire{tx: f.v, rx: peer}
	var got object
	err := w.exchange(t, func() error {
		var e error
		_, got, e = f.s.desktop(request{ctx: t.Context(), owner: true, actor: "web", client: "panel", path: "desktop/quick-open", data: m})
		return e
	})
	hosts, _ := got["serial_hosts"].([]string)
	if err == nil || err.Error() != errDesktopSSHRequired.Error() || got["code"] != "desktop-ssh-required" ||
		len(hosts) != 1 || hosts[0] != "192.0.2.42" || w.lines != 1 || w.commits != 1 || ch.workers.Load() != 0 {
		t.Fatal("expected one verified UART read and a request to configure SSH", err, got["code"], w.lines, w.commits)
	}
	f.expect(t, "")
}

func submitForDesktop(t *testing.T, f *apiFixture, tab, raw string) {
	t.Helper()
	f.call(t, "session-send", object{"serial": f.a.serial(), "sid": "serial", "client_id": tab, "connection_id": f.a.id, "data": raw}, 200)
	f.expect(t, raw)
	f.a.write.Lock()
	defer f.a.write.Unlock()
	f.a.lastTerminalInput = time.Now().Add(-2 * time.Second)
	if f.a.newline != "" {
		t.Fatal("manual entry enabled background serial commands")
	}
}

func TestDesktopAutoUnconfirmedEnter(t *testing.T) {
	f, _, base := desktopUSBFixture(t, "login")
	f.s.config.ADB.Listing = func(context.Context) (string, error) { return "", nil }
	m := autoDesktopRequest(t, f, base)
	var screen string
	for _, pass := range []struct{ input, output string }{
		{"", "test@fixture# "},
		{"\r", "\x1b[0m"},
		{"\r", "\r\nPassword: "},
		{"\r", "\r\nLinux version 6.18\r\ntest@fixture# "},
		{"echo partial", "\r\ntest@fixture# "},
	} {
		if pass.input != "" {
			submitForDesktop(t, f, "panel", pass.input)
		}
		screen += pass.output
		f.v.feed(t, pass.output)
		awaitBytes(t, f.a, screen)
		got := f.call(t, "desktop/quick-open", m, 409)
		if got["code"] != "desktop-serial-not-ready" || pass.input == "" && !strings.Contains(text(got, "error"), "回车") {
			t.Fatal("expected actionable help without a confirmed Enter", got["error"])
		}
		f.expect(t, "")
	}
}

func TestDesktopAutoManualSubmission(t *testing.T) {
	for _, entry := range []struct{ input, want string }{
		{"\r", "\r"}, {"\n", "\n"}, {"pwd\r", "\r"}, {"pwd", ""},
		{"\r\n", ""}, {"two\nlines\n", ""}, {"\x03", ""},
	} {
		var d serialDisplay
		var off int64
		feed := func(part string) {
			off += int64(len(part))
			d.observe([]byte(part), off, 4096)
		}
		feed("user@fixture:~$ ")
		d.inputPending = true
		d.submission.begin(entry.input, true)
		feed("\x1b[0m")
		feed("\r\nuser@fi")
		if d.submission.atPrompt || d.submission.ending != "" {
			t.Fatal("incomplete response accepted")
		}
		feed("xture:~$ ")
		if d.submission.ending != entry.want || d.submission.atPrompt != (entry.want != "" || entry.input == "\x03") {
			t.Fatalf("incorrect prompt confirmation after %q", entry.input)
		}
		feed("\r\nU-Boo")
		feed("t 2026.01\r\nuser@fixture:~$ ")
		if d.submission != (serialSubmission{}) {
			t.Fatal("evidence survived a reboot")
		}
		d.submission.begin("\r", false)
		feed("\r\nuser@fixture:~$ ")
		if d.submission != (serialSubmission{}) {
			t.Fatal("learned a line ending from a different grant")
		}
	}
}

type desktopSSHFixtureChannel struct {
	restricted bool
	lxqt       bool
	closed     atomic.Int32
	calls      atomic.Int32
}

func (*desktopSSHFixtureChannel) Engine() string { return "native-ssh-exec" }
func (c *desktopSSHFixtureChannel) Close() error { c.closed.Add(1); return nil }
func (c *desktopSSHFixtureChannel) Run(ctx context.Context, cmd string, in io.Reader, out, stderr io.Writer) (int, error) {
	if c.lxqt && cmd != "sh -s" {
		c.calls.Add(1)
		if !strings.Contains(cmd, "BOARD-1") || !strings.Contains(cmd, sampleBoot) || !strings.Contains(cmd, "serve_lxqt()") {
			return -1, errors.New("missing stream guard")
		}
		serveDesktopRFB(in, out, nil)
		return 0, nil
	}
	content, err := io.ReadAll(in)
	script := string(content)
	c.calls.Add(1)
	if err != nil || cmd != "sh -s" || !strings.Contains(script, "BOARD-1") || !strings.Contains(script, sampleBoot) || strings.Contains(script, "python3 -I - --usb-rdp") {
		return -1, errors.New("missing boot guard")
	}
	if c.restricted {
		return 0, json.NewEncoder(out).Encode(object{"desktop_access_limited": "gnome-grdctl", "uid": "2000", "system": "debian", "transport": "ssh"})
	}
	if c.lxqt {
		return 0, json.NewEncoder(out).Encode(object{"stage": "lxqt-desktop"})
	}
	if strings.Contains(script, "python3 -I - --stage-only") {
		_, err = io.WriteString(out, `{"stage":"login"}`)
		return 0, err
	}
	return 0, json.NewEncoder(out).Encode(object{"stage": "initial", "username": "rdp", "password": "fixture-private", "pin": strings.Repeat("a", 64), "port": 3390})
}

func TestDesktopAutoSerial(t *testing.T) {
	for _, mode := range []string{"ok", "lxqt", "restricted", "changed-boot", "ssh-restricted", "second-ip", "login-rejected", "no-adb-client", "no-adb-executable", "no-address", "wrong-board", "no-login", "host-key-rejected", "lost-channel", "lxqt-ssh-lost", "stage-ssh-refused", "stage-cancel", "new-tab"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "lxqt" && os.Getenv("DECKLAB_TEST_DESKTOP_WORKER") == "" {
				t.Skip("set DECKLAB_TEST_DESKTOP_WORKER to a locally built desktop-worker")
			}
			f, adb, base := desktopRecoveryFixture(t, "login", "rdp", 3389, false)
			f.client.Timeout = 20 * time.Second
			adbClient := f.s.config.ADB
			adbReads := int32(0)
			if mode == "restricted" || mode == "changed-boot" {
				adb.stage = "restricted"
				adbReads = 1
				adbClient.Identify = func(context.Context, string) (stationadb.Device, error) {
					return stationadb.Device{Serial: "BOARD-1", BootID: sampleBoot, UID: "2000"}, nil
				}
			} else {
				adbClient.Listing = func(context.Context) (string, error) { return "", nil }
			}
			if mode == "no-adb-executable" {
				t.Setenv("PATH", t.TempDir())
				f.s.desktops.adbPath = func() string { return "" }
			}
			if mode == "no-adb-client" {
				f.s.config.ADB = nil
			}
			if mode == "no-adb-client" || mode == "no-adb-executable" {
				setup := child(f.call(t, "desktop/sessions?serial="+f.a.serial(), nil, 200), "setup")
				if setup["auto_detect"] != true || setup["usb_recovery"] != false {
					t.Fatal("serial identification must remain available without USB")
				}
				usb := maps.Clone(base)
				usb["auto_usb"] = true
				f.call(t, "desktop/quick-open", usb, 409)
				f.expect(t, "")
			}
			host := testHostKey()
			if mode != "no-login" {
				key := newBoardKey(f.a.serial(), "operator")
				key.Pins = host
				f.seedFlashKey(t, key)
			}
			wireSSH := &desktopSSHFixtureChannel{lxqt: mode == "lxqt" || mode == "lxqt-ssh-lost", restricted: mode == "ssh-restricted"}
			var attempts atomic.Int32
			f.s.config.OpenSSH = func(ctx context.Context, o stationadb.SSHOptions, keys string) (stationadb.Channel, error) {
				n := attempts.Add(1)
				if n == 2 && mode == "lxqt-ssh-lost" {
					return nil, stationadb.ErrSSHConnect
				}
				if n == 2 && mode == "stage-ssh-refused" {
					return nil, stationadb.ErrSSHLogin
				}
				address := "192.0.2.42"
				if mode == "second-ip" {
					if n == 1 && o.Address == address {
						return nil, stationadb.ErrSSHConnect
					}
					address = "192.0.2.41"
				}
				if mode == "login-rejected" {
					return nil, stationadb.ErrSSHLogin
				}
				if o.Signer == nil || o.User != "operator" || o.Password != "" || o.HostKeys != host || keys != host || o.Address != address || o.Port != 22 {
					t.Error("did not use live SSH proof")
					return nil, stationadb.ErrSSHHost
				}
				if mode == "host-key-rejected" {
					return nil, stationadb.ErrSSHHost
				}
				if mode == "lost-channel" {
					return nil, stationadb.ErrDispatch
				}
				return wireSSH, nil
			}
			script := `#!/bin/sh
IFS= read -r req || exit 1
case "$req" in
 *'"certificate_sha256":'*'fixture-private@192.0.2.42:3390'*) ;;
 *) exit 2 ;;
esac
printf '%s\n' '{"type":"reply","id":1,"ok":true,"capabilities":{}}'
while IFS= read -r line; do :; done
`
			if mode == "second-ip" {
				script = strings.ReplaceAll(script, "192.0.2.42", "192.0.2.41")
			}
			worker := filepath.Join(t.TempDir(), "worker")
			if err := os.WriteFile(worker, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			if mode == "lxqt" {
				worker = os.Getenv("DECKLAB_TEST_DESKTOP_WORKER")
			}
			f.s.config.DesktopWorkerResolver = func() string { return worker }
			prompt := "root@fixture:~# "
			if mode == "new-tab" {
				submitForDesktop(t, f, "prior-tab", "\r")
				f.v.feed(t, "\r\n"+prompt)
				awaitBytes(t, f.a, "\r\n"+prompt)
				submitForDesktop(t, f, "prior-tab", "some text")
				// An unrelated prompt-like message must not clear the other
				// writer's unfinished input. A confirmed cancel may do so.
				f.v.feed(t, "\r\n"+prompt)
				awaitBytes(t, f.a, strings.Repeat("\r\n"+prompt, 2))
				if got := f.call(t, "desktop/quick-open", autoDesktopRequest(t, f, base), 409); got["error"] != errDesktopSerialPending.Error() {
					t.Fatal("failed to protect prior input", got["code"])
				}
				f.expect(t, "")
				submitForDesktop(t, f, "panel", "\x03")
				f.v.feed(t, "^C\r\n"+prompt)
				awaitBytes(t, f.a, strings.Repeat("\r\n"+prompt, 2)+"^C\r\n"+prompt)
			} else {
				f.a.write.Lock()
				f.a.newline = "\r"
				f.a.write.Unlock()
				f.v.feed(t, prompt)
				awaitBytes(t, f.a, prompt)
			}
			m := autoDesktopRequest(t, f, base)
			f.expect(t, "")
			type outcome struct {
				result object
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				_, data, err := f.s.desktop(request{ctx: t.Context(), owner: true, actor: "web", client: "panel", path: "desktop/quick-open", data: m})
				done <- outcome{data, err}
			}()
			wire := f.readWireTimeout(t, "", "unset __decklab_transfer __decklab_transfer_nl\r", 10*time.Second)
			nonce := regexp.MustCompile(`[0-9a-f]{24}__`).FindString(wire)
			if nonce == "" || !strings.Contains(wire, "SD_DESKTOP_") || !strings.Contains(wire, "ssh_host_") || strings.Contains(wire, "grdctl") || strings.Contains(wire, "fixture-private") {
				t.Fatal("expected only the fixed public identity command on the serial port")
			}
			facts := "serial=BOARD-1\nboot_id=" + sampleBoot + "\n" + host + "IP=docker0 192.0.2.6/24\n"
			if mode == "changed-boot" {
				facts = strings.ReplaceAll(facts, sampleBoot, "11234567-0123-4567-8901-0123456789ab")
			}
			if mode != "no-address" {
				facts += "IP=end0 192.0.2.42/24\nIP=end1 192.0.2.41/24\n"
			}
			if mode == "wrong-board" {
				facts = strings.ReplaceAll(facts, "BOARD-1", "BOARD-2")
			}
			reply := "SD_DESKTOP_" + strings.ReplaceAll(strings.TrimSpace(facts), "\n", "\r\nSD_DESKTOP_")
			f.v.feed(t, "\r\n__SD_B_"+nonce+"\r\n"+reply+"\r\n__SD_E_"+nonce+"\r\nroot@fixture:~# ")
			out := <-done
			if mode == "lxqt-ssh-lost" {
				recorder := httptest.NewRecorder()
				respond(recorder, 200, out.result, out.err)
				var reply object
				if recorder.Code != 409 || json.NewDecoder(recorder.Body).Decode(&reply) != nil ||
					reply["code"] != "desktop-ssh-unavailable" || reply["error"] != stationadb.ErrSSHConnect.Error() ||
					wireSSH.closed.Load() != 1 || attempts.Load() != 2 || f.s.desktops.get(f.a.serial()) != nil {
					t.Fatal("wrong SSH reconnect failure", recorder.Code, out.err)
				}
				f.expect(t, "")
				return
			}
			if mode == "ssh-restricted" {
				if out.err == nil || !strings.Contains(out.err.Error(), "当前账号无权") || out.result["code"] != "desktop-ssh-unavailable" ||
					wireSSH.calls.Load() != 1 || wireSSH.closed.Load() != 1 || attempts.Load() != 1 || f.s.desktops.get(f.a.serial()) != nil {
					t.Fatal("SSH permission must be terminal and visible", out.err)
				}
				f.expect(t, "")
				return
			}
			raw, _ := json.Marshal(out.result)
			if strings.Contains(string(raw), "fixture-private") || strings.Contains(string(raw), "ssh-ed25519") || adb.count.Load() != adbReads {
				t.Fatal("private data exposed or ADB command used")
			}
			if expected := map[string]string{"changed-boot": "desktop-identity-changed", "no-address": "desktop-network-required", "wrong-board": "desktop-identity-changed", "no-login": "desktop-ssh-required", "host-key-rejected": "desktop-ssh-unavailable", "lost-channel": "desktop-ssh-unavailable", "login-rejected": "desktop-ssh-unavailable"}[mode]; expected != "" {
				if out.err == nil || out.result["code"] != expected || wireSSH.calls.Load() != 0 || attempts.Load() > 1 || mode == "changed-boot" && attempts.Load() != 0 || f.s.desktops.get(f.a.serial()) != nil {
					t.Fatal(expected, out.err, out.result["code"])
				}
				f.expect(t, "")
				return
			}
			session := child(out.result, "session")
			stage, opens := "initial", int32(1)
			if mode == "lxqt" {
				stage, opens = "lxqt-desktop", 2
			} else if mode == "second-ip" {
				opens = 2
			}
			if out.err != nil || session["transport"] != "network" || session["auto_detect"] != true || session["identified_via"] != "serial-ssh" || session["login_stage"] != stage {
				t.Fatal("serial fallback", out.err, session)
			}
			got := child(f.call(t, "desktop/quick-open", m, 200), "session")
			if got["id"] != session["id"] || attempts.Load() != opens || wireSSH.closed.Load() != 1 {
				t.Fatal("repeated probe or leaked SSH")
			}
			req := maps.Clone(base)
			req["sid"] = session["id"]
			// Only WayVNC keeps the SSH transport after discovery. Network
			// RDP uses SSH again only when checking the next login stage.
			f.checkLinkGuard(t, mode == "lxqt", "ssh")
			if mode == "lxqt" {
				frame := child(f.call(t, "desktop/frame?serial="+f.a.serial()+"&sid="+text(session, "id")+"&client_id=panel", nil, 200), "frame")
				if session["provider"] != "vnc" || frame["width"] != float64(4) || frame["height"] != float64(3) || wireSSH.calls.Load() != 2 {
					t.Fatal("invalid SSH stream")
				}
			} else if mode == "stage-cancel" {
				checkSlowStage(t, f, req, true)
				if attempts.Load() != 1 || wireSSH.closed.Load() != 1 {
					t.Fatal("repeated SSH connection or leaked channel")
				}
				f.expect(t, "")
				return
			} else if mode == "stage-ssh-refused" {
				failure := f.call(t, "desktop/login-stage", req, 409)
				if failure["code"] != "desktop-ssh-unavailable" || failure["error"] != stationadb.ErrSSHLogin.Error() || attempts.Load() != 2 || wireSSH.closed.Load() != 1 {
					t.Fatal("unexpected stage response or repeated login")
				}
				f.call(t, "desktop/close", req, 200)
				f.expect(t, "")
				return
			} else if f.call(t, "desktop/login-stage", req, 200)["login_stage"] != "login" || wireSSH.closed.Load() != 2 {
				t.Fatal("stage check failed")
			}
			f.call(t, "desktop/close", req, 200)
			if wireSSH.closed.Load() != 2 {
				t.Fatal("SSH channel still open")
			}
			f.checkLinkGuard(t, false, "ssh")
			f.expect(t, "")
		})
	}
}

func TestDesktopAutomaticRefusesOtherBoardOnRememberedPort(t *testing.T) {
	f, ch, base := desktopUSBFixture(t, "login")
	m := autoDesktopRequest(t, f, base)
	f.a.verifiedADB.Store(&stationadb.Device{Serial: "BOARD-1", Port: "2-3", BootID: sampleBoot})
	f.s.config.ADB.Identify = func(context.Context, string) (stationadb.Device, error) {
		return stationadb.Device{Serial: "BOARD-2", BootID: sampleBoot}, nil
	}
	f.v.feed(t, "root@fixture:~# ")
	awaitBytes(t, f.a, "root@fixture:~# ")
	result := f.call(t, "desktop/quick-open", m, 409)
	if result["code"] != "desktop-error" || ch.count.Load() != 0 || ch.workers.Load() != 0 {
		t.Fatal("conflicting port allowed desktop discovery", result["code"])
	}
	f.expect(t, "")
}

func TestDesktopQuickOpenRejectsOnlyTheEntryActuallyUsed(t *testing.T) {
	for _, test := range []struct {
		mode  string
		saved bool
	}{{"saved-quick", true}, {"saved-manual", true}, {"automatic", false}, {"temporary-usb", false}} {
		t.Run(test.mode, func(t *testing.T) {
			f, _, base := desktopRecoveryFixture(t, "login", "rdp", 3390, false)
			worker := filepath.Join(t.TempDir(), "worker")
			if err := os.WriteFile(worker, []byte(`#!/bin/sh
IFS= read -r request || exit 1
printf '%s\n' '{"type":"reply","id":1,"ok":false,"error_details":{"provider":"rdp","stage":"connect","code":"desktop-authentication-failed"}}'
`), 0700); err != nil {
				t.Fatal(err)
			}
			f.s.config.DesktopWorkerResolver = func() string { return worker }
			endpoint := "desktop/quick-open"
			switch test.mode {
			case "saved-manual":
				endpoint = "desktop/open"
			case "saved-quick":
				f.s.config.ADB.Listing = func(context.Context) (string, error) { return "", nil }
			case "automatic":
				base = autoDesktopRequest(t, f, base)
			case "temporary-usb":
				base["auto_usb"] = true
			}
			got := f.call(t, endpoint, base, 502)
			if got["code"] != "desktop-authentication-failed" || got["saved_entry"] != test.saved || test.mode == "saved-quick" && got["login_stage"] != "usb-unavailable" {
				t.Fatalf("wrong credential source code=%v saved_entry=%v stage=%v", got["code"], got["saved_entry"], got["login_stage"])
			}
			f.expect(t, "")
		})
	}
}

func TestDesktopAutoUSBSlowStage(t *testing.T) {
	f, channel, base := desktopUSBFixture(t, "initial")
	session := child(f.call(t, "desktop/quick-open", autoDesktopRequest(t, f, base), 200), "session")
	base["sid"] = session["id"]
	checkSlowStage(t, f, base, false)
	if channel.count.Load() != 1 || channel.closed.Load() != 1 {
		t.Fatal("repeated USB connection or leaked channel")
	}
}

// The first-run monitor must never block the active desktop behind a
// stalled board, nor report a login screen for a closed desktop.
func checkSlowStage(t *testing.T, f *apiFixture, data object, viaSSH bool) {
	t.Helper()
	entered := make(chan struct{}, 2)
	block := func(ctx context.Context) (stationadb.Channel, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if viaSSH {
		open := f.s.config.OpenSSH
		f.s.config.OpenSSH = func(ctx context.Context, o stationadb.SSHOptions, keys string) (stationadb.Channel, error) {
			_, err := block(ctx)
			return nil, err
		}
		defer func() { f.s.config.OpenSSH = open }()
	} else {
		prepare := f.s.config.ADB.Prepare
		f.s.config.ADB.Prepare = func(ctx context.Context, _ stationadb.Device) (stationadb.Channel, error) {
			return block(ctx)
		}
		defer func() { f.s.config.ADB.Prepare = prepare }()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		_, result, err := f.s.desktop(request{ctx: ctx, owner: true, actor: "web", client: "panel", path: "desktop/login-stage", data: data})
		done <- err != nil && result["login_stage"] == nil
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("stage query did not start")
	}
	d := f.s.desktops.get(f.a.serial())
	if !d.mu.TryLock() {
		cancel()
		<-done
		d.close()
		t.Fatal("stage query locked the active desktop")
	}
	d.mu.Unlock()
	f.call(t, "desktop/login-stage", data, 409)
	f.call(t, "desktop/close", data, 200)
	select {
	case rejected := <-done:
		if !rejected || len(entered) != 0 || ctx.Err() != nil {
			t.Fatal("late or duplicated stage query")
		}
	case <-time.After(time.Second):
		cancel()
		<-done
		t.Fatal("close did not cancel stage query")
	}
}

func TestDesktopAutoVerifiedGeometry(t *testing.T) {
	for _, tc := range []struct {
		name, reply, ending string
		owner               bool
	}{
		{"fresh", "\r\n\x1b[8;33;121t", "\r", true},
		{"no-marker", "\r\n", "", true},
		{"old-marker", "\r\n\x1b[8;24;80t", "", true},
		{"reboot", "\r\n\x1b[8;33;121t\r\nU-Boot 2026.01\r\n", "", true},
		{"observer", "\r\n\x1b[8;33;121t", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := apiStation(t, false)
			prompt := "test@fixture:~$ "
			f.v.feed(t, prompt)
			awaitBytes(t, f.a, prompt)
			result := make(chan error, 1)
			go func() {
				v := view{f.a, f.a.board}
				r := request{ctx: t.Context(), owner: tc.owner, actor: "web", client: "panel", path: "session-resize", data: object{
					"observed_off": json.Number(strconv.Itoa(len(prompt))), "cols": json.Number("121"), "rows": json.Number("33"), "automatic": true,
				}}
				_, err := f.s.control(r, v)
				result <- err
			}()
			if !strings.Contains(f.readWire(t, "", "\r"), "rows 33 cols 121") {
				t.Fatal("wrong setup command")
			}
			f.v.feed(t, tc.reply+prompt)
			if err := <-result; err != nil {
				t.Fatal(err)
			}
			f.a.dispatch.Lock()
			got := f.a.display.submission
			f.a.dispatch.Unlock()
			if got.ending != tc.ending || f.a.newline != "" || got.atPrompt {
				t.Fatal("unexpected desktop or background line ending after terminal setup")
			}
			f.expect(t, "")
		})
	}
}
