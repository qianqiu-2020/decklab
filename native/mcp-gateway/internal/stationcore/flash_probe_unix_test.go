//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

func testUSB(address int, serial string) object {
	usb := object{"port_path": []int{1, 2, 3}, "vendor_id": 0x361c, "product_id": 0x1001, "usb_address": address}
	b := object{"device": usb, "mode": "loader", "usb_link_speed": 3}
	if serial != "" {
		maps.Copy(b, object{"profile": object{"id": "auto-spacemit-gpt-v1", "chip_family": "k3", "storages": []any{object{"id": "active", "label": "Active storage", "layout_source": "spacemit-gpt", "size_getvar": "__decklab_gpt_capacity", "sector_size": 512, "partitions": []any{}}}},
			"identity": object{"serialno": serial, "eeprom-serial": serial}, "serial": serial, "serial_source": "eeprom", "strong_serial": true, "supported": true, "inspection": object{"storages": []any{object{"verify": true}}}})
	}
	return b
}
func singleUSB(d object) object { return object{"devices": []any{d}} }
func (f *apiFixture) discoverOne(t *testing.T) object {
	t.Helper()
	scan := f.call(t, "flash-discover", nil, 200)
	list := scan["targets"].([]any)
	if len(list) != 1 {
		t.Fatalf("unexpected devices: %d", len(list))
	}
	return list[0].(object)
}
func usbParams(target object) object {
	return object{"target_id": target["id"], "target_generation": target["generation"], "serial": target["serial"]}
}
func TestProbeUSBEcho(t *testing.T) {
	for _, kind := range []string{"ok", "ambiguous", "changed", "shape", "wrong-id", "unknown-cleanup"} {
		t.Run(kind, func(t *testing.T) {
			f := pendingStation(t)
			var peer testPort
			if kind == "ambiguous" {
				peer = virtualPort(t, f.s.config.Directory, "neighbor")
				if err := f.s.Scan(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			var calls atomic.Int32
			var address atomic.Int32
			address.Store(42)
			const serial = "DEMO-USB-01"
			f.s.config.FlashFlags = func(context.Context) map[string]bool {
				return map[string]bool{"eeprom_identity": true, "custom_fastboot_sequence": true}
			}
			f.s.config.Flash = func(ctx context.Context, op string, m object, _ stationflash.EventSink) (object, error) {
				if op != "discover" {
					t.Errorf("unexpected operation %s", op)
				}
				if m["probe"] == false {
					return singleUSB(testUSB(int(address.Load()), "")), nil
				}
				calls.Add(1)
				dev := testUSB(42, serial)
				switch kind {
				case "changed":
					dev = testUSB(43, serial)
				case "shape":
					child(dev, "profile")["path"] = "other"
				case "wrong-id":
					child(dev, "identity")["eeprom-serial"] = "OTHER"
				case "unknown-cleanup":
					return nil, &stationflash.Failure{CleanupUnknown: true, Status: 503, Message: "mock"}
				default:
					marker := "decklab-link-" + text(m, "link_token")
					if len(marker) != 29 {
						t.Errorf("invalid nonce length %d", len(marker))
					}
					f.v.feed(t, "WARNING: "+marker[:9])
					f.v.feed(t, marker[9:]+"\n")
					if kind == "ambiguous" {
						peer.feed(t, marker+"\n")
					}
					dev["link_sent"] = true
				}
				return singleUSB(dev), nil
			}
			target := f.discoverOne(t)
			if target["eeprom_identity_supported"] != true || target["serial"] != "" {
				t.Fatalf("unexpected unbound capability %v", target)
			}
			want := map[string]int{"ok": 200, "ambiguous": 409, "changed": 409, "wrong-id": 409, "shape": 502, "unknown-cleanup": 503}[kind]
			result := f.call(t, "flash-target", usbParams(target), want)
			if kind == "ambiguous" && result["error"] != stationflash.ConsoleAmbiguous {
				t.Fatalf("expected multiple echoes, got %v", result)
			}
			if calls.Load() != 1 || f.s.echo.active.Load() {
				t.Fatal("unexpected dispatch or pending echo")
			}
			if kind != "ok" {
				if f.a.board != nil {
					t.Fatal("failed probe attached console")
				}
				if kind == "unknown-cleanup" {
					holds, e := f.s.registry.Probe(t.Context(), stationtask.FlashProbe{Action: "holds", TargetID: text(target, "id")})
					if e != nil || len(*holds.Holds) != 1 {
						t.Fatal("lost uncertain resource", e)
					}
				}
				return
			}
			probed := child(result, "target")
			if probed["serial"] != serial || child(probed, "console_link")["state"] != "linked" || child(probed, "serial_evidence")["verified"] != true || f.a.serial() != serial {
				t.Fatalf("missing link: %#v / %s", probed, f.a.serial())
			}
			if c := child(result, "capabilities"); c["supported"] != true || c["readback_supported"] != true || c["custom_fastboot_sequence"] != true {
				t.Errorf("missing capability: %v", c)
			}
			path := "flash-capabilities?target_id=" + text(target, "id") + "&target_generation=" + text(target, "generation")
			c := f.call(t, path, nil, 200)
			if c["board_serial"] != serial {
				t.Fatal("stale identity")
			}
			f.call(t, path+"&serial=OTHER", nil, 403)
			f.expect(t, "")
			address.Store(43)
			newTarget := f.discoverOne(t)
			if newTarget["serial"] != "" || newTarget["generation"] == probed["generation"] || newTarget["last_verified_serial"] != serial || child(newTarget, "serial_evidence")["verified"] == true {
				t.Fatal("address reused identity")
			}
			f.call(t, "flash-target", usbParams(probed), 409)
			if calls.Load() != 1 {
				t.Fatal("probed stale generation")
			}
		})
	}
}
func TestUSBProbeAfterSwappingBoardOnSameConsole(t *testing.T) {
	f := apiStation(t, true)
	original := f.a.serial()
	f.s.config.Flash = func(ctx context.Context, op string, m object, _ stationflash.EventSink) (object, error) {
		if op != "discover" {
			t.Errorf("unexpected operation %s", op)
		}
		if m["probe"] == false {
			return singleUSB(testUSB(20, "")), nil
		}
		dev := testUSB(20, "OTHER-BOARD")
		f.v.feed(t, "WARNING: decklab-link-"+text(m, "link_token")+"\n")
		dev["link_sent"] = true
		return singleUSB(dev), nil
	}
	target := f.discoverOne(t)
	result := f.call(t, "flash-target", usbParams(target), 409)
	if result["error"] != stationflash.ConsoleMismatch || original == "" || f.a.serial() != original {
		t.Fatalf("unexpected mismatch result %v, console %q", result, f.a.serial())
	}
	if again := f.discoverOne(t); again["serial"] != "" || again["supported"] == true {
		t.Fatalf("conflict attached a flash target: %v", again)
	}
	f.call(t, "switch-mode", f.switchBody(), 200)
}

func TestSwitchReportsUSBRecoveryBlocker(t *testing.T) {
	f := apiStation(t, true)
	f.s.config.Flash = func(ctx context.Context, op string, m object, _ stationflash.EventSink) (object, error) {
		if m["probe"] == false {
			return singleUSB(testUSB(20, "")), nil
		}
		return nil, &stationflash.Failure{CleanupUnknown: true, Status: 503, Message: "mock"}
	}
	target := f.discoverOne(t)
	failed := f.call(t, "flash-target", usbParams(target), 503)
	original := f.a.serial()
	blocked := f.call(t, "switch-mode", f.switchBody(), 423)
	if text(failed, "task_id") == "" || blocked["blocking_task_id"] != failed["task_id"] || original == "" || f.a.serial() != original {
		t.Fatalf("wrong recovery reference: %v / %v", failed, blocked)
	}
}

func TestProbeUSBKnown(t *testing.T) {
	f := apiStation(t, true)
	serial := f.a.serial()
	var wrong atomic.Bool
	f.s.config.Flash = func(ctx context.Context, op string, m object, _ stationflash.EventSink) (object, error) {
		if m["probe"] == false {
			return singleUSB(testUSB(20, "")), nil
		}
		if wrong.Load() {
			return singleUSB(testUSB(20, "OTHER-BOARD")), nil
		}
		return singleUSB(testUSB(20, serial)), nil
	}
	initial := f.discoverOne(t)
	result := f.call(t, "flash-target", usbParams(initial), 200)
	known := child(result, "target")
	if known["serial"] != serial {
		t.Fatalf("missing board %s", serial)
	}
	wrong.Store(true)
	f.call(t, "flash-target", usbParams(known), 409)
	wrong.Store(false)
	f.call(t, "flash-target", usbParams(known), 200)
}
func TestUSBScanCoalescing(t *testing.T) {
	f := pendingStation(t)
	var count atomic.Int32
	start := make(chan struct{})
	finish := make(chan struct{})
	f.s.config.Flash = func(ctx context.Context, op string, m object, _ stationflash.EventSink) (object, error) {
		if count.Add(1) == 1 {
			close(start)
			select {
			case <-finish:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return singleUSB(testUSB(42, "")), nil
	}
	var wg sync.WaitGroup
	rows := make([][]flashRow, 7)
	for index := range rows {
		wg.Go(func() {
			x, err := f.s.scanFlash(t.Context(), index == 6)
			if err != nil {
				t.Errorf("scan %d: %v", index, err)
			}
			rows[index] = x
		})
		if index == 0 {
			<-start
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := f.s.scanFlash(ctx, false); !errors.Is(e, context.Canceled) {
		t.Error(e)
	}
	time.Sleep(70 * time.Millisecond)
	close(finish)
	wg.Wait()
	if count.Load() != 2 || !reflect.DeepEqual(rows[0], rows[4]) || len(rows[0]) != 1 || rows[0][0].ID != rows[6][0].ID {
		t.Fatal(count.Load())
	}
}
func TestFlashProofExpires(t *testing.T) {
	sn := "DEMO-93"
	row := flashRow{Serial: &sn, Generation: "a", Present: true, Document: json.RawMessage(`{}`)}
	doc := object{"mode": "loader", "serial_evidence": object{"target_generation": "a", "serial": sn, "verified": true, "source": "eeprom"}}
	if serialProof(row, doc, true)["verified"] != true || serialProof(row, doc, false)["verified"] != false {
		t.Fatal("stale proof")
	}
	doc["mode"] = "bootrom"
	if serialProof(row, doc, true)["verified"] != false {
		t.Fatal("cross-mode proof")
	}
}
