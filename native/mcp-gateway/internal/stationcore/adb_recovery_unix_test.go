//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationusb"
)

// Only the virtual serial device receives the command frame. Bringing back
// the simulated transport is independent of the serial acknowledgment.
func (f *apiFixture) diagnoseADBLoss(t *testing.T, available *atomic.Bool) (object, func(string, string, string)) {
	t.Helper()
	listing := f.s.config.ADB.Listing
	f.s.config.ADB.Listing = func(ctx context.Context) (string, error) {
		if available.Load() {
			return listing(ctx)
		}
		return "", nil
	}
	f.a.write.Lock()
	f.a.newline = "\r"
	f.a.write.Unlock()
	f.v.feed(t, "root@fixture:~# ")
	for until := time.Now().Add(time.Second); time.Now().Before(until) && f.a.stream.cursor() < 8; {
		time.Sleep(time.Millisecond)
	}
	args := f.openArgs("adb")
	original := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	reply := func(id, token, raw string) {
		wire := f.readWire(t, id, "}\r")
		m := regexp.MustCompile(`[0-9a-f]{24}__`).FindString(wire)
		if m == "" || !strings.Contains(wire, token) {
			t.Fatal("unexpected console operation")
		}
		if token == "systemctl --no-block restart" {
			if strings.Count(wire, token) != 1 || !strings.Contains(wire, sampleBoot) || !strings.Contains(wire, "BOARD-1") {
				t.Fatal("restart not bound to the original board and boot")
			}
			if raw == "recovery=acknowledged" {
				available.Store(true)
			}
		}
		f.v.feed(t, fmt.Sprintf("\r\n__SD_B_%s\r\n%s\r\n__SD_E_%s\r\nroot@fixture:~# ", m, raw, m))
	}
	reply(original, "journalctl", "adbd=running\r\ngadget=configured\r\nusb_event=closed\r\nboot_id="+sampleBoot)
	task := f.waitJob(t, original)
	if task["state"] != "failed" || task["progress"].(object)["phase"] != "adb-usb-transport-closed" {
		t.Fatal("no evidence", task["state"], task["error"], task["progress"])
	}
	delete(args, "request_id")
	args["recover_from"] = original

	return args, reply
}

func TestInteractiveADBDiagnosis(t *testing.T) {
	f := apiStation(t, false)
	p := f.interactive()
	args, reply := f.diagnoseADBLoss(t, &atomic.Bool{})
	recovery := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	reply(recovery, "systemctl --no-block restart", "recovery=not-issued")
	task := f.waitJob(t, recovery)
	if task["state"] != "failed" || task["result"].(object)["code"] != "adb-recovery-not-issued" {
		t.Fatal("no refusal", task["state"], task["error"], task["progress"])
	}
	if f.call(t, "task-start", args, 202)["task"].(object)["id"] != recovery || p.count.Load() != 0 {
		t.Fatal("repeated recovery")
	}
	f.expect(t, "")
}

func TestInteractiveADBReconnect(t *testing.T) {
	for _, scenario := range []string{"same-board", "usb-desktop", "network-desktop", "wrong-boot", "usb-changed", "already-back", "already-rebooted"} {
		t.Run(scenario, func(t *testing.T) {
			f := apiStation(t, false)
			p := f.interactive()
			var online atomic.Bool
			c := f.s.config.ADB
			var dialed atomic.Int32
			open := f.s.config.ADBTerminal
			f.s.config.ADBTerminal = func(ctx context.Context, d stationadb.Device, rows, cols int) (stationadb.Terminal, error) {
				dialed.Add(1)
				return open(ctx, d, rows, cols)
			}
			if scenario == "wrong-boot" || scenario == "already-rebooted" {
				c.Identify = func(context.Context, string) (stationadb.Device, error) {
					return stationadb.Device{Serial: "BOARD-1", BootID: "11234567-0123-4567-8901-0123456789ab"}, nil
				}
			}
			if scenario == "usb-changed" {
				var observed atomic.Bool
				identify := c.Identify
				c.Identify = func(ctx context.Context, id string) (stationadb.Device, error) {
					observed.Store(true)
					return identify(ctx, id)
				}
				c.Generation = func(string) stationusb.Instance {
					g := stationusb.Instance{Address: 3, Node: 4}
					if observed.Load() {
						g.Node++
					}
					return g
				}
			}
			args, reply := f.diagnoseADBLoss(t, &online)
			if strings.HasSuffix(scenario, "-desktop") {
				ctx, cancel := context.WithCancel(t.Context())
				desk := &desktopSession{s: f.s, serial: f.a.serial(), connection: f.a.id, ctx: ctx, cancel: cancel}
				desk.usesADB.Store(scenario == "usb-desktop")
				pool := &f.s.desktops
				pool.mu.Lock()
				pool.boards = map[string]*desktopSession{desk.serial: desk}
				pool.mu.Unlock()
				defer desk.close()
			}
			back := strings.HasPrefix(scenario, "already-")
			if back {
				online.Store(true)
			}
			id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
			if !back && scenario != "usb-desktop" {
				// The request may be retried before its HTTP response reaches the browser.
				if text(f.call(t, "task-start", args, 202)["task"].(object), "id") != id {
					t.Fatal("repeated in-flight recovery")
				}
				reply(id, "systemctl --no-block restart", "recovery=acknowledged")
			}
			task := f.waitJob(t, id)
			result, _ := task["result"].(object)
			if scenario == "same-board" || scenario == "already-back" || scenario == "network-desktop" {
				if task["state"] != "completed" || result["recover_from"] != args["recover_from"] || text(result, "sid") == "" || dialed.Load() != 1 || p.count.Load() != 1 {
					t.Fatal("missing original diagnosis or terminal", task["state"], task["error"], result)
				}
			} else if task["state"] != "failed" || text(result, "sid") != "" || dialed.Load() != 0 || p.count.Load() != 0 {
				t.Fatal("wrong transport reopened", task["state"], task["error"], result)
			}
			if text(f.call(t, "task-start", args, 202)["task"].(object), "id") != id {
				t.Fatal("replayed recovery")
			}
			f.expect(t, "")
		})
	}
}

func TestADBMissingToolsKeepsReceipts(t *testing.T) {
	f := apiStation(t, false)
	f.interactive()
	args := f.openArgs("adb")
	id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	old := f.waitJob(t, id)
	if old["state"] != "completed" {
		t.Fatal("missing first session")
	}
	var absent *stationadb.Client
	if runtime.GOOS == "darwin" && !stationadb.Available() {
		absent = stationadb.Local()
	}
	f.s.config.ADB = absent
	if text(f.call(t, "task-start", args, 202)["task"].(object), "id") != id {
		t.Fatal("old receipt gone")
	}
	f.call(t, "task-start", f.openArgs("adb"), 503)
	path := "hardware?serial=BOARD-1&key=" + f.a.key() + "&connection_id=" + f.a.id
	f.call(t, path+"&adb_discovery=start", nil, 503)
	f.call(t, path+"&adb_binding=1", nil, 503)
	f.expect(t, "")
}
