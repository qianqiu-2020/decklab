//go:build darwin || linux

package stationusb

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationuart"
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

func TestMacHubDriverPreservesNestedPorts(t *testing.T) {
	const hub = "<key>bDeviceClass</key><integer>9</integer>"
	const ids = "<key>idVendor</key><integer>8457</integer><key>idProduct</key><integer>10263</integer>"
	const uart = "/dev/cu.usbserial-fixture"
	const rom = "<key>idVendor</key><integer>13852</integer><key>idProduct</key><integer>4097</integer>" +
		"<key>USB Address</key><integer>9</integer><key>sessionID</key><integer>23</integer>"
	location := func(id int) string { return fmt.Sprintf("<key>locationID</key><integer>%d</integer>", id) }
	port := func(n int, row string) string {
		return macRow(fmt.Sprintf("<key>usb-port-number</key><integer>%d</integer>", n), row)
	}
	driver := func(class string, loc int) string {
		return "<key>IOObjectClass</key><string>" + class + "</string>" + hub + location(loc)
	}
	// A dock and its downstream hub each have a driver with no USB address
	// between the physical device and its ports. Neither adds a hop.
	treeFor := func(inner string) *MacTree {
		t.Helper()
		callout := macRow("<key>IOCalloutDevice</key><string>" + uart + "</string>")
		ports := macRow(inner, port(2, macRow(bridge, callout)), port(3, macRow(rom+location(0x123000))))
		second := macRow(hub+ids+location(0x120000), ports)
		first := macRow(hub+ids+location(0x100000), macRow(driver("AppleUSB20Hub", 0x100000), port(2, second)))
		tree, err := MacTopology(macDoc(macRow(controller, port(1, first))))
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	for _, name := range []string{"AppleUSB20Hub", "AppleUSB30Hub"} {
		tree := treeFor(driver(name, 0x120000))
		if len(tree.Nodes) != 4 || len(tree.hidden) != 0 || tree.SerialPorts[uart] != "1-1.2.2" ||
			tree.Nodes["1-1.2.2"]["usb_id"] != "1a86:7523" || tree.Nodes["1-1.2.3"]["usb_id"] != "361c:1001" ||
			tree.Sessions["1-1.2.3"] != 23 {
			t.Fatal("driver hid or displaced a downstream device", name, tree)
		}
	}
	for _, suspect := range []string{driver("IOUSBHostDevice", 0x120000), driver("AppleUSB20Hub", 0x140000),
		driver("AppleUSB30Hub", 0x120000) + "<key>idVendor</key><integer>8457</integer>"} {
		if tree := treeFor(suspect); len(tree.hidden) == 0 || len(tree.SerialPorts) != 0 || len(tree.Sessions) != 0 {
			t.Fatal("unverified hub exposed its children", tree)
		}
	}
}

func TestMacControllerCandidates(t *testing.T) {
	const serial = "Fixture-Controller"
	const esp = controller + `<key>USB Address</key><integer>12</integer>
		<key>idVendor</key><integer>12346</integer><key>idProduct</key><integer>4097</integer>`
	const descriptor = `<key>USB Serial Number</key><string> ` + serial + ` </string>`
	callout := func(suffix string) string {
		return macRow(`<key>IOCalloutDevice</key><string>/dev/cu.usbmodem-` + suffix + `</string>`)
	}
	row := func(port, props string) string {
		return macRow(`<key>PortNum</key><integer>`+port+`</integer>`+props, callout(port))
	}
	tree, err := MacTopology(macDoc(macRow(controller+descriptor,
		row("1", descriptor+esp),
		row("2", esp),
		row("3", strings.Replace(esp, "4097", "4098", 1)+descriptor),
		row("4", strings.Replace(esp, "12346", "12347", 1)+descriptor),
	)))
	if err != nil {
		t.Fatal(err)
	}
	want := stationuart.ControllerIdentity("fixture-controller")
	for _, port := range []string{"1", "2", "3", "4", "5"} {
		id, isController := tree.ControllerCandidate("/dev/cu.usbmodem-" + port)
		if isController != (port == "1" || port == "2") ||
			port == "1" && (id == "" || id != want) || port != "1" && id != "" {
			t.Fatalf("wrong ESP controller or number on port %s", port)
		}
	}
	if encoded, err := json.Marshal(tree); err != nil ||
		strings.Contains(string(encoded), serial) || strings.Contains(string(encoded), want) {
		t.Fatal("controller descriptor leaked into the USB inventory")
	}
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

func TestMacSerialBridgeHints(t *testing.T) {
	const hub = controller + `<key>PortNum</key><integer>1</integer><key>bDeviceClass</key><integer>9</integer>
		<key>idVendor</key><integer>100</integer><key>idProduct</key><integer>101</integer>`
	const dev = "/dev/cu.usbserial-example"
	for _, tc := range []struct {
		vendor, product uint16
		serial          bool
	}{
		{0x1a86, 0x7522, true}, {0x1a86, 0x7523, true}, {0x1a86, 0x5523, true},
		{0x10c4, 0xea60, true}, {0x10c4, 0xea61, true}, {0x10c4, 0xea63, true},
		{0x10c4, 0xea70, true}, {0x10c4, 0xea71, true}, {0x0403, 0x6001, true},
		// CH341 in I²C and printer modes, MIDI, unrelated vendor and product.
		{0x1a86, 0x5512, false}, {0x1a86, 0x5584, false}, {0x1a86, 0x752d, false},
		{0x10c4, 0x7522, false}, {0x1a86, 0xea71, false},
	} {
		t.Run(fmt.Sprintf("%04x:%04x", tc.vendor, tc.product), func(t *testing.T) {
			props := controller + fmt.Sprintf(`<key>idVendor</key><integer>%d</integer>
				<key>idProduct</key><integer>%d</integer><key>PortNum</key><integer>2</integer>
				<key>bDeviceClass</key><integer>255</integer><key>USB Product Name</key><string>USB UART</string>`,
				tc.vendor, tc.product)
			read := func(children ...string) *MacTree {
				t.Helper()
				tree, err := MacTopology(macDoc(macRow(controller, macRow(hub, macRow(props, children...)))))
				if err != nil || len(tree.Nodes) != 2 || len(tree.Nodes["1-1.2"]["bindings"].([]node)) != 0 {
					t.Fatal("unexpected USB inventory", tree, err)
				}
				return tree
			}
			tree := read()
			if (tree.Nodes["1-1.2"]["serial_state"] == "no_callout") != tc.serial || len(tree.SerialPorts) != 0 {
				t.Fatal("wrong serial hint or invented port", tree)
			}
			tree = read(macRow("<key>IOCalloutDevice</key><string>" + dev + "</string>"))
			if tree.Nodes["1-1.2"]["serial_state"] != "unbound" || tree.SerialPorts[dev] != "1-1.2" {
				t.Fatal("missing or stale callout", tree)
			}
		})
	}
}

func TestMacStorageCounters(t *testing.T) {
	disk := bridge + "<key>PortNum</key><integer>4</integer><key>IORegistryEntryID</key><integer>1</integer>"
	unit := func(class, id, stats string) string {
		return macRow("<key>IOObjectClass</key><string>" + class + "</string><key>IORegistryEntryID</key><integer>" + id +
			"</integer><key>Statistics</key><dict><key>Ignored</key><array><string>example</string></array>" + stats + "</dict>")
	}
	const counts = "<key>Bytes (Read)</key><integer>0</integer><key>Bytes (Write)</key><integer>4294967310</integer>"
	const driver = "IOBlockStorageDriver"
	dev := unit(driver, "3", counts)
	read := func(units ...string) map[uint64]MacByteCounts {
		t.Helper()
		tree, err := MacTopology(macDoc(macRow(controller, macRow(disk, macRow("", units...)))))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(tree.Buses)
		if strings.Contains(string(b), "4294967310") {
			t.Fatal("private statistics leaked into topology")
		}
		return tree.Storage["1-4"]
	}
	if got := read(dev, unit(driver, "4", counts), unit("another", "5", counts)); len(got) != 2 || got[3] != (MacByteCounts{Written: 4294967310}) {
		t.Fatal(got)
	}
	for _, bad := range []string{dev, unit(driver, "0", counts), unit(driver, "5", ""), unit(driver, "6", strings.Replace(counts, "4294967310", "-1", 1))} {
		if got := read(dev, bad); len(got) != 0 {
			t.Fatal("invalid LUN accepted", got)
		}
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

func TestMacEnumerationAndADB(t *testing.T) {
	const uart = "/dev/cu.usbmodem-sample"
	makeTree := func(node, iface, proto string) *MacTree {
		t.Helper()
		child := macRow("<key>IOCalloutDevice</key><string>" + uart + "</string><key>IORegistryEntryID</key><integer>" + iface + "</integer>")
		adb := macRow("<key>bInterfaceClass</key><integer>255</integer><key>bInterfaceSubClass</key><integer>66</integer><key>bInterfaceProtocol</key><integer>" + proto + "</integer>")
		keys := bridge + "<key>PortNum</key><integer>2</integer><key>IORegistryEntryID</key><integer>" + node + "</integer>"
		tree, err := MacTopology(macDoc(macRow(controller, macRow(keys, adb, child))))
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	first := makeTree("4294967901", "4294967903", "1")
	want := Instance{Node: 4294967901, Address: 12, Vendor: 6790, Product: 29987}
	if first.Instances["1-2"] != want || first.ADB["1-2"] != want || first.Nodes["1-2"]["instance"] != want.Key() || first.SerialPorts[uart] != "1-2" || first.CalloutIDs[uart] != 4294967903 {
		t.Fatalf("unexpected enumeration: %+v", first)
	}
	rebound := makeTree("4294967901", "4294967904", "3") // fastboot
	if rebound.Instances["1-2"] != want || rebound.CalloutIDs[uart] == first.CalloutIDs[uart] || len(rebound.ADB) != 0 {
		t.Fatal("a serial rebind is not a USB replacement and fastboot is not ADB")
	}
	other := makeTree("4294967905", "4294967906", "1")
	if other.Instances["1-2"] == want || other.ADB["1-2"] == want {
		t.Fatal("address reuse across enumerations")
	}
	for _, bad := range []string{"", "0", "-1", "18446744073709551616"} {
		tree := makeTree(bad, bad, "1")
		if len(tree.Instances)+len(tree.ADB)+len(tree.CalloutIDs) != 0 || tree.SerialPorts[uart] == "" || tree.Nodes["1-2"]["instance"] != nil {
			t.Fatalf("missing generation accepted or physical view lost: %+v", tree)
		}
	}
}

func TestMacConnectorCompanionIsOnlyAHint(t *testing.T) {
	const usb2 = controller + `<key>usb-c-port-number</key><data>AQAAAA==</data><key>usb-port-number</key><data>AQAAAA==</data><key>UsbProtocol (2.0)</key><true/>`
	const usb3 = controller + `<key>UsbCPortNumber</key><integer>1</integer><key>port</key><data>BAAAAA==</data><key>UsbProtocol (3.x)</key><true/>`
	const partial = controller + `<key>IOObjectClass</key><string>IOUSBHostDevice</string>`
	for _, tc := range []struct {
		name string
		peer []string
		want string
	}{
		{"matching", []string{macRow(usb3)}, "1-4"},
		{"missing", nil, ""},
		{"same protocol", []string{macRow(strings.Replace(usb3, "3.x", "2.0", 1))}, ""},
		{"occupied", []string{macRow(usb3, macRow(bridge))}, ""},
		{"incomplete peer", []string{macRow(usb3, macRow(partial))}, ""},
		{"unlocated device", []string{macRow(usb3), macRow(partial)}, ""},
		{"unrelated device", []string{macRow(usb3), macRow(partial + "<key>PortNum</key><integer>6</integer>")}, "1-4"},
		{"ambiguous", []string{macRow(usb3), macRow(usb3)}, ""},
		{"unconfirmed", []string{macRow(strings.Replace(usb3, "true", "false", 1))}, ""},
		{"other connector", []string{macRow(strings.Replace(usb3, "integer>1", "integer>2", 1))}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := append([]string{macRow(usb2, macRow(bridge))}, tc.peer...)
			tree, err := MacTopology(macDoc(macRow(controller, rows...)))
			if err != nil || tree.CompanionHint("1-1") != tc.want || tree.CompanionHint("1-4") != "" || tree.CompanionHint("1-1.1") != "" {
				t.Fatalf("tree=%v err=%v", tree, err)
			}
			if tc.want != "" && (tree.Protocols["1-1"] != 5000 || tree.Nodes["1-1"]["speed_mbps"] != 12.0) {
				t.Fatal("negotiated and supported speed were conflated", tree)
			}
		})
	}
}

func TestMacCompositeAcrossHubs(t *testing.T) {
	const path = "1-1.4.2"
	const uart = "/dev/cu.usbmodem-demo"
	number := func(name string, n int) string { return fmt.Sprintf("<key>%s</key><integer>%d</integer>", name, n) }
	device := func(port, location, registry int) string {
		return number("PortNum", port) + number("locationID", location) + number("IORegistryEntryID", registry) +
			number("USB Address", port+8) + number("idVendor", 100) + number("idProduct", 200)
	}
	hub := number("bDeviceClass", 9)
	a, b := device(1, 1048576, 181)+hub, device(4, 1310720, 182)+hub
	serial := macRow(number("bInterfaceClass", 2)+number("bInterfaceSubClass", 2),
		macRow("<key>IOCalloutDevice</key><string>"+uart+"</string>"+number("IORegistryEntryID", 201)))
	iface := number("bInterfaceClass", 255) + number("bInterfaceSubClass", 66)
	adb := macRow(iface + number("bInterfaceProtocol", 1))
	sibling := macRow(device(3, 1323008, 184), macRow(iface+number("bInterfaceProtocol", 3)))
	for _, tc := range []struct{ name, class, missing string }{
		{"complete", "IOUSBHostDevice", ""},
		{"no-vendor", "IOUSBHostDevice", "idVendor"},
		{"no-product", "IOUSBHostDevice", "idProduct"},
		{"no-device-descriptor", "IOUSBDevice", "USB Address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := "<key>IOObjectClass</key><string>" + tc.class + "</string>" + device(2, 1318912, 183)
			if tc.missing != "" {
				keys = strings.Replace(keys, "<key>"+tc.missing+"</key>", "<key>absent</key>", 1)
			}
			second := macRow(b, macRow(keys, serial, adb), sibling)
			tree, err := MacTopology(macDoc(macRow(controller, macRow(a, second))))
			if err != nil || tree.Instances["1-1.4.3"].Node != 184 || tree.ADBPath("usb:0-1.4.3") != "" {
				t.Fatal("adjacent fastboot device lost or treated as ADB", tree, err)
			}
			if tc.missing != "" {
				if tree.Nodes[path] == nil || tree.Instances[path].Known() ||
					len(tree.SerialPorts) != 0 || len(tree.ADB) != 0 || tree.Nodes["1-1.4"]["serial_state"] != nil {
					t.Fatal("incomplete device treated as absent or interfaces inherited by hub", tree)
				}
				return
			}
			if tree.SerialPorts[uart] != path || tree.CalloutIDs[uart] != 201 || tree.Instances[path].Node != 183 ||
				tree.ADBPath("usb:0-1.4.2") != path || tree.ADBPath("usb:1318912X") != path || len(tree.ADB) != 1 {
				t.Fatal("composite interfaces separated", tree)
			}
		})
	}
}
