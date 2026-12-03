package stationuart

type linuxUSBBus struct {
	Bus       uint     `json:"bus"`
	Driver    string   `json:"driver"`
	SpeedMbps *float64 `json:"speed_mbps"`
	Ports     uint     `json:"ports"`
}

type linuxUSBDevice struct {
	Path       string    `json:"path"`
	Generation [4]uint64 `json:"generation"`
	SpeedMbps  float64   `json:"speed_mbps"`
	Connector  string    `json:"connector"`
	HubPorts   uint      `json:"hub_ports"`
	Product    string    `json:"product"`
	Revision   string    `json:"revision"`
	Network    []string  `json:"network"`
	Drivers    []string  `json:"drivers"`
	Billboard  bool      `json:"billboard"`
	ADB        bool      `json:"adb"`
}

type linuxUSBInventory struct {
	Buses   []linuxUSBBus    `json:"buses"`
	Devices []linuxUSBDevice `json:"devices"`
}
