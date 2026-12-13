//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
)

func TestEEPROMMemberRead(t *testing.T) {
	for _, scenario := range []string{"known", "replacement", "wrong-result"} {
		t.Run(scenario, func(t *testing.T) {
			f := apiStation(t, false)
			var reads, probes atomic.Int32
			f.s.config.FlashFlags = fakeIdentityFlags
			f.s.config.Flash = func(_ context.Context, op string, m object, _ stationflash.EventSink) (object, error) {
				switch op {
				case "discover":
					serial := ""
					if m["probe"] == true {
						serial = "BOARD-1"
						if probes.Add(1) > 1 && scenario == "replacement" {
							serial = "BOARD-2"
						}
					}
					return singleUSB(testUSB(20, serial)), nil
				case "eeprom-identity":
					reads.Add(1)
					if m["field"] != nil || m["value"] != nil {
						t.Error("write requested")
					}
					if scenario == "wrong-result" {
						return fakeContents("BOARD-2"), nil
					}
					return fakeContents("BOARD-1"), nil
				default:
					t.Errorf("unexpected operation: %s", op)
					return nil, context.Canceled
				}
			}
			submit := func(data object, omit string, status int) object {
				t.Helper()
				raw, _ := json.Marshal(data)
				r := httptest.NewRequest("POST", "/api/flash-target", bytes.NewReader(raw))
				r.Header.Set("X-DeckLab-Owner", "0")
				r.Header.Set("X-DeckLab-Collaborator", `{"id":"1234567890abcdef","name":"Demo"}`)
				r.Header.Set("X-DeckLab-Flash-Maintainer", "1")
				r.Header.Set("X-DeckLab-Flash-All", "1")
				if omit != "" {
					r.Header.Del("X-DeckLab-" + omit)
				}
				w := httptest.NewRecorder()
				f.s.ServeHTTP(w, r)
				var out object
				if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil || w.Code != status {
					t.Fatalf("%q HTTP %d, want %d: %s (%v)", omit, w.Code, status, w.Body, e)
				}
				return out
			}
			target := f.discoverOne(t)
			body := object{"actor": "web", "target_id": target["id"], "target_generation": target["generation"], "action": "eeprom-read", "request_id": randomID()}
			submit(body, "", 403)
			known := child(f.call(t, "flash-target", usbParams(target), 200), "target")
			if known["serial"] != "BOARD-1" || child(known, "serial_evidence")["verified"] != true {
				t.Fatal("missing fixture identity")
			}
			for _, header := range []string{"Owner", "Collaborator", "Flash-Maintainer", "Flash-All"} {
				submit(body, header, 403)
			}
			for key, value := range (object{"action": "eeprom-save", "expected_serial": "BOARD-2", "serial": "BOARD-2", "target_generation": randomID()}) {
				invalid := maps.Clone(body)
				invalid[key] = value
				submit(invalid, "", map[string]int{"action": 403, "expected_serial": 400, "serial": 400, "target_generation": 409}[key])
			}
			id := text(child(submit(body, "", 202), "task"), "id")
			task := f.waitJob(t, id)
			if scenario == "known" {
				if task["state"] != "completed" || child(task, "result")["serial"] != "BOARD-1" ||
					child(submit(body, "", 202), "task")["id"] != id || reads.Load() != 1 {
					t.Fatal("verified read or idempotency failed", task)
				}
				return
			}
			result, _ := json.Marshal(task["result"])
			if task["state"] == "completed" || strings.Contains(string(result), "BOARD-2") ||
				reads.Load() != map[string]int32{"replacement": 0, "wrong-result": 1}[scenario] {
				t.Fatal("replaced board accessed or disclosed", task)
			}
		})
	}
}
