package stationuart

type windowsUSBBus struct {
	Bus      int    `json:"bus"`
	Driver   string `json:"driver"`
	HubPorts int    `json:"hub_ports"`
}

type windowsUSBDevice struct {
	Path         string   `json:"path"`
	DeviceNumber uint16   `json:"device_number"`
	Instance     string   `json:"instance"`
	USBID        string   `json:"usb_id"`
	Product      string   `json:"product"`
	SpeedMbps    *float64 `json:"speed_mbps"`
	SpeedLabel   string   `json:"speed_label"`
	Revision     string   `json:"revision"`
	Connector    string   `json:"connector"`
	HubPorts     int      `json:"hub_ports"`
	Network      []string `json:"network"`
	Billboard    bool     `json:"billboard"`
	Drivers      []string `json:"drivers"`
	Serial       string   `json:"serial"`
}

type windowsUSBInventory struct {
	Buses         []windowsUSBBus    `json:"buses"`
	Devices       []windowsUSBDevice `json:"devices"`
	Controllers   map[int]string     `json:"controllers"`
	SerialPorts   map[string]string  `json:"serial_ports"`
	PortProtocols map[string]int     `json:"port_protocols"`
}
