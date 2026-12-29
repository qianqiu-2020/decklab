//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationflash"
)

func fakeContents(sn string) object {
	return object{"ok": true, "serial": sn, "mac": "02:00:00:00:00:13", "digest": strings.Repeat("a", 64)}
}
func fakeIdentityFlags(ctx context.Context) map[string]bool {
	return map[string]bool{"eeprom_identity": true}
}

func TestEEPROMJournalAPI(t *testing.T) {
	for _, kind := range []string{"read", "read-medium", "read-unset", "read-unrecognized", "read-policy", "mac", "serial", "changed", "bad-digest", "bad-verify", "busy", "invalid", "cancel", "unknown", "revoke-access", "wrong-expected"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			var reads, writes atomic.Int32
			entered := make(chan struct{}, 1)
			f.s.config.FlashFlags = fakeIdentityFlags
			f.s.config.Flash = func(ctx context.Context, op string, m object, ev stationflash.EventSink) (object, error) {
				switch op {
				case "discover":
					if m["link_token"] != nil {
						t.Error("standalone read sent link token")
					}
					if kind == "changed" && m["probe"] == true {
						return singleUSB(testUSB(11, "")), nil
					}
					return singleUSB(testUSB(10, "")), nil
				case "eeprom-identity":
					if m["field"] == nil {
						reads.Add(1)
						if e := ev(object{"event": "phase", "phase": "reading-eeprom", "workspace": "local-only", "extra": object{"source_path": "local-only"}}); e != nil {
							return nil, e
						}
						switch kind {
						case "cancel":
							entered <- struct{}{}
							<-ctx.Done()
							return nil, ctx.Err()
						case "unknown":
							return nil, &stationflash.Failure{Status: 502, Message: "unconfirmed", CleanupUnknown: true}
						case "read-medium", "read-unset", "read-unrecognized", "read-policy":
							result := fakeContents("FIRST-0")
							result["priority_source"] = map[string]string{
								"read-medium": "eeprom:SSD", "read-unset": "eeprom-unset",
								"read-unrecognized": "eeprom-unrecognized", "read-policy": "ram-policy",
							}[kind]
							return result, nil
						case "bad-digest":
							return object{"serial": "FIRST-0", "mac": "", "digest": "oops"}, nil
						}
						return fakeContents("FIRST-0"), nil
					}
					writes.Add(1)
					if m["expected"] != strings.Repeat("a", 64) {
						t.Error("lost digest")
					}
					result := fakeContents("FIRST-0")
					result[text(m, "field")] = m["value"]
					result["digest"] = strings.Repeat("b", 64)
					if kind != "bad-verify" {
						result["verify_result"] = "verified"
					}
					return result, nil
				default:
					return nil, errors.New("unexpected operation")
				}
			}
			target := f.discoverOne(t)
			body := object{"target_id": target["id"], "target_generation": target["generation"], "action": "eeprom-read", "request_id": randomID()}
			if kind == "wrong-expected" {
				body["expected_serial"] = "BOARD-1"
			}
			if kind == "revoke-access" {
				if _, _, e := f.s.startEEPROM(request{actor: "grant", data: body, ctx: t.Context()}); e == nil {
					t.Fatal("unscoped read")
				}
				return
			}
			start := func(doc object) string { return text(child(f.call(t, "flash-target", doc, 202), "task"), "id") }
			id := start(body)
			if kind == "cancel" {
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					t.Fatal("not active")
				}
				f.call(t, "task-cancel", object{"id": id}, 200)
			}
			task := f.waitJob(t, id)
			if start(body) != id || reads.Load() > 1 {
				t.Fatal("replayed read")
			}
			switch kind {
			case "changed", "bad-digest", "wrong-expected", "unknown", "cancel":
				if task["state"] == "completed" || kind == "changed" && reads.Load() > 0 || kind == "cancel" && task["state"] != "cancelled" {
					t.Fatalf("unexpected receipt: %v", task)
				}
				return
			}
			if task["state"] != "completed" || child(task, "result")["serial"] != "FIRST-0" {
				t.Fatalf("bad read: %v", task)
			}
			if strings.HasPrefix(kind, "read") {
				want := map[string]any{
					"read-medium": "eeprom:SSD", "read-unset": "eeprom-unset",
					"read-unrecognized": "eeprom-unrecognized",
				}[kind]
				if child(task, "result")["priority_source"] != want || reads.Load() != 1 || writes.Load() != 0 {
					t.Fatalf("unexpected boot medium on original identity receipt: %v", task["result"])
				}
				return
			}
			save := maps.Clone(body)
			save["action"], save["read_id"], save["field"], save["value"], save["request_id"] = "eeprom-save", id, "mac", "02:00:00:00:00:AF", randomID()
			switch kind {
			case "serial":
				save["field"], save["value"] = "serial", "SECOND-0"
			case "busy":
				save["field"], save["value"] = "serial", "BOARD-1"
				f.call(t, "flash-target", save, 409)
				return
			case "invalid":
				save["value"] = "ff:ff:ff:ff:ff:ff"
				f.call(t, "flash-target", save, 400)
				return
			}
			sid := start(save)
			outcome := f.waitJob(t, sid)
			if start(save) != sid || writes.Load() != 1 || (outcome["state"] == "completed") != (kind != "bad-verify") {
				t.Fatalf("bad save: %v", outcome)
			}
			save["request_id"] = randomID()
			f.call(t, "flash-target", save, 409)
			if writes.Load() != 1 {
				t.Fatal("stale request executed")
			}
		})
	}
}

