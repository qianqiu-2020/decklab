//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (f *apiFixture) switchBody() object {
	return object{"key": f.a.key(), "connection_id": f.a.id, "serial": f.a.serial(), "client_id": "mine"}
}

func TestSwitchPinnedReaderAndBindings(t *testing.T) {
	f := apiStation(t, false)
	id := f.a.serial()
	path := stationconfig.Path(f.s.config.Base)
	record := object{"version": 1, "environment": object{}, "documents": object{"hardware": object{
		"boards":         object{id: object{"control": object{"provider": "esphome-board"}, "note": "unchanged"}, "OTHER": object{"control": object{"provider": "bmc"}}},
		"home_assistant": object{"https://example.test": object{"slots": object{"one": object{"serial": id}, "two": object{"serial": "OTHER", "allow_agent": false}}}},
	}}}
	if err := os.WriteFile(path, stationconfig.Canonical(record), 0600); err != nil {
		t.Fatal(err)
	}
	f.call(t, "switch-mode", f.switchBody(), 409)
	loaded, err := stationconfig.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	doc := wiringDocument(loaded)
	f.s.wiring.Store(&doc)
	f.v.feed(t, "old-log\r\n")
	awaitBytes(t, f.a, "old-log\r\n")
	q := f.switchBody()
	delete(q, "serial")
	f.call(t, "switch-mode", q, 409)
	f.a.write.Lock()
	f.call(t, "switch-mode", f.switchBody(), 423)
	f.a.write.Unlock()
	before, e := stationconfig.Load(path)
	if e != nil || len(stationconfig.ObjectAt(before.Documents, "hardware", "home_assistant", "https://example.test", "slots")) != 2 {
		t.Fatal("prior change")
	}
	reply := f.call(t, "switch-mode", f.switchBody(), 200)
	f.s.mu.RLock()
	next := f.s.ports["demo"]
	f.s.mu.RUnlock()
	if next == f.a || next.device != f.a.device || next.id == f.a.id || reply["connection_id"] != next.id || next.serial() != "" || reply["old_serial"] != id || time.Until(next.armedUntil) < 14*time.Minute {
		t.Fatal(reply)
	}
	f.v.feed(t, "new-log\r\n")
	awaitBytes(t, next, "new-log\r\n")
	awaitBytes(t, f.a, "old-log\r\n")
	f.call(t, "switch-mode", f.switchBody(), 409)
	if f.s.current(view{f.a, f.a.board}) {
		t.Fatal("old view still current")
	}
	if _, e = f.s.selectView("", id, f.a.id); e == nil {
		t.Fatal("old serial writable")
	}
	after, e := stationconfig.Load(path)
	if e != nil {
		t.Fatal(e)
	}
	h := wiringDocument(after)
	slots := stationconfig.ObjectAt(h, "home_assistant", "https://example.test", "slots")
	if len(slots) != 1 || stationconfig.ObjectAt(slots, "two")["allow_agent"] != false || stationconfig.ObjectAt(h, "boards", id)["control"] != nil || stationconfig.ObjectAt(h, "boards", id)["note"] != "unchanged" || stationconfig.ObjectAt(h, "boards", "OTHER", "control")["provider"] != "bmc" {
		t.Fatal("wrong routing after switch")
	}
	stored, err := f.s.registry.Directory(t.Context(), stationtask.DirectoryRequest{Action: "switch-pending", Port: &next.port.Key})
	if err != nil || stored.SwitchPending == nil {
		t.Fatal("missing pending record")
	}
}

func TestSwitchNoByteGap(t *testing.T) {
	f := apiStation(t, false)
	chunks := strings.Repeat("0123456789ABCDEF", 128)
	f.v.feed(t, "first")
	awaitBytes(t, f.a, "first")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 8 {
			f.v.feed(t, chunks)
			time.Sleep(time.Millisecond)
		}
	}()
	f.call(t, "switch-mode", f.switchBody(), 200)
	<-done
	f.s.mu.RLock()
	next := f.s.ports["demo"]
	f.s.mu.RUnlock()
	f.v.feed(t, "end")
	wait := time.Now().Add(time.Second * 3)
	for !bytes.HasSuffix(next.stream.read(t.Context(), 0, "", 0, 0).Data, []byte("end")) && time.Now().Before(wait) {
		time.Sleep(time.Millisecond * 5)
	}
	raw := append(f.a.stream.read(t.Context(), 0, "", 0, 0).Data, next.stream.read(t.Context(), 0, "", 0, 0).Data...)
	if string(raw) != "first"+strings.Repeat(chunks, 8)+"end" {
		t.Fatal("missing or duplicate bytes across reader transition", len(raw))
	}
	if _, err := os.Lstat(filepath.Join(f.s.config.Base, "web-settings.json")); !os.IsNotExist(err) {
		t.Fatal("wrote unnecessary configuration")
	}
}
func TestSwitchDeadline(t *testing.T) {
	n := time.Unix(3000, 0)
	if !autoDeadline(3001, n).IsZero() || !autoDeadline(2100, n).IsZero() || autoDeadline(2101, n).Sub(n) != time.Second {
		t.Fatal("deadline")
	}
}

