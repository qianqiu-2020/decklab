//go:build decklab_registry_slice

package stationcore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoginDisabledStillReads(t *testing.T) {
	for _, raw := range []string{`{"mode":"manual","command":""}`, `{"mode":"invalid"}`} {
		// Seed the saved profile while the collector is stopped. Once it starts,
		// the capture journal and other workers share its single registry writer.
		opts, v := prepareAPIStation(t, false, 0)
		db, err := sql.Open("sqlite", filepath.Join(opts.Base, "registry.sqlite3"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.ExecContext(t.Context(), "insert into probe_settings(port,document) values(?,?)", v.port.Key, raw)
		if err := errors.Join(err, db.Close()); err != nil {
			t.Fatal(err)
		}
		f := openAPIStation(t, opts, v)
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

func TestIdentifyBianbuAtLoginPrompt(t *testing.T) {
	const issue = "Bianbu 4.0.9 k3 ttyS0\r\n"
	for _, timing := range []string{"before-restart", "while-waiting"} {
		t.Run(timing, func(t *testing.T) {
			opts, port := prepareAPIStation(t, false, 0)
			if err := opts.loadProposed(map[string]string{"CONSOLE_USER": "fixture", "CONSOLE_PASSWORD": "fixture-common"}, nil); err != nil {
				t.Fatal(err)
			}
			// The last completed identification predates the new image.
			db, err := sql.Open("sqlite", filepath.Join(opts.Base, "registry.sqlite3"))
			if err != nil {
				t.Fatal(err)
			}
			_, err = db.ExecContext(t.Context(), "UPDATE boards SET info=json_set(info,'$.os_id','debian','$.ts',1) WHERE serial='BOARD-1'")
			if err := errors.Join(err, db.Close()); err != nil {
				t.Fatal(err)
			}
			f := openAPIStation(t, opts, port)
			if timing == "before-restart" {
				port.feed(t, issue+"k3 login: ")
				awaitBytes(t, f.a, issue+"k3 login: ")
				hint := f.a.banners.last.Load()
				// More than one clean upgrade can occur while getty stays idle.
				for range 2 {
					if err := f.s.Close(); err != nil {
						t.Fatal(err)
					}
					f = openAPIStation(t, opts, port)
					if got := f.a.banners.last.Load(); got == nil || hint == nil || *hint != *got {
						t.Fatal("original OS observation changed across restart")
					}
					f.expect(t, "")
				}
			}
			args := f.identifyParams()
			id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
			if f.readWire(t, id, "\r") != "\r" {
				t.Fatal("expected one prompt check")
			}
			if timing == "while-waiting" {
				port.feed(t, "\r\nBian")
				port.feed(t, "bu 4.0.9 k3 ttyS0\r\n")
			}
			port.feed(t, "\r\nk3 login: ")
			if f.readWire(t, id, "\r") != "root\r" {
				t.Fatal("incorrect console account")
			}
			port.feed(t, "root\r\nPassword: ")
			if f.readWire(t, id, "\r") != "bianbu\r" {
				t.Fatal("current Bianbu banner did not select its built-in serial login")
			}
			settings := f.call(t, "probe-settings?serial=BOARD-1", nil, 200)
			raw, err := json.Marshal(settings)
			if err != nil || settings["login_os_family"] != "bianbu" || settings["console_login_source"] != "builtin" ||
				settings["console_login_override"] != false || strings.Contains(string(raw), "fixture-common") {
				t.Fatal("probe settings do not reflect the selected login safely")
			}
			port.feed(t, "\r\nWelcome to Bianbu 4.0.9\r\nroot@k3:~# ")
			f.answerIdentityProbe(t, id, "BOARD-1")
			if f.waitJob(t, id)["state"] != "completed" {
				t.Fatal("identification did not finish")
			}
			f.expect(t, "")
		})
	}
}

func TestIdentifySystemLoginRefused(t *testing.T) {
	opts, port := prepareAPIStation(t, false, 0)
	docs := object{"profiles": object{"login_defaults": object{
		"bianbu": object{"console_user": "fixture-first", "console_password": "fixture-one"},
		"debian": object{"console_user": "fixture-second", "console_password": "fixture-two"},
	}}}
	if err := opts.loadProposed(map[string]string{"CONSOLE_PASSWORD": "fixture-common"}, docs); err != nil {
		t.Fatal(err)
	}
	f := openAPIStation(t, opts, port)
	const issue = "Bianbu 4.0.9 k3 ttyS0\r\n"
	port.feed(t, issue)
	awaitBytes(t, f.a, issue)
	settings := f.call(t, "probe-settings?serial=BOARD-1", nil, 200)
	raw, err := json.Marshal(settings)
	if err != nil || settings["login_os_family"] != "bianbu" || settings["console_login_source"] != "os" ||
		settings["console_login_override"] != true || strings.Contains(string(raw), "fixture-") {
		t.Fatal("probe settings did not report only the relevant login source")
	}
	id := text(f.call(t, "task-start", f.identifyParams(), 202)["task"].(object), "id")
	if f.readWire(t, id, "\r") != "\r" {
		t.Fatal("initial newline")
	}
	port.feed(t, "\r\nk3 login: ")
	if f.readWire(t, id, "\r") != "fixture-first\r" {
		t.Fatal("did not use the configured Bianbu account")
	}
	port.feed(t, "Password: ")
	if f.readWire(t, id, "\r") != "fixture-one\r" {
		t.Fatal("did not use the matching Bianbu setting")
	}
	port.feed(t, "\r\nLogin incorrect\r\nk3 login: ")
	job := f.waitJob(t, id)
	result, _ := job["result"].(object)
	raw, err = json.Marshal(job)
	if err != nil || job["state"] != "failed" || result["code"] != "serial-login-refused" ||
		result["cleanup_confirmed"] != true || !strings.Contains(text(job, "error"), "拒绝串口登录") || strings.Contains(string(raw), "fixture-") {
		t.Fatalf("missing safe refusal receipt: state=%v code=%v clean=%v", job["state"], result["code"], result["cleanup_confirmed"])
	}
	f.expect(t, "")
}
