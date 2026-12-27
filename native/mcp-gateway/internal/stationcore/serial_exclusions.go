//go:build decklab_registry_slice

package stationcore

import (
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationboard"
	"decklab/mcp-gateway/internal/stationuart"
)

func serialPortName(name string) string {
	if transientCOM.MatchString(name) {
		return strings.ToUpper(name)
	}
	return name
}

// Filter before reconciliation, including failed-open placeholders. The key
// shown in the directory can be a USB location rather than the COM name.
// Rebuild the snapshot on every scan so a port move cannot hide a new owner
// of the old location. Never delete the administrator's saved aliases.
func (s *Station) filterSerialPorts(found []stationuart.Port) []stationuart.Port {
	if len(s.config.ExcludedSerial) == 0 {
		return found
	}
	hidden, endpoints := map[string]bool{}, map[string]bool{}
	for _, port := range s.config.ExcludedSerial {
		hidden[serialPortName(port)] = true
		if key, ok := strings.CutPrefix(port, "/dev/serial/by-path/"); ok {
			hidden[key] = true
		}
		endpoints[stationboard.PortKey(port)] = true
	}
	visible := slices.DeleteFunc(found, func(p stationuart.Port) bool {
		if !hidden[serialPortName(p.Key)] && !hidden[serialPortName(p.Device)] && !endpoints[stationboard.PortKey(p.Device)] {
			return false
		}
		hidden[serialPortName(p.Key)], hidden[serialPortName(p.Device)] = true, true
		return true
	})
	s.hiddenSerial.Store(&hidden)
	return visible
}

func (s *Station) serialHidden(name string) bool {
	list := s.hiddenSerial.Load()
	return list != nil && (*list)[serialPortName(name)]
}

// Configured relay and driver ports do not go through UART discovery.
// Resolve symlinks again at dispatch, even if discovery has not caught up.
func (s *Station) controlPortExcluded(port string) bool {
	if port == "" || len(s.config.ExcludedSerial) == 0 {
		return false
	}
	key := stationboard.PortKey(port)
	for _, excluded := range s.config.ExcludedSerial {
		if stationboard.PortKey(excluded) == key {
			return true
		}
	}
	return false
}

// A USB adapter may serve several COM ports. Only remove a leaf dedicated
// to excluded serial ports, never a hub or a sibling's board connection.
func (s *Station) hideSerialUSB(buses []object, ports map[string]string) {
	if len(s.config.ExcludedSerial) == 0 {
		return
	}
	hidden := map[string]bool{}
	for name, path := range ports {
		if hide, known := hidden[path]; path != "" && (!known || hide) {
			hidden[path] = s.serialHidden(name) || strings.HasPrefix(name, "/dev/cu.") && s.controlPortExcluded(name)
		}
	}
	var filter func(object) bool
	filter = func(node object) bool {
		children, _ := node["children"].([]object)
		if len(children) != 0 {
			node["children"] = slices.DeleteFunc(children, filter)
			return false
		}
		bindings, _ := node["bindings"].([]object)
		return hidden[text(node, "path")] && len(bindings) == 0 && node["hub_ports"] == 0 && node["hub"] != true
	}
	for _, bus := range buses {
		filter(bus)
	}
}
