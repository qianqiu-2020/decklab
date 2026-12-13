package stationapi

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func TestBoardPluginOwnerOnly(t *testing.T) {
	calls := 0
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api/plugins/board-control" || r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("X-DeckLab-Client-Id") != "panel" {
			t.Error("missing owner session")
		}
		if r.Method == "POST" {
			var obj Object
			if json.NewDecoder(r.Body).Decode(&obj) != nil || len(obj) != 1 || obj["id"] != "modbus-driver" {
				t.Error("plugin request is not exact")
			}
			w.WriteHeader(http.StatusAccepted)
		}
		io.WriteString(w, `{"ok":true}`)
	})
	srv := InProcess(h)
	args := Object{"plugin_id": "modbus-driver"}
	for _, name := range []string{"list_board_control_plugins", "install_board_control_plugin"} {
		if !IsAction(name) {
			t.Fatal("plugin tool missing")
		}
		for _, actor := range []string{"agent", "web"} {
			s := srv.Session("Bearer fixture", actor, "panel")
			_, e := s.Action(t.Context(), Attachment{}, name, args)
			if (e == nil) != (actor == "web") {
				t.Fatalf("wrong owner decision: %v", e)
			}
		}
	}
	if calls != 2 {
		t.Fatal("unauthorized or repeated request")
	}
}