func loaderFixture(t *testing.T) string {
	dir := t.TempDir()
	families := object{}
	for _, f := range []string{"k1", "k3"} {
		g := object{"protocol": stationflash.K3RAM}
		for _, key := range []string{"fsbl", "uboot", "usb2_uboot"} {
			name := f + "-" + key
			raw := []byte("simulator-" + name)
			digest := sha256.Sum256(raw)
			if e := os.WriteFile(filepath.Join(dir, name), raw, 0600); e != nil {
				t.Fatal(e)
			}
			g[key] = object{"file": name, "sha256": hex.EncodeToString(digest[:])}
		}
		if f == "k1" {
			g["protocol"] = stationflash.K1NOR
			g = object{"nor": g}
		}
		families[f] = g
	}
	path := filepath.Join(dir, "manifest.json")
	b, _ := json.Marshal(object{"version": 1, "families": families})
	if e := os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
	return path
}

func bootUSB(family string) object {
	chip := map[string]string{"k1": "K1", "k3": "K3"}[family]
	c := testUSB(42, "")
	c["mode"], c["preparable"], c["supported"] = "bootrom", true, true
	c["profile"] = object{"id": "auto-spacemit-gpt-v1", "chip_family": family, "identity": nil,
		"bootrom_identity": object{"version-IC": chip, "version-brom": "1.0"},
		"storages":         []any{object{"id": "active", "label": "Active storage", "layout_source": "spacemit-gpt", "size_getvar": "__decklab_gpt_capacity", "sector_size": 512, "sparse": true, "partitions": nil}}}
	return c
}
func preparedLoader(m object) object {
	materials := child(m, "boot_materials")
	profile := maps.Clone(child(m, "profile"))
	steps := []any{}
	for _, key := range []string{"fsbl", "uboot"} {
		f := child(materials, key)
		steps = append(steps, object{"kind": "stage", "path": f["path"], "sha256": f["sha256"]}, object{"kind": "continue"})
	}
	profile["ram_loader_protocol"], profile["prepare"] = materials["protocol"], steps
	return profile
}

