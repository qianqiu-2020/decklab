//go:build decklab_registry_slice

package stationweb

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationsettings"
)

func TestSettingsFirstRunAndOwnerBoundary(t *testing.T) {
	d := t.TempDir()
	t.Setenv("DECKLAB_AUTH_TOKEN", "")
	cfg, e := ReadConfig(d, d)
	if e != nil {
		t.Fatal(e)
	}
	cfg.Settings.ValidateProfiles = stationcore.ValidateProfiles
	password := "fixture-owner-example"
	if e = cfg.SavePassword(password); e != nil {
		t.Fatal(e)
	}
	if cfg.SavePassword("fixture-second-example") == nil {
		t.Fatal("overwrote first administrator")
	}
	loaded, e := ReadConfig(d, d)
	if e != nil || loaded.Password != password || loaded.Settings.Revision() != cfg.Settings.Revision() {
		t.Fatal("invalid startup after setup")
	}
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/settings-health" || r.Header.Get("Authorization") != "" {
			t.Fatal("unexpected collector call")
		}
		reply(w, 200, object{"restarting": false, "k3_usb_speed_supported": true})
	}, func(c *Config) {
		c.Password = password
		c.ServiceTokens = map[string]string{"worker": "fixture-worker"}
		c.Settings = cfg.Settings
	})
	post := func(body string) *http.Request { return bearer(request("/api/settings", body), password) }
	call(t, s, request("/api/settings", ""), 401)
	for _, body := range []string{"", `{"action":"export","include_secrets":true}`} {
		call(t, s, bearer(request("/api/settings", body), "fixture-worker"), 403)
	}
	for _, path := range []string{"backend-settings", "settings-health", "settings-activate"} {
		call(t, s, bearer(request("/api/"+path, ""), password), 404)
	}
	call(t, s, bearer(request("/api/settings?target=backend", ""), password), 400)
	call(t, s, post(`{"action":"export","action":"save"}`), 400)
	bad := post(`{"action":"export"}`)
	bad.Header.Set("Content-Type", "text/plain")
	call(t, s, bad, 400)
	w := call(t, s, post(""), 200)
	current := output(t, w)
	if _, ok := current["image_rapidgzip_supported"]; ok || current["image_import_pipeline_supported"] != nil {
		t.Fatal("legacy collector did not advertise importer support")
	}
	if current["active_revision"] != current["revision"] || current["k3_usb_speed_supported"] != true || bytes.Contains(w.Body.Bytes(), []byte(password)) {
		t.Fatal("incorrect initial snapshot")
	}
	api := stationapi.InProcess(s).Session("Bearer "+password, "web", "")
	for _, action := range []string{"preview", "save"} {
		data, e := api.Action(t.Context(), stationapi.Attachment{}, action+"_station_settings", object{"revision": current["revision"], "configuration": object{"version": 1, "environment": object{"PORT": "9387"}}})
		if e != nil || data["preview"] != (action == "preview") {
			t.Fatal("MCP change", e)
		}
	}
	exported, e := api.Action(t.Context(), stationapi.Attachment{}, "export_station_settings", object{"include_secrets": true})
	raw, _ := json.Marshal(exported)
	if e != nil || bytes.Contains(raw, []byte(password)) || stationconfig.ObjectAt(exported, "configuration", "environment")["PORT"] != "9387" {
		t.Fatal("MCP export")
	}
	secret := call(t, s, post(`{"action":"export","include_secrets":true}`), 200)
	if !bytes.Contains(secret.Body.Bytes(), []byte(password)) {
		t.Fatal("explicit private export")
	}
	call(t, s, post(`{"action":"save","revision":"`+current["revision"].(string)+`","configuration":{"version":1,"environment":{"AUTH_TOKEN":""}}}`), 409)
}

func TestSettingsHardwareSourceVisibleOnOwnerRead(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "hardware.json")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	saved, err := json.Marshal(object{"version": 1, "environment": object{"HARDWARE": path}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(stationconfig.Path(base), saved, 0600); err != nil {
		t.Fatal(err)
	}
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, object{"restarting": false})
	}, func(c *Config) {
		c.Settings = stationcore.NewSettings(base, "web")
		c.ServiceTokens = map[string]string{"worker": "fixture-worker"}
	})
	call(t, s, bearer(request("/api/settings", ""), "fixture-worker"), 403)
	got := output(t, call(t, s, bearer(request("/api/settings", ""), s.admin()), 200))
	if got["hardware_external"] != true || stationconfig.ObjectAt(got, "configuration", "documents", "hardware") == nil {
		t.Fatal("settings did not identify even an empty external document")
	}
	api := stationapi.InProcess(s).Session("Bearer "+s.admin(), "web", "")
	viaMCP, err := api.Action(t.Context(), stationapi.Attachment{}, "get_station_settings", object{})
	if err != nil || viaMCP["hardware_external"] != true || viaMCP["revision"] != got["revision"] {
		t.Fatal("MCP and HTTP must describe the same hardware source", err)
	}
}

