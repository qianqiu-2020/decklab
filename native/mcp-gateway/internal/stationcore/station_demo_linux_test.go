//go:build decklab_registry_slice

package stationcore

import (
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
