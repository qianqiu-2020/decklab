//go:build darwin || linux

package stationadb

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationusb"
)

func macUSBTree(t *testing.T, registry int) *stationusb.MacTree {
	t.Helper()
	// The high bit of locationID may be printed as a signed plist integer.
	data := fmt.Sprintf(`<plist><array><dict>
    <key>locationID</key><integer>-16777216</integer>
    <key>IORegistryEntryChildren</key><array><dict>
        <key>locationID</key><integer>-15728640</integer>
        <key>PortNum</key><integer>1</integer>
        <key>USB Address</key><integer>9</integer>
        <key>idVendor</key><integer>100</integer>
        <key>idProduct</key><integer>125</integer>
        <key>sessionID</key><integer>920001</integer>
        <key>IORegistryEntryID</key><integer>%d</integer>
        <key>IORegistryEntryChildren</key><array><dict>
            <key>bInterfaceClass</key><integer>255</integer>
            <key>bInterfaceSubClass</key><integer>66</integer>
            <key>bInterfaceProtocol</key><integer>1</integer>
        </dict></array>
    </dict></array></dict></array></plist>`, registry)
	tree, err := stationusb.MacTopology(strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func macDevice(address, kind, state, id string) string {
	return fmt.Sprintf("device {\n  serial: \"private-serial\"\n  state: %s\n  bus_address: %q\n  connection_type: %s\n  transport_id: %s\n}\n", state, address, kind, id)
}

func macClient(t *testing.T, response string, seen *[]string, read func(context.Context) (*stationusb.MacTree, error)) *Client {
	t.Helper()
	c := sampleClient("untrusted device usb:2-2 transport_id:7\n", seen)
	dial := func(ctx context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			request, err := readService(b)
			if request != "host:track-devices-proto-text" || err != nil {
				t.Errorf("transport type request: %v, %v", request, err)
				return
			}
			fmt.Fprintf(b, "OKAY%04x%s", len(response), response)
		}()
		return a, nil
	}
	configureMacUSB(c, dial, read)
	return c
}

func TestMacUSBTypedTransport(t *testing.T) {
	tree := macUSBTree(t, 516)
	gen := tree.ADB["256-1"]
	if !gen.Known() || tree.Sessions["256-1"] != 920001 {
		t.Fatal(tree)
	}
	read := func(context.Context) (*stationusb.MacTree, error) { return tree, nil }
	for _, address := range []string{"usb:4279238656X", "usb:255-1"} {
		t.Run(address, func(t *testing.T) {
			var seen []string
			raw := macDevice(address, "SOCKET", "DEVICE", "7") + macDevice(address, "USB", "DEVICE", "8")
			c := macClient(t, raw, &seen, read)
			list, err := c.Listing(t.Context())
			if err != nil || list != "usb device usb:256-1 transport_id:8\n" {
				t.Fatal(list, err)
			}
			d, err := c.Find(t.Context(), Search{Serial: "TEST", Strict: true})
			if err != nil || !slices.Equal(seen, []string{"8"}) || d.Serial != "TEST" || d.BootID != fakeBoot || d.Generation != gen || !c.Verify(d) {
				t.Fatal(d, err, seen)
			}
			states, found := c.Topology(t.Context(), tree.ADB)
			if states[d.Port] != "device" || found[d.Port] != d {
				t.Fatalf("USB snapshot mismatch %v %v", states, found)
			}
			scan, err := c.WiringScan(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if chosen, err := scan.Find(t.Context(), Search{Serial: "TEST"}); err != nil || chosen != d {
				t.Fatal(chosen, err)
			}
			next := macUSBTree(t, 517)
			tree = next
			if c.Verify(d) || scan.Verify(d) {
				t.Fatal("reused USB address")
			}
			if _, err = scan.Find(t.Context(), Search{Serial: "TEST"}); err == nil || errors.Is(err, ErrOffline) {
				t.Fatalf("stale scan returned %v", err)
			}
			tree = macUSBTree(t, 516)
		})
	}
}

func TestMacUSBDiscoveryRejectsUnknown(t *testing.T) {
	tree := macUSBTree(t, 516)
	read := func(context.Context) (*stationusb.MacTree, error) { return tree, nil }
	const addr = "usb:4279238656X"
	active := macDevice(addr, "USB", "DEVICE", "8")
	cases := []struct {
		name, body string
		want       error
	}{
		{"TCP", macDevice(addr, "SOCKET", "DEVICE", "8"), ErrOffline},
		{"offline", macDevice(addr, "USB", "OFFLINE", "8"), ErrOffline},
		{"unauthorized", macDevice(addr, "USB", "UNAUTHORIZED", "8"), ErrUnauthorized},
		{"host permission", macDevice(addr, "USB", "NOPERMISSION", "8"), ErrUSBPermission},
		{"serial not location", macDevice("TEST", "USB", "DEVICE", "8"), ErrListing},
		{"missing", macDevice("usb:4279238657X", "USB", "DEVICE", "8"), ErrListing},
		{"hex", macDevice("usb:FF100000X", "USB", "DEVICE", "8"), ErrListing},
		{"unknown", macDevice(addr, "UNKNOWN", "DEVICE", "8"), ErrListing},
		{"truncated", strings.TrimSuffix(active, "}\n"), ErrListing},
		{"ambiguous path", active + macDevice("usb:255-1", "USB", "DEVICE", "7"), ErrListing},
		{"ambiguous transport", active + macDevice(addr, "SOCKET", "DEVICE", "8"), ErrListing},
		{"duplicate field", strings.Replace(active, "state: DEVICE", "state: DEVICE\n  state: OFFLINE", 1), ErrListing},
	}
	for _, q := range cases {
		t.Run(q.name, func(t *testing.T) {
			var seen []string
			c := macClient(t, q.body, &seen, read)
			_, err := c.Find(t.Context(), Search{Serial: "TEST", Registered: "256-1"})
			if !errors.Is(err, q.want) || len(seen) != 0 {
				t.Fatalf("got %v, probed %v", err, seen)
			}
		})
	}
	for _, change := range []bool{false, true} {
		var seen []string
		calls := 0
		c := macClient(t, active, &seen, func(context.Context) (*stationusb.MacTree, error) {
			calls++
			if change && len(seen) > 0 {
				return macUSBTree(t, 1000), nil
			}
			if !change && calls > 1 {
				return nil, context.DeadlineExceeded
			}
			return tree, nil
		})
		if _, err := c.Find(t.Context(), Search{Serial: "TEST"}); err == nil || errors.Is(err, ErrOffline) {
			t.Fatalf("generation lost or replaced, got %v", err)
		}
		if c.Verify(Device{Port: "256-1"}) || c.Verify(Device{Port: "USB"}) {
			t.Fatal("unknown generation")
		}
	}
}