func TestSwitchAutoProbe(t *testing.T) {
	f := apiStation(t, false)
	reply := f.call(t, "switch-mode", f.switchBody(), 200)
	f.v.feed(t, "new device\r\nboard log")
	f.s.mu.RLock()
	next := f.s.ports["demo"]
	f.s.mu.RUnlock()
	awaitBytes(t, next, "new device\r\nboard log")
	if next.watch.started.Load() {
		t.Fatal("started without prompt")
	}
	f.v.feed(t, "in: ")
	f.sendProbe(t, "", "BOARD-NEW")
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		v, e := f.s.selectView("", "BOARD-NEW", text(reply, "connection_id"))
		if e == nil && v.live() {
			stored, err := f.s.registry.Directory(t.Context(), stationtask.DirectoryRequest{Action: "switch-pending", Port: &v.a.port.Key})
			if err != nil || stored.SwitchPending != nil {
				t.Fatal("pending after bind", err)
			}
			if !next.probeEdited.Load() {
				t.Fatal("not disarmed")
			}
			// Exercise the Windows handoff rules on the same bound PTY.
			f.s.ReleaseWindows()
			if records := f.s.windowsHandoff([]stationuart.Port{next.port}); len(records) != 1 || records[0].Serial != "BOARD-NEW" {
				t.Fatal("automatic bind did not replace the pending switch", records)
			}
			return
		}
		time.Sleep(time.Millisecond * 10)
	}
	t.Fatal("automatic bind failed", next.lastIdentity.Load())
}

func TestSwitchNoProbeAfterManualEdit(t *testing.T) {
	f := apiStation(t, false)
	reply := f.call(t, "switch-mode", f.switchBody(), 200)
	f.s.mu.RLock()
	a := f.s.ports["demo"]
	f.s.mu.RUnlock()
	f.call(t, "probe-settings", object{"key": reply["device_key"], "connection_id": a.id, "mode": "manual"}, 200)
	f.v.feed(t, "boot\r\n# ")
	awaitBytes(t, a, "boot\r\n# ")
	if !a.probeEdited.Load() || a.watch.started.Load() {
		t.Fatal("manual editing must disarm probes")
	}
}

func TestSwitchBriefReconnect(t *testing.T) {
	for _, state := range []string{"pending", "failed", "conflict", "confirmed", "switch-again"} {
		t.Run(state, func(t *testing.T) {
			f := apiStation(t, false)
			body := f.switchBody()
			reply := f.call(t, "switch-mode", body, 200)
			f.call(t, "switch-mode", body, 409)
			f.a = f.s.ports["demo"]
			if f.a.id != reply["connection_id"] || f.a.serial() != "" || f.s.checkpointEligible(f.a) {
				t.Fatal("switch retained the old identity")
			}
			want := ""
			if state != "pending" {
				args := f.identifyParams()
				id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
				probe, result := "unknown", "failed"
				switch state {
				case "confirmed", "switch-again":
					probe, result, want = "BOARD-NEW", "completed", "BOARD-NEW"
				case "conflict":
					probe = text(body, "serial")
					if _, err := f.s.registry.Identity(t.Context(), stationtask.IdentityRequest{Action: "mark-conflict", Serial: probe}); err != nil {
						t.Fatal(err)
					}
				}
				f.sendProbe(t, id, probe)
				if job := f.waitLocalJob(t, id); job["state"] != result || f.a.serial() != want {
					t.Fatal("unexpected identification", job["state"], f.a.serial())
				}
				if replay := f.call(t, "task-start", args, 202)["task"].(object); replay["id"] != id {
					t.Fatal("replayed identification changed task")
				}
				f.expect(t, "")
			}
			if f.s.checkpointEligible(f.a) != (want != "") {
				t.Error("wrong restart eligibility after switch")
			}
			if state == "switch-again" {
				f.call(t, "switch-mode", f.switchBody(), 200)
				f.a, want = f.s.ports["demo"], ""
			}
			f.a.halt()
			<-f.a.done
			f.a.readFailedAt = time.Now().Add(-400 * time.Millisecond)
			if err := os.Remove(filepath.Join(f.s.config.Directory, "demo")); err != nil {
				t.Fatal(err)
			}
			virtualPort(t, f.s.config.Directory, "demo")
			if err := f.s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			next := f.s.ports["demo"]
			if next == nil || next.id == f.a.id || next.serial() != want || (next.watch != nil) != (want == "") {
				t.Fatalf("wrong identity or probe after reconnect, wanted %q", want)
			}
		})
	}
}
