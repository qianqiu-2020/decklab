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
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
	"golang.org/x/crypto/ssh"
)

func TestBoardKeyRestorePreference(t *testing.T) {
	f := apiStation(t, false)
	key := newBoardKey(f.a.serial(), "lab")
	key.Pins = testHostKey()
	f.seedFlashKey(t, key)
	get := func() object {
		return child(f.call(t, "devices", nil, 200)["devices"].([]any)[0].(object), "ssh_settings")
	}
	if get()["key_auto_restore"] != true {
		t.Fatal("legacy key did not default to restoring")
	}
	args := f.keyRequest("preference", key.fingerprint())
	f.call(t, "task-start", args, 400)
	args["ssh_key_auto_restore"] = "false"
	f.call(t, "task-start", args, 400)
	for _, enabled := range []bool{false, true} {
		args["request_id"], args["ssh_key_auto_restore"] = randomID(), enabled
		task := f.runKeyJob(t, args)
		receipt := child(child(task, "result"), "ssh_enable_receipt")
		if task["state"] != "completed" || receipt["key_auto_restore"] != enabled || receipt["channel"] != "station" || receipt["key_status"] != "saved" || get()["key_auto_restore"] != enabled {
			t.Fatalf("preference not saved: %v %v %v", task["state"], task["error"], receipt)
		}
		if x, err := f.s.readBoardKey(f.a.serial()); err != nil || x.fingerprint() != key.fingerprint() || x.Pins != key.Pins {
			t.Fatal("preference changed the key")
		}
	}
	args["request_id"], args["ssh_key_fingerprint"] = randomID(), newBoardKey("other", "lab").fingerprint()
	if task := f.runKeyJob(t, args); task["state"] != "failed" {
		t.Fatal("stale preference was accepted")
	}
	f.expect(t, "")
	key.Pins, key.VerifiedBefore = "", true
	key.Restore = &keyRestoreResult{TaskID: randomID(), Status: "waiting"}
	f.seedFlashKey(t, key)
	if text(child(get(), "key_restore"), "status") != "unconfirmed" {
		t.Fatal("an interrupted restoration is still waiting")
	}
}

