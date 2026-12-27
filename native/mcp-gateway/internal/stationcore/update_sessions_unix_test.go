//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"decklab/mcp-gateway/internal/stationsettings"
)

func TestUpdatePreflightAndLeaseProtectSessions(t *testing.T) {
	f := apiStation(t, false)
	preview := func() {
		t.Helper()
		if data := f.call(t, "settings-health?check_update=1", nil, 200); data["update_ready"] != true {
			t.Fatal(data)
		}
		if !f.s.config.Settings.BeginWrite() {
			t.Fatal("idle preview closed admission")
		}
		f.s.config.Settings.EndWrite()
	}
	denied := func(reason string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/local-update-lease", nil)
		req = req.WithContext(context.WithValue(req.Context(), updatePeerKey{}, true))
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, req)
		var m object
		if w.Code != 423 || json.Unmarshal(w.Body.Bytes(), &m) != nil || m["blocker"] != reason || m["ok"] != false {
			t.Fatalf("cutover while busy: %d %s", w.Code, w.Body)
		}
		if data := f.call(t, "settings-health?check_update=1", nil, 423); data["blocker"] != reason {
			t.Fatal(data)
		}
		if runtime.GOOS == "darwin" {
			plan := &stationsettings.Plan{Active: map[string]string{"SOCKET": "prior"}, Environment: map[string]string{"SOCKET": "next"}, Phase: func(string) {}}
			failure, _ := f.s.prepareSettings(t.Context(), plan).(*stationsettings.Failure)
			if failure == nil || failure.Status != 423 || failure.Blocker != reason {
				t.Fatal("service path switch did not preserve the session", failure)
			}
		}
		if !f.s.config.Settings.BeginWrite() {
			t.Fatal("a refusal must leave the existing user able to work")
		}
		f.s.config.Settings.EndWrite()
	}
	for _, kind := range []string{"ssh", "adb"} {
		preview()
		h := &shell{sid: "session", kind: kind, persistent: true}
		f.a.shells.add(h)
		denied("terminal-session")
		if !h.alive() || len(f.a.shells.all()) != 1 {
			t.Fatal("updater closed the original session")
		}
		f.a.shells.remove(h)
	}
	if !f.a.shells.reserve(1) {
		t.Fatal("expected a free terminal")
	}
	denied("terminal-session")
	f.a.shells.release()
	preview()
	p := &f.s.desktops
	p.mu.Lock()
	p.boards = map[string]*desktopSession{"BOARD-1": {serial: "BOARD-1", s: f.s, cancel: func() {}}}
	p.mu.Unlock()
	denied("desktop-session")
	d := p.get("BOARD-1")
	if d == nil {
		t.Fatal("updater closed the existing desktop")
	}
	d.close()
	preview()
}
