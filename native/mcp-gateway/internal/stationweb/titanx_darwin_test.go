//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationtitanx"
)

// This opt-in test runs the actual paired programs from a staged Mac bundle.
// Keep MQTT at the first CONNECT so the worker cannot report system details,
// subscribe to commands or discover hardware. Use no installed configuration.
func TestMacTitanXBundledLifecycle(t *testing.T) {
	root := os.Getenv("DECKLAB_TEST_MAC_CASES")
	if root == "" {
		t.Skip("set DECKLAB_TEST_MAC_CASES to a reviewed bundle")
	}
	meta, err := os.ReadFile(filepath.Join(root, "installation.json"))
	if err != nil {
		t.Fatal(err)
	}
	var installation object
	if err = json.Unmarshal(meta, &installation); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	version := str(installation, "version")
	worker := NewMacTitanXWorker(root, base, version, nil)
	if worker == nil || worker.State(t.Context()) != "inactive" {
		t.Fatal("bundled worker not ready")
	}
	defer worker.Close()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err = os.MkdirAll(worker.station.GUI, 0700); err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	cfg, err := json.Marshal(object{"mode": "personal", "api_url": "https://" + address, "broker": "tcp://" + address,
		"allow_plain_mqtt": true, "node_id": "pc-fixture", "agent_key": "example-application", "mcp_token": "example-link",
		"slots": object{"1": "FIXTURE"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(worker.station.PersonalPath(), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(worker.station.GUI, "edge.yaml")
	for cycle := range 2 {
		origin := "http://" + address
		if worker.Tick(origin) != "activating" {
			t.Fatal("failed to start worker")
		}
		limit := time.Now().Add(8 * time.Second)
		if err = listener.SetDeadline(limit); err != nil {
			t.Fatal(err)
		}
		conn, err := listener.AcceptTCP()
		if err != nil {
			t.Fatalf("worker connection %v (%s)", err, worker.State(t.Context()))
		}
		defer conn.Close()
		if err = conn.SetReadDeadline(limit); err != nil {
			t.Fatal(err)
		}
		var b [1]byte
		if _, err = io.ReadFull(conn, b[:]); err != nil || b[0] != 0x10 {
			t.Fatal("expected local MQTT CONNECT")
		}
		if !stationtitanx.PersonalConfig(path) || worker.State(t.Context()) != "active" {
			t.Fatal("worker missing generated profile")
		}
		// Simulate a Web restart at the same origin. It must keep one
		// worker and leave the pending connection in place.
		done := worker.done
		if worker.Tick(origin) != "active" || worker.done != done {
			t.Fatal("new worker for existing origin")
		}
		if cycle == 0 {
			// A Web listener no longer reachable on a loopback address
			// cannot be used by the old worker.
			if worker.Tick("") != "inactive" {
				t.Fatal("worker survived a listener change")
			}
		} else {
			worker.Close()
		}
		if worker.State(t.Context()) != "inactive" {
			t.Fatal("worker still active")
		}
		if _, err = io.Copy(io.Discard, conn); err != nil {
			t.Fatal("worker did not close", err)
		}
		conn.Close()
	}
}
