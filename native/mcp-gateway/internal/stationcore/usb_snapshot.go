//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"fmt"
	"runtime"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationusb"
)

// macOS provides one hierarchy for all ports. Read it once per operation,
// outside any registry transaction, and use the same view for every row.
// A failed read has no active attachments. Never trust a saved path instead.
type usbSnapshot struct {
	mac       *stationusb.MacTree
	nodes     map[string]object
	serial    map[string]string
	callouts  map[string]string
	warnings  []object
	adb       map[string]stationusb.Instance
	sessions  map[string]uint64
	device    func(string) (stationusb.Instance, float64)
	companion func(string) string
}

func (snap *usbSnapshot) serialPath(a *attachment) string {
	if a.callout != "" && snap.callouts[a.port.Device] == a.callout {
		return snap.serial[a.port.Device]
	}
	return ""
}

func (s *Station) directoryUSB(ctx context.Context) *usbSnapshot {
	if s.config.simulated || runtime.GOOS != "darwin" {
		return nil
	}
	if s.readUSB == nil {
		return &usbSnapshot{}
	}
	snap, err := s.readUSB(ctx)
	if err != nil || snap == nil {
		return &usbSnapshot{}
	}
	return snap
}

func (snap *usbSnapshot) inspect(port string) (stationusb.Instance, float64) {
	if snap == nil {
		return stationusb.Device(port)
	}
	if snap.device != nil {
		return snap.device(port)
	}
	return stationusb.Instance{}, 0
}

func (snap *usbSnapshot) matchADB(c *stationadb.Client, d stationadb.Device) bool {
	if !c.Ready() || !d.Generation.Known() {
		return false
	}
	if snap != nil {
		return snap.adb[d.Port] == d.Generation
	}
	return c.Generation != nil && c.Verify(d)
}

func (snap *usbSnapshot) matchSession(port, value string) bool {
	session := snap.sessions[port]
	return session != 0 && fmt.Sprintf("%016x", session) == value
}
