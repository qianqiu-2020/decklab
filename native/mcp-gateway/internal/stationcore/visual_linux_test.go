//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestVisualNativeReservedDesktop(t *testing.T) {
	path := os.Getenv("DECKLAB_TEST_DESKTOP_WORKER")
	if path == "" {
		t.Skip("set DECKLAB_TEST_DESKTOP_WORKER to a locally built desktop-worker")
	}
	port, _ := desktopRFB(t)
	f := desktopFixture(t)
	f.s.config.DesktopWorker = path
	actor := "shared-agent/1234567890abcdef"
	serial := f.a.serial()
	setup := f.call(t, "desktop/sessions?serial="+serial, nil, 200)["setup"].(object)
	f.call(t, "desktop/configure", object{"serial": serial, "revision": setup["revision"], "provider": "vnc", "host": "127.0.0.1", "port": port, "allow_agent": true}, 200)
	base := object{"actor": actor, "serial": serial, "connection_id": f.a.id, "sid": "desktop-reserved-" + strings.Repeat("a", 32)}
	call := func(action string, data object, status int) object {
		raw, _ := json.Marshal(data)
		req, e := http.NewRequest("POST", f.server.URL+"/api/desktop/reserved-"+action, bytes.NewReader(raw))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("X-DeckLab-Actor", actor)
		req.Header.Set("X-DeckLab-Grant-Generation", "0")
		req.Header.Set("X-DeckLab-Connection", f.a.id)
		response, e := f.client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		var out object
		if json.NewDecoder(response.Body).Decode(&out) != nil || response.StatusCode != status {
			t.Fatalf("%s returned %d: %v", action, response.StatusCode, out["error"])
		}
		return out
	}
	call("open", base, 403)
	lease := object{"actor": actor, "scope": "board", "serial": serial, "connection_id": f.a.id}
	proof := f.call(t, "input-claim", lease, 200)["execution_lease"]
	base["execution_lease"], lease["execution_lease"] = proof, proof
	f.call(t, "desktop/reserved-open", base, 403)
	session := call("open", base, 200)["session"].(object)
	if session["id"] != base["sid"] || session["serial"] != serial {
		t.Fatal("reservation identity mismatch")
	}
	call("open", base, 423)
	frame := call("frame", base, 200)["frame"].(object)
	cmd := maps.Clone(base)
	cmd["frame_id"], cmd["request_id"], cmd["action"], cmd["keys"] = frame["id"], "visual-input-task", "key", []string{"a"}
	f.call(t, "desktop/input", cmd, 403)
	task := call("input", cmd, 202)["task"].(object)
	done := f.waitJob(t, text(task, "id"))
	if done["outcome"] != "acknowledged" {
		t.Fatalf("missing receipt %v", done["error"])
	}
	call("close", base, 200)
	call("close", base, 200)
	f.call(t, "input-release", lease, 200)
	if f.a.input.owner() != nil || f.s.desktops.get(serial) != nil {
		t.Fatal("reserved session leaked")
	}
}
