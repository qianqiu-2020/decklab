//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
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
	call := reservedDesktopCaller(t, f, actor)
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

func reservedDesktopCaller(t *testing.T, f *apiFixture, actor string) func(string, object, int) object {
	t.Helper()
	return func(action string, data object, status int) object {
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
}

func TestVisualReservedOpenFailureReceipt(t *testing.T) {
	f, c, base := desktopUSBFixture(t, "initial")
	worker := filepath.Join(t.TempDir(), "worker")
	// The failed worker stays alive until the collector closes its pipe.
	const script = `#!/bin/sh
IFS= read -r request || exit 1
case "$request" in *'"usb_rdp_endpoint":"8"'*) ;; *) exit 1 ;; esac
printf '%s\n' '{"type":"reply","id":1,"ok":false,"error_details":{"provider":"rdp","stage":"connect","code":"desktop-network-failed"}}'
while IFS= read -r line; do :; done
: > "$0.stopped"
`
	if err := os.WriteFile(worker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	f.s.config.DesktopWorkerResolver = func() string { return worker }
	actor := "shared-agent/1234567890abcdef"
	sn := f.a.serial()
	call := reservedDesktopCaller(t, f, actor)
	delete(base, "client_id")
	base["actor"], base["sid"], base["initial_setup"] = actor, "desktop-reserved-"+strings.Repeat("c", 32), true
	if rejected := call("open", base, 403); rejected["closed_sid"] != nil {
		t.Fatal("unverified open generated a cleanup receipt")
	}
	lease := object{"actor": actor, "scope": "board", "serial": sn, "connection_id": f.a.id}
	lease["execution_lease"] = f.call(t, "input-claim", lease, 200)["execution_lease"]
	base["execution_lease"] = lease["execution_lease"]
	out := call("open", base, 502)
	if out["ok"] != false || out["closed_sid"] != base["sid"] || out["login_stage"] != "initial" || out["code"] != "desktop-network-failed" {
		t.Fatal("missing failed-open receipt", out["code"], out["login_stage"], out["closed_sid"])
	}
	if _, err := os.Stat(worker + ".stopped"); err != nil || c.count.Load() != 1 || c.closed.Load() != 1 || f.s.desktops.get(sn) != nil {
		t.Fatal("cleanup receipt preceded worker or USB cleanup", err)
	}
	call("close", base, 200)
	f.call(t, "input-release", lease, 200)
}

func TestVisualReservedDesktopAgentPolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		disabled bool
		code     int
	}{
		{"default", false, 200}, {"disabled", true, 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c, base := desktopUSBFixture(t, "login")
			sn := f.a.serial()
			if tc.disabled {
				setup := child(f.call(t, "desktop/sessions?serial="+sn, nil, 200), "setup")
				f.call(t, "desktop/configure", object{"serial": sn, "revision": setup["revision"], "provider": "rdp", "transport": "usb", "allow_agent": false}, 200)
			}
			actor := "shared-agent/1234567890abcdef"
			base["actor"], base["sid"] = actor, "desktop-reserved-"+strings.Repeat("d", 32)
			delete(base, "client_id")
			call := reservedDesktopCaller(t, f, actor)
			call("open", base, 403)
			lease := object{"actor": actor, "scope": "board", "serial": sn, "connection_id": f.a.id}
			proof := f.call(t, "input-claim", lease, 200)["execution_lease"]
			lease["execution_lease"], base["execution_lease"] = proof, proof
			defer f.call(t, "input-release", lease, 200)
			result := call("open", base, tc.code)
			if tc.disabled {
				if c.count.Load() != 0 || c.workers.Load() != 0 {
					t.Fatal("disabled policy started a USB probe or worker")
				}
			} else {
				if child(result, "session")["transport"] != "usb" || c.workers.Load() != 1 {
					t.Fatal("missing reserved USB desktop")
				}
				call("close", base, 200)
				call("close", base, 200)
			}
			if c.count.Load() != c.closed.Load() || f.s.desktops.get(sn) != nil {
				t.Fatal("leaked session")
			}
		})
	}
}
