//go:build decklab_registry_slice

package stationcore

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationusb"
)

func downloadCompanion(port string) string {
	tree, err := stationusb.LinuxTopology(stationusb.LinuxRoot)
	if err != nil {
		return ""
	}
	return strings.Replace(tree.CompanionHint(port), "-", ".", 1)
}

func (s *Station) usbStatus(r request) (object, error) {
	if r.path == "usb-throughput" {
		return stationusb.LinuxThroughput(r.ctx), nil
	}
	tree, e := stationusb.LinuxTopology(stationusb.LinuxRoot)
	if e != nil {
		return object{"available": false, "buses": []object{}, "recorded": []object{}, "physical": []object{}, "reason": "无法读取控制机的 USB 拓扑。"}, nil
	}
	rows, _ := s.views()
	slices.SortFunc(rows, func(a, b view) int { return cmp.Compare(a.key(), b.key()) })
	for p, state := range s.discoverADB(r.ctx, rows, tree.ADB) {
		tree.Nodes[p]["adb_state"] = state
	}
	flash := s.usbFlashPresence(r.ctx)
	recorded := []object{}
	for _, v := range rows {
		snapshot := s.snapshot(v, false)
		w := s.usbWiringSnapshot(v, snapshot, flash[v.serial()])
		for _, kind := range []string{"serial", "adb", "flash"} {
			ob := child(w, kind)
			p := text(ob, "path")
			if p == "" {
				continue
			}
			state := text(ob, "state")
			binding := usbBinding(snapshot, kind, state)
			if n := tree.Nodes[p]; ob["current"] == true && n != nil && s.current(v) {
				if id, _ := stationusb.Device(p); id.Known() && id == tree.Generations[p] {
					n["bindings"] = append(n["bindings"].([]object), binding)
					continue
				}
			}
			if v.serial() != "" {
				binding["path"] = p
				if state != "registered" {
					binding["state"] = "last_verified"
				}
				recorded = append(recorded, binding)
			}
		}
	}
	if len(s.config.ExcludedSerial) != 0 {
		ports := map[string]string{}
		for _, port := range s.config.ExcludedSerial {
			if dev, err := filepath.EvalSymlinks(port); err == nil {
				ports[port] = serialUSBPath(dev, "")
			}
		}
		s.hideSerialUSB(tree.Buses, ports)
	}
	return object{"available": true, "buses": tree.Buses, "recorded": recorded, "physical": stationusb.Physical(tree.Buses, false, tree.Groups), "port_protocols": tree.Protocols}, nil
}
