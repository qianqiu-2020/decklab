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
	// CalloutIDs describe the serial clients. Instances describe their
	// physical USB parents. Neither identifier survives re-enumeration.
	CalloutIDs map[string]uint64
	Instances  map[string]Instance
	ADB        map[string]Instance
	// libusb uses the device sessionID, not the IORegistryEntryID.
	Sessions   map[string]uint64
	adbPaths   map[string]string
	Protocols  map[string]int
	companions map[string]string
}

func (tree *MacTree) Device(path string) (Instance, float64) {
	speed, _ := tree.Nodes[path]["speed_mbps"].(float64)
	return tree.Instances[path], speed
}

// ADBPath accepts only a location or bus path from the host USB backend.
// Neither ADB serial strings nor descriptor serials identify a cable.
func (tree *MacTree) ADBPath(address string) string {
	if path := tree.adbPaths[address]; tree.ADB[path].Known() {
		return path
	}
	return ""
}

func (tree *MacTree) addAddress(address, path string) {
	if _, duplicate := tree.adbPaths[address]; duplicate {
		tree.adbPaths[address] = ""
		return
	}
	tree.adbPaths[address] = path
}

// The two logical ports of a USB-C connector can have different hop
// numbers. Use the explicit port properties even if one branch is empty.
// Never infer a companion by adding one to an address or by reading speed.
func (tree *MacTree) rootPorts(root macEntry, bus int) {
	type port struct {
		path string
		rate int
	}
	ports := map[int][]port{}
	for _, entry := range root.children {
		number := entry.port("usb-port-number", "port")
		connector := entry.port("usb-c-port-number", "UsbCPortNumber")
		hs, ss := entry.number("UsbProtocol (2.0)") == 1, entry.number("UsbProtocol (3.x)") == 1
		if number == 0 || entry.bus() != bus || hs == ss || entry.number("idVendor") >= 0 {
			continue
		}
		path := fmt.Sprintf("%d-%d", bus, number)
		rate := 480
		if ss {
			rate = 5000
		}
		tree.Protocols[path] = rate
		if connector > 0 {
			ports[connector] = append(ports[connector], port{path, rate})
		}
	}
	for _, pair := range ports {
		if len(pair) != 2 || pair[0].rate == pair[1].rate || pair[0].path == pair[1].path {
			continue
		}
		a, b := pair[0].path, pair[1].path
		tree.companions[a], tree.companions[b] = b, a
		tree.Protocols[a], tree.Protocols[b] = 5000, 5000
	}
}

// CompanionHint only shortens the delay before an independent UART check.
func (tree *MacTree) CompanionHint(path string) string {
	if !ValidPath(path) || tree.Nodes[path] == nil {
		return ""
	}
	if peer := tree.companions[path]; peer != "" && tree.Nodes[peer] == nil {
		return peer
	}
	return hubCompanion(tree.Buses, tree.Nodes, nil, path)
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
	tree := &MacTree{
		Nodes: map[string]node{}, SerialPorts: map[string]string{},
		CalloutIDs: map[string]uint64{}, Instances: map[string]Instance{}, ADB: map[string]Instance{},
		Sessions: map[string]uint64{}, adbPaths: map[string]string{},
		Protocols: map[string]int{}, companions: map[string]string{},
	}
	seen := map[int]bool{}
	for _, root := range roots {
		bus := root.bus()
		if bus == 0 || seen[bus] {
			return nil, errMacInventory
		}
		seen[bus] = true
		tree.rootPorts(root, bus)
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
			// The macOS ADB backend prints the location as decimal followed
			// by literal 'X'. Its optional libusb backend uses zero-based buses.
			if loc, ok := entry.location(); ok && loc != 0 {
				tree.addAddress(fmt.Sprintf("usb:%dX", loc), p)
			}
			_, suffix, _ := strings.Cut(p, "-")
			tree.addAddress(fmt.Sprintf("usb:%d-%s", bus-1, suffix), p)
			if session := entry.unsigned("sessionID"); session != 0 {
				tree.Sessions[p] = session
			}
			if name := strings.Join(strings.Fields(entry.values["USB Product Name"]), " "); name != "" && len(name) <= 256 {
				branch["product"] = name
			}
			if n := entry.number("USB Address"); n > 0 && n <= 127 {
				branch["device_number"] = n
				gen := Instance{Node: entry.registryID(), Address: uint64(n), Vendor: uint64(vendor), Product: uint64(product)}
				if gen.Known() {
					tree.Instances[p] = gen
					branch["instance"] = gen.Key()
				}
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
				if n := entry.port("bNbrPorts"); n > 0 {
					branch["hub_ports"] = n
				}
				if revision := entry.number("bcdDevice"); revision >= 0 && revision <= 65535 {
					branch["revision"] = fmt.Sprintf("%04x", revision)
				}
			}
			if serialBridge(id) {
				branch["serial_state"] = "no_callout"
			}
			owner["children"] = append(children(owner), branch)
			tree.Nodes[p] = branch
		} else if path != "" && entry.number("bInterfaceClass") == 2 && entry.number("bInterfaceSubClass") == 2 && owner["serial_state"] == nil {
			owner["serial_state"] = "no_callout"
		} else if path != "" && entry.number("bInterfaceClass") == 0xff &&
			entry.number("bInterfaceSubClass") == 0x42 && entry.number("bInterfaceProtocol") == 1 {
			if gen := tree.Instances[path]; gen.Known() {
				tree.ADB[path] = gen
			}
		}
		if dev := entry.values["IOCalloutDevice"]; stationuart.MacCallout(dev) && field(branch, "path") != "" {
			if previous := tree.SerialPorts[dev]; previous != "" {
				return errMacInventory
			}
			tree.SerialPorts[dev] = field(branch, "path")
			if id := entry.registryID(); id != 0 {
				tree.CalloutIDs[dev] = id
			}
			branch["serial_state"] = "unbound"
		}
		if err := tree.walk(entry, branch, bus); err != nil {
			return err
		}
	}
	return nil
}
