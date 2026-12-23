package stationapi

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestUpdateMCPReadOnly(t *testing.T) {
	var calls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Fatal("unexpected update request")
		}
		switch r.URL.Path {
		case "/api/update-check":
			json.NewEncoder(w).Encode(Object{"local_install": true, "local_prepare": true, "web_component": Object{"can_install": true}})
		case "/api/components/desktop":
			if calls == 2 && r.URL.Query().Get("status") != "1" || calls == 3 && r.URL.RawQuery != "" {
				t.Fatal("wrong package lookup")
			}
			json.NewEncoder(w).Encode(Object{"needed": true, "local_install": true})
		case "/api/update-status":
			json.NewEncoder(w).Encode(Object{"update_install_failure": Object{"error": "local message", "blocking_task_id": "0123456789abcdef01234567", "exit_code": 1}})
		default:
			t.Fatal("unexpected route")
		}
	})
	client := InProcess(handler)
	for i, name := range []string{"check_station_update", "get_desktop_component", "get_desktop_component", "get_station_update_status"} {
		args := Object{"include_package": i == 2}
		if !IsAction(name) {
			t.Fatal("missing tool", name)
		}
		if _, e := client.Session("Bearer fixture", "agent", "").Action(t.Context(), Attachment{}, name, args); e == nil || calls != i {
			t.Fatal("non-owner update access")
		}
		result, e := client.Session("Bearer fixture", "web", "").Action(t.Context(), Attachment{}, name, args)
		if e != nil || calls != i+1 || result["local_install"] == true || has(result, "local_prepare") || has(result, "web_component") || obj(result, "update_install_failure")["error"] != nil || obj(result, "update_install_failure")["blocking_task_id"] != nil {
			t.Fatal(name, result, e)
		}
	}
}
