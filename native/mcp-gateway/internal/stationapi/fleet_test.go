package stationapi

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestFleetOwnerTools(t *testing.T) {
	calls := 0
	var action string
	api := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer fixture" || r.URL.Path != "/api/fleet-node" || r.URL.RawQuery != "" {
			t.Error("incorrect fleet request")
		}
		if action == "" {
			if r.Method != "GET" {
				t.Error("unexpected mutation")
			}
		} else {
			var m Object
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&m) != nil || m["action"] != action || has(m, "actor") || has(m, "execution_lease") || has(m, "serial") || has(m, "release_domain") || has(m, "domain_released") {
				t.Error("incorrect fleet settings")
			}
			if (action == "enroll") != has(m, "registration_code") || (action == "configure") != has(m, "maintenance_serials") {
				t.Error("credential or sharing field scope")
			}
		}
		response := Object{"revision": 2, "synced_revision": 1}
		if action == "unenroll" {
			response["domain_released"] = true
		}
		json.NewEncoder(w).Encode(response)
	}))
	for name, kind := range map[string]string{"get_fleet_station": "", "enroll_fleet_station": "enroll", "configure_fleet_sharing": "configure", "unenroll_fleet_station": "unenroll"} {
		if !IsAction(name) {
			t.Fatal("missing tool", name)
		}
		action = kind
		args := Object{"revision": 1, "name": "example", "center_url": "https://center.example.test", "registration_code": "dummy-code", "paused": false, "share_all": false, "shared_serials": []string{"A"}, "maintenance_serials": []string{"A"}, "actor": "malformed", "action": "ignored", "release_domain": true, "domain_released": true}
		before := calls
		if _, e := api.Session("Bearer fixture", "agent", "").Action(t.Context(), Attachment{}, name, args); e == nil || before != calls {
			t.Fatal("grant reached station settings")
		}
		result, e := api.Session("Bearer fixture", "web", "").Action(t.Context(), Attachment{}, name, args)
		if e != nil || (result["domain_released"] == true) != (kind == "unenroll") || !has(result, "synced_revision") || before+1 != calls {
			t.Fatal(name, e)
		}
	}
}
