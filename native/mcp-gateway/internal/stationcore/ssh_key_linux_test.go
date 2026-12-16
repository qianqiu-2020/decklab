//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationtask"
	"golang.org/x/crypto/ssh"
)

func (f *apiFixture) keyRequest(action, fingerprint string) object {
	return object{"kind": "ssh-enable", "actor": "web", "serial": f.a.serial(), "connection_id": f.a.id,
		"request_id": randomID(), "ssh_key_action": action, "ssh_user": "lab", "ssh_key_fingerprint": fingerprint}
}

func (f *apiFixture) runKeyJob(t *testing.T, args object) object {
	t.Helper()
	task := child(f.call(t, "task-start", args, 202), "task")
	id := text(task, "id")
	row := f.waitJob(t, id)
	recovered := child(f.call(t, "task?request_id="+text(args, "request_id")+"&connection_id="+f.a.id, nil, 200), "task")
	for _, got := range []object{task, row, recovered} {
		targets, _ := got["targets"].([]any)
		if got["id"] != id || got["kind"] != "ssh-enable" || got["request_id"] != args["request_id"] ||
			len(targets) != 1 || targets[0].(object)["connection_id"] != f.a.id || targets[0].(object)["serial"] != f.a.serial() {
			t.Fatal("task not bound to original request and connection", got["kind"], got["request_id"], got["targets"])
		}
	}
	if child(f.call(t, "task-start", args, 202), "task")["id"] != id {
		t.Fatal("request was replayed as a new operation")
	}
	return row
}

