//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationcli"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/stationweb"
)

// Optional interoperability fixtures for the separately built flash executor.
// Never export a live request. Only synthetic requests from the test below qualify.
func exportCardWire(t *testing.T, scenario, op string, q object) {
	t.Helper()
	dir := os.Getenv("DECKLAB_CARD_WIRE_OUTPUT")
	if dir == "" || !strings.HasPrefix(op, "media-") {
		return
	}
	switch scenario {
	case "k1", "sd", "usb", "cli-sd", "cli-usb", "raw":
	default:
		return
	}
	file, err := os.OpenFile(filepath.Join(dir, scenario+"-"+op+".json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Error(err)
		return
	}
	if err := json.NewEncoder(file).Encode(q); err != nil {
		t.Error(err)
	}
	if err := file.Close(); err != nil {
		t.Error(err)
	}
}

func cardTestPlan(q, media object) object {
	boot := q["mode"] == stationflash.BootCard
	parts := []string{"fsbl", "opensbi", "uboot", "env", "bootfs"}
	if boot {
		parts = append(parts, "rootfs")
	}
	var writes []any
	var total int64
	extent := func(kind, name string, offset, size int64) {
		writes = append(writes, object{"partition": name, "storage": media["id"], "target": media["id"], "kind": kind, "offset": offset, "size": size, "capacity": size, "write_size": size, "sector_size": 512, "sha256": fingerprint(name), "write_sha256": fingerprint(name)})
		total += size
	}
	if strings.HasSuffix(text(child(q, "artifact"), "name"), ".img.gz") {
		extent("card-image", "boot-image", 34*512, (64<<20)-67*512)
		parts = nil
	}
	for i, name := range parts {
		kind := "partition"
		if name == "bootfs" && !boot {
			kind = "fat32"
		}
		extent(kind, name, int64(i+1)<<20, 512)
	}
	extent("layout", "backup-gpt", (8<<30)-33*512, 33*512)
	extent("layout", "primary-gpt", 0, 34*512)
	plan := object{"version": 1, "ready": true, "image_type": "card", "write_layout": true, "physical_storage": media["id"], "media": media, "writes": writes, "binding_digest": fingerprint("card-plan"), "total_bytes": total}
	for _, k := range []string{"target_id", "target_generation", "board_serial", "mode", "artifact", "target_storage", "verify"} {
		plan[k] = q[k]
	}
	return plan
}

// This fixture has no serial ports, connected workstation disks or registered
// boards. Exercise actual task admission, sealed uploads and replay by request.
func TestUSBOnlyCard(t *testing.T) {
	for _, scenario := range []string{"sd", "k1", "usb", "raw", "cli-sd", "cli-usb", "legacy", "changed", "wrong-receipt", "cancel", "cancel-k1", "unconfirmed", "bad-policy", "readback-instead", "missing-count"} {
		t.Run(scenario, func(t *testing.T) {
			f := directUSBFixture(t)
			chip, slot, kind, mode := "k3", "mmc:0", "sd", stationflash.BootCard
			if scenario == "usb" || scenario == "cli-usb" || scenario == "cancel" {
				slot, kind, mode = "usb:2", "usb", stationflash.ProductionCard
			}
			if scenario == "k1" || scenario == "cancel-k1" {
				chip, mode = "k1", stationflash.ProductionCard
			}
			policy, expected := "none", "not-requested"
			switch scenario {
			case "usb", "cancel", "bad-policy", "cli-usb":
				policy, expected = "required", "verified"
			case "k1", "cancel-k1":
				policy, expected = "if-supported", "verified"
			}
			sim := &usbReaderFixture{family: chip, scenario: "direct"}
			if chip == "k3" {
				sim.scenario = "ss-ok"
				sim.preferUSB3 = true
			}
			f.s.config.FlashFlags = func(context.Context) map[string]bool {
				return map[string]bool{"eeprom_identity_read": true, "removable_media": scenario != "legacy", "k3_usb_speed": true, "k1_disk_inventory": true, "k1_disk_write": true}
			}
			var writes, scans, previews atomic.Int32
			cancelAtVerify := scenario == "cancel" || scenario == "cancel-k1"
			writing, proceed, ready := make(chan struct{}), make(chan struct{}), make(chan struct{})
			card := object{"id": slot, "kind": kind, "media_id": fingerprint(slot), "size": int64(8 << 30), "sector_size": 512, "capacity_verified": true}
			underlying := sim.executor(t)
			f.s.config.Flash = func(ctx context.Context, op string, q object, ev stationflash.EventSink) (object, error) {
				exportCardWire(t, scenario, op, q)
				switch op {
				case "prepare-image":
					return imageFixture(t, op, q)
				case "nor-read-profile":
					if q["board_serial"] == "BOARD-1" {
						return maps.Clone(child(q, "profile")), nil
					}
				case "media-inventory":
					scans.Add(1)
					return object{"ok": true, "board_serial": q["board_serial"], "target_generation": q["target_generation"], "media": []any{card}}, nil
				case "media-plan":
					previews.Add(1)
					if q["target_storage"] != slot || q["media_id"] != card["media_id"] || q["mode"] != mode || q["verify"] != policy {
						t.Errorf("bad plan: %v", q)
					}
					return object{"ok": true, "plan": cardTestPlan(q, card)}, nil
				case "media-execute":
					plan := child(q, "card_plan")
					if scenario == "raw" && (len(plan["writes"].([]any)) != 3 || child(plan, "artifact")["name"] != "boot.img.gz") {
						t.Error("raw card preview not preserved")
					}
					if writes.Add(1) != 1 || q["target_storage"] != slot || q["media_id"] != card["media_id"] || q["mode"] != mode || q["verify"] != policy || q["reset_after"] == true || q["plan"] != nil || plan["physical_storage"] != slot || plan["target_generation"] != q["target_generation"] || q["board_serial"] != "BOARD-1" {
						t.Error("unbound card write")
					}
					if e := ev(object{"event": "progress", "phase": "writing", "done": 1, "total": plan["total_bytes"]}); e != nil {
						return nil, e
					}
					if cancelAtVerify {
						close(writing)
						select {
						case <-proceed:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					if scenario == "unconfirmed" {
						return nil, problem(502, "outcome unknown")
					}
					if policy != "none" {
						if e := ev(object{"event": "progress", "phase": "verifying", "done": 0, "total": plan["total_bytes"]}); e != nil {
							return nil, e
						}
					}
					if cancelAtVerify {
						close(ready)
						<-ctx.Done()
						return nil, ctx.Err()
					}
					result := object{"ok": true, "write_result": "completed", "mode": mode, "media_id": card["media_id"], "target_storage": slot, "written_bytes": plan["total_bytes"], "verified_bytes": plan["total_bytes"], "board_serial": q["board_serial"], "target_generation": q["target_generation"], "artifact_sha256": child(q, "artifact")["sha256"], "verify_result": "verified", "boot_result": "not-requested"}
					if policy == "none" && scenario != "readback-instead" || scenario == "bad-policy" {
						result["verify_result"], result["verified_bytes"] = "not-requested", int64(0)
					}
					if scenario == "missing-count" {
						delete(result, "verified_bytes")
					}
					if scenario == "wrong-receipt" {
						result["media_id"] = fingerprint("other")
					}
					return result, nil
				}
				d, e := underlying(ctx, op, q, ev)
				if e == nil && op == "discover" && sim.prepared.Load() && chip == "k1" && q["probe"] == true {
					m := k1DiskUSB()
					child(m, "identity")["version-bootloader"] = stationflash.K1DiskVersion
					child(m, "identity")["eeprom-serial"] = "BOARD-1"
					child(m, "profile")["identity"] = child(m, "identity")
					return singleUSB(m), nil
				}
				return d, e
			}
			if strings.HasPrefix(scenario, "cli-") {
				f.runUSBCLI(t, mode, card, scenario == "cli-usb")
				if writes.Load() != 1 || scans.Load() != 1 || previews.Load() != 1 {
					t.Fatal("CLI repeated work")
				}
				return
			}
			entry := f.discoverOne(t)
			f.call(t, "flash-target", usbParams(entry), 200)
			done := func(route string, in object) object {
				id := text(child(f.call(t, route, in, 202), "task"), "id")
				task := f.waitJob(t, id)
				if task["state"] != "completed" {
					t.Fatalf("%s: %s %v %v", route, task["state"], task["error"], task["result"])
				}
				if text(child(f.call(t, route, in, 202), "task"), "id") != id {
					t.Fatal("lost response caused replay")
				}
				return child(task, "result")
			}
			identity := done("flash-target", object{"target_id": entry["id"], "target_generation": entry["generation"], "action": "eeprom-read", "request_id": randomID()})
			target := object{"target_id": identity["target_id"], "target_generation": identity["target_generation"]}
			caps := func() object { return child(f.call(t, "flash-target", target, 200), "capabilities") }
			c := caps()
			read := maps.Clone(target)
			maps.Copy(read, object{"kind": "nor-backup", "binding_revision": 1, "serial": "BOARD-1", "request_id": randomID(), "inventory_only": true, "read_system": true, "removable": true})
			if scenario == "legacy" {
				if c["removable_media_supported"] == true {
					t.Error("unsupported executor")
				}
				f.call(t, "task-start", read, 409)
				if scans.Load() != 0 {
					t.Fatal("legacy loader scanned")
				}
				return
			}
			if c["removable_media_supported"] != true {
				t.Fatalf("missing support: %v", c)
			}
			if bad := maps.Clone(read); bad != nil {
				bad["inventory_only"] = false
				f.call(t, "task-start", bad, 400)
			}
			withoutSerial := maps.Clone(read)
			delete(withoutSerial, "serial")
			f.call(t, "task-start", withoutSerial, 400)
			target["serial"] = "BOARD-1"
			inventory := done("task-start", read)
			ordinaryRead := maps.Clone(read)
			delete(ordinaryRead, "removable")
			f.call(t, "task-start", ordinaryRead, 409)
			if child(inventory, "storage_inventory")["removable"] != true || scans.Load() != 1 {
				t.Fatal(inventory)
			}
			c = caps()
			if child(c, "removable_media")["target_generation"] != target["target_generation"] {
				t.Fatalf("missing refreshed inventory %v", c)
			}
			content := []byte("sealed card archive")
			create := maps.Clone(target)
			create["name"] = "test.zip"
			if scenario == "raw" {
				create["name"] = "boot.img.gz"
			}
			create["size"] = len(content)
			file := child(f.call(t, "artifact-create", create, 200), "artifact")
			f.call(t, "artifact-append", object{"id": file["id"], "serial": "BOARD-1", "offset": 0, "data_b64": base64.StdEncoding.EncodeToString(content)}, 200)
			f.call(t, "artifact-seal", object{"id": file["id"], "serial": "BOARD-1"}, 200)
			preview := maps.Clone(target)
			maps.Copy(preview, object{"request_id": randomID(), "binding_revision": 1, "artifact_id": file["id"], "mode": mode, "target_storage": slot, "media_id": card["media_id"]})
			if policy != "none" || scenario == "raw" {
				preview["verify"] = policy
			}
			for k, v := range (object{"media_id": fingerprint("not selected"), "target_storage": "mmc:1", "verify": "off", "reset_after": true}) {
				bad := maps.Clone(preview)
				bad[k], bad["request_id"] = v, randomID()
				status := 400
				if k == "media_id" {
					status = 409
				}
				f.call(t, "flash-plan", bad, status)
			}
			withoutSerial = maps.Clone(preview)
			delete(withoutSerial, "serial")
			f.call(t, "flash-plan", withoutSerial, 409)
			plan := child(done("flash-plan", preview), "plan")
			if previews.Load() != 1 || text(plan, "plan_id") == "" {
				t.Fatal(plan)
			}
			submit := maps.Clone(target)
			maps.Copy(submit, object{"kind": "flash", "plan_id": plan["plan_id"], "request_id": randomID(), "binding_revision": 1})
			withoutSerial = maps.Clone(submit)
			delete(withoutSerial, "serial")
			f.call(t, "task-start", withoutSerial, 409)
			if scenario == "changed" {
				submit["target_generation"] = randomID()
				f.call(t, "task-start", submit, 409)
				if writes.Load() != 0 {
					t.Fatal("stale writer")
				}
				return
			}
			start := func() string { return text(child(f.call(t, "task-start", submit, 202), "task"), "id") }
			id := start()
			if cancelAtVerify {
				select {
				case <-writing:
				case <-time.After(4 * time.Second):
					t.Fatal(f.call(t, "task?id="+id, nil, 200))
				}
				func() {
					defer close(proceed)
					f.checkWriteProtected(t, id)
				}()
				select {
				case <-ready:
				case <-time.After(4 * time.Second):
					t.Fatal(f.call(t, "task?id="+id, nil, 200))
				}
				skip := maps.Clone(target)
				skip["action"], skip["id"] = "skip-verification", id
				f.call(t, "flash-selection", skip, 409)
				f.call(t, "task-cancel", object{"id": id}, 200)
			}
			task := f.waitJob(t, id)
			if writes.Load() != 1 || id != start() {
				t.Fatalf("write not exactly once: %v", task)
			}
			if scenario == "wrong-receipt" || scenario == "bad-policy" || scenario == "readback-instead" || scenario == "missing-count" || cancelAtVerify || scenario == "unconfirmed" {
				if task["state"] == "completed" {
					t.Fatal("unsafe completion")
				}
				return
			}
			result := child(task, "result")
			if policy == "none" && (task["outcome"] != "acknowledged" || fmt.Sprint(result["verified_bytes"]) != "0") ||
				policy != "none" && task["outcome"] != "verified" || result["written_bytes"] != child(result, "media_result")["written_bytes"] {
				t.Fatal("wrong verification receipt", task)
			}
			if task["state"] != "completed" || child(result, "media_result", "media")["media_id"] != card["media_id"] || result["verify_result"] != expected || result["boot_result"] != "not-requested" || child(result, "media_result")["mode"] != mode {
				t.Fatal(task)
			}
			f.waitCacheClean(t)
		})
	}
}

// Stand in for the Web process on the loopback fixture. Only this isolated
// collector receives the test owner marker. The client uses real HTTP and
// the same stationapi session as the MCP adapter.
func (f *apiFixture) runUSBCLI(t *testing.T, mode string, card object, remote bool) {
	t.Helper()
	const base = "https://images.example.test/sample/"
	f.s.config.FetchImage = func(ctx context.Context, q stationimage.FetchRequest) (*http.Response, error) {
		if !remote || q.URL != base+"firmware.zip" && q.URL != base+"complete.zip" {
			t.Error("wrong download")
		}
		body := "sealed " + strings.TrimPrefix(q.URL, base)
		return &http.Response{StatusCode: 200, ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	// Run through the actual station Web policy, without any device grants
	// or pre-existing catalogue rows. Only hardware and the download are simulated.
	link, closeLink := stationweb.DemoLink(t.Context(), f.s)
	defer closeLink()
	secret := randomID()
	web, err := stationweb.New(stationweb.Config{Store: f.s.grants, Password: secret, RequireLogin: true, Backend: link, StaticRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(web)
	defer server.Close()
	var target []string
	run := func(cmd string, opts ...string) object {
		t.Helper()
		args := append([]string{"--url", server.URL, "--token", secret, "--actor", "web", cmd}, target...)
		var out, stderr bytes.Buffer
		if status := stationcli.Run(t.Context(), append(args, opts...), nil, &out, &stderr); status != 0 {
			t.Fatalf("CLI %s: %s %s", cmd, out.String(), stderr.String())
		}
		var reply object
		if json.Unmarshal(out.Bytes(), &reply) != nil {
			t.Fatal("invalid CLI response")
		}
		return reply
	}
	done := func(o object) object {
		t.Helper()
		task := f.waitJob(t, text(child(o, "task"), "id"))
		if task["state"] != "completed" {
			t.Fatalf("CLI %s: %v", task["kind"], task["error"])
		}
		return child(task, "result")
	}
	entry := run("flash-targets")["targets"].([]any)[0].(object)
	target = []string{"--target-id", text(entry, "id"), "--target-generation", text(entry, "generation")}
	// Owner-only enrolment is not exposed through the ordinary agent role.
	for _, command := range [][]string{{"flash-probe"}, {"flash-identify", "--request-id", randomID()}} {
		var out bytes.Buffer
		args := append(append([]string{"--url", server.URL, "--token", secret}, command...), target...)
		if stationcli.Run(t.Context(), args, nil, &out, &out) == 0 || !strings.Contains(out.String(), "403") {
			t.Fatal("agent must not identify unknown target", out.String())
		}
	}
	run("flash-probe")
	initial := done(run("flash-identify", "--request-id", randomID()))
	target = []string{"--target-id", text(initial, "target_id"), "--target-generation", text(initial, "target_generation")}
	// EEPROM identifies the board. A probe on its resulting generation verifies
	// that the running temporary loader can independently see the same board.
	if probed := run("flash-probe"); child(probed, "target")["serial"] != initial["serial"] {
		t.Fatal("board changed")
	}
	target = append(target, "--serial", text(initial, "serial"))
	caps := run("flash-capabilities")
	if caps["supported"] != true || caps["board_serial"] != "BOARD-1" || initial["target_generation"] == entry["generation"] {
		t.Fatal("target did not bind to the verified board")
	}
	stage := func(name string) string {
		t.Helper()
		body := "sealed " + name
		var file object
		if remote {
			download := done(run("flash-download", "--image-url", base+name, "--sha256", fingerprint(body), "--request-id", randomID()))
			file = child(download, "artifact")
			if id := text(child(download, "preparation_task"), "id"); id != "" {
				task := f.waitJob(t, id)
				if task["state"] != "completed" {
					t.Fatal(task["error"])
				}
			}
		} else {
			local := filepath.Join(t.TempDir(), name)
			if e := os.WriteFile(local, []byte(body), 0600); e != nil {
				t.Fatal(e)
			}
			file = child(run("flash-upload", "--local", local), "artifact")
		}
		if file["sha256"] != fingerprint(body) {
			t.Fatal("bad upload", file)
		}
		return text(file, "id")
	}
	expected := "verified"
	args := []string{"--binding-revision", "1", "--request-id", randomID()}
	if card != nil {
		if caps["removable_media_supported"] != true {
			t.Fatal("no media in CLI")
		}
		found := done(run("flash-disks", "--removable", "--binding-revision", "1", "--request-id", randomID()))
		if child(found, "storage_inventory")["removable"] != true {
			t.Fatalf("wrong disks: %v", found)
		}
		if mode == stationflash.ProductionCard {
			args = append(args, "--verify", "required")
		} else {
			expected = "not-requested"
		}
		args = append(args, "--mode", mode, "--artifact", stage("complete.zip"), "--target-storage", text(card, "id"), "--media-id", text(card, "media_id"))
	} else {
		args = append(args, "--mode", "full", "--verify", "required")
		if mode == "firmware" {
			args = append(args, "--artifact", stage("firmware.zip"))
		} else {
			args = append(args, "--artifact", stage("complete.zip"), "--target-storage", "mmc:2")
			if mode == "paired" {
				args = append(args, "--firmware-artifact", stage("firmware.zip"))
			}
		}
	}
	plan := child(done(run("flash-plan", args...)), "plan")
	if plan["target_generation"] != initial["target_generation"] || plan["ready"] != true {
		t.Fatalf("invalid preview: %v", plan)
	}
	rid := randomID()
	first := run("flash-start", text(plan, "id"), "--binding-revision", "1", "--request-id", rid)
	receipt := done(first)
	if receipt["write_result"] != "completed" || receipt["verify_result"] != expected {
		t.Fatal(receipt)
	}
	if card != nil && child(receipt, "media_result", "media")["media_id"] != card["media_id"] {
		t.Fatal("wrong card")
	}
	if mode == "paired" {
		for _, medium := range []string{"system", "nor"} {
			row := child(receipt, "component_results", medium)
			if row["write_result"] != "completed" || row["verify_result"] != "verified" {
				t.Fatal("missing component receipt", receipt)
			}
		}
	}
	id := text(child(first, "task"), "id")
	if events := run("flash-events", id, "--after", "0"); events["ok"] != true {
		t.Fatal("USB flash event stream unavailable")
	}
	old := target
	target = nil
	for _, resp := range []object{run("task-request", rid), run("task", id)} {
		if text(child(resp, "task"), "id") != id || child(resp, "task")["state"] != "completed" || child(resp, "task", "result")["verify_result"] != expected {
			t.Fatal("original receipt missing")
		}
	}
	if events := run("flash-events", id); events["ok"] != true {
		t.Fatal("offline event stream unavailable")
	}
	target = old
	replay := run("flash-start", text(plan, "id"), "--binding-revision", "1", "--request-id", rid)
	if text(child(first, "task"), "id") != text(child(replay, "task"), "id") {
		t.Fatal("flash-start did not return the original task")
	}
}

// No UART, serial history, active terminal or prior slot assignment. Both
// chip families take the same path from BootROM through task readback.
func TestUSBOnlyNormalFlash(t *testing.T) {
	for _, chip := range []string{"k1", "k3"} {
		for _, source := range []string{"local", "url"} {
			for _, mode := range []string{"system", "firmware", "paired"} {
				t.Run(chip+"/"+source+"/"+mode, func(t *testing.T) {
					f := directUSBFixture(t)
					sim := &usbReaderFixture{family: chip, scenario: "direct"}
					if chip == "k3" {
						sim.scenario = "ss-ok"
						sim.preferUSB3 = true
					}
					f.s.config.FlashFlags = func(context.Context) map[string]bool {
						return map[string]bool{"eeprom_identity_read": true, "k3_usb_speed": true, "k1_disk_inventory": true, "k1_disk_write": true}
					}
					raw := sim.executor(t)
					var writes atomic.Int32
					f.s.config.Flash = func(ctx context.Context, op string, q object, ev stationflash.EventSink) (object, error) {
						switch op {
						case "prepare-image", "image-plan", "check-plan":
							return physicalImageFixture(t, op, q, "mmc:2", false)
						case "execute":
							plan := child(q, "plan")
							disk := "mmc:2"
							if writes.Add(1) == 1 && mode != "system" {
								disk = ""
							}
							if q["board_serial"] != "BOARD-1" || text(plan, "physical_storage") != disk || text(child(q, "profile"), "system_storage") != disk || q["target_generation"] != plan["target_generation"] && plan["target_generation"] != nil || q["reset_after"] == true {
								t.Errorf("wrong flash step %v %v %v", disk, q["board_serial"], plan["physical_storage"])
							}
							n := child(plan, "artifact")["size"]
							return object{"ok": true, "write_result": "completed", "verify_result": "verified", "written_bytes": n, "verified_bytes": n}, nil
						case "nor-read-profile":
							if q["board_serial"] == "BOARD-1" {
								return maps.Clone(child(q, "profile")), nil
							}
						case "storage-inventory":
							disk := object{"id": "mmc:2", "media_type": "emmc", "state": "layout-unavailable", "read_only": true, "sector_size": 512, "size": int64(32 << 30), "capacity_verified": true, "capacity_source": "block-count", "partitions": []any{}}
							return object{"ok": true, "read_only": true, "full_backup": false, "inventory_scope": "physical", "default_storage": "", "storages": []any{disk}}, nil
						}
						out, e := raw(ctx, op, q, ev)
						if e == nil && op == "discover" && sim.prepared.Load() && chip == "k1" && q["probe"] == true {
							m := k1DiskUSB()
							child(m, "identity")["version-bootloader"] = stationflash.K1DiskVersion
							child(m, "identity")["eeprom-serial"] = "BOARD-1"
							child(m, "profile")["identity"] = child(m, "identity")
							return singleUSB(m), nil
						}
						return out, e
					}
					f.runUSBCLI(t, mode, nil, source == "url")
					want := int32(1)
					if mode == "paired" {
						want = 2
					}
					if sim.loads.Load() != 1 || sim.reads.Load() != 1 || writes.Load() != want {
						t.Fatalf("bad load/read/write counts: %d/%d/%d", sim.loads.Load(), sim.reads.Load(), writes.Load())
					}
					f.waitCacheClean(t)
				})
			}
		}
	}
}
