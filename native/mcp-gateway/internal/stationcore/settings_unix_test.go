//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationconfig"
)

func TestLocalImporterPreferenceAppliesOnNextRequest(t *testing.T) {
	s := apiStation(t, false).s
	s.config.RapidGzip = false
	if s.useRapidGzip() {
		t.Fatal("local acceleration must be opt-in")
	}
	s.config.RapidGzip = true
	if !s.useRapidGzip() {
		t.Fatal("startup preference ignored")
	}
	for _, value := range []string{"0", "1", "0"} {
		tx, err := stationconfig.Begin(s.settingsPath(), "")
		if err != nil {
			t.Fatal(err)
		}
		saved := stationconfig.Clone(tx.Saved)
		child(saved, "environment")["IMAGE_RAPIDGZIP"] = value
		err = tx.Commit(saved, nil)
		tx.Close()
		if err != nil || s.useRapidGzip() != (value == "1") {
			t.Fatalf("live preference %s: %v", value, err)
		}
	}
}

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
	send("backend-settings", "", 404)
	send("backend-settings", `{"action":"save"}`, 404)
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
