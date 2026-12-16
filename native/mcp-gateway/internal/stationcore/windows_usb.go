//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

type windowsTree struct {
	buses []object
	nodes map[string]object
}

func windowsNodes(in stationuart.WindowsUSBInventory) *windowsTree {
	tree := &windowsTree{[]object{}, map[string]object{}}
	roots := map[string]object{}
	for _, bus := range in.Buses {
		root := object{"bus": bus.Bus, "driver": bus.Driver, "hub_ports": bus.HubPorts, "speed_mbps": nil, "children": []object{}}
		roots[strconv.Itoa(bus.Bus)] = root
		tree.buses = append(tree.buses, root)
	}
	for _, d := range in.Devices {
		bus, _, _ := strings.Cut(d.Path, "-")
		parent := roots[bus]
		if dot := strings.LastIndexByte(d.Path, '.'); dot >= 0 {
			parent = tree.nodes[d.Path[:dot]]
		}
		if parent == nil || tree.nodes[d.Path] != nil || !stationusb.ValidPath(d.Path) {
			return nil
		}
		// Descriptor serials stay private. Only the generation and bindings
		// verified for this enumeration are returned to the browser.
		node := object{"path": d.Path, "device_number": d.DeviceNumber, "instance": d.Instance, "usb_id": d.USBID, "product": d.Product,
			"speed_mbps": d.SpeedMbps, "speed_label": d.SpeedLabel, "revision": d.Revision, "connector": d.Connector, "hub_ports": d.HubPorts,
			"network": d.Network, "billboard": d.Billboard, "drivers": d.Drivers, "bindings": []object{}, "children": []object{}}
		parent["children"] = append(parent["children"].([]object), node)
		tree.nodes[d.Path] = node
	}
	return tree
}

func windowsFlashMatch(d stationuart.WindowsUSBDevice, p usbPresence) bool {
	_, ports, ok := strings.Cut(p.Path, "-")
	_, actual, valid := strings.Cut(d.Path, "-")
	if !ok || !valid || actual != ports || !p.Verified {
		return false
	}
	vendor, product, ok := strings.Cut(d.USBID, ":")
	a, e1 := strconv.ParseUint(vendor, 16, 16)
	b, e2 := strconv.ParseUint(product, 16, 16)
	serial := text(p.Selector, "usb_serial")
	return ok && e1 == nil && e2 == nil && usbNumber(p.Selector, "usb_address") == int(d.DeviceNumber) &&
		usbNumber(p.Selector, "vendor_id") == int(a) && usbNumber(p.Selector, "product_id") == int(b) && (serial == "" || strings.EqualFold(serial, d.Serial))
}

func addWindowsBinding(node, binding object) {
	node["bindings"] = append(node["bindings"].([]object), binding)
}

type windowsInventory func(bool) (stationuart.WindowsUSBInventory, error)

func (s *Station) windowsTopology(ctx context.Context, read windowsInventory) object {
	in, e := read(true)
	tree := windowsNodes(in)
	if e != nil || tree == nil || len(tree.buses) == 0 {
		return object{"available": false, "platform": "windows", "buses": []object{}, "physical": []object{}, "recorded": []object{}, "reason": "无法读取控制机的 USB 拓扑。"}
	}
	flash := s.usbFlashPresence(ctx)
	recorded := []object{}
	rows, _ := s.views()
	online := map[string]view{}
	for _, v := range rows {
		snapshot := s.snapshot(v, false)
		serial := v.serial()
		if v.live() && s.current(v) {
			state := "unidentified"
			if serial != "" {
				online[serial] = v
				state = "identified"
			}
			if n := tree.nodes[in.SerialPorts[strings.ToUpper(v.a.port.Device)]]; n != nil {
				addWindowsBinding(n, usbBinding(snapshot, "serial", state))
			}
		}
		p := flash[serial]
		if serial == "" || p.Path == "" || p.Ambiguous {
			continue
		}
		match := ""
		for _, d := range in.Devices {
			if windowsFlashMatch(d, p) {
				if match != "" {
					match = ""
					break
				}
				match = d.Path
			}
		}
		if match != "" {
			addWindowsBinding(tree.nodes[match], usbBinding(snapshot, "flash", "verified"))
		} else {
			row := usbBinding(snapshot, "flash", "last_verified")
			row["path"] = p.Path
			recorded = append(recorded, row)
		}
	}
	if len(online) > 0 && s.config.ADB != nil {
		bindWindowsDebug(ctx, s.config.ADB, tree, in, read, func(serial string) object {
			v, ok := online[serial]
			if !ok || !s.current(v) {
				return nil
			}
			known, e := s.registry.Terminal(ctx, stationtask.TerminalRequest{Action: "identified", Serial: serial, ConnectionID: v.connection()})
			if e != nil || known.Changed == nil || !*known.Changed || !s.current(v) {
				return nil
			}
			return usbBinding(s.snapshot(v, false), "adb", "verified")
		})
	}
	s.hideSerialUSB(tree.buses, in.SerialPorts)
	return object{"available": true, "platform": "windows", "buses": tree.buses, "physical": stationusb.Physical(tree.buses, true, nil), "recorded": recorded, "port_protocols": in.PortProtocols}
}

