//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationtask"
)

type remoteSample struct {
	run    func(string, io.Writer) error
	engine string
}

func (r remoteSample) Run(_ context.Context, script string, _ io.Reader, stdout, stderr io.Writer) (int, error) {
	return 0, r.run(script, stdout)
}
func (r remoteSample) Close() error   { return nil }
func (r remoteSample) Engine() string { return r.engine }

func (f *apiFixture) ip() {
	f.s.mu.Lock()
	f.a.board.info["ips"] = []any{"docker0 192.0.2.101/24", "eth0 192.0.2.12/24"}
	f.s.mu.Unlock()
}
func TestRemoteSSHProof(t *testing.T) {
	for _, mode := range []string{"adb", "uart", "scoped-adb", "scoped-uart", "changed", "login", "denied", "saved", "profile", "profile-denied", "profile-only", "wrong-board", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			opts, port := prepareAPIStation(t, false, 0)
			jobPassword, profilePassword := randomID(), randomID()
			user, password, source := "fixture", jobPassword, "job"
			if strings.HasPrefix(mode, "profile") || mode == "saved" {
				user, password, source = "local", profilePassword, "profile"
				if mode == "profile-denied" {
					user = "root"
				}
				raw := fmt.Sprintf(`{"login_defaults":{"debian":{"ssh_user":%q,"ssh_password":%q}}}`, user, password)
				var err error
				opts.Profiles, err = parseProfiles(defaultProfile(DefaultSettings()), []byte(raw))
				if err != nil {
					t.Fatal(err)
				}
			}
			f := openAPIStation(t, opts, port)
			// Debian without a local SSH profile requires an account: only
			// then can a job supply one instead of a DeckLab default.
			f.v.feed(t, "Debian GNU/Linux 13 fixture\r\n")
			awaitBytes(t, f.a, "Debian GNU/Linux 13 fixture\r\n")
			f.ip()
			m := &simulatedCommand{}
			adb := m.client()
			var offers, sent atomic.Int32
			if mode == "uart" || mode == "scoped-uart" {
				adb.Listing = func(context.Context) (string, error) { return "", nil }
			}
			if mode == "unknown" {
				adb.Identify = func(context.Context, string) (stationadb.Device, error) {
					return stationadb.Device{}, stationadb.ErrUnknown
				}
			}
			keys := "serial=BOARD-1\nboot_id=" + sampleBoot + "\nssh-ed25519 synthetic\n"
			if mode == "wrong-board" {
				keys = strings.ReplaceAll(keys, "BOARD-1", "BOARD-2")
			}
			if mode == "changed" {
				keys = strings.ReplaceAll(keys, sampleBoot, "11234567-0123-4567-8901-0123456789ab")
			}
			adb.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) {
				return remoteSample{func(script string, out io.Writer) error {
					if script != stationadb.HostKeyProbe {
						return errors.New("unexpected ADB command")
					}
					_, e := io.WriteString(out, keys)
					return e
				}, "native-adb-shell-v2"}, nil
			}
			f.s.config.ADB = adb
			if mode == "saved" {
				user, password, source = "prior", randomID(), "saved"
				rev := int64(0)
				reply, e := f.s.registry.Terminal(t.Context(), stationtask.TerminalRequest{Action: "save-login", Serial: "BOARD-1", ConnectionID: f.a.id, User: user, Password: password, Revision: &rev})
				if e != nil || reply.Changed == nil || !*reply.Changed {
					t.Fatal("save", e)
				}
			}
			f.s.config.OpenSSH = func(ctx context.Context, o stationadb.SSHOptions, host string) (stationadb.Channel, error) {
				offers.Add(1)
				if o.Address != "192.0.2.12" || o.Port != 22 || o.User != user || o.Password != password || !strings.Contains(host, "ssh-ed25519 synthetic") {
					return nil, errors.New("wrong target or login")
				}
				if mode == "denied" || mode == "profile-denied" {
					return nil, stationadb.ErrSSHLogin
				}
				if mode == "login" {
					return nil, fmt.Errorf("private %s", password)
				}
				return remoteSample{func(script string, out io.Writer) error {
					sent.Add(1)
					marker := regexp.MustCompile(`DECKLAB-SSH-[0-9a-f]{24}`).FindString(script)
					if !strings.Contains(script, sampleBoot) || !strings.Contains(script, "BOARD-1") || strings.Contains(script, password) {
						return errors.New("wrong shell identity")
					}
					_, e := fmt.Fprintf(out, "answer\x1e%s:0\n", marker)
					return e
				}, "native-ssh-exec"}, nil
			}
			var args object
			if strings.HasPrefix(mode, "scoped-") {
				args = channelCommand(f.channelClaim(t, "ssh"))
				if mode == "scoped-uart" {
					f.channelClaim(t, "adb")
				} else {
					f.channelClaim(t, "serial")
				}
			} else {
				args = f.serialArgs(t)
			}
			args["kind"] = "ssh-command"
			login := object{"user": "fixture", "password": jobPassword}
			if mode == "profile-denied" {
				login["user"] = "root"
			}
			if mode != "profile-only" {
				args["ssh_login"] = login
			}
			if mode == "unknown" {
				f.call(t, "task-start", args, 409)
				f.expect(t, "")
				return
			}
			started := make(chan string, 1)
			go func() {
				defer close(started)
				started <- text(f.call(t, "task-start", args, 202)["task"].(object), "id")
			}()
			if mode == "uart" || mode == "scoped-uart" {
				id := "probe"
				f.readWire(t, id, "\r")
				f.v.feed(t, "root@fixture:~# ")
				wire := f.readWire(t, id, "}\r")
				nonce := regexp.MustCompile(`[0-9a-f]{24}__`).FindString(wire)
				if nonce == "" || !strings.Contains(wire, "ssh_host_") {
					t.Fatal("missing serial key probe")
				}
				f.v.feed(t, "\r\n__SD_B_"+nonce+"\r\n"+strings.ReplaceAll(keys, "\n", "\r\n")+"__SD_E_"+nonce+"\r\n# ")
			}
			id := <-started
			if id == "" {
				return
			}
			task := f.waitJob(t, id)
			if mode == "scoped-uart" && m.probes.Load() != 0 {
				t.Fatal("used offline identity channel")
			}
			result, _ := task["result"].(object)
			receipt, _ := result["ssh_receipt"].(object)
			meta := f.call(t, "devices", nil, 200)
			raw, _ := json.Marshal([]object{task, meta})
			// The original UART transcript includes the board's public key.
			// It must not be duplicated into command results or saved login fields.
			taskRaw, _ := json.Marshal(task)
			if strings.Contains(string(raw), password) || strings.Contains(string(raw), jobPassword) || strings.Contains(string(raw), profilePassword) || strings.Contains(string(taskRaw), "ssh-ed25519 synthetic") {
				t.Fatal("private fields in response")
			}
			if offers.Load() > 0 && receipt["login_source"] != source || offers.Load() == 0 && receipt["login_source"] != nil {
				t.Fatal("wrong SSH login source", receipt["login_source"], offers.Load())
			}
			switch mode {
			case "denied", "profile-denied":
				hint := "本次 SSH 登录"
				if mode == "profile-denied" {
					hint = "root 密码登录"
				}
				if receipt["state"] != "auth-failed" || task["outcome"] != "not-issued" || sent.Load() != 0 || offers.Load() != 1 || !strings.Contains(text(task, "error"), hint) {
					t.Fatal("missing denial", receipt["state"], task["error"])
				}
			case "wrong-board", "changed", "login":
				if task["state"] != "failed" || sent.Load() != 0 || mode != "login" && offers.Load() != 0 {
					t.Fatal("unproven identity", offers.Load(), sent.Load())
				}
			default:
				wantIdentity := "adb"
				if mode == "uart" || mode == "scoped-uart" {
					wantIdentity = "uart"
				}
				if task["state"] != "completed" || receipt["stdout"] != "answer" || receipt["identity_channel"] != wantIdentity || sent.Load() != 1 {
					t.Fatal(task["state"], task["error"], receipt["state"], sent.Load(), offers.Load())
				}
				login["password"] = randomID()
				if f.call(t, "task-start", args, 202)["task"].(object)["id"] != id || offers.Load() != 1 {
					t.Fatal("repeated login")
				}
				login["user"] = "different"
				args["ssh_login"] = login
				f.call(t, "task-start", args, 409)
			}
		})
	}
}
