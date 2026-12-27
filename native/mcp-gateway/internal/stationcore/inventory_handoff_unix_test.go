//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
)

func TestInventorySwitchHidesPreviousBoard(t *testing.T) {
	f := apiStation(t, false)
	f.call(t, "switch-mode", f.switchBody(), 200)
	rows, history := f.s.views()
	v := view{a: f.s.ports["demo"]}
	if !time.Now().Before(v.a.armedUntil) || f.s.candidate(v, rows, history) != nil {
		t.Fatal("stale candidate during board switch")
	}

	// A normal, idle, unidentified attachment still gets a display hint.
	a := &attachment{port: v.a.port, id: randomID()}
	s := &Station{ports: map[string]*attachment{"demo": a}}
	hint := func() object { return s.candidate(view{a: a}, rows, history) }
	if text(hint(), "serial") != "BOARD-1" {
		t.Fatal("missing idle port history")
	}
	a.write.Lock()
	busy := hint()
	a.write.Unlock()
	if busy != nil {
		t.Fatal("busy input showed a candidate")
	}
	a.inspecting.Store(true)
	if hint() != nil {
		t.Fatal("controller inspection showed a candidate")
	}
	a.inspecting.Store(false)
	j := &job{kind: "identify"}
	j.admission.ConnectionID = a.id
	s.jobs.active = map[string]*job{"test": j}
	if hint() != nil {
		t.Fatal("identification task showed a candidate")
	}
}

func TestInventoryOfflineSSHMetadata(t *testing.T) {
	s, p := readerFixture(t)
	a := assertReader(t, s, p, "BOARD-1")
	reply, err := s.registry.Terminal(t.Context(), stationtask.TerminalRequest{
		Action: "save-login", Serial: a.serial(), ConnectionID: a.id,
		User: "operator", Password: "sample", Revision: new(int64),
	})
	if err != nil || reply.Changed == nil || !*reply.Changed {
		t.Fatal("could not populate temporary login metadata", err)
	}
	p.feed(t, "Debian GNU/Linux 13 ttyS0\r\n")
	awaitBytes(t, a, "Debian GNU/Linux 13 ttyS0\r\n")
	if m, err := s.sshMetadata(t.Context(), view{a, a.board}); err != nil || m["os_family"] != "debian" {
		t.Fatal("live banner ignored", err)
	}
	if err := os.Remove(filepath.Join(s.config.Directory, p.port.Key)); err != nil {
		t.Fatal(err)
	}
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []struct{ owner, restricted bool }{{true, false}, {false, false}, {false, true}, {true, true}} {
		rows := s.inventory(t.Context(), scope.owner, scope.restricted)["devices"].([]object)
		if len(rows) != 1 || rows[0]["state"] != "offline" {
			t.Fatal("expected offline board")
		}
		m := child(rows[0], "ssh_settings")
		if scope.owner && !scope.restricted {
			if len(m) != 2 || m["user"] != "operator" || m["saved"] != true {
				t.Fatal("owner should only see saved login metadata, without stale banner")
			}
		} else if len(m) != 0 {
			t.Fatal("offline SSH metadata visible outside owner scope")
		}
	}
}

func TestHandoffGeometryValidation(t *testing.T) {
	for _, raw := range []string{"null", "[]", `{"rows":1,"cols":100}`, `{"rows":201,"cols":120}`,
		`{"rows":40,"cols":19}`, `{"rows":40,"cols":501}`, `{"rows":5,"cols":"80"}`} {
		var d serialDisplay
		d.restoreGeometry(json.RawMessage(raw), 123)
		if d.cols != 0 || d.rows != 0 || len(d.history) > 0 {
			t.Fatal("invalid geometry accepted")
		}
	}
	var d serialDisplay
	d.restoreGeometry(json.RawMessage(`{"rows":33,"cols":120}`), 123)
	if d.at(122) != nil || d.at(123) == nil || d.cols != 120 || d.rows != 33 || d.ready() || d.configured() {
		t.Fatal("restored geometry must not restore a prompt or a prior setup claim")
	}
	d.observe([]byte("\nU-Boot 2026.01\n"), 139, 4096)
	if d.at(139) != nil || d.cols != 0 {
		t.Fatal("boot did not reset restored geometry")
	}
}

func TestHandoffObservedGeometry(t *testing.T) {
	worker := os.Getenv("DECKLAB_TEST_TERMINAL_WORKER")
	if worker == "" {
		t.Skip("requires native terminal worker")
	}
	opts := Options{Base: t.TempDir(), Directory: t.TempDir(), TerminalWorker: worker}
	p := virtualPort(t, opts.Directory, "demo")
	prepareStation(t, opts, p)
	open := func() *Station {
		s := newTestStation(t, opts)
		if err := s.Scan(t.Context()); err != nil || s.ports["demo"].serial() != "BOARD-1" {
			t.Fatal("could not restore verified board", err)
		}
		return s
	}
	s := open()
	data := "\r\n\x1b[8;37;124troot@demo:~# "
	p.feed(t, data)
	awaitBytes(t, s.ports["demo"], data)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	restored := open().ports["demo"]
	off := restored.stream.cursor()
	out := object{}
	restored.presentSerial(out, terminalRead{screen: true}, off)
	state := child(out, "terminal_state")
	if off != int64(len(data)) || state["serial_ready"] != false || state["serial_configured"] != false {
		t.Fatal("wrong cursor or restored terminal authority")
	}
	for _, field := range []string{"terminal_geometry", "terminal_initial_geometry"} {
		grid := child(out, field)
		if grid["cols"] != 124 || grid["rows"] != 37 {
			t.Fatal("missing observed geometry", field)
		}
	}
}