func TestMacSettingsMissingImportCapabilities(t *testing.T) {
	for _, tc := range []struct {
		mac      bool
		code     int
		health   object
		rapid    any
		pipeline bool
	}{
		{false, 503, object{}, nil, false},
		{false, 200, object{}, nil, false},
		{true, 503, object{"image_import_pipeline_supported": true}, false, false},
		{true, 200, object{}, false, false},
		{true, 200, object{"image_import_pipeline_supported": true}, false, true},
		{true, 200, object{"image_rapidgzip_supported": false, "image_import_pipeline_supported": true}, false, true},
	} {
		base := t.TempDir()
		if err := os.WriteFile(stationconfig.Path(base), []byte(`{"version":1,"environment":{"IMAGE_RAPIDGZIP":"1"}}`), 0600); err != nil {
			t.Fatal(err)
		}
		svc := stationcore.NewSettings(base, "web")
		if tc.mac {
			svc.MacPaths = &stationsettings.MacServicePaths{Base: base}
		}
		s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			reply(w, tc.code, tc.health)
		}, func(c *Config) { c.Settings = svc })
		current := output(t, call(t, s, bearer(request("/api/settings", ""), s.admin()), 200))
		if current["image_rapidgzip_supported"] != tc.rapid || (current["image_import_pipeline_supported"] == true) != tc.pipeline {
			t.Fatalf("wrong import capability for mac=%t, status=%d, health=%v", tc.mac, tc.code, tc.health)
		}
		if stationconfig.ObjectAt(current, "configuration", "environment")["IMAGE_RAPIDGZIP"] != "1" {
			t.Fatal("missing collector support reset the saved import setting")
		}
	}
}

func TestSettingsRapidGzipCapability(t *testing.T) {
	for _, tc := range []struct {
		rapid     bool
		pipeline  any
		advertise bool
	}{{false, false, false}, {true, nil, false}, {false, true, true}, {true, true, false}, {false, "true", false}} {
		svc := stationcore.NewSettings(t.TempDir(), "web")
		s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			reply(w, 200, object{"image_rapidgzip_supported": tc.rapid, "image_import_pipeline_supported": tc.pipeline})
		}, func(c *Config) { c.Settings = svc })
		get := func() object {
			return output(t, call(t, s, bearer(request("/api/settings", ""), s.admin()), 200))
		}
		current := get()
		pipeline, present := current["image_import_pipeline_supported"]
		if current["image_rapidgzip_supported"] != tc.rapid || present != tc.advertise || present && pipeline != true {
			t.Fatal("incorrect local image capability")
		}
		api := stationapi.InProcess(s).Session("Bearer "+s.admin(), "web", "")
		settings, err := api.Action(t.Context(), stationapi.Attachment{}, "get_station_settings", nil)
		if err != nil || settings["image_rapidgzip_supported"] != tc.rapid || settings["image_import_pipeline_supported"] != current["image_import_pipeline_supported"] {
			t.Fatal("MCP capability does not match the Web snapshot", err)
		}
		for _, key := range []string{"image_rapidgzip_supported", "image_import_pipeline_supported"} {
			body := `{"action":"save","revision":"` + current["revision"].(string) + `","configuration":{"version":1,"environment":{"` + key + `":"1"}}}`
			call(t, s, bearer(request("/api/settings", body), s.admin()), 400)
		}
		if get()["revision"] != current["revision"] {
			t.Fatal("capability must be read only")
		}
	}
}

func TestSettingsRejectExplicitTarget(t *testing.T) {
	svc := stationcore.NewSettings(t.TempDir(), "web")
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) { t.Error("forwarded targeted settings request") }, func(c *Config) { c.Settings = svc })
	change := `{"action":"save","revision":"` + svc.Revision() + `","configuration":{"version":1,"environment":{"PORT":"9387"}}}`
	for _, query := range []string{"target=web", "target=backend", "target=", "target&target=web"} {
		for _, body := range []string{"", change} {
			call(t, s, bearer(request("/api/settings?"+query, body), s.admin()), 400)
		}
	}
	call(t, s, bearer(request("/api/settings", `{"target":null,`+change[1:]), s.admin()), 400)
	if _, err := os.Stat(svc.Path()); !os.IsNotExist(err) {
		t.Fatal("targeted request wrote local settings")
	}
}

