//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
)

// Start with neither a UART nor a directory record, like a new workstation.
func directUSBFixture(t *testing.T) *apiFixture {
	t.Helper()
	s := newTestStation(t, Options{Base: stationTestBase(t), Directory: t.TempDir(), Loaders: loaderFixture(t)})
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	return &apiFixture{s: s, server: server, client: &http.Client{Timeout: 5 * time.Second}}
}

func configureDirectUSB(t *testing.T, f *apiFixture, family, feature string) *usbReaderFixture {
	t.Helper()
	sim := &usbReaderFixture{family: family, scenario: "direct"}
	if family == "k3" {
		sim.scenario = "ss-ok"
		sim.preferUSB3 = true
	}
	f.s.config.FlashFlags = func(context.Context) map[string]bool {
		return map[string]bool{feature: true, "k3_usb_speed": true, "k1_disk_inventory": true, "k1_disk_write": true, "custom_fastboot_sequence": true}
	}
	underlying := sim.executor(t)
	f.s.config.Flash = func(ctx context.Context, op string, q object, ev stationflash.EventSink) (object, error) {
		d, e := underlying(ctx, op, q, ev)
		if e == nil && op == "discover" && sim.prepared.Load() && family == "k1" && q["probe"] == true {
			b := d["devices"].([]any)[0].(object)
			child(b, "profile")["chip_family"] = "k1"
			child(b, "profile")["identity"] = object{"version-IC": "K1", "version-bootloader": "U-Boot 2025-decklab-k1-nor", "eeprom-serial": "BOARD-1", "serialno": "BOARD-1"}
		}
		return d, e
	}
	return sim
}

func TestDirectUSBWithoutUART(t *testing.T) {
	for _, family := range []string{"k1", "k3"} {
		for _, feature := range []string{"legacy", "eeprom_identity_read", "eeprom_identity"} {
			t.Run(family+"-"+feature, func(t *testing.T) {
				f := directUSBFixture(t)
				sim := configureDirectUSB(t, f, family, feature)
				target := f.discoverOne(t)
				initial := f.call(t, "flash-target", usbParams(target), 200)
				caps := child(initial, "capabilities")
				if caps["supported"] == true || caps["eeprom_identity_write_supported"] != (feature == "eeprom_identity") {
					t.Fatalf("unexpected initial capabilities: %v", caps)
				}
				req := object{"target_id": target["id"], "target_generation": target["generation"], "action": "eeprom-read", "request_id": randomID()}
				if feature == "legacy" {
					if caps["eeprom_identity_supported"] == true {
						t.Fatal("unsupported reader")
					}
					f.call(t, "flash-target", req, 409)
					return
				}
				if caps["reason"] != "board-identity-read-required" {
					t.Fatalf("cannot advance from BootROM: %v", caps)
				}
				id := text(child(f.call(t, "flash-target", req, 202), "task"), "id")
				end := f.waitJob(t, id)
				result := child(end, "result")
				if end["state"] != "completed" || result["serial"] != "BOARD-1" || result["target_generation"] == target["generation"] {
					t.Fatal(end)
				}
				if text(child(f.call(t, "flash-target", req, 202), "task"), "id") != id || sim.loads.Load() != 1 || sim.reads.Load() != 1 {
					t.Fatal("read replayed")
				}
				next := object{"target_id": result["target_id"], "target_generation": result["target_generation"]}
				verified := f.call(t, "flash-target", next, 200)
				c := child(verified, "capabilities")
				if c["supported"] != true || c["storage_inventory_supported"] != true || child(verified, "target")["serial"] != "BOARD-1" || c["board_serial"] != "BOARD-1" || c["can_upload"] != true {
					t.Fatalf("direct mode blocked: %v", verified)
				}
				if feature == "eeprom_identity_read" {
					f.call(t, "flash-target", object{"target_id": result["target_id"], "target_generation": result["target_generation"], "action": "eeprom-save", "request_id": randomID(), "read_id": id, "field": "serial", "value": "OTHER-1"}, 409)
				}
				f.waitCacheClean(t)
			})
		}
	}
}
