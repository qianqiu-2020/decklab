//go:build decklab_registry_slice

package stationweb

import (
	"decklab/mcp-gateway/internal/stationsettings"
	"net/http"
	"testing"
)

func TestTitanXSettingsBoundaries(t *testing.T) {
	d := t.TempDir()
	svc := stationsettings.New(d, "web")
	// Never consult an optional TitanX installation on the test host.
	svc.OverrideDefaults(map[string]string{"BASE": ""})
	s := fixture(t, nil, func(c *Config) {
		c.Settings = svc
		c.Password = "fixture-owner"
		c.ServiceTokens = map[string]string{"worker": "fixture-worker"}
	})
	for _, action := range []string{"titanx-status", "titanx-labs", "titanx-initialize", "titanx-maintain", "titanx-add-board"} {
		body := `{"action":"` + action + `"}`
		call(t, s, bearer(request("/api/settings", body), "fixture-worker"), 403)
		call(t, s, bearer(request("/api/settings?target=backend", body), s.admin()), 400)
		call(t, s, bearer(request("/api/settings", body), s.admin()), 409)
	}
}
func TestTitanXCollectorLink(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-DeckLab-Owner") != "1" || r.Header.Get("Authorization") != "" {
			t.Error("incorrect collector privileges")
		}
		switch r.URL.Path {
		case "/api/devices":
			if r.URL.Query().Get("desktop_access") != "1" || r.URL.Query().Get("session_activity") != "1" {
				t.Error("missing desktop policy or session activity query")
			}
			reply(w, 200, object{"devices": []object{{"key": "demo", "serial": "ONE", "connection_id": "live", "desktop_access": "disabled", "info": object{"identity_status": "confirmed"}}}})
		case "/api/hardware":
			q := r.URL.Query()
			if q.Get("adb_binding") != "1" || q.Get("key") != "demo" || q.Get("connection_id") != "live" || q.Get("serial") != "ONE" {
				t.Error("incorrect identity handoff")
			}
			reply(w, 200, object{"adb_binding": object{"usb_port": "2-1"}})
		default:
			t.Error("unexpected path")
		}
	}, nil)
	d := t.TempDir()
	station := titanXStation(d, s.cfg.Backend)
	station.System = ""
	station.GUI = d
	out, e := station.Request(t.Context(), object{"action": "titanx-status"})
	if e != nil || out["configured"] != false || len(out["boards"].([]object)) != 1 || out["boards"].([]object)[0]["desktop_access"] != "disabled" {
		t.Fatal("no board candidate", e)
	}
	items, e := station.Devices(t.Context())
	if e != nil || len(items) != 1 {
		t.Fatal(e)
	}
	b, e := station.Binding(t.Context(), items[0])
	if e != nil || b["usb_port"] != "2-1" {
		t.Fatal("missing wiring", e)
	}
	worker := NewTitanXWorker(d, d, "1.2.3", s.cfg.Backend)
	defer worker.Close()
	if worker.Tick("http://127.0.0.1:12345") != "inactive" {
		t.Fatal("missing worker was started")
	}
}

func TestTitanXDegradedDirectoryCannotConfirmIdle(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, object{"registry_degraded": true, "devices": []object{}})
	}, nil)
	station := titanXStation(t.TempDir(), s.cfg.Backend)
	if rows, err := station.Devices(t.Context()); err == nil || rows != nil {
		t.Fatal("directory without reliable occupancy was accepted")
	}
}