func TestBoardKeyLifecycle(t *testing.T) {
	f := apiStation(t, false)
	f.ip()
	f.interactive()
	password := randomID()
	if _, err := f.s.registry.Terminal(t.Context(), stationtask.TerminalRequest{
		Action: "save-login", Serial: f.a.serial(), ConnectionID: f.a.id, User: "previous", Password: password, Revision: new(int64),
	}); err != nil {
		t.Fatal(err)
	}
	host := string(ssh.MarshalAuthorizedKey(newBoardKey("host", "lab").signer().PublicKey()))
	var writes, attempts atomic.Int32
	var public atomic.Value
	f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) {
		return remoteSample{func(script string, out io.Writer) error {
			if script == stationadb.HostKeyProbe {
				_, err := io.WriteString(out, "serial=BOARD-1\nboot_id="+sampleBoot+"\n"+host)
				return err
			}
			marker := regexp.MustCompile(`DECKLAB-KEY-[0-9a-f]{24}`).FindString(script)
			key := regexp.MustCompile(`ssh-ed25519 [A-Za-z0-9+/=]+`).FindString(script)
			if key == "" || marker == "" || !strings.Contains(script, "BOARD-1") || !strings.Contains(script, sampleBoot) ||
				strings.Contains(script, password) || strings.Contains(script, "sshd_config") || strings.Contains(script, "PRIVATE KEY") {
				return errors.New("unsafe or unguarded key edit")
			}
			if old := public.Load(); old != nil && old != key {
				return errors.New("different key")
			}
			public.Store(key)
			writes.Add(1)
			_, err := fmt.Fprintln(out, marker+":0")
			return err
		}, "native-adb-shell-v2"}, nil
	}
	accepts := func(o stationadb.SSHOptions) bool {
		return o.User == "lab" && o.LoginSource == "key" && o.Password == "" && o.HostKeys == host &&
			o.Signer != nil && strings.TrimSpace(string(ssh.MarshalAuthorizedKey(o.Signer.PublicKey()))) == public.Load()
	}
	f.s.config.OpenSSH = func(ctx context.Context, o stationadb.SSHOptions, live string) (stationadb.Channel, error) {
		if !accepts(o) || !strings.Contains(live, host) {
			return nil, errors.New("wrong key login")
		}
		if attempts.Add(1) == 1 {
			return nil, stationadb.ErrSSHLogin
		}
		return remoteSample{func(script string, out io.Writer) error {
			if strings.Contains(script, "id -un") {
				_, err := io.WriteString(out, sampleBoot+"\nlab\n")
				return err
			}
			marker := regexp.MustCompile(`DECKLAB-SSH-[0-9a-f]{24}`).FindString(script)
			if marker == "" {
				return errors.New("missing command guard")
			}
			_, err := fmt.Fprintf(out, "ok\x1e%s:0\n", marker)
			return err
		}, "native-ssh-exec"}, nil
	}
	metadata := func() object {
		data := f.call(t, "devices", nil, 200)["devices"].([]any)
		return child(data[0].(object), "ssh_settings")
	}
	if settings := metadata(); settings["key_management"] != true || settings["user"] != "previous" {
		t.Fatal("owner cannot manage keys", settings)
	}
	args := f.keyRequest("install", "")
	row := f.runKeyJob(t, args)
	receipt := child(child(row, "result"), "ssh_enable_receipt")
	key, err := f.s.readBoardKey(f.a.serial())
	if err != nil || key == nil || key.Pins != "" || row["state"] != "failed" || row["outcome"] != "observed" ||
		row["error"] != stationtask.SSHKeyVerifyFailed || receipt["key_status"] != "verification-failed" ||
		receipt["channel"] != "adb" || receipt["key_fingerprint"] != key.fingerprint() || attempts.Load() != 1 {
		t.Fatal("unverified key", row["state"], row["error"], receipt, err)
	}
	settings := metadata()
	if settings["key_status"] != "pending" || settings["user"] != "previous" || settings["key_user"] != "lab" {
		t.Fatal(settings)
	}
	view := view{f.a, f.a.board}
	opts, err := f.s.boardLogin(t.Context(), view, nil)
	if err != nil || opts.LoginSource != "saved" || opts.Signer != nil || opts.Password != password {
		t.Fatal("pending key took precedence", err)
	}
	args = f.keyRequest("install", key.fingerprint())
	row = f.runKeyJob(t, args)
	receipt = child(child(row, "result"), "ssh_enable_receipt")
	if row["state"] != "completed" || receipt["key_status"] != "verified" || attempts.Load() != 2 || writes.Load() != 2 {
		t.Fatal("re-enrollment", row["state"], row["error"], receipt)
	}
	settings = metadata()
	if settings["key_status"] != "ready" || settings["key_fingerprint"] != key.fingerprint() || settings["user"] != "lab" ||
		settings["saved"] != true || settings["needs_credentials"] == true {
		t.Fatal("wrong verified login", settings)
	}
	raw, _ := json.Marshal([]object{settings, row})
	for _, s := range []string{base64.StdEncoding.EncodeToString(key.Seed), public.Load().(string), strings.TrimSpace(host), password} {
		if bytes.Contains(raw, []byte(s)) {
			t.Fatal("key or password in receipt")
		}
	}
	path, _ := f.s.boardKeyPath(f.a.serial(), false)
	if stat, err := os.Stat(path); err != nil || stat.Mode().Perm() != 0600 {
		t.Fatal("private key permissions", err)
	}
	stale := f.runKeyJob(t, f.keyRequest("remove", newBoardKey("other", "lab").fingerprint()))
	if stale["state"] != "failed" || stale["error"] != stationtask.SSHKeyChanged || writes.Load() != 2 {
		t.Fatal("stale request", stale["error"])
	}
	term := f.s.config.SSHTerminal
	var terminalAttempts atomic.Int32
	f.s.config.SSHTerminal = func(ctx context.Context, o stationadb.SSHOptions, rows, cols int, check func() error) (stationadb.Terminal, error) {
		if !accepts(o) {
			return nil, errors.New("terminal did not use managed identity")
		}
		if terminalAttempts.Add(1) == 1 {
			return nil, stationadb.ErrSSHHost
		}
		return term(ctx, o, rows, cols, check)
	}
	denied := f.waitJob(t, text(child(f.call(t, "task-start", f.openArgs("ssh"), 202), "task"), "id"))
	if denied["state"] != "failed" || child(denied, "result")["code"] != "ssh-key-failed" ||
		denied["error"] != stationtask.SSHKeyLoginDenied || terminalAttempts.Load() != 1 {
		t.Fatal("host change was accepted or the login was retried", denied["state"], denied["error"])
	}
	f.openShell(t, f.openArgs("ssh"))
	proof := f.serialArgs(t)
	proof["kind"] = "ssh-command"
	proof["ssh_login"] = object{"user": "job", "password": randomID()}
	command := f.waitJob(t, text(child(f.call(t, "task-start", proof, 202), "task"), "id"))
	if command["state"] != "completed" || child(child(command, "result"), "ssh_receipt")["login_source"] != "key" ||
		attempts.Load() != 3 {
		t.Fatal("job did not use key", command["state"], command["error"])
	}
	remove := f.keyRequest("remove", key.fingerprint())
	remove["client_id"], remove["execution_lease"] = "first", proof["execution_lease"]
	row = f.runKeyJob(t, remove)
	if row["state"] != "completed" || child(child(row, "result"), "ssh_enable_receipt")["key_status"] != "removed" ||
		writes.Load() != 3 || attempts.Load() != 3 {
		t.Fatal("remove", row["state"], row["error"])
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("key persisted after removal")
	}
	opts, err = f.s.boardLogin(t.Context(), view, nil)
	if err != nil || opts.LoginSource != "saved" || opts.Password != password || opts.User != "previous" {
		t.Fatal("password changed on key login", err)
	}
}

