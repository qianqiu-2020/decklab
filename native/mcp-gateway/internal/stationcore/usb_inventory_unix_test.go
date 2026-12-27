//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationusb"
)

func TestDeviceUSBPresence(t *testing.T) {
	f := apiStation(t, false)
	s := f.s
	v, e := s.selectView("", f.a.serial(), f.a.id)
	if e != nil {
		t.Fatal(e)
	}
	proof := object{"verified": true, "serial": v.serial(), "source": "eeprom", "target_generation": "old"}
	p := usbPresence{Path: "1-5.8", Mode: "loader", Verified: true, Connected: true, Connection: v.connection(), SpeedMbps: 5000, Seen: 1234, Evidence: proof}
	snapshot := s.snapshot(v, false)
	s.applyUSB(v, snapshot, p)
	w := child(snapshot, "usb_wiring")
	if child(w, "flash")["current"] != true || child(w, "serial")["current"] != true || snapshot["flash_mode_current"] != "loader" || child(snapshot, "serial_evidence")["verified"] != true {
		t.Fatal(w, snapshot["serial_evidence"])
	}
	p.Connection = "old"
	s.applyUSB(v, snapshot, p)
	flash := child(child(snapshot, "usb_wiring"), "flash")
	if flash["state"] != "last_verified" || flash["current"] != false || flash["speed_mbps"] != nil || snapshot["flash_mode_current"] != "" || child(snapshot, "serial_evidence")["verified"] != false || proof["verified"] != true {
		t.Fatal("reused retired connection", flash)
	}
	p.Ambiguous = true
	d := s.snapshot(v, false)
	s.applyUSB(v, d, p)
	if child(child(d, "usb_wiring"), "flash")["state"] != "ambiguous" || child(d, "serial_evidence")["verified"] != false {
		t.Fatal("duplicate live observations")
	}
	if reply := s.inventory(t.Context(), false, true); len(child(reply["devices"].([]object)[0], "usb_wiring")) != 0 {
		t.Fatal("connection-only grant received board links")
	}
	for _, p := range []string{"usb-topology", "usb-throughput"} {
		if status, _, _ := s.handle(request{ctx: t.Context(), path: p}); status != 403 {
			t.Fatal("usb endpoint unexpectedly available", p, status)
		}
	}
}
func TestUSBTopologyADBProof(t *testing.T) {
	f := apiStation(t, false)
	s := f.s
	view, e := s.selectView("", f.a.serial(), f.a.id)
	if e != nil {
		t.Fatal(e)
	}
	gen := stationusb.Instance{Node: 1, Address: 7, Vendor: 2, Product: 3}
	calls := 0
	listing := "demo device usb:2-1 transport_id:44\n"
	s.config.ADB = &stationadb.Client{
		Generation: func(string) stationusb.Instance { return gen },
		Listing:    func(context.Context) (string, error) { calls++; return listing, nil },
		Identify: func(context.Context, string) (stationadb.Device, error) {
			return stationadb.Device{Serial: view.serial(), BootID: "abcdef01-0123-4567-89ab-0123456789ab"}, nil
		},
	}
	r, _ := s.views()
	ports := map[string]stationusb.Instance{"2-1": gen}
	for range 2 {
		states := s.discoverADB(t.Context(), r, ports)
		if states["2-1"] != "device" {
			t.Fatal(states)
		}
	}
	if calls != 1 || f.a.verifiedADB.Load() == nil || view.b.rememberedADB() != "2-1" {
		t.Fatal("observation was lost or repeated", calls, f.a.verifiedADB.Load(), view.b.rememberedADB())
	}
	observed := func() object { return child(s.usbWiringSnapshot(view, s.snapshot(view, false), usbPresence{}), "adb") }
	if observed()["current"] != true {
		t.Fatal(observed())
	}
	gen.Node++
	if d := observed(); d["current"] != false || d["state"] != "last_verified" {
		t.Fatal("changed USB device still verified", d)
	}
	listing += "second device usb:2-2 transport_id:45\n"
	s.discoverADB(t.Context(), r, map[string]stationusb.Instance{"2-1": gen, "2-2": gen})
	if observed()["current"] == true || f.a.verifiedADB.Load() != nil {
		t.Fatal("ambiguous ADB identity", observed())
	}
}

func TestMacTopologyRechecksGenerationAfterDiscovery(t *testing.T) {
	f := apiStation(t, false)
	channel := &simulatedCommand{}
	f.s.config.ADB = channel.client()
	for _, replaced := range []bool{false, true} {
		count := 0
		var n object
		read := func(context.Context) (*stationusb.MacTree, error) {
			count++
			gen := f.s.config.ADB.Generation("2-3")
			if replaced && count > 1 {
				gen.Node++
			}
			n = object{"path": "2-3", "bindings": []object{}, "children": []object{}}
			return &stationusb.MacTree{Nodes: map[string]object{"2-3": n}, Instances: map[string]stationusb.Instance{"2-3": gen},
				Buses: []object{{"bus": 2, "children": []object{n}}}, ADB: map[string]stationusb.Instance{"2-3": gen}}, nil
		}
		out := f.s.macTopology(t.Context(), read)
		if out["available"] != true || count != 2 {
			t.Fatal(out, count)
		}
		active := n["bindings"].([]object)
		history := out["recorded"].([]object)
		if replaced {
			if len(active) != 0 || len(history) != 1 || history[0]["state"] != "last_verified" || n["adb_state"] != nil {
				t.Fatal(out)
			}
		} else if len(active) != 1 || active[0]["serial"] != "BOARD-1" || active[0]["kind"] != "adb" || n["adb_state"] != "device" || len(history) != 0 {
			t.Fatal(out)
		}
	}
	if channel.probes.Load() != 1 {
		t.Fatal("same generation should reuse the fresh snapshot")
	}
}

func TestADBPriorReceiptSurvivesToolRemoval(t *testing.T) {
	f := apiStation(t, false)
	channel := &simulatedCommand{sent: make(chan string, 1)}
	f.s.config.ADB = channel.client()
	args := f.serialArgs(t)
	args["kind"] = "adb-command"
	first := f.call(t, "task-start", args, 202)["task"].(object)
	f.waitJob(t, text(first, "id"))
	f.s.config.ADB = nil
	if got := f.call(t, "task-start", args, 202)["task"].(object); got["id"] != first["id"] {
		t.Fatal(got)
	}
	args["request_id"] = "new-adb-command"
	f.call(t, "task-start", args, 503)
	if channel.count.Load() != 1 {
		t.Fatal("reissued command")
	}
}
