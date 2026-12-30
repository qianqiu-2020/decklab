//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSupportSerialResolvesTaskBoardAndCompleteWindow(t *testing.T) {
	f := apiStation(t, false)
	db, err := openFixtureRegistry(f.s)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	write := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Date(2026, 1, 5, 23, 50, 0, 0, time.Local).Unix()
	task := func(kind, sn string) string {
		id := randomID()
		write("INSERT INTO tasks VALUES(?,?,'web','','failed','{}','{}','',?,?,0)", id, kind, start, start+1200)
		write("INSERT INTO task_board_targets VALUES(?,?)", id, sn)
		write("INSERT INTO flash_details VALUES(?,'{}',1)", id)
		return id
	}
	serial := f.a.serial()
	id := task("flash-preview", serial)
	dir := filepath.Join(f.s.logs.Name(), f.a.board.archive)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"serial-20260105.log":                        "2026-01-05 23:49:59  previous\n2026-01-05 23:50:00  first\n",
		"serial-20260106.log":                        "2026-01-06 00:10:00  last\n2026-01-06 00:10:01  later\n",
		"ssh-20260105.log":                           "2026-01-05 23:50:00  private\n",
		"serial-" + randomID() + "-adb-20260106.log": "2026-01-06 00:10:00  private\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	base := "support-serial?serial=" + serial + "&"
	resp, err := f.client.Get(f.server.URL + "/api/" + base + "task=" + id)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatal("non-owner", resp.StatusCode)
	}
	f.call(t, base+"task="+task("flash", "OTHER"), nil, 404)
	f.call(t, base+"task="+task("serial-command", serial), nil, 404)
	f.call(t, base+"file=ssh-20260105.log", nil, 404)
	f.call(t, base+"file=serial-20260105.log&task="+id, nil, 400)
	f.call(t, "support-serial?connection_id="+f.a.id+"&file=serial-20260105.log", nil, 404)
	handle := text(f.call(t, base+"task="+id, nil, 200), "handle")
	page := "support-serial?handle=" + handle + "&after="
	got := text(f.call(t, page+"0", nil, 200), "data")
	if got != "2026-01-05 23:50:00  first\n2026-01-06 00:10:00  last\n" {
		t.Fatal(got)
	}
	f.call(t, page+"3", nil, 400)
	file := text(f.call(t, base+"file=serial-20260105.log", nil, 200), "handle")
	f.call(t, page+"0", nil, 404)
	got = text(f.call(t, "support-serial?handle="+file+"&after=0", nil, 200), "data")
	if !strings.Contains(got, "previous") || strings.Contains(got, "last") {
		t.Fatal(got)
	}
}

func TestSupportSerialPinsPendingConnection(t *testing.T) {
	f := pendingStation(t)
	dir := filepath.Join(f.s.logs.Name(), "_unprovisioned", f.a.temporary, f.a.id)
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(dir, "serial-20260105.log"), []byte("captured\n"), 0600); e != nil {
		t.Fatal(e)
	}
	query := "support-serial?file=serial-20260105.log&connection_id="
	f.call(t, query+randomID(), nil, 404)
	handle := text(f.call(t, query+f.a.id, nil, 200), "handle")
	if got := text(f.call(t, "support-serial?handle="+handle+"&after=0", nil, 200), "data"); got != "captured\n" {
		t.Fatal(got)
	}
	f.expect(t, "")
}
