package flashplan

import (
	"crypto/sha256"
	"fmt"
	"net"
	"regexp"
	"strings"
)

// The standalone USB reader accepts no mutation fields. The digest binds a
// read receipt only. The workstation must not offer EEPROM editing with it.
type USBIdentityRequest struct {
	Version int            `json:"version"`
	Device  DeviceSelector `json:"device"`
}

var baseMAC = regexp.MustCompile(`(?m)^Base MAC Address[ \t]+0x24[ \t]+6[ \t]+([[:xdigit:]:]{17})[ \t]*\r?$`)

func ReadUSBIdentity(req USBIdentityRequest, open func(DeviceSelector) (*Session, error)) (map[string]any, error) {
	if req.Version != 1 || req.Device.VendorID != 0x361c || req.Device.USBAddress == 0 || validateSelector(req.Device) != nil {
		return nil, fmt.Errorf("select a SpacemiT USB download port with its connection address")
	}
	s, err := open(req.Device)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	dev := s.Device
	ic, err := discoveryGetVar(dev, "version-IC")
	if err != nil {
		return nil, err
	}
	var serial, mac, priority string
	var evidence []byte
	switch chipFamily(ic) {
	case "k3":
		tlv, err := readEEPROM(dev)
		if err != nil {
			return nil, err
		}
		serial = tlv.serial()
		priority = tlv.identityPrioritySource()
		if v := tlv.fields[0x24]; len(v) == 6 {
			mac = net.HardwareAddr(v).String()
		}
		evidence = tlv.raw[:tlv.end]
	case "k1":
		version, err := discoveryGetVar(dev, "version-bootloader")
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(version) == k1FlashVersion {
			serial, err = k1FlashSerial(dev)
			if err != nil {
				return nil, err
			}
			evidence = []byte(serial)
			break
		}
		n, ok := dev.(nativeDevice)
		if !ok || !strings.HasPrefix(version, "U-Boot ") || !strings.HasSuffix(strings.TrimSpace(version), k1NORLoaderVersion) {
			return nil, fmt.Errorf("managed K1 download loader required")
		}
		if _, err = n.NativeCommand("tlv_eeprom read"); err != nil {
			return nil, err
		}
		dump, err := n.NativeCommand("tlv_eeprom")
		if err != nil {
			return nil, err
		}
		serial, err = k1RAMBootEEPROM(dump)
		if err != nil {
			return nil, err
		}
		if v, err := net.ParseMAC(exactLineField(baseMAC, dump)); err == nil && len(v) == 6 {
			mac = v.String()
		}
		evidence = []byte(dump)
	}
	if validEEPROMSerial(serial) == "" {
		return nil, &IdentityUnavailableError{"eeprom-serial"}
	}
	result := map[string]any{"serial": serial, "mac": mac, "digest": fmt.Sprintf("%x", sha256.Sum256(evidence)), "ok": true}
	if priority != "" {
		result["priority_source"] = priority
	}
	return result, nil
}
