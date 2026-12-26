//go:build decklab_registry_slice

package stationweb

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationvisual"
)

func TestVisualNativeWebAuthorization(t *testing.T) {
	board := object{"key": "demo", "serial": "BOARD", "connection_id": "current", "alive": true}
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/devices" {
			t.Error("unexpected route", r.URL.Path)
		}
		reply(w, 200, object{"devices": []object{board}})
	}, func(c *Config) {
		if e := ConfigureAgent(c, AgentOptions{Base: c.StaticRoot, Root: c.StaticRoot}); e != nil {
			t.Fatal(e)
		}
	})
	defer s.CloseAgent()
	if e := os.WriteFile(filepath.Join(s.cfg.Agent.Base, "visual-cases.json"), []byte(`{"gui_checks":[{"id":"UI","title":"Read","steps":"Observe","assertion":"Visible","session":"desktop","desktop":"observe"}]}`), 0600); e != nil {
		t.Fatal(e)
	}
	grant := func(serial, role string) string {
		tok, _, e := s.cfg.Store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "device", Serial: serial, Role: role})
		if e != nil {
			t.Fatal(e)
		}
		return tok
	}
	user := grant("BOARD", "")
	maintainer := grant("BOARD", "maintainer")
	all := issue(t, s, "all", "maintainer")
	other := grant("OTHER", "maintainer")
	owner := s.admin()
	api := func(auth, path string, d object, status int) object {
		body := ""
		if d != nil {
			b, _ := json.Marshal(d)
			body = string(b)
		}
		r := request(path, body)
		r.Header.Set("Authorization", "Bearer "+auth)
		return output(t, call(t, s, r, status))
	}
	path := "/api/visual-login-account"
	get := path + "?key=demo&connection_id=current"
	p := object{"key": "demo", "connection_id": "current", "action": "save", "username": "demo", "password": stationagent.NewID(), "allow_mcp": true, "expected_revision": ""}
	api(user, get, nil, 403)
	api(other, get, nil, 409)
	api(user, path, p, 403)
	api(other, path, p, 409)
	api(all, get+"&serial=OTHER", nil, 409)
	saved := api(maintainer, path, p, 200)
	if saved["username"] != "demo" || saved["password"] != nil || len(str(saved, "revision")) != 64 {
		t.Fatal("missing private revision or password leak")
	}
	api(owner, path, p, 409)
	view := api(maintainer, get, nil, 200)
	legacy := agentObject(view["saved_account"])
	if view["username"] != stationvisual.TestUser || view["revision"] == saved["revision"] || view["password"] != nil || view["allow_mcp"] != true ||
		legacy["username"] != "demo" || legacy["revision"] != saved["revision"] || legacy["password"] != nil || legacy["allow_mcp"] != true || legacy["can_edit"] == false {
		t.Fatal("incorrect maintainer account summary")
	}
	p["expected_revision"] = saved["revision"]
	p["allow_mcp"] = false
	if summary := api(all, path, p, 200); summary["username"] != "demo" || summary["password"] != nil || summary["allow_mcp"] != false || summary["revision"] == saved["revision"] {
		t.Fatal("all-device maintainer could not update the account safely")
	}
	if api(user, "/api/visual-case-catalog", nil, 200)["can_edit"] != false {
		t.Fatal("device can edit catalogue")
	}
	api(user, "/api/visual-case-definition", object{"action": "save"}, 403)
	id := stationagent.NewID()
	run := object{"run_id": id, "board": board, "stage": "desktop", "state": "completed", "cases": []object{{"id": "UI", "title": "Read"}}, "results": []object{}, "created": 1, "principal": "different", "case_turns": object{}}
	raw, _ := json.Marshal(run)
	dir := filepath.Join(s.cfg.Agent.Base, "visual-runs", id)
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	if e := stationowner.ReplacePrivate(filepath.Join(dir, "run.json"), raw, nil); e != nil {
		t.Fatal(e)
	}
	route := "/api/visual-case-run?run_id=" + id
	api(user, route, nil, 404)
	api(other, route, nil, 404)
	data := api(maintainer, route, nil, 200)
	if data["state"] != "completed" || data["principal"] != nil || data["case_turns"] != nil {
		t.Fatal("archive scope leak")
	}
	api(other, "/api/visual-case-run?serial=BOARD", nil, 403)
	api(maintainer, "/api/visual-case-run?serial=BOARD", nil, 200)
	api(all, "/api/visual-case-run?serial=BOARD", nil, 200)
	api(all, route, nil, 200)
	api(all, "/api/board-visual-test?chat_id="+id+"&turn_id="+id, nil, 400)
	replay := "/api/visual-case-replay?run_id=" + id + "&case_id=UI"
	api(other, replay, nil, 404)
	api(user, replay, nil, 200)
	api(owner, "/api/board-visual-test?chat_id="+id+"&turn_id="+id, nil, 403)
	secretPayload, _ := json.Marshal(p)
	unsafe := request(path, string(secretPayload))
	unsafe.RemoteAddr = "192.0.2.10:4096"
	unsafe.Header.Set("Authorization", "Bearer "+owner)
	rejection := call(t, s, unsafe, 403)
	if bytes.Contains(rejection.Body.Bytes(), []byte(str(p, "password"))) {
		t.Fatal("password echoed by refusal")
	}
}