func TestBoardKeyAdmission(t *testing.T) {
	f := apiStation(t, false)
	f.ip()
	m := &simulatedCommand{}
	f.s.config.ADB = m.client()
	for _, field := range []string{"ssh_password", "private_key", "command", "ssh_login", "ssh_user", "ssh_key_action", "ssh_key_fingerprint"} {
		args := f.keyRequest("install", "")
		args[field] = "invalid input"
		f.call(t, "task-start", args, 400)
	}
	args := f.keyRequest("install", "")
	delete(args, "request_id")
	f.call(t, "task-start", args, 400)
	args = f.keyRequest("install", "")
	args["actor"] = "agent"
	f.call(t, "task-start", args, 403)
	f.call(t, "task-start", f.keyRequest("remove", ""), 400)
	f.serialArgs(t)
	f.call(t, "task-start", f.keyRequest("install", ""), 423)
	if m.probes.Load() != 0 {
		t.Fatal("probed before ownership was established")
	}
	f.expect(t, "")
}

func TestBoardKeyStorage(t *testing.T) {
	f := apiStation(t, false)
	f.ip()
	serial := f.a.serial()
	key := newBoardKey(serial, "lab")
	key.Pins = string(ssh.MarshalAuthorizedKey(newBoardKey("host", "lab").signer().PublicKey()))
	path, err := f.s.boardKeyPath(serial, true)
	if err != nil {
		t.Fatal(err)
	}
	save := func(k *boardKey) {
		t.Helper()
		raw, err := json.Marshal(k)
		if err != nil || os.WriteFile(path, raw, 0600) != nil {
			t.Fatal("failed to prepare key record")
		}
	}
	check := func(want string) {
		t.Helper()
		device := f.call(t, "devices", nil, 200)["devices"].([]any)[0].(object)
		info := child(device, "ssh_settings")
		if info["key_status"] != want {
			t.Fatal("unexpected key status", info["key_status"])
		}
		opt, err := f.s.boardLogin(t.Context(), view{f.a, f.a.board}, &credentials{"other", randomID(), true})
		if want == "ready" {
			if err != nil || opt.LoginSource != "key" || opt.Password != "" || opt.Signer == nil || opt.HostKeys != key.Pins {
				t.Fatal("saved key was not loaded")
			}
		} else if err == nil || opt.Signer != nil || opt.Password != "" || info["key_user"] != nil || info["key_fingerprint"] != nil {
			t.Fatal("bad key must stop automatic SSH selection")
		}
	}
	save(key)
	check("ready")
	save(newBoardKey("other-board", "lab"))
	check("error")
	bad := *key
	bad.Seed = nil
	save(&bad)
	check("error")
	bad = *key
	bad.Pins = "unexpected"
	save(&bad)
	check("error")
	save(key)
	for _, p := range []string{path, filepath.Dir(path)} {
		fi, err := os.Stat(p)
		if err != nil || os.Chmod(p, fi.Mode().Perm()|0040) != nil {
			t.Fatal("could not change permissions")
		}
		check("error")
		if err := os.Chmod(p, fi.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
		check("ready")
		if err := os.Rename(p, p+".save"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p+".save", p); err != nil {
			t.Fatal(err)
		}
		check("error")
		if os.Remove(p) != nil || os.Rename(p+".save", p) != nil {
			t.Fatal("could not restore fixture")
		}
		check("ready")
	}
}

func TestBoardKeyInterrupted(t *testing.T) {
	for _, mode := range []string{"reboot", "lost", "unknown-user", "unsafe-directory", "different-boot"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			f.ip()
			adb := (&simulatedCommand{mode: mode}).client()
			host := string(ssh.MarshalAuthorizedKey(newBoardKey("host", "lab").signer().PublicKey()))
			var writes atomic.Int32
			adb.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) {
				return remoteSample{func(script string, w io.Writer) error {
					if script == stationadb.HostKeyProbe {
						_, err := io.WriteString(w, "serial=BOARD-1\nboot_id="+sampleBoot+"\n"+host)
						return err
					}
					writes.Add(1)
					if mode == "lost" {
						return io.ErrUnexpectedEOF
					}
					code := 0
					if mode == "unknown-user" {
						code = 11
					} else if mode == "unsafe-directory" {
						code = 15
					}
					marker := regexp.MustCompile(`DECKLAB-KEY-[0-9a-f]{24}`).FindString(script)
					_, err := fmt.Fprintf(w, "%s:%d\n", marker, code)
					return err
				}, "native-adb-shell-v2"}, nil
			}
			f.s.config.ADB = adb
			f.s.config.OpenSSH = func(context.Context, stationadb.SSHOptions, string) (stationadb.Channel, error) {
				return remoteSample{func(_ string, w io.Writer) error { _, err := io.WriteString(w, "different\nlab\n"); return err }, "native-ssh-exec"}, nil
			}
			row := f.runKeyJob(t, f.keyRequest("install", ""))
			key, err := f.s.readBoardKey(f.a.serial())
			if row["state"] != "failed" || err != nil {
				t.Fatal("unexpected outcome", row["state"], err)
			}
			switch mode {
			case "lost":
				if writes.Load() != 1 || row["outcome"] != "unknown" || key == nil || key.Pins != "" || child(row, "result")["cleanup_confirmed"] != false {
					t.Fatal("lost response was replayed or not retained", row["outcome"], row["error"])
				}
				f.call(t, "task-start", f.keyRequest("install", key.fingerprint()), 423)
				f.call(t, "task-recovery", object{"id": row["id"], "expected_updated": row["updated"], "process_stopped_confirmed": true, "reason": "fixture transport closed"}, 200)
				if got := child(f.call(t, "task?id="+text(row, "id"), nil, 200), "task"); got["state"] != "failed" || got["outcome"] != "unknown" || writes.Load() != 1 {
					t.Fatal("recovery changed or replayed the original result", got["state"], got["outcome"])
				}
			case "reboot":
				if writes.Load() != 0 || key != nil || row["outcome"] != "not-issued" {
					t.Fatal("wrote after reboot")
				}
			case "unknown-user":
				if key != nil || row["error"] != stationtask.SSHKeyNoUser {
					t.Fatal("cannot correct username", row["error"])
				}
			case "unsafe-directory":
				if key != nil || row["error"] != stationtask.SSHKeyWriteFailed {
					t.Fatal("refused directory left an unremovable key", row["error"])
				}
			case "different-boot":
				if key == nil || key.Pins != "" || row["error"] != stationtask.SSHKeyVerifyFailed {
					t.Fatal("accepted changed target", row["error"])
				}
			}
		})
	}
}