func TestFlashRestoreBoardKey(t *testing.T) {
	for _, mode := range []string{
		"legacy", "stream", "stream-no-reset", "leased", "uart", "disabled", "unverified", "no-key", "no-reset",
		"different-board", "earlier-boot", "missing-user", "ssh-rejected", "unconfirmed", "write-failed",
		"edit-channel-lost", "reboot-after-probe", "previous-unconfirmed", "cancel",
		"adb-reserved", "ssh-reserved", "serial-reserved",
	} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			f.ip()
			f.interactive()
			key := newBoardKey(f.a.serial(), "lab")
			oldHost, newHost := testHostKey(), testHostKey()
			key.Pins = oldHost
			if mode == "disabled" {
				key.DisableRestore = true
			}
			if mode == "unverified" {
				key.Pins = ""
			}
			if mode == "previous-unconfirmed" {
				key.Pins, key.VerifiedBefore = "", true
				key.Restore = &keyRestoreResult{TaskID: randomID(), Status: "unconfirmed", Message: stationtask.SSHKeyUnconfirmed}
			}
			if mode == "earlier-boot" {
				key.BootID = sampleBoot
			}
			if mode != "no-key" {
				f.seedFlashKey(t, key)
			}
			var writes, logins, flashes, channels atomic.Int32
			waiting := make(chan struct{}, 1)
			if mode == "uart" || mode == "serial-reserved" {
				f.s.config.ADB.Listing = func(context.Context) (string, error) { return "", nil }
			}
			if mode == "reboot-after-probe" {
				identify := f.s.config.ADB.Identify
				f.s.config.ADB.Identify = func(ctx context.Context, id string) (stationadb.Device, error) {
					d, err := identify(ctx, id)
					if channels.Load() != 0 {
						d.BootID = "11234567-0123-4567-8901-0123456789ab"
					}
					return d, err
				}
			}
			f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) {
				if channels.Add(1) == 2 && mode == "edit-channel-lost" {
					return nil, stationadb.ErrListing
				}
				// A real stationadb.Channel can execute exactly one command.
				var used atomic.Bool
				return remoteSample{func(script string, out io.Writer) error {
					if used.Swap(true) {
						return stationadb.ErrDispatch
					}
					if script == restoreProbe {
						if mode == "cancel" {
							select {
							case waiting <- struct{}{}:
							default:
							}
							_, err := fmt.Fprintf(out, "serial=BOARD-1\nboot_id=%s\nSSHD=inactive\n", sampleBoot)
							return err
						}
						sn := "BOARD-1"
						if mode == "different-board" {
							sn = "BOARD-2"
						}
						_, err := fmt.Fprintf(out, "serial=%s\nboot_id=%s\n%sIP=eth0 192.0.2.52/24\nSSHD=active\n", sn, sampleBoot, newHost)
						return err
					}
					marker := regexp.MustCompile("DECKLAB-KEY-[0-9a-f]{24}").FindString(script)
					pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key.signer().PublicKey())))
					if marker == "" || !strings.Contains(script, pub) || !strings.Contains(script, sampleBoot) || !strings.Contains(script, "BOARD-1") {
						t.Error("unbound key edit")
						return errors.New("invalid script")
					}
					writes.Add(1)
					if mode == "unconfirmed" {
						return io.ErrUnexpectedEOF
					}
					code := 0
					if mode == "missing-user" {
						code = 11
					}
					_, err := fmt.Fprintf(out, "%s:%d\n", marker, code)
					return err
				}, "native-adb-shell-v2"}, nil
			}
			f.s.config.OpenSSH = func(ctx context.Context, login stationadb.SSHOptions, live string) (stationadb.Channel, error) {
				logins.Add(1)
				if login.User != "lab" || login.Password != "" || login.LoginSource != "key" || login.Address != "192.0.2.52" || login.HostKeys != newHost || live != newHost || login.Signer == nil || ssh.FingerprintSHA256(login.Signer.PublicKey()) != key.fingerprint() {
					t.Error("login used stale identity or wrong address")
				}
				if mode == "ssh-rejected" {
					return nil, stationadb.ErrSSHLogin
				}
				return remoteSample{func(script string, out io.Writer) error {
					_, err := io.WriteString(out, sampleBoot+"\nlab\n")
					return err
				}, "native-ssh-exec"}, nil
			}
			row := f.stageNamed(t, "fixture.img", []byte("sealed"))
			m := f.diskSetup(t, func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
				switch op {
				case "storage-inventory":
					return streamInventoryFixture(), nil
				case "execute", "stream-flash":
					flashes.Add(1)
					if mode == "uart" || mode == "serial-reserved" {
						f.v.feed(t, "\r\nDebian GNU/Linux 13 fixture ttyS0\r\nroot@fixture:~# ")
					}
					if mode == "write-failed" {
						return nil, problem(502, "fixture failed")
					}
					result := object{"ok": true, "write_result": "completed", "verify_result": "verified", "boot_result": "reset-command-acknowledged", "system_disk": "mmc:0", "ssh_key_restore": object{"status": "forged"}}
					if mode == "no-reset" {
						result["boot_result"] = "not-requested"
					}
					return result, nil
				default:
					return imageFixture(t, op, q)
				}
			})
			if mode == "leased" {
				lease := f.serialArgs(t)
				m["client_id"], m["execution_lease"] = lease["client_id"], lease["execution_lease"]
			}
			endpoint := "task-start"
			if mode == "stream" || mode == "stream-no-reset" {
				if mode == "stream-no-reset" {
					// Even a spurious reset acknowledgment must not authorize
					// board access when the user chose to stay in the loader.
					m["reset_after"] = false
				}
				for _, k := range []string{"kind", "binding_revision", "inventory_only", "read_system"} {
					delete(m, k)
				}
				m["url"], m["system_storage"] = streamLink, "mmc:0"
				endpoint = "flash-stream"
			} else {
				preview := planInput(m, text(row, "id"))
				preview["reset_after"] = mode != "no-reset"
				p := child(f.call(t, "flash-plan", preview, 202), "task")
				prepared := f.waitJob(t, text(p, "id"))
				plan := child(child(prepared, "result"), "plan")
				m = object{"kind": "flash", "plan_id": plan["plan_id"], "target_id": preview["target_id"], "target_generation": preview["target_generation"], "binding_revision": 1, "request_id": randomID()}
				if mode == "leased" {
					m["client_id"], m["execution_lease"] = preview["client_id"], preview["execution_lease"]
				}
			}
			if path, reserved := strings.CutSuffix(mode, "-reserved"); reserved {
				defer f.holdTestLink(t, f.a, path)()
			}
			id := text(child(f.call(t, endpoint, m, 202), "task"), "id")
			switch mode {
			case "uart":
				f.readWireTimeout(t, id, "\r", 8*time.Second)
				f.v.feed(t, "root@fixture:~# ")
				probe := f.stagedProbe(t, id, false)
				nonce := regexp.MustCompile(`[0-9a-f]{24}__`).FindString(probe)
				if nonce == "" || !strings.Contains(probe, "ssh_host_") || !strings.Contains(probe, "SSHD=") {
					t.Fatal("expected guarded UART readiness probe")
				}
				f.v.feed(t, "\r\n__SD_B_"+nonce+"\r\nserial=BOARD-1\r\nboot_id="+sampleBoot+"\r\n"+strings.TrimSpace(newHost)+"\r\nIP=eth0 192.0.2.52/24\r\nSSHD=active\r\n__SD_E_"+nonce+"\r\n# ")
				script := f.stagedProbeTimeout(t, id, false, 30*time.Second)
				marker := regexp.MustCompile(`DECKLAB-KEY-[0-9a-f]{24}`).FindString(script)
				nonce = regexp.MustCompile(`[0-9a-f]{24}__`).FindString(script)
				if marker == "" || nonce == "" || !strings.Contains(script, sampleBoot) || !strings.Contains(script, "BOARD-1") {
					t.Fatal("unguarded serial key edit")
				}
				writes.Add(1)
				f.v.feed(t, "\r\n__SD_B_"+nonce+"\r\n"+marker+":0\r\n__SD_E_"+nonce+"\r\n# ")
			case "cancel":
				select {
				case <-waiting:
					f.call(t, "task-cancel", object{"id": id}, 200)
				case <-time.After(4 * time.Second):
					t.Fatal("readiness probe never ran")
				}
			}
			task := f.waitJob(t, id)
			result := child(task, "result")
			got := child(result, "ssh_key_restore")
			if id != text(child(f.call(t, endpoint, m, 202), "task"), "id") || flashes.Load() != 1 {
				t.Fatal("flash was repeated")
			}
			if mode == "cancel" {
				if writes.Load() != 0 || logins.Load() != 0 || result["write_result"] != "completed" || result["verify_result"] != "verified" || got["status"] != "unconfirmed" {
					t.Fatalf("lost verified flash or edited after cancellation: %v %v", task["state"], result)
				}
				return
			}
			if mode == "uart" && got["channel"] != "uart" {
				t.Fatalf("missing serial receipt: %v", got)
			}
			if mode == "write-failed" {
				if task["state"] != "failed" || got != nil || writes.Load() != 0 {
					t.Fatal("failed flash triggered restoration")
				}
				return
			}
			if task["state"] != "completed" || result["write_result"] != "completed" || result["verify_result"] != "verified" {
				t.Fatalf("lost flash result: %v %v %v", task["state"], task["error"], result)
			}
			status, edits, attempts := "verified", int32(1), int32(1)
			switch mode {
			case "unverified", "no-key":
				status, edits, attempts = "", 0, 0
			case "disabled", "no-reset", "stream-no-reset":
				status, edits, attempts = "skipped", 0, 0
			case "different-board", "earlier-boot", "edit-channel-lost", "reboot-after-probe":
				status, edits, attempts = "failed", 0, 0
			case "adb-reserved", "ssh-reserved", "serial-reserved":
				f.expect(t, "")
				if channels.Load() != 0 {
					t.Fatal("reserved restoration channel reached the board")
				}
				status, edits, attempts = "failed", 0, 0
			case "missing-user":
				status, attempts = "failed", 0
			case "unconfirmed":
				status, attempts = "unconfirmed", 0
			case "ssh-rejected":
				status = "failed"
			}
			if text(got, "status") != status || writes.Load() != edits || logins.Load() != attempts || status != "" && (got["task_id"] != id || got["finished_at"] == nil || text(got, "message") == "") {
				t.Fatalf("unexpected restoration %v edits=%d logins=%d", got, writes.Load(), logins.Load())
			}
			if mode == "reboot-after-probe" && channels.Load() != 1 {
				t.Fatal("prepared an edit channel for a different boot")
			}
			if (edits == 1 && mode != "uart" || mode == "edit-channel-lost") && channels.Load() != 2 {
				t.Fatalf("expected a probe and one independent edit channel, got %d", channels.Load())
			}
			if status == "" {
				return
			}
			stored, err := f.s.readBoardKey(f.a.serial())
			if err != nil || stored.fingerprint() != key.fingerprint() || stored.Restore == nil || stored.Restore.Status != status || (status == "verified") != (stored.Pins == newHost) || stored.Pins == oldHost {
				t.Fatalf("stale verification state for %s", mode)
			}
			if status == "skipped" && (!stored.VerifiedBefore || stored.Pins != "" || got["channel"] != nil) {
				t.Fatalf("skipped restoration must retire the old verification without contacting the board: %v", got)
			}
			if status == "verified" {
				opts, err := f.s.boardLogin(t.Context(), view{f.a, f.a.board}, nil)
				if err != nil || opts.Address != "192.0.2.52" || opts.LoginSource != "key" {
					t.Fatal("new SSH address not reused")
				}
			}
			raw, _ := json.Marshal(task)
			for _, secret := range []string{strings.TrimSpace(oldHost), strings.TrimSpace(newHost), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key.signer().PublicKey())))} {
				if strings.Contains(string(raw), secret) {
					t.Fatal("key leaked to task")
				}
			}
		})
	}
}