func TestOfflineManagedIdentityProfile(t *testing.T) {
	path, program := os.Getenv("DECKLAB_TEST_RAM_MANIFEST"), os.Getenv("DECKLAB_TEST_FLASH_EXECUTOR")
	if path == "" || program == "" {
		t.Skip("installed flash materials not specified")
	}
	for _, tc := range []struct {
		name, family string
		usb2         bool
	}{{"k1", "k1", true}, {"k3", "k3", false}, {"k3-usb2", "k3", true}} {
		t.Run(tc.name, func(t *testing.T) {
			family := tc.family
			base := t.TempDir()
			work := filepath.Join(base, "cache", "plan-12345678")
			if e := os.MkdirAll(work, 0700); e != nil {
				t.Fatal(e)
			}
			materials, e := stationflash.LoadMaterials(path)
			if e != nil {
				t.Fatal(e)
			}
			bundle, e := materials.Stage(t.Context(), base, work, family, "identity", tc.usb2, nil)
			if e != nil {
				t.Fatal(e)
			}
			target := bootUSB(family)
			profile := child(target, "profile")
			q := flashBinding(randomID(), randomID(), "", child(target, "device"), profile)
			q["boot_materials"], q["workspace"], q["mode"], q["max_cache_bytes"] = bundle, work, "partitions", 800<<20
			out, e := stationflash.Executor(program, base)(t.Context(), "nor-read-profile", q, nil)
			if e != nil {
				t.Fatal(e)
			}
			if e = stationflash.ValidateLoader(t.Context(), base, work, profile, out, bundle); e != nil {
				t.Fatalf("profile: %v, %v", e, stationflash.Public(out))
			}
		})
	}
}

type usbReaderFixture struct {
	family, scenario  string
	preferUSB3        bool
	initial, prepared atomic.Bool
	loads, reads      atomic.Int32
}

// The USB backend may lowercase the descriptor while the K3 loader
// reports BOARD-1 verbatim from the EEPROM on the new bus.
func relocatedUSBFixture(device object) {
	device["port_path"], device["usb_serial"], device["usb_instance"] = []int{2, 3}, "board-1", "000000000000000a"
}

func (sim *usbReaderFixture) executor(t *testing.T) stationflash.Execute {
	return func(ctx context.Context, op string, q object, ev stationflash.EventSink) (object, error) {
		switch op {
		case "discover":
			if sim.initial.Load() {
				if q["probe"] == true {
					return singleUSB(testUSB(23, "BOARD-1")), nil
				}
				return singleUSB(testUSB(23, "")), nil
			}
			if !sim.prepared.Load() {
				return singleUSB(bootUSB(sim.family)), nil
			}
			if strings.HasPrefix(sim.scenario, "ss-") {
				d := testUSB(43, "")
				if q["probe"] == true {
					d = testUSB(43, "BOARD-1")
					child(d, "profile")["ram_loader_protocol"] = stationflash.K3RAM
				}
				relocatedUSBFixture(child(d, "device"))
				if sim.scenario == "ss-reattached" {
					child(d, "device")["usb_instance"] = "000000000000000b"
				}
				d["usb_link_speed"] = 4
				if sim.scenario == "ss-stale" {
					// The final scan contradicts the earlier SuperSpeed event.
					d["usb_link_speed"] = 3
				}
				return singleUSB(d), nil
			}
			if q["probe"] == true {
				return singleUSB(testUSB(43, "BOARD-1")), nil
			}
			if sim.scenario == "changed" {
				return singleUSB(testUSB(44, "")), nil
			}
			if sim.scenario == "duplicate" {
				return object{"devices": []any{testUSB(43, ""), testUSB(44, "")}}, nil
			}
			return singleUSB(testUSB(43, "")), nil
		case "nor-read-profile":
			if q["mode"] != "partitions" || q["board_serial"] != "" {
				t.Error("unexpected profile request")
			}
			path := text(child(q, "boot_materials", "uboot"), "path")
			if (filepath.Base(filepath.Dir(path)) == "usb2") != (sim.family == "k3" && !sim.preferUSB3) {
				t.Error("unexpected loader")
			}
			p := preparedLoader(q)
			if sim.scenario == "tamper" {
				p["prepare"].([]any)[0].(object)["path"] = path
			}
			return p, nil
		case "prepare":
			sim.loads.Add(1)
			if limit, ok := ctx.Deadline(); !ok || time.Until(limit) > 2*time.Minute || time.Until(limit) < time.Minute {
				t.Error("identity loader needs its own short preparation deadline")
			}
			if sim.scenario == "timeout" {
				return nil, context.DeadlineExceeded
			}
			if sim.scenario == "cancel-loader" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			if (q["skip_usb3"] == true) == sim.preferUSB3 || q["identity_only"] != (sim.family == "k3") || sim.family == "k1" && q["mode"] != "partitions" {
				t.Error("wrong RAM profile")
			}
			sim.prepared.Store(true)
			id := object{"version-IC": strings.ToUpper(sim.family), "version-bootloader": "U-Boot 2025-seriald-ram"}
			if sim.family == "k1" {
				id["version-bootloader"] = "U-Boot 2025-decklab-k1-nor"
			}
			d := child(testUSB(43, ""), "device")
			if strings.HasPrefix(sim.scenario, "ss-") {
				relocatedUSBFixture(d)
				id["serialno"], id["eeprom-serial"] = "BOARD-1", "BOARD-1"
				if sim.scenario == "ss-missing" {
					delete(id, "eeprom-serial")
				}
				if err := ev(object{"event": "usb-link", "usb_link_speed": 4}); err != nil {
					return nil, err
				}
			}
			if sim.scenario == "moves" {
				d["port_path"] = []int{2, 3}
			}
			if sim.scenario == "old" {
				d["usb_address"] = 42
			}
			if sim.scenario == "unverified" {
				id["version-bootloader"] = "other"
			}
			return object{"final_checked": true, "prepared": true, "final_device": d, "final_identity": id, "write_result": "not-started"}, nil
		case "eeprom-identity":
			sim.reads.Add(1)
			if !sim.prepared.Load() || q["field"] != nil || child(q, "device")["usb_address"] != float64(43) {
				t.Error("read used a stale connection")
			}
			if sim.scenario == "wrong" || sim.scenario == "ss-swapped" {
				return fakeContents("WRONG-1"), nil
			}
			result := fakeContents("BOARD-1")
			if sim.scenario == "ss-ok" {
				result["priority_source"] = "eeprom:SSD"
			}
			return result, nil
		}
		return nil, errors.New("unexpected operation")
	}
}