func TestSettingsCoordinatedRestart(t *testing.T) {
	for _, lost := range []bool{true, false} {
		d := t.TempDir()
		if e := os.WriteFile(filepath.Join(d, "index.html"), nil, 0600); e != nil {
			t.Fatal(e)
		}
		svc := stationcore.NewSettings(d, "web")
		restarted := make(chan struct{})
		svc.Restart = func() { close(restarted) }
		var submitted atomic.Int32
		var revision string
		s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				submitted.Add(1)
				if r.URL.Path != "/api/settings-activate" {
					t.Error("unexpected POST")
				}
				reply(w, 202, object{"ok": true, "state": "restarting"})
				return
			}
			reply(w, 200, object{"revision": revision, "restarting": false})
		}, func(c *Config) { c.Settings = svc })
		if lost {
			original := s.cfg.Backend.transport
			s.cfg.Backend.transport = backendFn(func(r *http.Request) (*http.Response, error) {
				if r.Method == "POST" {
					submitted.Add(1)
					return nil, errors.New("fixture disconnect")
				}
				return original.RoundTrip(r)
			})
		}
		send := func(body string, status int) object {
			return output(t, call(t, s, bearer(request("/api/settings", body), "test password only"), status))
		}
		saved := send(`{"action":"save","revision":"`+svc.Revision()+`","configuration":{"version":1,"environment":{"BAUD":"9600"}}}`, 200)
		revision = str(saved, "revision")
		action := `{"action":"activate","revision":"` + revision + `"}`
		if lost {
			send(action, 503)
			if stationconfig.ObjectAt(send("", 200), "activation")["state"] != "unknown" {
				t.Fatal("lost reply must stay uncertain")
			}
		} else {
			send(action, 202)
			select {
			case <-restarted:
			case <-time.After(2 * time.Second):
				t.Fatal("restart not requested")
			}
			send(action, 409)
			boot := stationcore.NewSettings(d, "web")
			code, report, _ := boot.Request(t.Context(), nil, stationsettings.Policy{})
			if code != 200 || stationconfig.ObjectAt(report, "activation")["state"] != "applied" {
				t.Fatal("missing durable activation receipt")
			}
		}
		if submitted.Load() != 1 {
			t.Fatal("restart replayed")
		}
	}
}

func TestSettingsCombinedCollectorRoundTrip(t *testing.T) {
	d := t.TempDir()
	if e := os.WriteFile(filepath.Join(d, "index.html"), nil, 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("DECKLAB_AUTH_TOKEN", "fixture-admin-example")
	cfg, e := ReadConfig(d, d)
	if e != nil {
		t.Fatal(e)
	}
	cfg.Settings.ValidateProfiles = stationcore.ValidateProfiles
	cfg.Settings.Combined = true
	restarted := false
	cfg.Settings.Restart = func() { restarted = true }
	o := stationcore.Options{Base: d, Directory: t.TempDir()}
	if e = o.LoadSettings(); e != nil {
		t.Fatal(e)
	}
	o.Settings.Combined = true
	o.Settings.Restart = func() { t.Error("backend prematurely stopped a combined process") }
	backend, e := stationcore.Open(t.Context(), o)
	if e != nil {
		t.Fatal(e)
	}
	defer backend.Close()
	s := fixture(t, backend.ServeHTTP, func(c *Config) { c.Settings = cfg.Settings; c.Password = cfg.Password })
	session := stationapi.InProcess(s).Session("Bearer "+cfg.Password, "web", "")
	action := func(name string, args object) object {
		result, e := session.Action(t.Context(), stationapi.Attachment{}, name, args)
		if e != nil {
			t.Fatal(name, e)
		}
		return result
	}
	report := action("get_station_diagnostics", nil)
	if len(stationconfig.ObjectAt(report, "read_errors")) != 0 || stationconfig.ObjectAt(report, "collector_health")["registry_owner"] != "go" {
		t.Fatal("missing native health")
	}
	state := action("get_station_settings", nil)
	if state["image_rapidgzip_supported"] != false || state["image_import_pipeline_supported"] != nil {
		t.Fatal("collector without a packaged importer advertised acceleration")
	}
	saved := action("save_station_settings", object{"revision": state["revision"], "configuration": object{"version": 1, "environment": object{"BAUD": "9600"}}})
	action("activate_station_settings", object{"revision": saved["revision"]})
	if !restarted || !o.Settings.Applying() {
		t.Fatal("collector did not close admission before Web restart")
	}
	if e = backend.Close(); e != nil {
		t.Fatal(e)
	}
	boot := stationcore.NewSettings(d, "backend")
	if boot.Revision() != saved["revision"] || boot.Environment()["BAUD"] != "9600" {
		t.Fatal("failed to load new revision")
	}
}
