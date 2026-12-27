//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

func TestMacSerialWriteCounter(t *testing.T) {
	p := virtualPort(t, t.TempDir(), "isolated")
	a := &attachment{port: p.port, settings: DefaultSettings(), written: new(atomic.Int64)}
	line, e := a.openLine()
	if e != nil {
		t.Fatal(e)
	}
	defer line.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	guards := stationuart.WriteGuards{
		BeforeOpen: func(context.Context) error { return nil },
		BeforeWrite: func(_ context.Context, accepted int) error {
			if accepted == 2 {
				return context.Canceled
			}
			return nil
		},
		Bytewise: true,
	}
	n, err := line.Write(ctx, []byte("abc"), guards)
	if !errors.Is(err, context.Canceled) || n != 2 || a.written.Load() != 2 {
		t.Fatal("partial write counted incorrectly", n, err, a.written.Load())
	}
	if n, err = line.Write(ctx, []byte("d"), guards); n != 1 || err != nil || a.written.Load() != 3 {
		t.Fatal(n, err, a.written.Load())
	}
	guards.BeforeOpen = func(context.Context) error { return context.Canceled }
	if n, err = line.Write(ctx, []byte("e"), guards); n != 0 || err == nil || a.written.Load() != 3 {
		t.Fatal("refused bytes counted", n, err, a.written.Load())
	}
}

func TestMacPayloadCounterScope(t *testing.T) {
	const path = "1-2"
	gen := stationusb.Instance{Node: 10, Address: 2}
	a := &attachment{id: "first"}
	sample := func(step uint64) macSample {
		tree := &stationusb.MacTree{
			Instances: map[string]stationusb.Instance{path: gen},
			ADB:       map[string]stationusb.Instance{path: gen},
			Storage: map[string]map[uint64]stationusb.MacByteCounts{path: {
				1: {Read: 100 + step*18, Written: 50 + step*12},
				2: {Read: 110 + step*6, Written: 50 + step*4},
			}},
		}
		return macSample{tree: tree, serial: map[string]map[*attachment]stationusb.MacByteCounts{path: {a: {Read: 6 + step*10, Written: 7 + step*20}}}}
	}
	adb := func(p string, id stationusb.Instance) (uint64, uint64, bool) {
		if p != path || id != gen {
			t.Fatal("wrong endpoint")
		}
		return 4, 2, true
	}
	before, after := sample(0), sample(1)
	got := macPayload(before, after, path, adb, 2*time.Second)
	if !reflect.DeepEqual(got, object{"instance": "10:2", "supported": true, "sources": []string{"serial", "storage", "adb"}, "tx_bytes_per_second": 20.0, "rx_bytes_per_second": 18.0}) {
		t.Fatal(got)
	}
	for _, alter := range []func(macSample){
		func(b macSample) { b.tree.Instances[path] = stationusb.Instance{Node: 11, Address: 2} },
		func(b macSample) { delete(b.tree.Storage[path], 2) },
		func(b macSample) { b.tree.Storage[path][2] = stationusb.MacByteCounts{Read: 1, Written: 9} },
		func(b macSample) {
			delete(b.serial[path], a)
			b.serial[path][&attachment{}] = stationusb.MacByteCounts{Read: 20, Written: 30}
		},
	} {
		after := sample(1)
		alter(after)
		got := macPayload(before, after, path, adb, time.Second)
		if got["supported"] != false || got["tx_bytes_per_second"] != nil || got["rx_bytes_per_second"] != nil {
			t.Fatal("unstable counters accepted", got)
		}
	}
}

func TestMacRatesUnsupportedAndCancelled(t *testing.T) {
	s := &Station{}
	const path = "1-3"
	read := func(context.Context) (*stationusb.MacTree, error) {
		gen := stationusb.Instance{Node: 9, Address: 7}
		return &stationusb.MacTree{Instances: map[string]stationusb.Instance{path: gen}, ADB: map[string]stationusb.Instance{path: gen}}, nil
	}
	sample := s.macRates(t.Context(), read, 0)
	if sample["throughput_scope"] != "payload" || sample["available"] != true || !reflect.DeepEqual(child(child(sample, "devices"), path), object{"instance": "9:7", "supported": false}) {
		t.Fatal("unobserved device must not show zero", sample)
	}
	active := stationadb.StartUSBTraffic(nil)
	if active == nil {
		t.Fatal("leaked active window")
	}
	t.Cleanup(active.Close)
	if got := s.macRates(t.Context(), read, 0); got["pending"] != true || got["devices"] != nil {
		t.Fatal(got)
	}
	active.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var reads int
	res := s.macRates(ctx, func(ctx context.Context) (*stationusb.MacTree, error) {
		reads++
		if reads == 2 {
			cancel()
		}
		return read(ctx)
	}, 0)
	if reads != 2 || res["available"] != false || res["devices"] != nil {
		t.Fatal(res)
	}
	if got := s.macRates(t.Context(), read, 0); got["pending"] == true {
		t.Fatal("cancelled window still active")
	}
}