func TestEEPROMReaderTransition(t *testing.T) {
	for _, kind := range []string{"k1", "legacy", "timeout", "cancel-loader", "ss-ok", "ss-stale", "ss-reattached", "ss-missing", "ss-swapped", "ss-forced", "fallback", "forced", "port", "tamper", "moves", "old", "unverified", "changed", "duplicate"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			sim := &usbReaderFixture{scenario: kind, family: "k3"}
			if kind == "k1" {
				sim.family = kind
			}
			f.s.config.Loaders = loaderFixture(t)
			sim.preferUSB3 = kind != "k1" && kind != "legacy" && kind != "forced" && kind != "port" && kind != "ss-forced"
			if kind == "forced" || kind == "ss-forced" {
				f.s.config.K3USBSpeed = "usb2"
			}
			if kind == "port" {
				f.s.config.USB2Ports = "5.1, 1.2.3"
			}
			f.s.config.FlashFlags = func(context.Context) map[string]bool {
				return map[string]bool{"eeprom_identity": true, "k3_usb_speed": kind != "legacy"}
			}
			f.s.config.Flash = sim.executor(t)
			target := f.discoverOne(t)
			req := object{"target_id": target["id"], "target_generation": target["generation"], "action": "eeprom-read", "request_id": randomID()}
			id := text(child(f.call(t, "flash-target", req, 202), "task"), "id")
			if kind == "cancel-loader" {
				for deadline := time.Now().Add(3 * time.Second); sim.loads.Load() == 0; {
					if time.Now().After(deadline) {
						t.Fatal("loader did not start")
					}
					time.Sleep(10 * time.Millisecond)
				}
				f.call(t, "task-cancel", object{"id": id, "target_id": target["id"]}, 200)
			}
			ret := f.waitJob(t, id)
			if kind == "timeout" || kind == "cancel-loader" {
				result := child(ret, "result")
				if kind == "timeout" && !strings.Contains(text(ret, "error"), "临时加载器超时") ||
					kind == "cancel-loader" && ret["state"] != "cancelled" ||
					result["cleanup_confirmed"] != true || result["write_result"] != "not-started" || result["serial"] != nil {
					t.Errorf("unsafe stop after loader: %v", ret)
				}
			}
			pass := kind == "legacy" || kind == "k1" || kind == "ss-ok" || kind == "forced" || kind == "port" || kind == "fallback"
			if kind == "ss-ok" {
				result := child(ret, "result")
				if result["previous_usb_endpoint"] != "1.2.3" || result["previous_target_generation"] != target["generation"] || stationflash.PhysicalPort(child(result, "usb")) != "2-3" || result["serial"] != "BOARD-1" {
					t.Errorf("missing relocation receipt: %v", ret)
				}
				compact, failed := stationapi.MCPTaskResult(ret)
				got := child(compact, "task", "result")
				if failed || got["serial"] != "BOARD-1" || got["mac"] != result["mac"] || got["priority_source"] != "eeprom:SSD" ||
					got["target_generation"] != result["target_generation"] {
					t.Fatal("MCP did not preserve the identity from the same read", compact)
				}
			}
			if pass != (ret["state"] == "completed") || (pass || kind == "ss-swapped") != (sim.reads.Load() == 1) || (kind == "tamper") != (sim.loads.Load() == 0) {
				t.Fatalf("loads %d reads %d, result %v %v", sim.loads.Load(), sim.reads.Load(), ret["state"], ret["error"])
			}
			if pass && child(ret, "result")["target_generation"] == target["generation"] {
				t.Error("old generation retained")
			}
			if text(child(f.call(t, "flash-target", req, 202), "task"), "id") != id {
				t.Fatal("replayed")
			}
			f.waitCacheClean(t)
		})
	}
}
func (f *apiFixture) waitCacheClean(t *testing.T) {
	t.Helper()
	for i := 0; i < 100; i++ {
		paths, e := os.ReadDir(filepath.Join(f.s.flashRoot(), "cache"))
		if e == nil && len(paths) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("workspace not removed")
}

func TestOfflineManagedRAMProfile(t *testing.T) {
	path, program := os.Getenv("DECKLAB_TEST_RAM_MANIFEST"), os.Getenv("DECKLAB_TEST_FLASH_EXECUTOR")
	if path == "" || program == "" {
		t.Skip("installed RAM materials not specified")
	}
	materials, e := stationflash.LoadMaterials(path)
	if e != nil {
		t.Fatal(e)
	}
	for _, entry := range []struct{ family, mode, op, protocol string }{{"k1", "ram-boot", "ram-boot-profile", stationflash.K1Boot}, {"k3", "nor", "nor-read-profile", stationflash.K3RAM}} {
		t.Run(entry.family, func(t *testing.T) {
			base := t.TempDir()
			work := filepath.Join(base, "cache", "plan-abcd1234")
			if e := os.MkdirAll(work, 0700); e != nil {
				t.Fatal(e)
			}
			bundle, e := materials.Stage(t.Context(), base, work, entry.family, entry.mode, false, nil)
			if e != nil {
				t.Fatal(e)
			}
			dev := bootUSB(entry.family)
			p := child(dev, "profile")
			q := flashBinding(randomID(), randomID(), "BOARD-1", child(dev, "device"), p)
			q["workspace"], q["max_cache_bytes"], q["mode"], q["boot_materials"] = work, 800<<20, "partitions", bundle
			out, e := stationflash.Executor(program, base)(t.Context(), entry.op, q, nil)
			if e != nil {
				t.Fatal(e)
			}
			if out["ram_loader_protocol"] != entry.protocol {
				t.Fatal("unexpected loader protocol")
			}
			if e = stationflash.ValidateLoader(t.Context(), base, work, p, out, bundle); e != nil {
				t.Fatal(e)
			}
		})
	}
}
