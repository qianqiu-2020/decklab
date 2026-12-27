//go:build darwin || linux

package stationflash

import (
	"context"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationusb"
)

type macEndpoint struct {
	session                  uint64
	address, vendor, product int64
}

func (d macEndpoint) event(port, status string) Document {
	return Document{"event": "host-usb", "status": status, "usb_port": port,
		"usb_address": d.address, "vendor_id": d.vendor, "product_id": d.product}
}

// Missing USB devices are evidence only on a controller we actually read.
// An incomplete entry or a failed IORegistry query says nothing about removal.
func sampleEndpoint(tree *stationusb.MacTree, port string) (macEndpoint, bool) {
	if tree == nil {
		return macEndpoint{}, false
	}
	if tree.Nodes[port] == nil {
		bus, _, _ := strings.Cut(port, "-")
		for _, row := range tree.Buses {
			if id, ok := row["bus"].(int); ok && strconv.Itoa(id) == bus {
				return macEndpoint{}, true
			}
		}
		return macEndpoint{}, false
	}
	id := tree.Instances[port]
	return macEndpoint{tree.Sessions[port], int64(id.Address), int64(id.Vendor), int64(id.Product)}, id.Known() && tree.Sessions[port] != 0
}

// Sampling is diagnostic only. No device opens, neighbor guesses, or writes.
// On an unchanged port a new session can reuse the previous USB address.
// Session IDs are compared privately and never included in the journal.
func sampleMacUSB(parent context.Context, port, instance string, start Document, read func(context.Context) (*stationusb.MacTree, error)) usbMonitor {
	start["usb_observation"], start["watched_usb_ports"] = "unavailable-on-host", []string{}
	n, e := strconv.ParseUint(instance, 16, 64)
	prev := macEndpoint{n, count64(start["usb_address"]), count64(start["vendor_id"]), count64(start["product_id"])}
	if e != nil || len(instance) != 16 || n == 0 || !stationusb.ValidPath(port) || prev.address <= 0 || prev.vendor <= 0 || prev.product <= 0 {
		return usbMonitor{}
	}
	start["usb_observation"], start["watched_usb_ports"] = "sampling", []string{port}
	ctx, cancel := context.WithCancel(parent)
	events := make(chan Document, 2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		notify := func(d Document) bool {
			select {
			case events <- d:
				return true
			case <-ctx.Done():
				return false
			}
		}
		// Establish the baseline on this controller first. A stale selection
		// or a transition before our first sample cannot prove a disconnect.
		first := true
		lastChange := time.Now()
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			tree, err := read(ctx)
			if ctx.Err() != nil {
				return
			}
			cur, ok := sampleEndpoint(tree, port)
			if err != nil || !ok || cur != prev && (first || cur.session == prev.session) {
				notify(Document{"event": "host-usb", "status": "observation-interrupted"})
				return
			}
			first = false
			if cur != prev {
				if prev.session != 0 && !notify(prev.event(port, "remove")) {
					return
				}
				if cur.session != 0 && !notify(cur.event(port, "add")) {
					return
				}
				prev, lastChange = cur, time.Now()
			}
			// Back off during a long transfer. Never wait for IORegistry
			// in the executor's event, cancellation or journal paths.
			delay := time.Second
			if time.Since(lastChange) < 10*time.Second {
				delay = 250 * time.Millisecond
			}
			timer.Reset(delay)
		}
	}()
	return usbMonitor{close: func() { cancel(); <-done }, drain: func(record EventSink) error {
		for {
			select {
			case d := <-events:
				if err := record(d); err != nil {
					return err
				}
			default:
				return nil
			}
		}
	}}
}
