//go:build darwin && !libusb

package transport

import (
	"time"

	"goflash/internal/macusb"
	"goflash/internal/usbstat"
	"goflash/internal/utils"
)

var meter = usbstat.Inherited()

func NewDefaultBackend() USBBackend {
	b := macusb.New(uint32(DefaultTimeout / time.Millisecond))
	if meter != nil {
		b.Count = func(d macusb.Device, read bool, n int) {
			meter.Count(d.PortPath, d.Instance, d.Address, d.Vendor, d.Product, read, n)
		}
	}
	return b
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
