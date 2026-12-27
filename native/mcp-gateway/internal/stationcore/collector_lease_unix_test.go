//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"decklab/mcp-gateway/internal/stationtask"
)

func TestCollectorHandoffKeptLease(t *testing.T) {
	opts, p := prepareAPIStation(t, false, 0)
	f := openAPIStation(t, opts, p)
	data := object{"scope": "board", "serial": "BOARD-1", "connection_id": f.a.id, "client_id": "first"}
	claim := f.call(t, "input-claim", data, 200)
	proof := claim["execution_lease"].(object)
	f.server.Close()
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	next := openAPIStation(t, opts, p)
	devices := next.call(t, "devices", nil, 200)["devices"].([]any)
	owner := devices[0].(object)["input_owner"]
	if !reflect.DeepEqual(owner, claim["input_owner"]) || next.a.id == f.a.id {
		t.Fatal("clean restart must preserve the board owner, generation and expiry but issue a new connection", owner)
	}
	data["execution_lease"] = proof
	data["data"] = "hello\r"
	next.call(t, "send", data, 404)
	data["connection_id"] = next.a.id
	data["client_id"] = "second"
	next.call(t, "send", data, 423)
	next.expect(t, "")
	data["client_id"] = "first"
	next.call(t, "input-renew", data, 200)
	next.call(t, "send", data, 200)
	next.expect(t, "hello\r")
	next.call(t, "input-release", data, 200)
}

func TestCollectorHandoffFencesUncertainLease(t *testing.T) {
	for _, kind := range []string{"crash", "crash-observed", "expired", "recovery", "hold", "stale", "unplug", "conflict", "replaced", "reserved"} {
		t.Run(kind, func(t *testing.T) {
			opts, p := prepareAPIStation(t, false, 0)
			if kind == "crash-observed" {
				opts.Checkpoint = filepath.Join(t.TempDir(), "observed")
			}
			f := openAPIStation(t, opts, p)
			data := object{"scope": "board", "serial": "BOARD-1", "connection_id": f.a.id, "client_id": "first"}
			proof := f.call(t, "input-claim", data, 200)["execution_lease"].(object)
			f.server.Close()
			db, err := openFixtureRegistry(f.s)
			if err != nil {
				t.Fatal(err)
			}
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := db.Exec(q, args...); err != nil {
					t.Fatal(err)
				}
			}
			switch kind {
			case "expired":
				exec("UPDATE board_input_owners SET expires=1")
			case "recovery":
				exec("UPDATE board_input_owners SET state='recovery'")
			case "conflict":
				exec("INSERT INTO identity_conflicts(serial,detected) VALUES('BOARD-1',1)")
			case "hold":
				id := randomID()
				exec("INSERT INTO tasks VALUES(?,'serial-command','web','','interrupted','{}','{}','',1,1,0)", id)
				exec("INSERT INTO flash_resource_holds VALUES('board:BOARD-1',?,'recovery',1)", id)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if err := f.s.close(kind != "crash" && kind != "crash-observed"); err != nil {
				t.Fatal(err)
			}
			if kind == "unplug" || kind == "replaced" {
				if err := os.Remove(filepath.Join(opts.Directory, p.port.Key)); err != nil {
					t.Fatal(err)
				}
				if kind == "replaced" {
					virtualPort(t, opts.Directory, p.port.Key)
				}
			}
			if kind == "reserved" {
				opts.Reserved = []string{p.port.Key}
			}
			s := newTestStation(t, opts)
			if kind == "stale" {
				s.prior.until = -1
			}
			if err := s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			if kind == "crash-observed" {
				if a := s.ports[p.port.Key]; a == nil || a.id == f.a.id || a.serial() != "BOARD-1" {
					t.Fatal("expected a new attachment for the same board")
				}
			}
			got, err := s.registry.Lease(t.Context(), stationtask.LeaseRequest{Action: "status", Serial: "BOARD-1", Actor: "service"})
			if err != nil || got.InputOwner == nil || got.InputOwner.ID != proof["id"] || got.InputOwner.State != "recovery" {
				t.Fatal("uncertain owner must stay fenced", kind, err, got.InputOwner)
			}
		})
	}
}

func TestCollectorHandoffKeepsOnlyTheConnectedAgentBoard(t *testing.T) {
	opts := Options{Base: t.TempDir(), Directory: t.TempDir()}
	p, q := virtualPort(t, opts.Directory, "uart-a"), virtualPort(t, opts.Directory, "uart-b")
	prepareStation(t, opts, p, q)
	first := newTestStation(t, opts)
	if err := first.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	claim := func(port testPort) stationtask.LeaseRequest {
		t.Helper()
		a := first.ports[port.port.Key]
		req := stationtask.LeaseRequest{Action: "claim", Serial: a.serial(), Actor: "shared-agent/0123456789abcdef", ConnectionID: a.id, TTL: 1800}
		res, err := first.registry.Lease(t.Context(), req)
		if err != nil || res.ExecutionLease == nil {
			t.Fatal("claim", err)
		}
		req.Action, req.Proof, req.ConnectionID = "renew", res.ExecutionLease, ""
		return req
	}
	a, b := claim(p), claim(q)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(opts.Directory, q.port.Key)); err != nil {
		t.Fatal(err)
	}
	next := newTestStation(t, opts)
	if err := next.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	other := a
	other.Proof = b.Proof
	if _, err := next.registry.Lease(t.Context(), other); err == nil {
		t.Fatal("foreign board proof accepted")
	}
	if _, err := next.registry.Lease(t.Context(), b); err == nil {
		t.Fatal("disconnected owner renewed")
	}
	res, err := next.registry.Lease(t.Context(), a)
	if err != nil || res.ExecutionLease == nil || *res.ExecutionLease != *a.Proof {
		t.Fatal("original proof not kept", err)
	}
	a.Action, a.TTL = "release", 0
	if _, err := next.registry.Lease(t.Context(), a); err != nil {
		t.Fatal("release", err)
	}
}
