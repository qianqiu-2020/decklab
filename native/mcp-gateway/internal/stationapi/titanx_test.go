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
		case "titanx-maintain":
			if body["operation"] != "connection" || obj(body, "connection")["accept_dispatch"] != false || len(obj(body, "connection")) != 1 {
				t.Error("wrong connection update")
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
	if _, e = owner.TitanX(t.Context(), "list_titanx_labs", Object{"api_url": "https://example.test"}); e == nil {
		t.Fatal("partial credentials allowed")
	}
	if _, e = owner.TitanX(t.Context(), "retry_titanx_registration", nil); e == nil {
		t.Fatal("retry without revision")
	}
	_, e = owner.TitanX(t.Context(), "configure_titanx_station", Object{"revision": rev, "accept_dispatch": false, "node_id": "invalid"})
	var f *Failure
	if !errors.As(e, &f) || f.Detail["code"] != "titanx-change-unconfirmed" || calls != 2 {
		t.Fatal("uncertain change repeated or hidden")
	}
}
