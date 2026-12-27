//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"fmt"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
	"golang.org/x/sys/unix"
)

// Entries must name both the serial client and its nearest USB device in a
// single inventory. Never substitute a descriptor, remembered path or label.
func macCallouts(tree *stationusb.MacTree) map[string]string {
	out := make(map[string]string, len(tree.SerialPorts))
	for dev, path := range tree.SerialPorts {
		gen, client := tree.Instances[path], tree.CalloutIDs[dev]
		if client != 0 && gen.Known() && stationuart.MacCallout(dev) && stationusb.ValidPath(path) {
			out[dev] = fmt.Sprintf("%d:%d:%d", client, gen.Node, gen.Address)
		}
	}
	return out
}

func macObservations(tree *stationusb.MacTree) map[string]observedCallout {
	instances := macCallouts(tree)
	out := make(map[string]observedCallout, len(tree.SerialPorts))
	for dev, path := range tree.SerialPorts {
		key, controller := tree.ControllerCandidate(dev)
		out[dev] = observedCallout{
			instance: instances[dev], usbPath: path, usbInterface: tree.CalloutInterfaces[dev],
			controllerID: key, controller: controller,
		}
	}
	return out
}

func macRescueAttachment(tree *stationusb.MacTree, p stationuart.Port) *stationtask.RescueAttachment {
	id := p.Identity
	instance := macCallouts(tree)[p.Device]
	if id == [3]uint64{} || instance == "" {
		return nil
	}
	tty := fmt.Sprintf("%d:%d:%x:%x", id[0], id[1], unix.Major(id[2]), unix.Minor(id[2]))
	return stationtask.NewRescueAttachment(p.Key, p.Device, tree.SerialPorts[p.Device], tty, instance)
}
