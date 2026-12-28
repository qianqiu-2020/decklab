//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
)

// The public HTTP policy is covered in stationweb. Supply the authenticated
// collector headers here so every poll and replay runs as the original agent.
func asUSBMaintainer(t *testing.T, f *apiFixture) string {
	t.Helper()
	_, grant, err := f.s.grants.Issue(t.Context(), stationaccess.GrantRequest{Scope: "all", Role: "maintainer", Name: "USB demo"})
	if err != nil {
		t.Fatal(err)
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-DeckLab-Owner", "0")
		r.Header.Set("X-DeckLab-Actor", grant.Actor)
		r.Header.Set("X-DeckLab-Grant-Generation", strconv.FormatInt(grant.Generation, 10))
		r.Header.Set("X-DeckLab-Maintainer-Scope", "all")
		r.Header.Set("X-DeckLab-Flash-Maintainer", "1")
		r.Header.Set("X-DeckLab-Flash-All", "1")
		f.s.ServeHTTP(w, r)
	}))
	t.Cleanup(f.server.Close)
	return grant.Actor
}

func TestUnboundUSBMaintainer(t *testing.T) {
	for _, family := range []string{"k1", "k3"} {
		for _, feature := range []string{"legacy", "eeprom_identity_read", "eeprom_identity"} {
			t.Run(family+"-"+feature, func(t *testing.T) {
				f := directUSBFixture(t)
				actor := asUSBMaintainer(t, f)
				sim := configureDirectUSB(t, f, family, feature)
				target := f.discoverOne(t)
				if target["serial"] != "" || target["eeprom_identity_supported"] != (feature != "legacy") || target["eeprom_identity_write_supported"] != false || target["custom_fastboot_sequence"] != false {
					t.Fatalf("bad discovery: %v", target)
				}
				a := object{"target_id": target["id"], "target_generation": target["generation"]}
				c := child(f.call(t, "flash-target", a, 200), "capabilities")
				path := "flash-capabilities?target_id=" + text(target, "id")
				f.call(t, path, nil, 403)
				current := f.call(t, path+"&target_generation="+text(target, "generation"), nil, 200)
				for _, cap := range []object{c, current} {
					if cap["supported"] != false || cap["can_upload"] != false || cap["eeprom_identity_supported"] != (feature != "legacy") || cap["eeprom_identity_write_supported"] != false {
						t.Fatal(cap)
					}
				}
				body := maps.Clone(a)
				body["action"], body["request_id"] = "eeprom-read", randomID()
				for k, bad := range (object{"serial": "OTHER", "execution_lease": object{}, "target_generation": randomID(), "action": "eeprom-save"}) {
					changed := maps.Clone(body)
					changed[k] = bad
					f.call(t, "flash-target", changed, map[string]int{"serial": 409, "execution_lease": 403, "target_generation": 409, "action": 403}[k])
				}
				if feature == "legacy" {
					f.call(t, "flash-target", body, 409)
					if sim.loads.Load() != 0 || sim.reads.Load() != 0 {
						t.Fatal("old executor invoked")
					}
					return
				}
				id := text(child(f.call(t, "flash-target", body, 202), "task"), "id")
				end := f.waitJob(t, id)
				result := child(end, "result")
				if end["state"] != "completed" || end["actor"] != actor || result["serial"] != "BOARD-1" || result["target_generation"] == target["generation"] {
					t.Fatal(end)
				}
				queried := child(f.call(t, "task?request_id="+text(body, "request_id")+"&target_id="+text(target, "id"), nil, 200), "task")
				if queried["id"] != id || child(f.call(t, "flash-target", body, 202), "task")["id"] != id || sim.loads.Load() != 1 || sim.reads.Load() != 1 {
					t.Fatal("read was repeated or lost")
				}
				next := object{"target_id": result["target_id"], "target_generation": result["target_generation"]}
				v := child(f.call(t, "flash-target", next, 200), "target")
				if v["serial"] != "BOARD-1" || child(v, "serial_evidence")["verified"] != true {
					t.Fatalf("missing serial: %v", v)
				}
				next["action"], next["request_id"] = "eeprom-read", randomID()
				f.call(t, "flash-target", next, 403)
				next["action"], next["serial"] = "eeprom-save", "BOARD-1"
				f.call(t, "flash-target", next, 403)
				f.waitCacheClean(t)
			})
		}
	}
}
