package stationadb

import (
	"context"
	"slices"
	"time"

	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

// Topology inspects only ADB interfaces actually present in the caller's USB
// snapshot. Every result is bound to the same transport and device instance.
func (c *Client) Topology(parent context.Context, instances map[string]stationusb.Instance) (map[string]string, map[string]Device) {
	states, found := map[string]string{}, map[string]Device{}
	if len(instances) == 0 || c == nil || c.Listing == nil || c.Generation == nil || c.Identify == nil {
		return states, found
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	raw, e := c.Listing(ctx)
	if e != nil {
		return states, found
	}
	rows := parseList(raw)
	paths := make([]string, 0, len(instances))
	for p := range instances {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		state := rows.state[p]
		if state == "" {
			state = "unavailable"
		}
		states[p] = state
		ids := rows.online[p]
		gen := instances[p]
		if ctx.Err() != nil || state != "device" || len(ids) != 1 || !validTransportID(ids[0]) || !gen.Known() || c.Generation(p) != gen {
			continue
		}
		probe, stop := context.WithTimeout(ctx, 3*time.Second)
		d, e := c.Identify(probe, ids[0])
		expired := probe.Err() != nil
		stop()
		if e != nil || expired || !ValidBoot(d.BootID) || !stationuart.UsableSerial(d.Serial) || c.Generation(p) != gen {
			continue
		}
		d.Generation, d.Port, d.Transport = gen, p, ids[0]
		found[p] = d
	}
	return states, found
}
