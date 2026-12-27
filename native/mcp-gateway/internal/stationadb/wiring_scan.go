package stationadb

import (
	"context"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationusb"
)

// WiringScan creates a read-only discovery pass for a group of queries. A
// cached identity is valid only on the original USB enumeration. Commands
// always use the live Client instead.
func (c *Client) WiringScan(ctx context.Context) (*Client, error) {
	timeout := 3 * time.Second
	if c.Windows {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	listing, e := c.Listing(ctx)
	if e != nil || ctx.Err() != nil {
		return nil, ErrListing
	}
	type probe struct {
		mu         sync.Mutex
		port       string
		generation stationusb.Instance
		device     Device
		err        error
		done       bool
	}
	var probes sync.Map
	for port, ids := range parseList(listing).online {
		if len(ids) != 1 {
			continue
		}
		probes.Store(ids[0], &probe{port: port, generation: c.Generation(port)})
	}
	scan := &Client{Windows: c.Windows, Generation: c.Generation, requireInstance: c.requireInstance}
	scan.Listing = func(context.Context) (string, error) { return listing, nil }
	var once sync.Once
	var extra []string
	var extraErr error
	scan.ExtraUSB = func(ctx context.Context) ([]string, error) {
		once.Do(func() { extra, extraErr = c.ExtraUSB(ctx) })
		return extra, extraErr
	}
	scan.Identify = func(ctx context.Context, id string) (Device, error) {
		value, _ := probes.LoadOrStore(id, &probe{})
		entry := value.(*probe)
		entry.mu.Lock()
		defer entry.mu.Unlock()
		if entry.port != "" && c.Generation(entry.port) != entry.generation {
			return Device{}, ErrChanged
		}
		if !entry.done {
			entry.device, entry.err = c.Identify(ctx, id)
			entry.done = true
		}
		return entry.device, entry.err
	}
	return scan, nil
}
