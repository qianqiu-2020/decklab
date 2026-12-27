//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"math"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
	"decklab/mcp-gateway/internal/usbstat"
)

// macOS exposes counters for some drivers but not for all USB transfers.
// Keep statistics out of the topology and collect deltas only on demand.
type macSample struct {
	flash  *usbstat.Window
	tree   *stationusb.MacTree
	serial map[string]map[*attachment]stationusb.MacByteCounts
}

func (s *Station) macSample(tree *stationusb.MacTree) macSample {
	sample := macSample{tree: tree, serial: map[string]map[*attachment]stationusb.MacByteCounts{}}
	rows, _ := s.views()
	snap := macSnapshot(tree)
	for _, v := range rows {
		if !v.live() || v.a.written == nil {
			continue
		}
		a := v.a
		path := snap.serialPath(a)
		if path == "" || s.serialHidden(a.port.Device) || s.controlPortExcluded(a.port.Device) || !stationuart.Attached(s.config.Directory, a.port) || !s.current(v) {
			continue
		}
		if sample.serial[path] == nil {
			sample.serial[path] = map[*attachment]stationusb.MacByteCounts{}
		}
		// Never read a.device. A plugin can temporarily reopen the line.
		sample.serial[path][a] = stationusb.MacByteCounts{Written: uint64(a.written.Load()), Read: uint64(a.bytes.Load())}
	}
	return sample
}

// A USB device can have multiple callouts or logical units. Losing or
// replacing even one invalidates the aggregate for this sample.
func macDelta[K comparable](before, after map[K]stationusb.MacByteCounts) (tx, rx float64, ok bool) {
	if len(before) == 0 || len(before) != len(after) {
		return 0, 0, false
	}
	for id, first := range before {
		last, found := after[id]
		if !found || last.Written < first.Written || last.Read < first.Read {
			return 0, 0, false
		}
		tx += float64(last.Written - first.Written)
		rx += float64(last.Read - first.Read)
	}
	return tx, rx, true
}

func macPayload(before, after macSample, path string, adb func(string, stationusb.Instance) (uint64, uint64, bool), elapsed time.Duration) object {
	gen := after.tree.Instances[path]
	row := object{"instance": gen.Key(), "supported": false}
	if !gen.Known() || gen != before.tree.Instances[path] || elapsed <= 0 {
		return row
	}
	var sources []string
	var sent, received float64
	if before.serial[path] != nil || after.serial[path] != nil {
		tx, rx, ok := macDelta(before.serial[path], after.serial[path])
		if !ok {
			return row
		}
		sources = append(sources, "serial")
		sent += tx
		received += rx
	}
	start, had := before.tree.Storage[path]
	end, has := after.tree.Storage[path]
	if had || has {
		tx, rx, ok := macDelta(start, end)
		if !ok {
			return row
		}
		sources = append(sources, "storage")
		sent += tx
		received += rx
	}
	if before.tree.ADB[path] == gen && after.tree.ADB[path] == gen {
		// An advertised interface alone does not prove an active channel.
		if tx, rx, ok := adb(path, gen); ok && (tx != 0 || rx != 0) {
			sources = append(sources, "adb")
			sent += float64(tx)
			received += float64(rx)
		}
	}
	if c, ok := before.flash.Bytes(path, after.tree); ok {
		sources = append(sources, "flash")
		sent += float64(c.Written)
		received += float64(c.Read)
	}
	if len(sources) != 0 {
		row["supported"], row["sources"] = true, sources
		row["tx_bytes_per_second"] = math.RoundToEven(sent / elapsed.Seconds())
		row["rx_bytes_per_second"] = math.RoundToEven(received / elapsed.Seconds())
	}
	return row
}

func (s *Station) macRates(ctx context.Context, read func(context.Context) (*stationusb.MacTree, error), interval time.Duration) object {
	unavailable := object{"available": false, "platform": "darwin", "reason": "当前控制机无法读取 USB 实时速率。"}
	first, err := read(ctx)
	if err != nil || ctx.Err() != nil {
		return unavailable
	}
	before := s.macSample(first)
	adb := stationadb.StartUSBTraffic(first.ADB)
	if adb == nil {
		return object{"available": true, "pending": true}
	}
	defer adb.Close()
	start := time.Now()
	before.flash = usbstat.Start(first)
	defer before.flash.Close()
	select {
	case <-ctx.Done():
		return unavailable
	case <-time.After(interval):
	}
	last, err := read(ctx)
	if err != nil || ctx.Err() != nil {
		return unavailable
	}
	after := s.macSample(last)
	before.flash.Close()
	adb.Close()
	elapsed := time.Since(start)
	devices := object{}
	for path := range last.Instances {
		devices[path] = macPayload(before, after, path, adb.Bytes, elapsed)
	}
	return object{"platform": "darwin", "throughput_scope": "payload", "available": true, "dropped": 0, "devices": devices}
}
