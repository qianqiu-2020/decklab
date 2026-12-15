//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationsettings"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func demoTestStation(t *testing.T) *apiFixture {
	t.Helper()
	base := t.TempDir()
	s, e := OpenDemo(t.Context(), base, os.Getenv("DECKLAB_TEST_TERMINAL_WORKER"), "demo")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if e := s.Close(); e != nil {
			t.Error(e)
		}
	})
	if e = s.Scan(t.Context()); e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 5 * time.Second
	return &apiFixture{s: s, a: s.ports["demo-usb-0"], server: server, client: client}
}

func TestDemoNativeIsolation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "existing"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenDemo(t.Context(), dir, "", ""); err == nil {
		t.Fatal("accepted existing data directory")
	}
	f := demoTestStation(t)
	if paths := f.s.config.workbench; paths.System != "" || paths.GUI != filepath.Join(f.s.config.Base, "titanx") {
		t.Fatal("demo must not read the installed TitanX profiles")
	}
	if len(f.s.ports) != 2 || len(f.s.boards) != 3 || f.a == nil {
		t.Fatal("invalid simulated board set")
	}
	for _, endpoint := range []string{"rescue", "ssh-enable", "adb-connect", "flash-plan", "backend-settings", "desktop/quick-open", "switch-mode", "plugins/board-control"} {
		f.call(t, endpoint, object{"serial": "DEMO-001"}, 409)
	}
	for _, kind := range []string{"adb-command", "hardware-reset", "serial-rescue", "ssh-enable", "board-test"} {
		f.call(t, "task-start", object{"kind": kind}, 409)
	}
	f.call(t, "control-slots", object{"action": "discover"}, 409)
	if f.call(t, "usb-topology", nil, 200)["supported"] != false {
		t.Fatal("USB must be unavailable")
	}
	for _, key := range []string{"demo-k1", "demo-k3", "demo-offline"} {
		archive := f.call(t, "logs?key="+key, nil, 200)
		if boots, ok := archive["boots"].([]any); !ok || len(boots) != 2 {
			t.Fatalf("%s boots %d", key, len(boots))
		}
	}
}

func TestDemoNativeSerialAndSSH(t *testing.T) {
	f := demoTestStation(t)
	args := object{"serial": "DEMO-001", "connection_id": f.a.id, "client_id": "first", "sid": "serial", "data": "pwx"}
	f.call(t, "session-send", args, 200)
	prefix := "DeckLab demo: no real hardware or shell execution\r\nroot@demo-k1:~# pwx"
	awaitBytes(t, f.a, prefix)
	args["data"] = "\b" + "d\r"
	f.call(t, "session-send", args, 200)
	awaitBytes(t, f.a, prefix+"\b \bd\r\n/root\r\nroot@demo-k1:~# ")
	delete(args, "data")
	delete(args, "sid")
	args["scope"] = "board"
	proof := f.call(t, "input-claim", args, 200)["execution_lease"]
	delete(args, "scope")
	args["execution_lease"] = proof
	for _, channel := range []string{"serial", "ssh"} {
		args["kind"], args["request_id"], args["command"] = channel+"-command", randomID(), "uname -a"
		id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
		row := f.waitJob(t, id)
		receipt := child(row, "result", channel+"_receipt")
		if row["state"] != "completed" || receipt["state"] != "exited" || !strings.Contains(text(receipt, "stdout"), "demo-k1 6.18.0-demo") {
			t.Fatalf("%s %s %v", channel, text(row, "state"), row["error"])
		}
	}
}

func TestDemoNativeSSHHandoff(t *testing.T) {
	f := demoTestStation(t)
	sid := f.openShell(t, f.openArgs("ssh"))
	read := func(viewer string, writable bool) any {
		row := f.call(t, "session?serial=DEMO-001&sid="+sid+"&wait=0&client_id="+viewer, nil, 200)
		if row["terminal_writable"] != writable {
			t.Fatalf("viewer %s writable %v", viewer, row["terminal_writable"])
		}
		return child(row, "terminal_state")["control_revision"]
	}
	revision := read("first", true)
	read("second", false)
	q := object{"serial": "DEMO-001", "connection_id": f.a.id, "sid": sid, "client_id": "second", "control_revision": revision}
	f.call(t, "session-takeover", q, 200)
	read("first", false)
	q["control_revision"] = read("second", true)
	f.call(t, "session-release", q, 200)
	read("first", true)
	read("second", false)
}

func TestDemoTemporarySettings(t *testing.T) {
	// Even an unreadable external document must not enter a demo snapshot.
	t.Setenv("DECKLAB_HARDWARE", filepath.Join(t.TempDir(), "no-such-configuration"))
	t.Setenv("DECKLAB_SSH_USER", "fixture-operator")
	t.Setenv("DECKLAB_TEAM_CATALOGUE_TOKEN", "fixture-credential")
	t.Setenv("DECKLAB_TEAM_CATALOGUE_URL", "https://example.test/fixture-team")
	f := demoTestStation(t)
	resultCode, result, _ := f.s.config.Settings.Request(t.Context(), nil, stationsettings.Policy{})
	if resultCode != 200 {
		t.Fatal(resultCode)
	}
	body, e := json.Marshal(result)
	if e != nil || strings.Contains(string(body), "fixture-") || strings.Contains(string(body), "no-such-configuration") {
		t.Fatal("demo imported a station field")
	}
	env := child(result, "configuration", "environment")
	if result["restart_available"] != false || env["BASE"] != f.s.config.Base || env["SSH_PASSWORD"] != "" {
		t.Fatal("wrong demo settings")
	}
	for _, action := range []string{"save", "activate", "export"} {
		if code, _, _ := f.s.config.Settings.Request(t.Context(), object{"action": action}, stationsettings.Policy{}); code != 409 {
			t.Fatal(code)
		}
	}
	if _, err := os.Stat(f.s.settingsPath()); !os.IsNotExist(err) {
		t.Fatal("demo saved configuration")
	}
}
