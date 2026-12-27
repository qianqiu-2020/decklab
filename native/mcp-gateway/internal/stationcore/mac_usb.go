//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"cmp"
	"context"
	"slices"

	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

func (s *Station) macTopology(ctx context.Context, read func(context.Context) (*stationusb.MacTree, error)) object {
	// A port must remain the same live connection across the registry read.
	// Do not infer an identity from an old label or from a USB descriptor.
	rows, _ := s.views()
	tree, err := read(ctx)
	if err != nil || ctx.Err() != nil {
		return object{"available": false, "platform": "darwin", "buses": []object{}, "physical": []object{}, "recorded": []object{}, "reason": "无法读取控制机的 USB 拓扑。"}
	}
	slices.SortFunc(rows, func(a, b view) int { return cmp.Compare(a.key(), b.key()) })
	for _, v := range rows {
		if !v.live() {
			continue
		}
		dev := v.a.port.Device
		n := tree.Nodes[tree.SerialPorts[dev]]
		if n == nil || s.serialHidden(dev) || s.controlPortExcluded(dev) || !stationuart.Attached(s.config.Directory, v.a.port) || !s.current(v) {
			continue
		}
		state := "unidentified"
		if v.serial() != "" {
			state = "identified"
		} else if v.byPort() || v.a.controllerReady() {
			state = "connected"
		}
		binding := usbBinding(s.snapshot(v, false), "serial", state)
		n["bindings"] = append(n["bindings"].([]object), binding)
		n["serial_state"] = "connected"
	}
	s.hideSerialUSB(tree.Buses, tree.SerialPorts)
	return object{"available": true, "platform": "darwin", "buses": tree.Buses, "physical": stationusb.Physical(tree.Buses, false, nil), "recorded": []object{}}
}