type windowsADB struct{ state, endpoint string }

var windowsTransport = regexp.MustCompile("^[1-9][0-9]{0,19}$")

func debugRows(raw string) map[string]windowsADB {
	out := map[string]windowsADB{}
	counts := map[string]int{}
	endpoints := map[string]int{}
	for _, line := range strings.Split(raw, "\n") {
		cols := strings.Fields(line)
		if len(cols) < 2 || cols[1] != "device" && cols[1] != "offline" && cols[1] != "unauthorized" {
			continue
		}
		key := strings.ToUpper(cols[0])
		counts[key]++
		item := windowsADB{state: cols[1]}
		for _, v := range cols[2:] {
			if id, ok := strings.CutPrefix(v, "transport_id:"); ok {
				if item.endpoint != "" {
					counts[key]++
				}
				item.endpoint = id
				endpoints[id]++
			}
		}
		out[key] = item
	}
	for key, v := range out {
		if counts[key] != 1 || v.endpoint != "" && endpoints[v.endpoint] != 1 {
			delete(out, key)
		}
	}
	return out
}

func descriptors(in stationuart.WindowsUSBInventory) map[string]stationuart.WindowsUSBDevice {
	found := map[string]stationuart.WindowsUSBDevice{}
	for _, d := range in.Devices {
		key := strings.ToUpper(d.Serial)
		if key == "" {
			continue
		}
		if _, dup := found[key]; dup {
			found[key] = stationuart.WindowsUSBDevice{}
		} else {
			found[key] = d
		}
	}
	return found
}

// Device serial descriptors alone are not proof of USB transport or board
// identity. Confirm both sides again after querying the board's boot identity.
func bindWindowsDebug(ctx context.Context, client *stationadb.Client, tree *windowsTree, in stationuart.WindowsUSBInventory, read windowsInventory, confirm func(string) object) {
	if client.Listing == nil || client.ExtraUSB == nil || client.Identify == nil {
		return
	}
	unique := descriptors(in)
	if len(unique) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 16*time.Second)
	defer cancel()
	list, e := client.Listing(ctx)
	if e != nil {
		return
	}
	rows := debugRows(list)
	candidates := map[string]windowsADB{}
	for key, d := range unique {
		n := tree.nodes[d.Path]
		entry, ok := rows[key]
		if n == nil || !ok {
			continue
		}
		n["adb_state"] = entry.state
		if entry.state == "device" && windowsTransport.MatchString(entry.endpoint) && d.Instance != "" {
			candidates[key] = entry
		}
	}
	if len(candidates) == 0 {
		return
	}
	endpoints := func() map[string]int {
		ids, e := client.ExtraUSB(ctx)
		if e != nil {
			return nil
		}
		counts := map[string]int{}
		for _, id := range ids {
			counts[id]++
		}
		return counts
	}
	before := endpoints()
	matched := map[string][]string{}
	budget, stop := context.WithTimeout(ctx, 6*time.Second)
	defer stop()
	for key, entry := range candidates {
		if before[entry.endpoint] != 1 || budget.Err() != nil {
			continue
		}
		probe, end := context.WithTimeout(budget, 2*time.Second)
		facts, e := client.Identify(probe, entry.endpoint)
		end()
		if e == nil && facts.Serial != "" && stationadb.ValidBoot(facts.BootID) {
			matched[facts.Serial] = append(matched[facts.Serial], key)
		}
	}
	if len(matched) == 0 {
		return
	}
	fresh, e := client.Listing(ctx)
	if e != nil {
		return
	}
	current := debugRows(fresh)
	after := endpoints()
	observed, e := read(false)
	if e != nil || ctx.Err() != nil {
		return
	}
	still := descriptors(observed)
	for serial, keys := range matched {
		if len(keys) != 1 {
			continue
		}
		k := keys[0]
		d := unique[k]
		if current[k] != candidates[k] || after[candidates[k].endpoint] != 1 || still[k].Path != d.Path || still[k].Instance != d.Instance {
			continue
		}
		if binding := confirm(serial); binding != nil {
			addWindowsBinding(tree.nodes[d.Path], binding)
		}
	}
}
