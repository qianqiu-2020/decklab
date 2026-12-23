package stationapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestTitanXMCP(t *testing.T) {
	calls := 0
	server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body Object
		if r.Method != "POST" || r.URL.Path != "/api/settings" || json.NewDecoder(r.Body).Decode(&body) != nil || body["actor"] != "web" {
			t.Error("wrong settings endpoint")
		}
		switch body["action"] {
		case "titanx-status":
			json.NewEncoder(w).Encode(Object{"component": Object{"local_install": true, "error": "private"}})
		case "titanx-add-board":
			if body["node_id"] != "pc-test" || body["serial"] != "SAMPLE" || body["slot"] != float64(1) || len(body) != 6 {
				t.Error("unexpected board update")
			}
			w.WriteHeader(503)
		default:
			t.Error("wrong action")
		}
	}))
	owner := server.Session("Bearer sample", "web", "")
	rev := strings.Repeat("a", 64)
	out, e := owner.TitanX(t.Context(), "get_titanx_station", nil)
	if e != nil || obj(out, "component")["local_install"] != false || obj(out, "component")["error"] != nil {
		t.Fatal("component owner fields leaked")
	}
	if _, e = server.Session("Bearer sample", "shared-agent/test", "").TitanX(t.Context(), "get_titanx_station", nil); !errors.Is(e, errOwner) {
		t.Fatal("shared user accessed settings")
	}
	for _, name := range []string{"list_titanx_labs", "initialize_titanx_station", "configure_titanx_station", "retry_titanx_registration"} {
		if TitanXTool(name) {
			t.Fatal("legacy tool exposed", name)
		}
		if _, e = owner.TitanX(t.Context(), name, Object{"revision": rev}); e == nil {
			t.Fatal("legacy tool accepted", name)
		}
	}
	if _, e = owner.TitanX(t.Context(), "add_titanx_board", Object{"revision": rev, "lab_id": 42}); e == nil {
		t.Fatal("lab setting accepted")
	}
	if _, e = owner.TitanX(t.Context(), "add_titanx_board", Object{"revision": rev, "node_id": "pc-test", "serial": "SAMPLE", "slot": 12, "custom_slot": true}); e == nil || calls != 1 {
		t.Fatal("MCP forwarded owner-only custom slot selection")
	}
	_, e = owner.TitanX(t.Context(), "add_titanx_board", Object{"revision": rev, "node_id": "pc-test", "serial": "SAMPLE", "slot": 1})
	var f *Failure
	if !errors.As(e, &f) || f.Detail["code"] != "titanx-change-unconfirmed" || calls != 2 {
		t.Fatal("uncertain change repeated or hidden")
	}
}
