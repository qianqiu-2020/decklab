package stationusb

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
	// libusb uses the device sessionID, not the IORegistryEntryID.
	Sessions      map[string]uint64
	adbPaths      map[string]string
	Protocols     map[string]int
	companions    map[string]string
	controllerIDs map[string]string
}

type MacByteCounts struct{ Read, Written uint64 }
