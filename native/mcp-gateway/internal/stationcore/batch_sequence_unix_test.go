//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
)

func TestBatchTwoPass(t *testing.T) {
	for _, mode := range []string{"restore", "collision", "late", "cancel", "slow-cancel"} {
		t.Run(mode, func(t *testing.T) {
			f := pendingStation(t)
			ports := []testPort{f.v, virtualPort(t, f.s.config.Directory, "peer")}
			if err := f.s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			inventory := object{}
			for i := 0; i < 2; i++ {
				name := fmt.Sprintf("button.demo_board_%d_", i)
				inventory[fmt.Sprintf("demo/%d", i)] = object{"name": "demo", "area": "demo", "entities": object{"reset": name + "reset", "enter-download": name + "fastboot_mode"}}
			}
			var mu sync.Mutex
			var resets []time.Time
			slot, reads := -1, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/states/") {
					json.NewEncoder(w).Encode(object{"entity_id": strings.TrimPrefix(r.URL.Path, "/api/states/"), "state": "ready"})
					return
				}
				var m object
				if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&m) != nil {
					t.Error("unexpected call")
					w.WriteHeader(400)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if strings.HasSuffix(text(m, "entity_id"), "_reset") {
					n := len(resets)
					if n > 1 || m["entity_id"] != fmt.Sprintf("button.demo_board_%d_reset", n) {
						t.Error(m)
						w.WriteHeader(400)
						return
					}
					resets = append(resets, time.Now())
					if mode == "restore" || mode == "late" {
						ports[n].feed(t, "U-Boot SPL 2024.01\r\nLinux ver")
						ports[n].feed(t, "sion 6.1.0\r\n")
					}
				} else {
					slot++
					if slot > 1 || m["entity_id"] != fmt.Sprintf("button.demo_board_%d_fastboot_mode", slot) {
						t.Error(m)
						w.WriteHeader(400)
						return
					}
					reads = 0
					ports[slot].feed(t, "U-Boot SPL 2024.01\r\n")
				}
				io.WriteString(w, "[]")
			}))
			t.Cleanup(server.Close)
			cfg := object{"home_assistant": object{server.URL: object{"controller_tokens": object{"demo": "fixture"}, "slots": object{}}}}
			r := request{ctx: t.Context()}
			saved, err := f.s.editSlots(r, "", func(tx *stationconfig.Transaction, _ *wiring) (object, error) {
				return f.s.commitWiring(r, tx, cfg, map[string]bool{}, nil, "", nil)
			})
			if err != nil {
				t.Fatal(err)
			}
			scan := &controlScan{origin: server.URL, inventory: inventory, controller: "demo", token: "fixture", revision: text(saved, "revision")}
			f.s.scans.put(scan)
			f.s.config.FlashFlags = fakeIdentityFlags
			f.s.config.Flash = func(ctx context.Context, op string, m object, _ stationflash.EventSink) (object, error) {
				mu.Lock()
				defer mu.Unlock()
				switch op {
				case "discover":
					rows := []any{}
					reads++
					for i := 0; i <= slot; i++ {
						if i == slot && reads < 3 {
							continue
						}
						d := testUSB(10+i, "")
						child(d, "device")["port_path"] = []int{1, 3, i + 1}
						if m["device"] != nil && i != slot {
							continue
						}
						if nonce := text(m, "link_token"); nonce != "" {
							d["link_sent"] = true
							port := i
							if mode == "late" {
								port = 0
							}
							ports[port].feed(t, "decklab-link-"+nonce+"\r\n")
						}
						rows = append(rows, d)
					}
					return object{"devices": rows}, nil
				case "eeprom-identity":
					if m["field"] != nil || m["value"] != nil || slot < 0 {
						t.Error("unexpected write")
					}
					if mode == "collision" {
						return fakeContents("DUPLICATE-1"), nil
					}
					return fakeContents(fmt.Sprintf("SERIAL-%d", slot)), nil
				}
				t.Error(op)
				return nil, context.Canceled
			}
			body := object{"request_id": randomID(), "scan": scan.id, "revision": scan.revision, "slots": []string{"demo/1", "demo/0"}, "restore_os": true}
			id := text(child(f.call(t, "identify-batch", body, 200), "task"), "id")
			cancelled := false
			var task object
			for end := time.Now().Add(16 * time.Second); time.Now().Before(end); {
				task = child(f.call(t, "task?id="+id, nil, 200), "task")
				if task["state"] != "queued" && task["state"] != "running" {
					break
				}
				if (mode == "cancel" || mode == "slow-cancel") && !cancelled {
					progress := child(task, "progress")
					rows, _ := progress["slots"].([]any)
					if len(rows) > 0 && child(rows[0].(object), "restore")["verification"] == "waiting" {
						if mode == "slow-cancel" {
							// Only the cancellation should have to wait for the writer.
							// Let the second slot publish its progress before taking it.
							if progress["slot"] != float64(1) {
								time.Sleep(25 * time.Millisecond)
								continue
							}
							db, err := openFixtureRegistry(f.s)
							if err != nil {
								t.Fatal(err)
							}
							defer db.Close()
							tx, err := db.Begin()
							if err != nil {
								t.Fatal(err)
							}
							// Span the two-second interval between reset commands.
							time.AfterFunc(2300*time.Millisecond, func() { _ = tx.Rollback() })
						}
						f.call(t, "task-cancel", object{"id": id}, 200)
						cancelled = true
					}
				}
				time.Sleep(25 * time.Millisecond)
			}
			mu.Lock()
			defer mu.Unlock()
			slots, _ := child(task, "result")["slots"].([]any)
			if len(slots) != 2 || slot != 1 {
				t.Fatalf("incomplete: %d %v", slot, task)
			}
			first, second := slots[0].(object), slots[1].(object)
			pass := false
			switch mode {
			case "restore":
				pass = task["state"] == "completed" && len(resets) == 2 && resets[1].Sub(resets[0]) > 1950*time.Millisecond && child(first, "restore")["verified"] == true && child(second, "restore")["verified"] == true && child(first, "slot_binding")["state"] == "saved" && child(second, "slot_binding")["state"] == "saved"
			case "collision":
				pass = len(resets) == 0 && first["status"] == "conflict" && second["status"] == "conflict" && f.a.serial() == ""
			case "late":
				pass = first["status"] == "bound" && second["status"] == "failed" && second["code"] == "echo-from-other-uart" && len(resets) == 1
			case "cancel", "slow-cancel":
				pass = cancelled && task["state"] == "cancelled" && len(resets) == 1 && child(first, "restore")["verification"] == "cancelled" && child(first, "restore")["result"] == "reset"
			}
			if !pass {
				t.Fatalf("unexpected state=%v error=%v resets=%d first=%v second=%v", task["state"], task["error"], len(resets), first, second)
			}
		})
	}
}
