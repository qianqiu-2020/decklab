package stationusb

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationuart"
)

type LinuxTree struct {
	Buses       []node
	Nodes       map[string]node
	Generations map[string]Instance
	ADB         map[string]Instance
	Protocols   map[string]int
	Groups      map[string]string
}

func position(path string) []int {
	parts := strings.FieldsFunc(path, func(c rune) bool { return c == '-' || c == '.' })
	out := make([]int, len(parts))
	for i, p := range parts {
		out[i], _ = strconv.Atoi(p)
	}
	return out
}

func LinuxTopology(root string) (*LinuxTree, error) {
	observed, e := stationuart.ReadLinuxUSB(root)
	if e != nil {
		return nil, e
	}
	buses := map[uint]node{}
	t := &LinuxTree{[]node{}, map[string]node{}, map[string]Instance{}, map[string]Instance{}, map[string]int{}, map[string]string{}}
	slices.SortFunc(observed.Buses, func(i, j stationuart.LinuxUSBBus) int { return cmp.Compare(i.Bus, j.Bus) })
	for _, b := range observed.Buses {
		bus := node{"bus": b.Bus, "driver": b.Driver, "speed_mbps": b.SpeedMbps, "children": []node{}}
		buses[b.Bus] = bus
		t.Buses = append(t.Buses, bus)
	}
	slices.SortFunc(observed.Devices, func(a, b stationuart.LinuxUSBDevice) int { return slices.Compare(position(a.Path), position(b.Path)) })
	for _, d := range observed.Devices {
		p := d.Path
		if !ValidPath(p) {
			continue
		}
		parent := buses[uint(position(p)[0])]
		if dot := strings.LastIndexByte(p, '.'); dot >= 0 {
			parent = t.Nodes[p[:dot]]
		}
		if parent == nil {
			continue
		}
		g := d.Generation
		gen := Instance{g[0], g[1], g[2], g[3]}
		n := node{"path": p, "speed_mbps": d.SpeedMbps, "product": d.Product, "connector": d.Connector, "hub_ports": int(d.HubPorts), "revision": d.Revision, "network": d.Network, "billboard": d.Billboard, "drivers": d.Drivers, "device_number": gen.Address, "instance": gen.Key(), "usb_id": fmt.Sprintf("%04x:%04x", gen.Vendor, gen.Product), "bindings": []node{}, "children": []node{}}
		parent["children"] = append(children(parent), n)
		t.Nodes[p] = n
		t.Generations[p] = gen
		if d.ADB {
			t.ADB[p] = gen
		}
	}
	names, peer := map[string]string{}, map[string]string{}
	locations, connectors := map[string][]string{}, map[string][]string{}
	facts := func(name, iface, prefix string, speed float64, count int, isRoot bool) {
		var rate int
		for _, v := range []int{5000, 480, 12} {
			if speed >= float64(v) {
				rate = v
				break
			}
		}
		if rate == 0 {
			return
		}
		for port := 1; port <= min(count, 255); port++ {
			suffix := strconv.Itoa(port)
			p, portName := prefix+suffix, name+"-port"+suffix
			t.Protocols[p] = rate
			names[portName] = p
			dir := filepath.Join(root, iface, portName)
			if path, e := filepath.EvalSymlinks(filepath.Join(dir, "peer")); e == nil {
				peer[p] = filepath.Base(path)
			}
			if !isRoot {
				continue
			}
			if c, e := filepath.EvalSymlinks(filepath.Join(dir, "connector")); e == nil && connectorPort.MatchString(filepath.Base(c)) {
				connectors[c] = append(connectors[c], p)
			} else if readAttr(dir, "connect_type") == "hotplug" {
				loc := strings.ToLower(readAttr(dir, "location"))
				if loc != "0x80000000" && firmwarePort.MatchString(loc) {
					locations[loc] = append(locations[loc], p)
				}
			}
		}
	}
	for _, b := range observed.Buses {
		if b.SpeedMbps != nil {
			base := fmt.Sprint(b.Bus)
			facts("usb"+base, base+"-0:1.0", base+"-", *b.SpeedMbps, int(b.Ports), true)
		}
	}
	for path, n := range t.Nodes {
		if ports(n) > 0 {
			facts(path, path+":1.0", path+".", n["speed_mbps"].(float64), ports(n), false)
		}
	}
	t.joinRoots(names, peer, locations)
	promote := func(a, b string) {
		speed := max(t.Protocols[a], t.Protocols[b])
		t.Protocols[a], t.Protocols[b] = speed, speed
	}
	for a, b := range t.Groups {
		promote(a, b)
	}
	for path, other := range peer {
		if p := names[other]; p != "" {
			promote(path, p)
		}
	}
	for _, paths := range connectors {
		var rate int
		for _, p := range paths {
			rate = max(rate, t.Protocols[p])
		}
		for _, p := range paths {
			t.Protocols[p] = rate
		}
	}
	return t, nil
}

var connectorPort = regexp.MustCompile(`^port[0-9]+$`)
var firmwarePort = regexp.MustCompile(`^0x8000[0-9a-f]{4}$`)

func readAttr(dir, k string) string {
	b, _ := os.ReadFile(filepath.Join(dir, k))
	return strings.TrimSpace(string(b))
}

func (t *LinuxTree) joinRoots(names, peer map[string]string, locations map[string][]string) {
	root := func(p string) bool {
		n := t.Nodes[p]
		return !strings.Contains(p, ".") && ports(n) > 0 && field(n, "connector") == ""
	}
	join := func(a, b string) {
		if slices.Compare(position(a), position(b)) > 0 {
			a, b = b, a
		}
		t.Groups[a], t.Groups[b] = a, a
	}
	for a, key := range peer {
		b := names[key]
		if root(a) && root(b) && (names[peer[b]] == "" || names[peer[b]] == a) {
			join(a, b)
		}
	}
	// A firmware location alone cannot prove that two hubs are companions.
	// Require matching hub layouts on opposite speed branches as well.
	for _, paths := range locations {
		if len(paths) != 2 {
			continue
		}
		a, b := paths[0], paths[1]
		if !root(a) || !root(b) || peer[a] != "" || peer[b] != "" || t.Groups[a] != "" || t.Groups[b] != "" || (t.Protocols[a] >= 5000) == (t.Protocols[b] >= 5000) {
			continue
		}
		layout := Physical([]node{{"children": []node{t.Nodes[a], t.Nodes[b]}}}, false, map[string]string{a: a, b: a})
		if len(layout) == 1 && layout[0]["slots"] != nil {
			join(a, b)
		}
	}
}

// CompanionHint returns the other speed branch of an occupied hub socket.
// The layout is a search hint. It cannot establish a device's identity.
func (t *LinuxTree) CompanionHint(path string) string {
	if !ValidPath(path) || t.Nodes[path] == nil {
		return ""
	}
	for _, hub := range Physical(t.Buses, false, t.Groups) {
		slots, _ := hub["slots"].([]node)
		for _, slot := range slots {
			if field(slot, "device_path") != path {
				continue
			}
			paths, _ := slot["paths"].([]string)
			if len(paths) == 2 && slices.Contains(paths, path) {
				for _, other := range paths {
					if other != path && t.Nodes[other] == nil && ValidPath(other) {
						return other
					}
				}
			}
		}
	}
	return ""
}
