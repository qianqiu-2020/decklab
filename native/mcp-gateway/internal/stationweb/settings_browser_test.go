//go:build decklab_registry_slice

package stationweb

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationdb"
	"decklab/mcp-gateway/internal/stationtask"
)

// Only tools/settings_smoke.js starts this fixture. Keep ordinary package
// tests independent of Chromium, stdin and the developer's station.
func TestSettingsBrowser(t *testing.T) {
	if os.Getenv("DECKLAB_SETTINGS_BROWSER") != "1" || flag.Lookup("test.run").Value.String() != "^TestSettingsBrowser$" {
		t.Skip("requires the settings browser runner")
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	base, ports := t.TempDir(), t.TempDir()
	t.Setenv("DECKLAB_STATIC", root)
	t.Setenv("DECKLAB_BY_PATH", ports)
	t.Setenv("DECKLAB_RESCUE_BIN", "")
	t.Setenv("DECKLAB_MCP_ENABLED", "0")
	seedBrowserPreferences(t, base)
	manifest := ""
	if bin := os.Getenv("DECKLAB_SETTINGS_CHANNEL_PROBE"); bin != "" {
		// Built by the browser runner from examples/channel-probe. The
		// sample never opens USB. The browser cannot supply an executable.
		manifest = filepath.Join(base, "channels.json")
		raw, err := json.Marshal(object{"version": 1, "channels": []object{{
			"id": "probe", "label": "JTAG", "type": "debug", "protocol": "rsp", "resource": "probe-1",
			"mode": "exclusive", "board_policy": "independent", "binding": "manual", "serial": "FIXTURE-A",
			"display": "device", "argv": []string{bin}, "actions": []object{{"id": "status", "label": "Status"}},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(manifest, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}

	// Serialize the combined restart with HTTP dispatch. Do not call Run or
	// Scan: the registry has one offline board and there are no live ports.
	var mu sync.Mutex
	var web *Server
	var collector *stationcore.Station
	restart := make(chan struct{}, 1)
	open := func() {
		mu.Lock()
		defer mu.Unlock()
		if collector != nil {
			if err := collector.Close(); err != nil {
				t.Fatal(err)
			}
		}
		opts := stationcore.Options{Base: base, Directory: ports, ADB: &stationadb.Client{}, ChannelPlugins: manifest}
		if err := opts.LoadSettings(); err != nil {
			t.Fatal(err)
		}
		opts.Settings.Combined = true
		opts.Settings.Restart = func() { t.Error("collector restarted independently") }
		collector, err = stationcore.Open(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		web = fixture(t, collector.ServeHTTP, func(c *Config) {
			c.Password, c.RequireLogin, c.StaticRoot = "", false, root
			c.Settings = stationcore.NewSettings(base, "web")
			c.Settings.Combined = true
			c.Settings.Restart = func() { restart <- struct{}{} }
		})
	}
	open()
	defer func() {
		if collector != nil {
			if err := collector.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !direct(r) || !browserSettingsRequest(r) {
			http.NotFound(w, r)
			return
		}
		// Background workbench refreshes must not enumerate LAN or USB.
		switch r.URL.Path {
		case "/api/access":
			reply(w, 200, object{"settings_enabled": true, "open_access": true, "image_storage_authorized": true, "extension_channels_authorized": manifest != "", "lan_hosts": []string{}})
			return
		case "/api/devices":
			reply(w, 200, object{"devices": []object{}, "extension_channels_enabled": manifest != ""})
			return
		}
		mu.Lock()
		defer mu.Unlock()
		web.ServeHTTP(w, r)
	}))
	defer server.Close()
	if err := json.NewEncoder(os.Stdout).Encode(object{"address": server.URL, "base": base}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		io.Copy(io.Discard, os.Stdin)
		close(done)
	}()
	for {
		select {
		case <-done:
			return
		case <-restart:
			open()
		}
	}
}

func seedBrowserPreferences(t *testing.T, base string) {
	t.Helper()
	db, err := stationdb.OpenRegistry(t.Context(), filepath.Join(base, "registry.sqlite3"), stationdb.AuditPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := stationtask.ImportIdentity(t.Context(), tx, "FIXTURE-A", "fixture-a", "fixture-a", "fixture-physical-port", "/fake/tty"); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO attachment_labels(port,label) VALUES('fixture-port','fixture-left')`,
		`INSERT INTO probe_settings(port,document) VALUES('fixture-port','{"mode":"manual","command":""}')`,
	} {
		if _, err := tx.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// Restrict the loopback fixture to this script's routes and editable fields.
// In particular a preview cannot reference arbitrary configuration files.
func browserSettingsRequest(r *http.Request) bool {
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/", "/index.html", "/api/access", "/api/devices", "/api/port-aliases", "/api/plugins/board-control", "/api/settings", "/api/device-preferences", "/api/tasks":
			return true
		}
		return strings.HasPrefix(r.URL.Path, "/static/") || strings.HasPrefix(r.URL.Path, "/vendor/")
	}
	if r.Method == http.MethodPost && r.URL.Path == "/api/plugins/serial-preview" {
		return true // strict preview never opens a serial connection
	}
	if r.Method == http.MethodPost && r.URL.Path == "/api/channels" {
		return os.Getenv("DECKLAB_SETTINGS_CHANNEL_PROBE") != ""
	}
	if r.Method != http.MethodPost || !one(r.URL.Path, "/api/settings", "/api/device-preferences", "/api/control-slots", "/api/image-workspace") {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	body, err := decode(raw)
	if err != nil {
		return false
	}
	if r.URL.Path == "/api/control-slots" {
		return body["action"] == "list"
	}
	if r.URL.Path == "/api/image-workspace" {
		return body["action"] == "usage" && len(body) == 1
	}
	if r.URL.Path == "/api/device-preferences" {
		return true
	}
	cfg, _ := body["configuration"].(object)
	env, _ := cfg["environment"].(object)
	docs, _ := cfg["documents"].(object)
	for key := range env {
		if !one(key, "PUBLIC_ORIGIN", "BAUD", "SERIAL_EXCLUDE_PORTS", "TRANSFER_MAX_FILE_BYTES", "TRANSFER_MAX_TOTAL_BYTES") {
			return false
		}
	}
	for key := range docs {
		if key == "hardware" {
			hardware, _ := docs[key].(object)
			rows, ok := hardware["serial_drivers"].([]any)
			if !ok || len(hardware) != 1 {
				return false
			}
			for _, raw := range rows {
				row, _ := raw.(object)
				if row["enabled"] != false && (row["port"] != "COM93241" || row["serial"] != "TEST-BOARD") {
					return false
				}
			}
			continue
		}
		if key != "profiles" {
			return false
		}
	}
	return true
}
