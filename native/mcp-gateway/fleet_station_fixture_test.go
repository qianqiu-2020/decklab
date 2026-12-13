//go:build decklab_registry_slice

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationweb"
	"decklab/mcp-gateway/internal/strictjson"
)

// Only tools/test_fleet_station.py opts into this test. The installed binary
// and ordinary demos have no enrollment switch. A closed stdin ends the test.
func TestFleetStationFixture(t *testing.T) {
	if os.Getenv("DECKLAB_FLEET_FIXTURE") != "1" || flag.Lookup("test.run").Value.String() != "^TestFleetStationFixture$" {
		t.Skip("requires the isolated station/center runner")
	}
	port, err := strconv.ParseUint(os.Getenv("DECKLAB_FIXTURE_CENTER_PORT"), 10, 16)
	if err != nil || port == 0 {
		t.Fatal("expected a temporary center port")
	}
	center := "http://127.0.0.1:" + strconv.FormatUint(port, 10)
	version := os.Getenv("DECKLAB_FIXTURE_VERSION")
	if version == "" {
		t.Fatal("missing fixture version")
	}
	if err := clearDemoEnvironment(); err != nil {
		t.Fatal(err)
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	station, err := stationcore.OpenDemo(ctx, base, "", version)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := station.Close(); err != nil {
			t.Error(err)
		}
	}()
	store, err := stationaccess.Open(ctx, filepath.Join(base, "agent-grants.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	backend, closeBackend := stationweb.DemoLink(ctx, station)
	defer closeBackend()
	server := httptest.NewUnstartedServer(nil)
	defer server.Listener.Close()
	host := server.Listener.Addr().String()
	cfg := stationweb.Config{Backend: backend, Store: store, StaticRoot: root, Settings: stationcore.NewSettings(base, "web"),
		Version: version, Language: "auto", LocalPort: server.Listener.Addr().(*net.TCPAddr).Port}
	// Resolve deployment defaults against the empty fixture installation.
	cfg.Fleet, err = stationweb.OpenFleet(ctx, base, t.TempDir(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer cfg.Fleet.Close()
	web, err := nativeWeb(cfg, catalog{})
	if err != nil {
		t.Fatal(err)
	}
	server.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	server.Config.ReadHeaderTimeout = 5 * time.Second
	server.Config.ReadTimeout = 15 * time.Second
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/api/fleet-node" {
			web.ServeDemo(w, r)
			return
		}
		if r.Method == "POST" && !fleetFixtureTarget(r, center) {
			http.Error(w, "only the paired loopback center is allowed", http.StatusForbidden)
			return
		}
		web.ServeHTTP(w, r)
	})
	server.Start()
	done := make(chan struct{})
	go func() {
		defer close(done)
		web.Reconcile(ctx)
	}()
	defer func() {
		cancel()
		server.Close()
		<-done
	}()
	if err := json.NewEncoder(os.Stdout).Encode(map[string]string{"address": server.URL}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

func fleetFixtureTarget(r *http.Request, center string) bool {
	if r.ContentLength <= 0 || r.ContentLength > 65536 {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 65537))
	if err != nil || int64(len(raw)) != r.ContentLength {
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	value, err := strictjson.Decode(raw)
	body, ok := value.(map[string]any)
	if err != nil || !ok {
		return false
	}
	switch body["action"] {
	case "enroll":
		return body["center_url"] == center
	case "configure", "unenroll":
		return true
	}
	return false
}

func TestFleetFixtureTarget(t *testing.T) {
	const center = "http://127.0.0.1:8080"
	for body, want := range map[string]bool{
		`{"action":"enroll","center_url":"http://127.0.0.1:8080"}`:                                      true,
		`{"action":"configure"}`:                                                                        true,
		`{"action":"unenroll"}`:                                                                         true,
		`{"action":"self-enroll"}`:                                                                      false,
		`{"action":"enroll","center_url":"https://center.example.test"}`:                                false,
		`{"action":"enroll","center_url":"http://127.0.0.1:8081"}`:                                      false,
		`{"action":"enroll","center_url":"http://127.0.0.1:8080","center_url":"http://127.0.0.1:8081"}`: false,
	} {
		r := httptest.NewRequest("POST", "/api/fleet-node", bytes.NewBufferString(body))
		if fleetFixtureTarget(r, center) != want {
			t.Errorf("unexpected enrollment decision for %s", body)
		}
	}
}
