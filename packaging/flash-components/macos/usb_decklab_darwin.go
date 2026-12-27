//go:build darwin && !libusb

package transport

import (
	"time"

	"goflash/internal/macusb"
	"goflash/internal/utils"
)

func NewDefaultBackend() USBBackend {
	return macusb.New(uint32(DefaultTimeout / time.Millisecond))
}

func ListDevices() ([]DeviceInfo, error) {
	devices, err := macusb.List()
	if err != nil {
		return nil, err
	}
	result := make([]DeviceInfo, 0, len(devices))
	for _, d := range devices {
		result = append(result, DeviceInfo{
			PortPath: d.PortPath, USBAddress: d.Address, Instance: d.Instance,
			VendorID: d.Vendor, ProductID: d.Product, Serial: d.Serial,
			Online: true, Speed: d.Speed, SpeedDesc: utils.USBSpeedDesc(d.Speed),
		})
	}
	return result, nil
}
