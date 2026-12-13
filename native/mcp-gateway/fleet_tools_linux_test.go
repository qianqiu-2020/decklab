//go:build decklab_registry_slice

package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationfleet"
	"decklab/mcp-gateway/internal/stationweb"
)

func TestFleetNativeMCP(t *testing.T) {
	type object = map[string]any
	base := t.TempDir()
	owner, invitation, id := stationagent.NewID(), stationagent.NewID(), stationagent.NewID()
	var sender atomic.Value
	var retirements atomic.Int32
	center := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body object
		if r.Method == "POST" && json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("invalid center request")
			w.WriteHeader(400)
			return
		}
		auth := r.Header.Get("Authorization")
		if r.URL.Path == "/api/fleet/enroll" {
			token, _ := body["token"].(string)
			if auth != "Bearer "+invitation || body["name"] != "Demo" || token == "" || sender.Load() != nil {
				t.Error("invalid enrollment")
			}
			sender.Store(token)
			json.NewEncoder(w).Encode(object{"node_id": id})
			return
		}
		token, _ := sender.Load().(string)
		if token == "" || auth != "Bearer "+token {
			t.Error("invalid station identity")
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/api/fleet/unenroll":
			if body["node_id"] != id || retirements.Add(1) != 1 {
				t.Error("invalid retirement")
			}
			json.NewEncoder(w).Encode(object{"node_id": id, "retired": true})
		case "/api/fleet/sync":
			json.NewEncoder(w).Encode(object{"commands": []object{}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer center.Close()
	cert := filepath.Join(base, "root.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: center.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DECKLAB_FLEET_CENTER_URL", center.URL)
	t.Setenv("DECKLAB_FLEET_CENTER_CA", cert)
	node, err := stationfleet.Open(t.Context(), base, base, "fixture", "https://example.test", func(_ context.Context, path, actor string, _, _ object) (object, int, error) {
		if path != "devices" || actor != "fleet/inventory" {
			t.Errorf("unexpected private route %s", path)
		}
		return object{"devices": []object{}}, 200, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	store, err := stationaccess.Open(t.Context(), filepath.Join(base, "access"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	link, err := stationweb.Unix(filepath.Join(base, "api"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := stationweb.Config{Store: store, Password: owner, RequireLogin: true, Backend: link, StaticRoot: base, PublicOrigin: "https://example.test", Fleet: node}
	cat := contractMCP(t, func(name string) bool { return strings.Contains(name, "_fleet_") })
	if len(cat.Tools) != 4 {
		t.Fatal("missing Fleet tool")
	}
	web, err := nativeWeb(cfg, cat)
	if err != nil {
		t.Fatal(err)
	}
	call := checkedMCP(t, web, owner, invitation)
	for _, scope := range []string{"all", "device", "connection"} {
		tok, _, err := store.Issue(t.Context(), stationaccess.GrantRequest{Scope: scope, Role: "maintainer", Serial: "board", Key: "port", Connection: "link"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(call(tok, "", nil, true), "_fleet_") {
			t.Fatal("Fleet tools listed for", scope)
		}
		call(tok, "get_fleet_station", object{}, false)
	}
	read := func(name string, args object) object {
		t.Helper()
		data := call(owner, name, args, true)
		if tok, _ := sender.Load().(string); tok != "" && strings.Contains(data, tok) {
			t.Fatal("station secret in result")
		}
		var reply struct {
			Result struct{ StructuredContent object }
		}
		if err := json.Unmarshal([]byte(data), &reply); err != nil {
			t.Fatal(err)
		}
		return reply.Result.StructuredContent
	}
	if read("get_fleet_station", object{})["enrolled"] != false {
		t.Fatal("unexpected enrollment")
	}
	first := read("enroll_fleet_station", object{"center_url": center.URL, "name": "Demo", "registration_code": invitation})
	if first["node_id"] != id {
		t.Fatal("missing station ID")
	}
	cfgArgs := object{"revision": first["revision"], "share_all": false, "paused": false, "shared_serials": []string{"board"}, "maintenance_serials": []string{"board"}}
	updated := read("configure_fleet_sharing", cfgArgs)
	call(owner, "configure_fleet_sharing", cfgArgs, false)
	current := read("get_fleet_station", object{})
	if current["revision"] != updated["revision"] || current["revision"] == first["revision"] || !node.Allowed(id, "board") || node.Allowed(id, "foreign") {
		t.Fatal("sharing not applied")
	}
	call(owner, "unenroll_fleet_station", object{"revision": first["revision"]}, false)
	if read("unenroll_fleet_station", object{"revision": current["revision"]})["enrolled"] != false || retirements.Load() != 1 || node.Allowed(id, "board") {
		t.Fatal("retirement failed")
	}
}
