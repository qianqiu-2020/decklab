//go:build decklab_registry_slice

package stationcore

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
)

func TestSerialStatusCaptureLifecycle(t *testing.T) {
	f := apiStation(t, false)
	a := f.a
	status := func() []any {
		return f.call(t, "activity?capture=1&serial="+a.serial(), nil, 200)["capture_events"].([]any)
	}
	if rows := status(); len(rows) != 1 || rows[0].(object)["event"] != "serial-capture-started" {
		t.Fatal(rows)
	}
	// Force only the per-board archive write to fail. The reader and in-memory
	// window must continue receiving, and the transition is recorded only once.
	dir := filepath.Join(f.s.config.Base, "logs", a.log.directory)
	if e := os.MkdirAll(filepath.Dir(dir), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(dir, nil, 0600); e != nil {
		t.Fatal(e)
	}
	f.v.feed(t, "one\ntwo\n")
	awaitBytes(t, a, "one\ntwo\n")
	a.dispatch.Lock()
	a.dispatch.Unlock()
	if e := os.Remove(dir); e != nil {
		t.Fatal(e)
	}
	f.v.feed(t, "three\n")
	awaitBytes(t, a, "one\ntwo\nthree\n")
	a.halt()
	<-a.done
	if e := f.s.Scan(t.Context()); e != nil {
		t.Fatal(e)
	}
	want := []string{"serial-reader-disconnected", "serial-archive-write-resumed", "serial-archive-write-failed", "serial-capture-started"}
	got := status()
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for i, row := range got {
		if item := row.(object); item["event"] != want[i] || item["connection_id"] != a.id {
			t.Fatal(item)
		}
	}
	if e := f.s.Close(); e != nil {
		t.Fatal(e)
	}
	next := newTestStation(t, Options{Base: f.s.config.Base, Directory: f.s.config.Directory})
	saved, e := next.registry.Terminal(t.Context(), stationtask.TerminalRequest{Action: "capture", Serial: a.serial()})
	if e != nil || saved.Capture == nil || len(*saved.Capture) != len(want) {
		t.Fatal("missing persisted boundaries", e)
	}
}
func TestSerialStatusCaptureScope(t *testing.T) {
	f := demoTestStation(t)
	v := view{f.a, f.a.board}
	saved := stationtask.CaptureRecord{Serial: v.serial(), Event: stationtask.CaptureDetail{At: epoch() - 10, ConnectionID: randomID(), Event: "serial-reader-disconnected"}}
	if _, e := f.s.registry.Terminal(t.Context(), stationtask.TerminalRequest{Action: "capture-log", Capture: []stationtask.CaptureRecord{saved}}); e != nil {
		t.Fatal(e)
	}
	for _, scope := range []string{"", v.connection()} {
		rows, e := f.s.captureTimeline(request{ctx: t.Context(), connection: scope}, v)
		if e != nil {
			t.Fatal(e)
		}
		entries := rows["capture_events"].([]stationtask.CaptureDetail)
		if scope == "" && len(entries) != 2 || scope != "" && len(entries) != 1 || entries[0].ConnectionID != v.connection() {
			t.Fatal(scope, entries)
		}
	}
}
func TestSerialStatusArchivedPreview(t *testing.T) {
	f := demoTestStation(t)
	for _, actor := range []string{"web", "agent"} {
		page := f.s.serialDirectory(request{ctx: t.Context(), actor: actor})
		found := false
		for _, row := range page["devices"].([]object) {
			if row["state"] != "offline" {
				continue
			}
			found = true
			entries, _ := row["recent_output"].([]object)
			if actor == "web" && (len(entries) != 3 || entries[0]["archived"] != true) || actor == "agent" && len(entries) != 0 {
				t.Fatal(actor, entries)
			}
		}
		if !found {
			t.Fatal("missing offline device")
		}
	}
}
func TestSerialStatusArchiveRejectsSymlinksAndNonSerialLogs(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "board")
	if e := os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	write := func(name, text string) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(dir, name), []byte("2026-02-03 04:05:06  "+text+"\n"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write("ssh-session-20260204.log", "private")
	write("serial-20260203.log", "*** service marker ***")
	write("abcdef123456-serial-frame-20260202.log", "hello")
	write("serial-abcdef123456abcdef123456-ssh-old-20260206.log", "hidden")
	write("serial-abcdef123456abcdef123456-adb-old-20260207.log", "hidden")
	if e := os.Symlink("ssh-session-20260204.log", filepath.Join(dir, "serial-20260205.log")); e != nil {
		t.Fatal(e)
	}
	logs, e := os.OpenRoot(root)
	if e != nil {
		t.Fatal(e)
	}
	defer logs.Close()
	rows := archiveTail(logs, "board")
	if len(rows) != 1 || rows[0]["text"] != "hello" || rows[0]["at"] != time.Date(2026, 2, 3, 4, 5, 6, 0, time.Local).Unix() {
		t.Fatal(rows)
	}
}
func TestSerialStatusUSBWarnings(t *testing.T) {
	root, udev := t.TempDir(), t.TempDir()
	for _, item := range []struct{ port, product, driver, dev string }{
		{"1-1.3", "1a86/7523/264", "usbfs", "189:3"},
		{"1-2", "403/6001/0600", "", "189:4"},
		{"1-3", "403/6001/0600", "ftdi_sio", "189:5"},
		{"1-4", "0000/0000/0600", "", "189:6"},
	} {
		iface := filepath.Join(root, item.port+":1.0")
		if os.Mkdir(iface, 0700) != nil || os.Mkdir(filepath.Join(root, item.port), 0700) != nil {
			t.Fatal("USB fixture")
		}
		content := "PRODUCT=" + item.product + "\n"
		if item.driver != "" {
			content += "DRIVER=" + item.driver + "\n"
		}
		if os.WriteFile(filepath.Join(iface, "uevent"), []byte(content), 0600) != nil || os.WriteFile(filepath.Join(root, item.port, "dev"), []byte(item.dev), 0600) != nil {
			t.Fatal("USB fixture")
		}
	}
	if e := os.WriteFile(filepath.Join(udev, "c189:3"), []byte("E:BRLTTY_BRAILLE_DRIVER=example\n"), 0600); e != nil {
		t.Fatal(e)
	}
	warnings := usbSerialWarnings(root, udev)
	if len(warnings) != 2 || warnings[0]["brltty_rule"] != true || warnings[1]["chip"] != "FTDI FT232" {
		t.Fatal(warnings)
	}
}
