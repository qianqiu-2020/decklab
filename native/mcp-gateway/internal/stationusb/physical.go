package stationusb

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type node = map[string]any

func children(n node) []node        { v, _ := n["children"].([]node); return v }
func ports(n node) int              { v, _ := n["hub_ports"].(int); return v }
func field(n node, k string) string { v, _ := n[k].(string); return v }

type hub struct {
	vendor, revision string
	ports            int
}
type branch struct {
	layout map[string]hub
	slots  map[string]bool
	total  int
}

// Physical joins companion hubs only where every hub in the cascade has
// matching descriptors and no logical ports collide.
func Physical(buses []node, single bool, rootGroups map[string]string) []node {
	groups := map[string][]node{}
	for _, root := range buses {
		for _, n := range children(root) {
			k := field(n, "connector")
			if k == "" {
				bindings, _ := n["bindings"].([]node)
				if ports(n) == 0 && n["hub"] != true && n["serial_state"] == nil && len(bindings) == 0 {
					continue
				}
				path := field(n, "path")
				k = cmp.Or(rootGroups[path], path)
			}
			groups[k] = append(groups[k], n)
		}
	}
	out := []node{}
	for _, roots := range groups {
		paths := []string{}
		connector := field(roots[0], "connector")
		for _, r := range roots {
			paths = append(paths, field(r, "path"))
		}
		row := node{"paths": paths}
		out = append(out, row)
		if connector != "" {
			row["connector"] = connector
		}
		bindings, _ := roots[0]["bindings"].([]node)
		if len(roots) == 1 && slices.ContainsFunc(bindings, func(b node) bool { return b["kind"] == "serial" }) {
			row["kind"] = "direct_serial"
			continue
		}
		networks := map[string]bool{}
		billboard := false
		counts := map[int]bool{}
		observed := make([]branch, len(roots))
		for i, root := range roots {
			b := branch{layout: map[string]hub{}, slots: map[string]bool{}, total: 1}
			var walk func(node)
			walk = func(n node) {
				network, _ := n["network"].([]string)
				for _, v := range network {
					networks[v] = true
				}
				billboard = billboard || n["billboard"] == true
				path := field(n, "path")
				occupied := map[string]node{}
				for _, c := range children(n) {
					occupied[field(c, "path")] = c
					walk(c)
				}
				size := ports(n)
				if size <= 0 || size > 255 {
					return
				}
				b.total += size - 1
				suffix := strings.TrimPrefix(path, paths[i])
				vendor, _, _ := strings.Cut(field(n, "usb_id"), ":")
				b.layout[suffix] = hub{vendor, field(n, "revision"), size}
				for p := 1; p <= size; p++ {
					tail := "." + strconv.Itoa(p)
					if c := occupied[path+tail]; ports(c) == 0 {
						b.slots[suffix+tail] = c != nil
					}
				}
			}
			walk(root)
			if ports(root) > 0 {
				counts[b.total] = true
			}
			observed[i] = b
		}
		row["connector"] = connector
		network := slices.Sorted(maps.Keys(networks))
		if network == nil {
			network = []string{}
		}
		row["network"] = network
		switch {
		case billboard && len(networks) > 0:
			row["kind"] = "dock"
		case len(counts) > 0:
			row["kind"] = "hub"
			if len(counts) == 1 {
				for count := range counts {
					row["downstream_ports"] = count
					if slots := hubSlots(observed, paths, single); len(slots) == count {
						row["slots"] = slots
					}
				}
			}
		// A hub can be visible even when the OS omits its port count.
		case slices.ContainsFunc(roots, func(n node) bool { return n["hub"] == true }):
			row["kind"] = "hub"
		case connector != "":
			row["kind"] = "typec"
		default:
			row["kind"] = "direct_usb"
		}
	}
	slices.SortFunc(out, func(a, b node) int {
		x, y := field(a, "connector"), field(b, "connector")
		if x == "" && y != "" {
			return 1
		}
		if y == "" && x != "" {
			return -1
		}
		return cmp.Or(strings.Compare(x, y), strings.Compare(a["paths"].([]string)[0], b["paths"].([]string)[0]))
	})
	return out
}

func hubSlots(b []branch, paths []string, single bool) []node {
	if len(b) != 2 && !(single && len(b) == 1) {
		return nil
	}
	if len(b) == 2 {
		if !maps.Equal(b[0].layout, b[1].layout) || len(b[0].slots) != len(b[1].slots) {
			return nil
		}
		for _, h := range b[0].layout {
			if h.revision == "" {
				return nil
			}
		}
	}
	keys := slices.SortedFunc(maps.Keys(b[0].slots), func(x, y string) int {
		return slices.CompareFunc(strings.Split(x, "."), strings.Split(y, "."), func(a, b string) int {
			i, _ := strconv.Atoi(a)
			j, _ := strconv.Atoi(b)
			return cmp.Compare(i, j)
		})
	})
	slots := []node{}
	for _, suffix := range keys {
		endpoints := []string{}
		device := ""
		for i, m := range b {
			path := paths[i] + suffix
			endpoints = append(endpoints, path)
			used, ok := m.slots[suffix]
			if !ok || used && device != "" {
				return nil
			}
			if used {
				device = path
			}
		}
		slots = append(slots, node{"port": suffix[1:], "paths": endpoints, "device_path": device})
	}
	return slots
}

func hubCompanion(buses []node, nodes map[string]node, groups map[string]string, path string) string {
	if !ValidPath(path) || nodes[path] == nil {
		return ""
	}
	for _, hub := range Physical(buses, false, groups) {
		slots, _ := hub["slots"].([]node)
		for _, slot := range slots {
			if field(slot, "device_path") != path {
				continue
			}
			paths, _ := slot["paths"].([]string)
			if len(paths) == 2 && slices.Contains(paths, path) {
				for _, other := range paths {
					if other != path && nodes[other] == nil && ValidPath(other) {
						return other
					}
				}
			}
		}
	}
	return ""
}
