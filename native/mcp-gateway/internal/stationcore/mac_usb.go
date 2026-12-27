//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"cmp"
	"context"
	"slices"

	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

func macSnapshot(tree *stationusb.MacTree) *usbSnapshot {
	return &usbSnapshot{
		mac:   tree,
		nodes: tree.Nodes, serial: tree.SerialPorts, callouts: macCallouts(tree),
		warnings: macSerialWarnings(tree),
		adb:      tree.ADB, sessions: tree.Sessions,
		device: tree.Device, companion: tree.CompanionHint,
	}
}

func (s *Station) macTopology(ctx context.Context, read func(context.Context) (*stationusb.MacTree, error)) object {
	unavailable := object{"available": false, "platform": "darwin", "buses": []object{}, "physical": []object{}, "recorded": []object{}, "reason": "无法读取控制机的 USB 拓扑。"}
	// A port must remain the same live connection across the registry read.
	// Do not infer an identity from an old label or from a USB descriptor.
	rows, _ := s.views()
	tree, err := read(ctx)
	if err != nil || ctx.Err() != nil {
		return unavailable
	}
	slices.SortFunc(rows, func(a, b view) int { return cmp.Compare(a.key(), b.key()) })
	if len(tree.ADB) > 0 && s.config.ADB.Ready() && s.registry != nil {
		prior := tree.ADB
		states := s.discoverADB(ctx, rows, prior)
		// Discovery may wait for the server or a board. Do not bind a state
		// to the new device that reused its connector while we waited.
		tree, err = read(ctx)
		if err != nil || ctx.Err() != nil {
			return unavailable
		}
		for path, state := range states {
			if node := tree.Nodes[path]; node != nil && prior[path].Known() && prior[path] == tree.ADB[path] {
				node["adb_state"] = state
			}
		}
	}
	snap := macSnapshot(tree)
	flash := s.flashPresence(ctx, snap)
	recorded := []object{}
	for _, v := range rows {
		snapshot := s.snapshot(v, false)
		if v.live() {
			dev := v.a.port.Device
			n := tree.Nodes[snap.serialPath(v.a)]
			if n != nil && !s.serialHidden(dev) && !s.controlPortExcluded(dev) && stationuart.Attached(s.config.Directory, v.a.port) && s.current(v) {
				state := "unidentified"
				if v.serial() != "" {
					state = "identified"
				} else if v.byPort() || v.a.controllerReady() {
					state = "connected"
				}
				binding := usbBinding(snapshot, "serial", state)
				n["bindings"] = append(n["bindings"].([]object), binding)
				n["serial_state"] = "connected"
			}
		}
		if v.serial() == "" {
			continue
		}
		w := s.usbWiringWithSnapshot(v, snapshot, flash[v.serial()], snap)
		for _, kind := range []string{"adb", "flash"} {
			observation := child(w, kind)
			path := text(observation, "path")
			if path == "" {
				continue
			}
			state := text(observation, "state")
			binding := usbBinding(snapshot, kind, state)
			if n := tree.Nodes[path]; n != nil && observation["current"] == true && s.current(v) {
				n["bindings"] = append(n["bindings"].([]object), binding)
			} else {
				binding["path"] = path
				if state != "registered" {
					binding["state"] = "last_verified"
				}
				recorded = append(recorded, binding)
			}
		}
	}
	s.hideSerialUSB(tree.Buses, tree.SerialPorts)
	return object{"available": true, "platform": "darwin", "throughput_scope": "payload", "buses": tree.Buses, "physical": stationusb.Physical(tree.Buses, false, nil), "recorded": recorded, "port_protocols": tree.Protocols}
}
