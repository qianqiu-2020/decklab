package stationusb

import (
	"strconv"
	"strings"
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
	Storage    map[string]map[uint64]MacByteCounts
	// Keep interface zero distinct from a missing interface descriptor.
	CalloutInterfaces map[string]string `json:"-"`
	// libusb uses the device sessionID, not the IORegistryEntryID.
	Sessions      map[string]uint64
	adbPaths      map[string]string
	Protocols     map[string]int
	companions    map[string]string
	controllerIDs map[string]string
	hidden        []string
}

type MacByteCounts struct{ Read, Written uint64 }

// KnownEmpty distinguishes a vacant path from a missing controller or a
// subtree hidden behind an incomplete device. Prefixes end in '-' or '.'.
func (tree *MacTree) KnownEmpty(path string) bool {
	if tree == nil || !ValidPath(path) || tree.Nodes[path] != nil {
		return false
	}
	for _, prefix := range tree.hidden {
		if strings.HasPrefix(path, prefix) {
			return false
		}
	}
	bus, _, _ := strings.Cut(path, "-")
	for _, root := range tree.Buses {
		if id, ok := root["bus"].(int); ok && strconv.Itoa(id) == bus {
			return true
		}
	}
	return false
}
