//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationconfig"
)

func TestSettingsCollectorIdleAndDiagnostics(t *testing.T) {
	f := apiStation(t, false)
	svc := f.s.config.Settings
	var restarted int
	svc.Restart = func() { restarted++ }
	send := func(route, body string, status int) object {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req := httptest.NewRequest(method, "/api/"+route, strings.NewReader(body))
		req.Header.Set("X-DeckLab-Owner", "1")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, req)
		var result object
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("settings route %s returned %d, wanted %d", route, w.Code, status)
		}
		return result
	}
	report := send("diagnostics", "", 200)
	raw, _ := json.Marshal(report)
	if bytes.Contains(raw, []byte(f.a.serial())) || bytes.Contains(raw, []byte(f.a.port.Device)) || bytes.Contains(raw, []byte(f.s.config.Base)) || len(report["boards"].([]any)) != 1 {
		t.Fatal("diagnostics exposed private metadata")
	}
	settings := send("backend-settings", "", 200)
	if settings["node_role"] != "backend" || stationconfig.ObjectAt(settings, "configuration", "environment")["AUTH_TOKEN"] != nil {
		t.Fatal("backend scope")
	}
	send("backend-settings", `{"action":"export","action":"save"}`, 400)
	send("backend-settings", `{"action":"save","revision":"`+svc.Revision()+`","configuration":{"version":1,"environment":{"PORT":"9900"}}}`, 400)
	send("settings-activate", `{"revision":"stale"}`, 409)
	activate := `{"revision":"` + svc.Revision() + `"}`
	if !svc.BeginWrite() {
		t.Fatal("writer refused")
	}
	send("settings-activate", activate, 423)
	svc.EndWrite()
	f.a.input.mu.Lock()
	f.a.input.current = object{"actor": "fixture"}
	f.a.input.mu.Unlock()
	send("settings-activate", activate, 423)
	f.a.input.drop("fixture")
	if restarted != 0 || svc.Applying() {
		t.Fatal("busy collector restarted")
	}
	send("settings-activate", activate, 202)
	if restarted != 1 || send("settings-health", "", 200)["restarting"] != true || svc.BeginWrite() {
		t.Fatal("no admission barrier during restart")
	}
	send("settings-activate", activate, 409)
	send("label", `{}`, 423)
}
