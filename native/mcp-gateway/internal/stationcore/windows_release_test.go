//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"sync"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

func TestWindowsShutdownHandoff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := stationuart.Port{Key: "usb-demo", Device: "COM42", Identity: [3]uint64{1, 2, 3}}
	a := &attachment{port: p, stop: make(chan struct{}), board: &board{record: stationtask.BoardRecord{Serial: "DEMO"}}}
	s := &Station{ctx: ctx, stop: cancel, ports: map[string]*attachment{p.Key: a}}
	var workers sync.WaitGroup
	for range 5 {
		workers.Go(s.ReleaseWindows)
	}
	workers.Wait()
	if !a.stopping.Load() || ctx.Err() == nil {
		t.Fatal("reader did not stop")
	}
	if records := s.windowsHandoff([]stationuart.Port{p}); len(records) != 1 || records[0].Serial != "DEMO" {
		t.Fatal(records)
	}
	moved := p
	moved.Device = "COM43"
	changed := p
	changed.Identity[2]++
	for _, ports := range [][]stationuart.Port{nil, {moved}, {changed}, {p, p}} {
		if len(s.windowsHandoff(ports)) != 0 {
			t.Fatal("changed or ambiguous endpoint accepted")
		}
	}
	a.board = &board{record: stationtask.BoardRecord{Serial: "NEW"}}
	if len(s.windowsHandoff([]stationuart.Port{p})) != 0 {
		t.Fatal("replacement inherited display")
	}
	a.board = a.exitBoard
	a.armedUntil = time.Now().Add(time.Minute)
	if len(s.windowsHandoff([]stationuart.Port{p})) != 0 {
		t.Fatal("pending switch inherited display")
	}
}
func TestWindowsShutdownPaused(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := stationuart.Port{Key: "usb-demo", Device: "COM5", Identity: [3]uint64{1, 2, 3}}
	a := &attachment{port: p, stop: make(chan struct{}), board: &board{record: stationtask.BoardRecord{Serial: "DEMO"}}}
	a.pause.request = &serialHandoff{}
	s := &Station{ctx: ctx, stop: cancel, ports: map[string]*attachment{p.Key: a}}
	s.ReleaseWindows()
	if len(s.windowsHandoff([]stationuart.Port{p})) != 0 {
		t.Fatal("paused port inherited display")
	}
}
