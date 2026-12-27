//go:build darwin || linux

package stationusb

import (
	"encoding/base64"
	"encoding/xml"
	"errors"
	"io"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationuart"
)

// IOService (unlike the IOUSB plane) contains the serial clients below their
// USB interfaces. Decode only the properties needed for this view. Never pass
// the registry, descriptor serials or user-client properties to the caller.
type macEntry struct {
	values       map[string]string
	children     []macEntry
	storage      *MacByteCounts
	controllerID string
}

// IOBlockStorageDriver reports completed bytes per logical unit. The
// controller's IO count and link speed cannot substitute for these counters.
func macStatistics(d *xml.Decoder) (*MacByteCounts, error) {
	counters := map[string]uint64{}
	for {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		switch k := t.(type) {
		case xml.EndElement:
			if len(counters) != 2 {
				return nil, nil
			}
			return &MacByteCounts{Read: counters["Bytes (Read)"], Written: counters["Bytes (Write)"]}, nil
		case xml.StartElement:
			if k.Name.Local != "key" {
				return nil, errMacInventory
			}
			var key string
			if err := d.DecodeElement(&key, &k); err != nil {
				return nil, err
			}
			var v struct {
				XMLName xml.Name
				Value   string `xml:",chardata"`
			}
			if err := d.Decode(&v); err != nil {
				return nil, err
			}
			if (key == "Bytes (Read)" || key == "Bytes (Write)") && v.XMLName.Local == "integer" {
				if n, err := strconv.ParseUint(v.Value, 10, 64); err == nil {
					counters[key] = n
				}
			}
		}
	}
}

var errMacInventory = errors.New("invalid USB inventory")

func readMacEntries(d *xml.Decoder, depth int) ([]macEntry, error) {
	var rows []macEntry
	if depth > 64 {
		return nil, errMacInventory
	}
	for {
		token, err := d.Token()
		if err != nil {
			return nil, err
		}
		switch start := token.(type) {
		case xml.EndElement:
			return rows, nil
		case xml.StartElement:
			if start.Name.Local != "dict" {
				return nil, errMacInventory
			}
			row := macEntry{values: map[string]string{}}
			if err := row.decode(d, depth); err != nil {
				return nil, err
			}
			rows = append(rows, row)
		}
	}
}

func (e *macEntry) decode(d *xml.Decoder, depth int) error {
	key := ""
	for {
		token, err := d.Token()
		if err != nil {
			return err
		}
		switch start := token.(type) {
		case xml.EndElement:
			if key != "" {
				return errMacInventory
			}
			return nil
		case xml.StartElement:
			kind := start.Name.Local
			if key == "" {
				if kind != "key" {
					return errMacInventory
				}
				if err := d.DecodeElement(&key, &start); err != nil {
					return err
				}
				continue
			}
			switch key {
			case "USB Serial Number":
				// IORegistry property order is arbitrary. Discard the descriptor
				// here and only keep its digest for a matching controller below.
				if kind != "string" {
					err = d.Skip()
					break
				}
				var serial string
				err = d.DecodeElement(&serial, &start)
				if len(serial) <= 256 {
					e.controllerID = stationuart.ControllerIdentity(serial)
				}
			case "IORegistryEntryChildren":
				if kind != "array" {
					return errMacInventory
				}
				e.children, err = readMacEntries(d, depth+1)
			case "UsbProtocol (2.0)", "UsbProtocol (3.x)":
				if kind == "true" {
					e.values[key] = "1"
				}
				err = d.Skip()
			case "Statistics":
				if kind == "dict" {
					e.storage, err = macStatistics(d)
				} else {
					err = d.Skip()
				}
			case "IOObjectClass", "IOCalloutDevice", "IORegistryEntryID", "USB Product Name", "locationID", "sessionID", "PortNum", "bNbrPorts", "bcdDevice",
				"port", "usb-port-number", "UsbCPortNumber", "usb-c-port-number",
				"USB Address", "idVendor", "idProduct", "bDeviceClass", "bInterfaceClass",
				"bInterfaceNumber", "bInterfaceSubClass", "bInterfaceProtocol", "USBSpeed":
				if kind != "integer" && kind != "string" && kind != "data" {
					err = d.Skip()
					break
				}
				var value string
				err = d.DecodeElement(&value, &start)
				if kind == "data" {
					if key != "port" && key != "usb-port-number" && key != "usb-c-port-number" {
						break
					}
					// Port numbers on the parent are little-endian OSData.
					b, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(value))
					if decErr != nil || len(b) == 0 || len(b) > 4 || strings.Trim(string(b[1:]), "\x00") != "" {
						break
					}
					value = strconv.Itoa(int(b[0]))
				}
				e.values[key] = value
			default:
				err = d.Skip()
			}
			if err != nil {
				return err
			}
			key = ""
		}
	}
}

func (e macEntry) number(name string) int {
	n, err := strconv.Atoi(e.values[name])
	if err != nil {
		return -1
	}
	return n
}

func (e macEntry) registryID() uint64 {
	return e.unsigned("IORegistryEntryID")
}

func (e macEntry) unsigned(name string) uint64 {
	id, err := strconv.ParseUint(e.values[name], 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func (e macEntry) port(names ...string) int {
	for _, name := range names {
		if n := e.number(name); n > 0 && n <= 255 {
			return n
		}
	}
	return 0
}

func (e macEntry) location() (uint32, bool) {
	n, err := strconv.ParseInt(e.values["locationID"], 10, 64)
	if err != nil || n < -1<<31 || n > 1<<32-1 {
		return 0, false
	}
	return uint32(n), true
}

func (e macEntry) bus() int {
	location, ok := e.location()
	if !ok {
		return 0
	}
	// The USB executor exposes libusb's zero-based bus as a one-based ID.
	return int(location>>24) + 1
}

func (e *macRoots) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	rows, err := readMacEntries(d, 0)
	*e = rows
	return err
}

type macRoots []macEntry

func macControllers(r io.Reader) (macRoots, error) {
	var doc struct {
		XMLName xml.Name `xml:"plist"`
		Roots   macRoots `xml:"array"`
	}
	if err := xml.NewDecoder(r).Decode(&doc); err != nil || len(doc.Roots) == 0 {
		return nil, errMacInventory
	}
	return doc.Roots, nil
}
