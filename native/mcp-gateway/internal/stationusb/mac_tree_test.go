//go:build darwin || linux

package stationusb

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const controller = "<key>locationID</key><integer>0</integer>"
const bridge = controller + `
	<key>idVendor</key><integer>6790</integer>
	<key>idProduct</key><integer>29987</integer>
	<key>bDeviceClass</key><integer>255</integer>
	<key>USB Product Name</key><string>USB UART</string>
	<key>USB Serial Number</key><string>private-descriptor</string>
	<key>USB Address</key><integer>12</integer>
	<key>USBSpeed</key><integer>1</integer>
	<key>Device Speed</key><integer>2</integer>`

func macRow(keys string, children ...string) string {
	if len(children) != 0 {
		keys += "<key>IORegistryEntryChildren</key><array>" + strings.Join(children, "") + "</array>"
	}
	return "<dict>" + keys + "</dict>"
}
func macDoc(rows ...string) *strings.Reader {
	return strings.NewReader(`<?xml version="1.0"?><plist version="1.0"><array>` + strings.Join(rows, "") + "</array></plist>")
}

func TestMacHubAndCallouts(t *testing.T) {
	hub := controller + `<key>bDeviceClass</key><integer>9</integer>
		<key>idVendor</key><integer>100</integer><key>idProduct</key><integer>101</integer>
		<key>USBSpeed</key><integer>3</integer>`
	// A USB-C port can have two logical paths. PortNumber can be the
	// connector number; libusb uses PortNum or the port on the parent.
	hs := `<key>UsbCPortNumber</key><integer>2</integer><key>PortNumber</key><integer>2</integer>
		<key>port</key><data>AQAAAA==</data>`
	ss := `<key>usb-c-port-number</key><data>AgAAAA==</data>
		<key>usb-port-number</key><data>AgAAAA==</data>`
	client := func(dev string) string { return macRow("<key>IOCalloutDevice</key><string>/dev/" + dev + "</string>") }
	iface := `<key>bInterfaceClass</key><integer>2</integer><key>bInterfaceSubClass</key><integer>2</integer>`
	uart := macRow(bridge, macRow(iface, macRow("", client("cu.usbserial-A"), client("cu.usbserial-B"), client("tty.usbserial-A"))))
	empty := macRow(bridge+`<key>PortNum</key><integer>7</integer>`, client("cu.debug-console"))
	tree, err := MacTopology(macDoc(macRow(controller,
		macRow(hs, macRow(hub, macRow("<key>port</key><data>BAAAAA==</data>", uart), empty)),
		macRow(ss, macRow(strings.Replace(hub, "<integer>3", "<integer>4", 1))))))
	if err != nil {
		t.Fatal(err)
	}
	n := tree.Nodes["1-1.4"]
	if len(tree.Nodes) != 4 || n["product"] != "USB UART" || n["usb_id"] != "1a86:7523" || n["speed_mbps"] != 12.0 ||
		n["device_number"] != 12 || n["serial_state"] != "unbound" || tree.Nodes["1-1.7"]["serial_state"] != "no_callout" ||
		len(tree.SerialPorts) != 2 || tree.SerialPorts["/dev/cu.usbserial-A"] != "1-1.4" || tree.SerialPorts["/dev/cu.usbserial-B"] != "1-1.4" {
		t.Fatal("wrong callout or adapter mapping", tree)
	}
	groups := Physical(tree.Buses, false, nil)
	if len(groups) != 1 || groups[0]["kind"] != "hub" || groups[0]["connector"] != "2" || groups[0]["slots"] != nil ||
		!slices.Equal(groups[0]["paths"].([]string), []string{"1-1", "1-2"}) ||
		tree.Nodes["1-1"]["speed_mbps"] != 480.0 || tree.Nodes["1-2"]["speed_mbps"] != 5000.0 {
		t.Fatal("incorrect pairing", groups)
	}
	raw, err := json.Marshal(tree.Buses)
	if err != nil || strings.Contains(string(raw), "private-descriptor") || strings.Contains(string(raw), "/dev/") {
		t.Fatal("private registry value in USB tree")
	}
}

func TestMacUSBStates(t *testing.T) {
	tree, err := MacTopology(macDoc(macRow(controller, macRow("<key>other</key><array><dict><key>idVendor</key><integer>12</integer></dict></array>"))))
	if err != nil || len(tree.Buses) != 1 || len(tree.Nodes) != 0 {
		t.Fatal("a real empty bus must not be a read error")
	}
	unknown := strings.Replace(bridge, "<integer>6790", "<integer>9999", 1)
	nonUART := macRow(unknown + `<key>PortNum</key><integer>1</integer>`)
	acm := macRow(unknown+`<key>PortNum</key><integer>2</integer>`,
		macRow(`<key>bInterfaceClass</key><integer>2</integer><key>bInterfaceSubClass</key><integer>2</integer>`))
	highBus := `<key>locationID</key><integer>-16777216</integer>`
	tree, err = MacTopology(macDoc(macRow(highBus, macRow(strings.Replace(bridge, controller, highBus, 1)+"<key>PortNum</key><integer>4</integer>")), macRow(controller, nonUART, acm)))
	if err != nil || tree.Nodes["1-1"]["serial_state"] != nil || tree.Nodes["1-2"]["serial_state"] != "no_callout" ||
		tree.Nodes["256-4"]["serial_state"] != "no_callout" || tree.Buses[0]["bus"] != 1 || len(Physical(tree.Buses, false, nil)) != 2 {
		t.Fatal("CDC, unrelated device or one-based bus mismatch", tree, err)
	}
}

func TestMacUSBRejectsAmbiguousTrees(t *testing.T) {
	uart := func(port string) string {
		return macRow(bridge+"<key>PortNum</key><integer>"+port+"</integer>", macRow("<key>IOCalloutDevice</key><string>/dev/cu.custom</string>"))
	}
	for i, doc := range []*strings.Reader{
		strings.NewReader(""), strings.NewReader("<plist><array><dict>"), macDoc(), macDoc(macRow("")),
		macDoc(macRow(controller), macRow(controller)), macDoc(macRow(controller, macRow(bridge))),
		macDoc(macRow(controller, uart("0"))), macDoc(macRow(controller, uart("3"), uart("3"))),
		macDoc(macRow(controller, uart("3"), uart("4"))), macDoc(macRow(controller + "<key>IORegistryEntryChildren</key><string>invalid</string>")),
	} {
		if _, err := MacTopology(doc); err == nil {
			t.Errorf("accepted missing or ambiguous registry data %d", i)
		}
	}
}
