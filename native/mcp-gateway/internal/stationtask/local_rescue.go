//go:build decklab_registry_slice

package stationtask

type RescueAttachment = serialRescueAttachment

func NewRescueAttachment(path, device, usb, ttyID, usbID string) *RescueAttachment {
	a := &RescueAttachment{uartIdentifyAttachment: uartIdentifyAttachment{Path: path, Device: device}, USBPort: usb, TTYIdentity: ttyID, USBIdentity: usbID}
	if !a.valid() {
		return nil
	}
	return a
}
