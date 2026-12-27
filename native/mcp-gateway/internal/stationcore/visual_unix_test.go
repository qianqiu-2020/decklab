//go:build decklab_registry_slice && (linux || darwin)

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
	return visualDesktopCaller(t, f, actor, false)
}

func visualDesktopCaller(t *testing.T, f *apiFixture, actor string, maintainer bool) func(string, object, int) object {
	return reservedRunCaller(t, f, actor, maintainer, "")
}

func reservedRunCaller(t *testing.T, f *apiFixture, actor string, maintainer bool, run string) func(string, object, int) object {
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
		if run != "" {
			req.Header.Set("X-DeckLab-Initial-User", run)
		}
		if maintainer {
			req.Header.Set("X-DeckLab-Desktop-Maintainer", "1")
		}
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
	for _, tc := range []struct{ code, message string }{
		{"desktop-network-failed", "远程桌面连接失败"},
		{"desktop-connection-timeout", "远程桌面连接超时"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			testReservedOpenFailure(t, tc.code, tc.message)
		})
	}
}

func testReservedOpenFailure(t *testing.T, code, message string) {
	f, c, base := desktopUSBFixture(t, "initial")
	worker := filepath.Join(t.TempDir(), "worker")
	// The failed worker stays alive until the collector closes its pipe.
	const script = `#!/bin/sh
IFS= read -r request || exit 1
case "$request" in *'"usb_rdp_endpoint":"8"'*) ;; *) exit 1 ;; esac
printf '%s\n' '{"type":"reply","id":1,"ok":false,"error_details":{"provider":"rdp","stage":"connect","code":"__CODE__"}}'
while IFS= read -r line; do :; done
: > "$0.stopped"
`
	if err := os.WriteFile(worker, []byte(strings.Replace(script, "__CODE__", code, 1)), 0700); err != nil {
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
	if out["ok"] != false || out["closed_sid"] != base["sid"] || out["login_stage"] != "initial" || out["code"] != code {
		t.Fatal("missing failed-open receipt", out["code"], out["login_stage"], out["closed_sid"])
	}
	if out["error"] != message {
		t.Errorf("automation cannot tell why the connection failed: %v", out["error"])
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

func TestVisualReservedUSB(t *testing.T) {
	for _, test := range []struct {
		name, stage, flag string
		status, probes    int
	}{
		{"initial", "initial", "initial_setup", 200, 1},
		{"login", "login", "system_login", 200, 1},
		{"unsupported", "initial", "", 400, 0},
		{"wrong-stage", "login", "initial_setup", 409, 1},
		{"no-pin", "login", "system_login", 409, 1},
		{"disabled", "initial", "initial_setup", 404, 0},
		{"operator", "login", "system_login", 403, 0},
		{"stale", "initial", "initial_setup", 404, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			// A previously saved address is deliberately unreachable. The fixture
			// also checks the saved revision, address and opt-out after close.
			f, c, base := desktopRecoveryFixture(t, test.stage, "rdp", 3389, test.name != "disabled")
			c.missingPin = test.name == "no-pin"
			actor := "shared-agent/1234567890abcdef"
			call := visualDesktopCaller(t, f, actor, test.name != "operator")
			delete(base, "client_id")
			base["actor"], base["sid"], base["auto_usb"] = actor, "desktop-reserved-"+strings.Repeat("b", 32), true
			if test.flag != "" {
				base[test.flag] = true
			}
			call("open", base, 403)
			lease := object{"actor": actor, "scope": "board", "serial": f.a.serial(), "connection_id": f.a.id}
			proof := f.call(t, "input-claim", lease, 200)["execution_lease"]
			lease["execution_lease"], base["execution_lease"] = proof, proof
			defer f.call(t, "input-release", lease, 200)
			if test.name == "stale" {
				base["connection_id"] = "previous"
			}
			out := call("open", base, test.status)
			if int(c.count.Load()) != test.probes {
				t.Fatal("unexpected USB probes", c.count.Load())
			}
			if test.status != 200 {
				if out["session"] != nil || c.workers.Load() != 0 {
					t.Fatal("opened a desktop or fell back to the network")
				}
				return
			}
			defer call("close", base, 200)
			session := child(out, "session")
			if session["id"] != base["sid"] || session["auto_usb"] != true || session["transport"] != "usb" ||
				session["provider"] != "rdp" || session["boot_id"] != sampleBoot || session["login_stage"] != test.stage ||
				session["connection_id"] != f.a.id || c.workers.Load() != 1 {
				t.Fatal("missing USB session evidence", session)
			}
		})
	}
}
