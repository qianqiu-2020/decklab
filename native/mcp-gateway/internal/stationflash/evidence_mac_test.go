//go:build darwin || linux

package stationflash

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationusb"
)

func macInventory(t *testing.T, session int) *stationusb.MacTree {
	t.Helper()
	item := func(port, id int) string {
		return fmt.Sprintf("<dict><key>locationID</key><integer>0</integer><key>PortNum</key><integer>%d</integer>"+
			"<key>IORegistryEntryID</key><integer>777</integer><key>USB Address</key><integer>5</integer>"+
			"<key>idVendor</key><integer>13852</integer><key>idProduct</key><integer>2</integer>"+
			"<key>USB Serial Number</key><string>private</string><key>sessionID</key><integer>%d</integer></dict>", port, id)
	}
	children := item(2, session+10)
	if session >= 0 {
		children += item(1, session)
	}
	in := `<plist version="1.0"><array><dict><key>locationID</key><integer>0</integer><key>IORegistryEntryChildren</key><array>` + children + "</array></dict></array></plist>"
	tree, err := stationusb.MacTopology(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestMacUSBEvidence(t *testing.T) {
	initial := macInventory(t, 1)
	empty := macInventory(t, -1)
	next := macInventory(t, 2)
	incomplete := macInventory(t, 0)
	for _, tc := range []struct {
		name   string
		src    *stationusb.MacTree
		status []string
	}{
		{"same-address-new-session", next, []string{"remove", "add"}},
		{"gone", empty, []string{"remove"}},
		{"incomplete-entry", incomplete, []string{"observation-interrupted"}},
		{"changed-before-baseline", next, []string{"observation-interrupted"}},
		{"initially-missing", empty, []string{"observation-interrupted"}},
		{"missing-controller", &stationusb.MacTree{}, []string{"observation-interrupted"}},
		{"read-failed", nil, []string{"observation-interrupted"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := Document{"usb_address": 5, "vendor_id": 13852, "product_id": 2}
			samples := 0
			monitor := sampleMacUSB(t.Context(), "1-1", "0000000000000001", start, func(ctx context.Context) (*stationusb.MacTree, error) {
				samples++
				if samples == 1 && tc.name != "changed-before-baseline" && tc.name != "initially-missing" {
					return initial, nil
				}
				if tc.src == nil {
					return empty, errors.New("private")
				}
				return tc.src, nil
			})
			defer monitor.close()
			if start["usb_observation"] != "sampling" || !reflect.DeepEqual(start["watched_usb_ports"], []string{"1-1"}) {
				t.Fatal(start)
			}
			seen := make(chan Document, 8)
			_, finish := monitor.watch(func(d Document) error { seen <- d; return nil })
			defer finish()
			for _, status := range tc.status {
				select {
				case d := <-seen:
					want := Document{"event": "host-usb", "status": status}
					if status != "observation-interrupted" {
						want["usb_port"] = "1-1"
						want["usb_address"], want["vendor_id"], want["product_id"] = int64(5), int64(13852), int64(2)
					}
					if !reflect.DeepEqual(d, want) {
						t.Fatalf("got %v, want %v", d, want)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("no event for silent loader")
				}
			}
		})
	}
}

func TestMacUSBEvidenceCancel(t *testing.T) {
	start := Document{"usb_address": 5, "vendor_id": 13852, "product_id": 2}
	started, stopped := make(chan struct{}), make(chan struct{})
	read := func(ctx context.Context) (*stationusb.MacTree, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return nil, ctx.Err()
	}
	for _, old := range []string{"", "1", "0000000000000000", "invalid"} {
		if sampleMacUSB(t.Context(), "1-1", old, start, read).drain != nil || start["usb_observation"] != "unavailable-on-host" {
			t.Fatal("old selector must not start a query")
		}
	}
	m := sampleMacUSB(t.Context(), "1-1", "0000000000000001", start, read)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("not started")
	}
	if err := m.drain(func(Document) error { return errors.New("unexpected event") }); err != nil {
		t.Fatal(err)
	}
	m.close()
	select {
	case <-stopped:
	default:
		t.Fatal("reader leaked")
	}
	if err := m.drain(func(Document) error { return errors.New("cancellation is not a disconnect") }); err != nil {
		t.Fatal(err)
	}
}

func TestMacUSBHiddenDownstream(t *testing.T) {
	// A partial hub cannot prove that the loader attached below it was unplugged.
	const branch = `<dict><key>IOObjectClass</key><string>IOUSBHostDevice</string>
		<key>locationID</key><integer>0</integer><key>PortNum</key><integer>1</integer>
		<key>bDeviceClass</key><integer>9</integer><key>idVendor</key><integer>100</integer>
		<key>IORegistryEntryChildren</key><array><dict>
		<key>USB Address</key><integer>8</integer><key>locationID</key><integer>0</integer>
		<key>PortNum</key><integer>3</integer><key>idVendor</key><integer>100</integer><key>idProduct</key><integer>200</integer>
		</dict></array></dict>`
	const peer = `<dict><key>locationID</key><integer>0</integer><key>PortNum</key><integer>2</integer>
		<key>USB Address</key><integer>9</integer><key>idVendor</key><integer>100</integer><key>idProduct</key><integer>200</integer>
		<key>IORegistryEntryID</key><integer>201</integer><key>sessionID</key><integer>42</integer></dict>`
	const start = `<plist><array><dict><key>locationID</key><integer>0</integer><key>IORegistryEntryChildren</key><array>`
	for _, test := range []struct {
		name, row  string
		knownEmpty bool
	}{
		{"partial-hub", branch, true},
		{"vendor-hub", strings.Replace(branch, "IOUSBHostDevice", "FixtureHub", 1), true},
		{"unlocated-bus", strings.Replace(branch, "locationID", "missing", 1), false},
		{"unlocated-hub", strings.Replace(branch, "PortNum", "missing", 1), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := stationusb.MacTopology(strings.NewReader(start + test.row + peer + "</array></dict></array></plist>"))
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{"1-1", "1-1.3", "1-1.3.4", "2-4"} {
				if _, ok := sampleEndpoint(tree, path); ok {
					t.Error("claimed absent", path)
				}
			}
			if d, ok := sampleEndpoint(tree, "1-2"); !ok || d.session != 42 {
				t.Fatal("unrelated peer lost", d, ok)
			}
			if d, ok := sampleEndpoint(tree, "1-10.3"); ok != test.knownEmpty || d.session != 0 {
				t.Fatal("unrelated path", d, ok)
			}
		})
	}
}