func TestBoardKeySerialSetup(t *testing.T) {
	f := apiStation(t, false)
	f.ip()
	adb := (&simulatedCommand{}).client()
	adb.Listing = func(context.Context) (string, error) { return "", nil }
	f.s.config.ADB = adb
	host := string(ssh.MarshalAuthorizedKey(newBoardKey("host", "lab").signer().PublicKey()))
	f.s.config.OpenSSH = func(_ context.Context, cfg stationadb.SSHOptions, live string) (stationadb.Channel, error) {
		if cfg.Signer == nil || live != host || cfg.HostKeys != host {
			return nil, errors.New("unverified host")
		}
		return remoteSample{func(_ string, w io.Writer) error { _, err := io.WriteString(w, sampleBoot+"\nlab\n"); return err }, "native-ssh-exec"}, nil
	}
	id := text(child(f.call(t, "task-start", f.keyRequest("install", ""), 202), "task"), "id")
	f.readWire(t, id, "\r")
	f.v.feed(t, "root@fixture:~# ")
	probe := f.readWire(t, id, "}\r")
	nonce := regexp.MustCompile(`[0-9a-f]{24}__`).FindString(probe)
	if nonce == "" || !strings.Contains(probe, "ssh_host_") {
		t.Fatal("no key proof")
	}
	f.v.feed(t, "\r\n__SD_B_"+nonce+"\r\nserial=BOARD-1\r\nboot_id="+sampleBoot+"\r\n"+strings.TrimSpace(host)+"\r\n__SD_E_"+nonce+"\r\n# ")
	// The public-key script is longer than the identification probe. Allow
	// the same paced UART staging budget as the real console.
	script := f.stagedProbeTimeout(t, id, false, 30*time.Second)
	marker := regexp.MustCompile(`DECKLAB-KEY-[0-9a-f]{24}`).FindString(script)
	nonce = regexp.MustCompile(`[0-9a-f]{24}__`).FindString(script)
	if marker == "" || nonce == "" || !strings.Contains(script, sampleBoot) {
		t.Fatal("no guarded command")
	}
	f.v.feed(t, "\r\n__SD_B_"+nonce+"\r\n"+marker+":0\r\n__SD_E_"+nonce+"\r\n# ")
	row := f.waitJob(t, id)
	receipt := child(child(row, "result"), "ssh_enable_receipt")
	if row["state"] != "completed" || receipt["channel"] != "uart" || receipt["key_status"] != "verified" {
		t.Fatal(row["state"], row["error"], receipt)
	}
	for until := time.Now().Add(time.Second); time.Now().Before(until); {
		f.s.jobs.mu.Lock()
		active := f.s.jobs.active[id] != nil
		f.s.jobs.mu.Unlock()
		if !active {
			f.serialArgs(t)
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("temporary lease was not released")
}
