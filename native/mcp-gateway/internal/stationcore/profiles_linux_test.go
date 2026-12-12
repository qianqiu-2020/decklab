//go:build decklab_registry_slice

package stationcore

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoginDisabledStillReads(t *testing.T) {
	for _, raw := range []string{`{"mode":"manual","command":""}`, `{"mode":"invalid"}`} {
		f := apiStation(t, false)
		db, err := sql.Open("sqlite", filepath.Join(f.s.config.Base, "registry.sqlite3"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		if _, e := db.ExecContext(t.Context(), "insert into probe_settings(port,document) values(?,?)", f.a.port.Key, raw); e != nil {
			t.Fatal(e)
		}
		f.v.feed(t, "log in manual mode\r\n")
		awaitBytes(t, f.a, "log in manual mode\r\n")
		row := f.call(t, "task-start", f.serialArgs(t), 202)["task"].(object)
		if f.waitJob(t, text(row, "id"))["state"] != "failed" {
			t.Fatal("expected no automatic input")
		}
		f.expect(t, "")
		f.v.feed(t, "still active\r\n")
		awaitBytes(t, f.a, "log in manual mode\r\nstill active\r\n")
	}
}
func TestLoginChinesePrompts(t *testing.T) {
	f := apiStation(t, false)
	raw := `{"login_defaults":{"debian":{"console_user":"guest","console_password":"fixture-phrase"}}}`
	book, e := parseProfiles(defaultProfile(DefaultSettings()), []byte(raw))
	if e != nil {
		t.Fatal(e)
	}
	f.s.config.Profiles = book
	f.v.feed(t, "Debian GNU/Linux 13 fixture\r\n")
	awaitBytes(t, f.a, "Debian GNU/Linux 13 fixture\r\n")
	id := text(f.call(t, "task-start", f.serialArgs(t), 202)["task"].(object), "id")
	if f.readWire(t, id, "\r") != "\r" {
		t.Fatal("initial newline")
	}
	f.v.feed(t, "用户名： ")
	if f.readWire(t, id, "\r") != "guest\r" {
		t.Fatal("wrong user")
	}
	f.v.feed(t, "密码： ")
	if f.readWire(t, id, "\r") != "fixture-phrase\r" {
		t.Fatal("wrong login")
	}
	f.v.feed(t, "登录错误\r\n")
	job := f.waitJob(t, id)
	if job["state"] != "failed" || strings.Contains(text(job, "error"), "fixture-phrase") {
		t.Fatal("no confirmed shell")
	}
	f.expect(t, "")
}
