//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"decklab/mcp-gateway/internal/stationflash"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"
)

func TestCapabilitiesCompanionPath(t *testing.T) {
	doc := object{"last_verified_serial": "BOARD"}
	item := object{"present": true, "serial": "", "eeprom_identity_supported": true,
		"usb": object{"port_path": []any{json.Number("4"), json.Number("2"), json.Number("1")}}}
	ports := func(path string) ([][]int, error) {
		if path != "4-2.1" {
			t.Fatal(path)
		}
		return [][]int{{4, 2, 1}, {5, 2, 3}}, nil
	}
	for key, value := range (object{"present": false, "serial": "BOARD", "eeprom_identity_supported": false, "usb": object{}}) {
		row := maps.Clone(item)
		row[key] = value
		discoveryHints(row, doc, func(string) ([][]int, error) { t.Fatal("ineligible hint", key); return nil, nil })
	}
	discoveryHints(item, doc, func(string) ([][]int, error) { return [][]int{{4, 2, 1}}, nil })
	if item["usb_companion_path"] != nil || item["last_verified_serial"] != "BOARD" {
		t.Fatal(item)
	}
	discoveryHints(item, doc, ports)
	if !slices.Equal(item["usb_companion_path"].([]int), []int{5, 2, 3}) || item["serial"] != "" {
		t.Fatal(item)
	}
}

func TestK3NORWorkspaceWithoutGPT(t *testing.T) {
	for _, tc := range []struct {
		name, reason    string
		ram, partitions bool
	}{
		{"independent-nor", "live-gpt-unavailable", true, true},
		{"unknown-loader", "live-gpt-unavailable", false, false},
		{"invalid-layout", "live-layout-invalid", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := apiStation(t, false)
			f.s.config.Flash = func(_ context.Context, op string, q object, _ stationflash.EventSink) (object, error) {
				if op != "discover" {
					t.Errorf("capabilities unexpectedly requested %s", op)
				}
				if q["probe"] != true {
					return singleUSB(testUSB(20, "")), nil
				}
				d := testUSB(20, "BOARD-1")
				delete(d, "inspection")
				d["reason"], d["modes"] = tc.reason, []any{"full"}
				if tc.ram {
					child(d, "profile")["ram_loader_protocol"] = stationflash.K3RAM
				}
				return singleUSB(d), nil
			}
			target := f.discoverOne(t)
			q := usbParams(target)
			f.call(t, "flash-target", q, 200)
			caps := f.call(t, "flash-capabilities?serial=BOARD-1&target_id="+text(q, "target_id")+"&target_generation="+text(q, "target_generation"), nil, 200)
			modes, _ := caps["modes"].([]any)
			if !slices.Contains(modes, any("full")) || slices.Contains(modes, any("partitions")) != tc.partitions || caps["readback_supported"] != false {
				t.Fatal("unexpected capabilities", caps)
			}
		})
	}
}

func TestCapabilitiesStorageWorkspace(t *testing.T) {
	f := apiStation(t, false)
	params := f.diskSetup(t, func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
		switch op {
		case "nor-read-profile":
			return child(q, "profile"), nil
		case "snapshot-nor":
			return norFixture(q, false)
		case "storage-inventory":
			return diskInventoryFixture(), nil
		default:
			t.Errorf("unexpected operation %q", op)
			return nil, context.Canceled
		}
	})
	endpoint := "flash-capabilities?serial=BOARD-1&target_id=" + text(params, "target_id") + "&target_generation=" + text(params, "target_generation")
	check := func(route string, data object, role string, status int) object {
		t.Helper()
		raw, e := json.Marshal(data)
		if e != nil {
			t.Fatal(e)
		}
		method := "POST"
		if data == nil {
			method = "GET"
			raw = nil
		}
		r, e := http.NewRequest(method, f.server.URL+"/api/"+route, bytes.NewReader(raw))
		if e != nil {
			t.Fatal(e)
		}
		r.Header.Set("X-DeckLab-Owner", "0")
		if role != "unnamed" {
			r.Header.Set("X-DeckLab-Collaborator", `{"id":"1234567890abcdef","name":"Demo"}`)
		}
		if role != "operator" {
			r.Header.Set("X-DeckLab-Flash-Maintainer", "1")
			r.Header.Set("X-DeckLab-Flash-All", "1")
		}
		if role == "connection" {
			r.Header.Set("X-DeckLab-Connection", f.a.id)
		}
		res, e := f.client.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		var out object
		if e = json.NewDecoder(res.Body).Decode(&out); e != nil || res.StatusCode != status {
			t.Fatalf("%s %s got %d want %d: %v %v", role, route, res.StatusCode, status, e, out["error"])
		}
		return out
	}
	for _, caps := range []object{f.call(t, endpoint, nil, 200), check(endpoint, nil, "maintainer", 200)} {
		if caps["nor_workspace_supported"] != true || caps["storage_inventory_supported"] != true || caps["storage_inventory_preferred"] != true || caps["storage_inventory_only"] != false {
			t.Fatal(caps)
		}
	}
	readonly := check(endpoint, nil, "operator", 200)
	if readonly["nor_workspace_supported"] != false || readonly["storage_inventory_only"] != true || readonly["storage_inventory_preferred"] == true {
		t.Fatal(readonly)
	}
	delete(params, "inventory_only")
	params["temporary_snapshot"] = true
	for _, role := range []string{"operator", "unnamed", "connection"} {
		check("task-start", params, role, 403)
	}
	for _, key := range []string{"serial", "target_generation"} {
		stale := maps.Clone(params)
		stale[key] = randomID()
		check("task-start", stale, "maintainer", 409)
	}
	missing := maps.Clone(params)
	delete(missing, "serial")
	check("task-start", missing, "maintainer", 409)
	id := text(child(check("task-start", params, "maintainer", 202), "task"), "id")
	live := child(f.waitingWorkspace(t, id), "flash")
	if child(live, "nor_before") == nil || child(live, "storage_inventory") == nil {
		t.Fatal("workspace not attached")
	}
	f.call(t, "task-cancel", object{"id": id}, 200)
	if f.waitJob(t, id)["state"] != "cancelled" {
		t.Fatal("cancelled workspace still running")
	}
}
