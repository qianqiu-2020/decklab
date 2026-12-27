//go:build darwin || linux

package stationusb

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationuart"
)

// SerialPorts links a callout to its nearest USB device, not to a sibling
// interface or the hub. It is private to the collector.
type MacTree struct {
	Buses       []node
	Nodes       map[string]node
	SerialPorts map[string]string
}

// Common bridges can be recognised even before a BSD serial client appears.
// This hint must never select a reader, driver or board.
func serialBridge(id string) bool {
	switch id {
	case "1a86:7523", "1a86:55d4", "10c4:ea60", "10c4:ea70", "067b:2303",
		"0403:6001", "0403:6010", "0403:6011", "0403:6014", "0403:6015":
		return true
	}
	return false
}

func MacTopology(r io.Reader) (*MacTree, error) {
	roots, err := macControllers(r)
	if err != nil {
		return nil, err
	}
	tree := &MacTree{Nodes: map[string]node{}, SerialPorts: map[string]string{}}
	seen := map[int]bool{}
	for _, root := range roots {
		bus := root.bus()
		if bus == 0 || seen[bus] {
			return nil, errMacInventory
		}
		seen[bus] = true
		b := node{"bus": bus, "children": []node{}}
		if err := tree.walk(root, b, bus); err != nil {
			return nil, err
		}
		tree.Buses = append(tree.Buses, b)
	}
	slices.SortFunc(tree.Buses, func(a, b node) int { return cmp.Compare(a["bus"].(int), b["bus"].(int)) })
	return tree, nil
}

func (tree *MacTree) walk(parent macEntry, owner node, bus int) error {
	path := field(owner, "path")
	for _, entry := range parent.children {
		branch := owner
		vendor, product := entry.number("idVendor"), entry.number("idProduct")
		if vendor >= 0 && product >= 0 && entry.number("bInterfaceClass") < 0 &&
			(entry.number("bDeviceClass") >= 0 || entry.number("USB Address") >= 0) {
			// Match libusb on both sides of the macOS 26 port key change.
			// PortNumber may describe the connector, not the bus hop.
			port := cmp.Or(entry.port("PortNum"), parent.port("usb-port-number", "port"))
			if port == 0 || vendor > 65535 || product > 65535 || entry.bus() != bus {
				return errMacInventory
			}
			prefix := path + "."
			if path == "" {
				prefix = strconv.Itoa(bus) + "-"
			}
			p := prefix + strconv.Itoa(port)
			if tree.Nodes[p] != nil || !ValidPath(p) {
				return errMacInventory
			}
			id := fmt.Sprintf("%04x:%04x", vendor, product)
			branch = node{"path": p, "usb_id": id, "hub_ports": 0, "children": []node{}, "bindings": []node{}}
			if name := strings.Join(strings.Fields(entry.values["USB Product Name"]), " "); name != "" && len(name) <= 256 {
				branch["product"] = name
			}
			if n := entry.number("USB Address"); n > 0 && n <= 127 {
				branch["device_number"] = n
			}
			if path == "" {
				if c := parent.port("usb-c-port-number", "UsbCPortNumber"); c > 0 {
					branch["connector"] = strconv.Itoa(c)
				}
			}
			// USBSpeed is tIOUSBHostConnectionSpeed, not Device Speed.
			if speed := entry.number("USBSpeed"); speed > 0 && speed <= 6 {
				branch["speed_mbps"] = [...]float64{0, 12, 1.5, 480, 5000, 10000, 20000}[speed]
			}
			if entry.number("bDeviceClass") == 9 {
				branch["hub"] = true
			}
			if serialBridge(id) {
				branch["serial_state"] = "no_callout"
			}
			owner["children"] = append(children(owner), branch)
			tree.Nodes[p] = branch
		} else if path != "" && entry.number("bInterfaceClass") == 2 && entry.number("bInterfaceSubClass") == 2 && owner["serial_state"] == nil {
			owner["serial_state"] = "no_callout"
		}
		if dev := entry.values["IOCalloutDevice"]; stationuart.MacCallout(dev) && field(branch, "path") != "" {
			if previous := tree.SerialPorts[dev]; previous != "" && previous != field(branch, "path") {
				return errMacInventory
			}
			tree.SerialPorts[dev] = field(branch, "path")
			branch["serial_state"] = "unbound"
		}
		if err := tree.walk(entry, branch, bus); err != nil {
			return err
		}
	}
	return nil
}
