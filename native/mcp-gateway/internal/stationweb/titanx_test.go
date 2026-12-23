//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationsettings"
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
	for _, action := range []string{"titanx-labs", "titanx-enroll", "titanx-archive"} {
		body := `{"action":"` + action + `"}`
		call(t, s, bearer(request("/api/settings", body), s.admin()), 400)
	}
	for _, action := range []string{"titanx-status", "titanx-initialize", "titanx-maintain", "titanx-add-board"} {
		body := `{"action":"` + action + `"}`
		call(t, s, bearer(request("/api/settings", body), "fixture-worker"), 403)
		call(t, s, bearer(request("/api/settings?target=backend", body), s.admin()), 400)
		call(t, s, bearer(request("/api/settings", body), s.admin()), 409)
	}
}

func TestTitanXDelegatedOperationsDoNotGrantSettingsAccess(t *testing.T) {
	svc := stationsettings.New(t.TempDir(), "web")
	svc.OverrideDefaults(map[string]string{"BASE": ""})
	s := fixture(t, nil, func(c *Config) {
		c.Settings, c.Password = svc, "fixture-owner"
	})
	maint := issue(t, s, "all", "maintainer")
	for _, g := range []struct{ scope, role string }{
		{"all", "operator"}, {"all", "observer"}, {"device", "maintainer"}, {"connection", "maintainer"},
	} {
		token := issue(t, s, g.scope, g.role)
		call(t, s, bearer(request("/api/settings", `{"action":"titanx-status"}`), token), 403)
	}
	for _, body := range []string{
		`{"action":"titanx-status","actor":"decklab-mcp"}`,
		`{"action":"titanx-add-board","slot":1,"serial":"ok","revision":"rev","node_id":"station"}`,
		`{"action":"titanx-maintain","operation":"resume","revision":"rev","slot":1,"serial":"ok"}`,
		`{"action":"titanx-maintain","operation":"pause","revision":"rev","slot":1,"serial":"ok"}`,
	} {
		// Reaches the unavailable-component check, without consulting a real station.
		call(t, s, bearer(request("/api/settings", body), maint), 409)
	}
	for _, body := range []string{
		"", "{}", `{"action":"export"}`, `{"action":"titanx-status","actor":"web"}`,
		`{"action":"titanx-initialize"}`, `{"action":"titanx-labs"}`,
		`{"action":"titanx-add-board","configuration":{}}`,
		`{"action":"titanx-add-board","slot":5,"serial":"ok","revision":"rev","node_id":"station","custom_slot":true}`,
		`{"action":"titanx-add-board","lab_id":42,"com":1}`,
		`{"action":"titanx-maintain","operation":"pause","connection":{}}`,
		`{"action":"titanx-maintain","operation":"connection"}`,
		`{"action":"titanx-maintain","operation":"disconnect"}`,
	} {
		call(t, s, bearer(request("/api/settings", body), maint), 403)
	}
	private := object{"connection": "private", "platform_error": "private", "lab_id": "private", "first_com": "private", "boards": "private", "slots": object{"1": "ok"}, "revision": "rev"}
	private["available_boards"] = []object{{"serial": "candidate"}}
	private["applied_slots"] = object{"1": "ok"}
	private["worker_warning"] = "private"
	private["custom_slot_supported"] = "private"
	private["personal_supported"] = false
	view := titanxBoardStatus(private)
	raw, _ := json.Marshal(view)
	if strings.Contains(string(raw), "private") || view["revision"] != "rev" || view["slots"] == nil || view["platform_error"] == nil ||
		view["applied_slots"] == nil || view["available_boards"] == nil || view["personal_supported"] != false {
		t.Errorf("unexpected status: %s", raw)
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
		default:
			t.Error("unexpected path")
		}
	}, nil)
	d := t.TempDir()
	station := titanXStation(d, s.cfg.Backend)
	station.GUI = d
	out, e := station.Request(t.Context(), object{"action": "titanx-status"})
	if e != nil || out["configured"] != false || len(out["boards"].([]object)) != 1 || out["boards"].([]object)[0]["desktop_access"] != "disabled" {
		t.Fatal("no board candidate", e)
	}
	items, e := station.Devices(t.Context())
	if e != nil || len(items) != 1 {
		t.Fatal(e)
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
