//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationowner"
)

func TestCollectorStartupRollback(t *testing.T) {
	opts := Options{Base: t.TempDir(), Directory: t.TempDir()}
	var ports []testPort
	for i := range 4 {
		ports = append(ports, virtualPort(t, opts.Directory, fmt.Sprintf("uart-%d", i)))
	}
	records := prepareStation(t, opts, ports...)
	path := filepath.Join(opts.Base, "collector-handoff.json")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range []string{"listener", "discovery", "cancel"} {
		attempt := opts
		if failure == "discovery" {
			attempt.Directory = path // regular file instead of a directory
		}
		s := newTestStation(t, attempt)
		if other, err := Open(t.Context(), opts); !errors.Is(err, stationowner.ErrBusy) {
			if other != nil {
				other.Close()
			}
			t.Fatal("ownership lost before first scan", err)
		}
		switch failure {
		case "listener":
			// The Linux service closes immediately if it cannot bind.
		case "discovery":
			if err := s.Scan(t.Context()); err == nil {
				t.Fatal("expected failed discovery")
			}
		case "cancel":
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := s.Scan(ctx); err == nil {
				t.Fatal("expected interrupted scan")
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, original) {
			t.Fatal(failure, "changed the previous collector's evidence", err)
		}
	}
	next := newTestStation(t, opts)
	for range 2 {
		if err := next.Scan(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("handoff not consumed at first scan", err)
		}
		for _, r := range records {
			if a := next.ports[r.Key]; a == nil || a.serial() != r.Serial {
				t.Fatal("lost board after failed startup", r.Key)
			}
		}
	}
}

func TestCollectorStartupReplacedHandoff(t *testing.T) {
	opts := Options{Base: t.TempDir(), Directory: t.TempDir()}
	records := prepareStation(t, opts, virtualPort(t, opts.Directory, "slot"))
	s := newTestStation(t, opts)
	path := s.config.Handoff
	records[0].Serial = "replacement"
	if err := saveHandoff(path, records); err != nil {
		t.Fatal(err)
	}
	replacement, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: "@decklab-test-" + randomID()})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := s.Serve(ctx, listener, cancel); !errors.Is(err, errHandoff) || len(s.ports) != 0 {
		t.Fatal("replacement must stop startup before opening readers", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, replacement) {
		t.Fatal("modified the replacement handoff", err)
	}
}
