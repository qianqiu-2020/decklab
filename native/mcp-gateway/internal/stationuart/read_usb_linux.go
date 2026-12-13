package stationuart

type LinuxUSBBus = linuxUSBBus
type LinuxUSBDevice = linuxUSBDevice
type LinuxUSBInventory = linuxUSBInventory

// ReadLinuxUSB shares the same inventory with native and legacy collectors.
func ReadLinuxUSB(root string) (LinuxUSBInventory, error) { return linuxUSB(root) }
