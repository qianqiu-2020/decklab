//go:build darwin || linux

package stationadb

import (
	"context"
	"fmt"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationusb"
)

// The macOS backend prints a decimal locationID with a literal X suffix.
// Resolve it against the current IOService tree before normal discovery.
// A socket or a serial that happens to look like a USB path is not evidence.
func configureMacUSB(c *Client, dial Dial, read func(context.Context) (*stationusb.MacTree, error)) {
	start := c.Listing
	c.requireInstance = true
	c.Listing = func(ctx context.Context) (string, error) {
		// Allow only the bundled CLI to start the local server. Its plain
		// text listing lacks the transport type, so use one typed snapshot.
		if _, err := start(ctx); err != nil {
			return "", err
		}
		conn, err := dial(ctx)
		if err != nil {
			return "", ErrListing
		}
		cancel := context.AfterFunc(ctx, func() { conn.Close() })
		defer cancel()
		rows, err := trackDevices(conn)
		if err != nil || ctx.Err() != nil {
			return "", ErrListing
		}
		tree, err := read(ctx)
		if err != nil || ctx.Err() != nil {
			return "", ErrListing
		}
		seen := map[string]bool{}
		var out strings.Builder
		for _, row := range rows {
			if row.kind == "SOCKET" {
				continue
			}
			path := tree.ADBPath(row.address)
			if row.kind != "USB" || path == "" || seen[path] {
				// Never mark an ambiguous or unverified transport "offline":
				// that would allow the serial recovery path to restart adbd.
				return "", ErrListing
			}
			seen[path] = true
			state := "offline"
			switch row.state {
			case "DEVICE":
				state = "device"
			case "UNAUTHORIZED", "AUTHORIZING":
				state = "unauthorized"
			case "NOPERMISSION":
				state = "no"
			case "OFFLINE", "CONNECTING", "DETACHED", "BOOTLOADER", "HOST", "RECOVERY", "SIDELOAD", "RESCUE":
			default:
				return "", ErrListing
			}
			fmt.Fprintf(&out, "usb %s usb:%s transport_id:%s\n", state, path, row.id)
		}
		return out.String(), nil
	}
	c.Generation = func(port string) stationusb.Instance {
		if stationusb.ValidPath(port) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if tree, err := read(ctx); err == nil {
				return tree.ADB[port]
			}
		}
		return stationusb.Instance{}
	}
}
