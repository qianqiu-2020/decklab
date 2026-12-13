//go:build decklab_registry_slice

package stationcore

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

func TestAutomaticMarkerPromotion(t *testing.T) {
	const marker = "boot-4e75e47e-c41f-4e9b-8f61-ccc2d2e2c1e9"
	const serial = "TEST-BOARD-1"
	for _, mode := range []string{"original-port", "moved", "manual", "other-source", "conflict", "late-move", "unconfirmed-marker", "already-online"} {
		t.Run(mode, func(t *testing.T) {
			f := pendingStation(t)
			s, a := f.s, f.a
			port, src := a.port.Key, "boot-marker"
			if mode == "moved" {
				port = "another-port"
			}
			if mode == "other-source" {
				src = "soc-sysfs"
			}
			raw, _ := json.Marshal(object{"serial": marker, "identity_status": "provisional", "serial_source": src})
			name, id := "kept-name", randomID()
			seed := stationtask.IdentityRequest{Action: "bind", Serial: marker, Path: port, Device: "fixture", Info: raw, ConnectionID: &id, Label: &name}
			saved, err := s.registry.Identity(t.Context(), seed)
			if err != nil {
				t.Fatal(err)
			}
			old, err := newBoard(*saved.Board, "")
			if err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			s.boards[marker] = old
			s.mu.Unlock()
			root := filepath.Join(s.config.Base, "logs")
			previous := filepath.Join(root, old.archive)
			if err = os.MkdirAll(previous, 0700); err != nil {
				t.Fatal(err)
			}
			const file = "serial-20260105.log"
			if err = os.WriteFile(filepath.Join(previous, file), []byte("marker history\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "conflict" {
				if _, err = s.registry.Identity(t.Context(), stationtask.IdentityRequest{Action: "mark-conflict", Serial: marker}); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "already-online" {
				peer := virtualPort(t, s.config.Directory, "peer")
				if err = s.Scan(t.Context()); err != nil {
					t.Fatal(err)
				}
				s.mu.Lock()
				s.ports[peer.port.Key].board = old
				s.mu.Unlock()
			}
			info := object{"serial": serial, "boot_marker": marker, "eeprom_serial": serial, "hostname": "demo"}
			if mode == "unconfirmed-marker" {
				delete(info, "boot_marker")
			}
			if mode == "late-move" {
				seed.Path = "moved-after-scan"
				seed.Label = nil
				if _, err = s.registry.Identity(t.Context(), seed); err != nil {
					t.Fatal(err)
				}
				info["serial_source"], info["identity_status"] = "eeprom-onie", "confirmed"
				data, _ := json.Marshal(info)
				_, err = s.registry.Bind(t.Context(), stationtask.IdentityRequest{Action: "promote", OldSerial: marker, Serial: serial, Info: data, Path: port, Device: a.port.Device, ConnectionID: &a.id}, func() bool { return true })
			} else {
				j := &job{ctx: t.Context(), automatic: mode != "manual", target: view{a: a}, s: s}
				err = j.bind(info, stationuart.IdentityEvidence{Reported: serial, ReportedUsable: true, EEPROM: serial, Marker: marker})
			}
			lookup := func(key string) *stationtask.BoardRecord {
				reply, e := s.registry.Directory(t.Context(), stationtask.DirectoryRequest{Action: "lookup", Serial: &key})
				if e != nil {
					t.Fatal(e)
				}
				return reply.Record.Board
			}
			if mode != "original-port" {
				var problem *stationtask.QueueFailure
				if !errors.As(err, &problem) || problem.Status != 409 || a.serial() != "" || lookup(marker) == nil || lookup(serial) != nil {
					t.Fatalf("unconfirmed promotion: %v", err)
				}
				if _, e := os.Stat(filepath.Join(previous, file)); e != nil {
					t.Fatal(e)
				}
				if _, e := os.Stat(filepath.Join(root, serial, file)); !os.IsNotExist(e) {
					t.Fatal("uncommitted copy retained")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			live := lookup(serial)
			if live == nil || live.Label != name || live.LastPath != port || a.serial() != serial || lookup(marker) != nil {
				t.Fatalf("old or incomplete identity: %v", live)
			}
			s.mu.RLock()
			mapped, orphan := s.boards[serial], s.boards[marker]
			s.mu.RUnlock()
			if mapped != a.board || orphan != nil || mapped.info["serial_source"] != "eeprom-onie" {
				t.Fatal("stale provisional identity in directory")
			}
			if _, e := os.Stat(previous); !os.IsNotExist(e) {
				t.Fatal("stale provisional directory")
			}
			if b, e := os.ReadFile(filepath.Join(root, serial, file)); e != nil || string(b) != "marker history\n" {
				t.Fatal("missing history", e)
			}
		})
	}
}
