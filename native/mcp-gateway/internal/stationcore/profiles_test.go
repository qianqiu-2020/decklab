//go:build decklab_registry_slice

package stationcore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfilePriorityAndLogins(t *testing.T) {
	file := filepath.Join(t.TempDir(), "profiles.json")
	raw := `{"default":"local","profiles":{"local":{"newline":"crlf","probe":"custom","probe_command":"printf sample"},"slow":{"serial":{"baud":9600,"parity":"E"},"probe":"manual"},"board":{"console_user":"operator"}},"ports":{"location":"slow"},"boards":{"sample":"board"},"login_defaults":{"test-os":{"console_user":"oslogin","console_password":"sample","ssh_user":"test","ssh_password":"sample"}}}`
	if err := os.WriteFile(file, append([]byte{0xef, 0xbb, 0xbf}, raw...), 0600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"DECKLAB_PROFILES": file, "DECKLAB_SSH_USER": "test", "DECKLAB_DATA_BITS": "7"}
	load := func() (*Profiles, error) {
		return loadProfiles(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	}
	b, e := load()
	if e != nil {
		t.Fatal(e)
	}
	p := b.resolve("x", "other")
	if p.ending != "\r\n" || p.probe != "custom" || p.automatic || p.console.user != "test" {
		t.Fatal("fallback")
	}
	if v := b.resolve("x", "location"); v.line.Baud != 9600 || v.line.Parity != "E" || v.line.DataBits != 7 || v.probe != "manual" || v.automatic {
		t.Fatal("port")
	}
	p = b.login(b.resolve("sample", "location"), "test-os")
	if p.line.Baud != 115200 || p.console.user != "operator" || p.ssh.user != "test" || !p.ssh.override {
		t.Fatal("explicit board override")
	}
	if b.login(b.resolve("x", "location"), "test-os").console.user != "oslogin" {
		t.Fatal("missing OS defaults")
	}
	env["DECKLAB_BAUD"] = "wrong"
	if _, e = load(); e == nil {
		t.Fatal("invalid environment")
	}
}
func TestProfileInvalidSettings(t *testing.T) {
	for _, raw := range []string{
		`[]`, `{"x":5}`, `{"profiles":{"default":{},"default":{}}}`, `{"ports":{"p":"missing"}}`,
		`{"default":null}`, `{"profiles":{"x":{"serial":{"baud":true}}}}`,
		`{"profiles":{"x":{"serial":{"flow_control":"bad"}}}}`, `{"profiles":{"x":{"probe":"manual","auto_configure_ssh":true}}}`,
		`{"profiles":{"x":{"probe":"custom","probe_command":" "}}}`, `{"profiles":{"x":{"console_user":"-flag"}}}`,
		`{"profiles":{"x":{"ssh_password":"x\ny"}}}`, `{"login_defaults":{"test":{"ssh_user":"test"}}}`,
	} {
		if _, e := parseProfiles(defaultProfile(DefaultSettings()), []byte(raw)); e == nil || strings.Contains(e.Error(), "test") {
			t.Fatal("expected a sanitized error")
		}
	}
}

func TestProfileConsoleDefaultsBySystem(t *testing.T) {
	env := map[string]string{
		"DECKLAB_CONSOLE_USER": "station", "DECKLAB_CONSOLE_PASSWORD": "fixture-common",
		"DECKLAB_SSH_USER": "remote", "DECKLAB_SSH_PASSWORD": "fixture-remote",
	}
	base, err := loadProfiles(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	book, err := parseProfiles(base.named["default"], []byte(`{
		"profiles":{"fixed":{"console_user":"fixed"},"socket":{"console_user":"socket"}},
		"boards":{"sample":"fixed"},"ports":{"slot":"socket"},
		"login_defaults":{
			"bianbu":{"console_user":"first","console_password":"fixture-one"},
			"debian":{"console_user":"second","console_password":"fixture-two"},
			"ubuntu":{"ssh_user":"custom","ssh_password":"fixture-ssh"}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		book                                         *Profiles
		serial, port, family, source, user, password string
	}{
		{book, "sample", "slot", "bianbu", "board", "fixed", "fixture-common"},
		{book, "", "slot", "bianbu", "port", "socket", "fixture-common"},
		{book, "", "other", "bianbu", "os", "first", "fixture-one"},
		{book, "", "other", "debian", "os", "second", "fixture-two"},
		{book, "", "other", "ubuntu", "station", "station", "fixture-common"},
		{book, "", "other", "", "station", "station", "fixture-common"},
		{base, "", "", "bianbu", "builtin", "root", "bianbu"},
		{base, "", "", "debian", "builtin", "root", "debian"},
		{base, "", "", "buildroot", "station", "station", "fixture-common"},
	} {
		p := tc.book.login(tc.book.resolve(tc.serial, tc.port), tc.family)
		if p.console.user != tc.user || p.console.password != tc.password || p.consoleSource != tc.source {
			t.Errorf("%q did not select the %s serial login", tc.family, tc.source)
		}
		wantSSH := "remote"
		if tc.family == "ubuntu" {
			wantSSH = "custom"
		}
		if p.ssh.user != wantSSH {
			t.Errorf("%q changed SSH selection", tc.family)
		}
	}
}

func TestLoginRecentOSOnly(t *testing.T) {
	b := banners{}
	b.observe([]byte("Welcome to Deb"))
	b.observe([]byte("ian GNU/Linux 13 demo\r\n"))
	if b.last.Load() == nil || b.last.Load().Family != "debian" {
		t.Fatal("banner split")
	}
	b.observe([]byte("ordinary session\r\n"))
	if b.last.Load().Family != "debian" {
		t.Fatal("lost banner")
	}
	b.observe([]byte("U-Boot 2024.10\r\n"))
	if b.last.Load() != nil {
		t.Fatal("stale banner survived reset")
	}
	b.observe([]byte("Welcome to Buildroot\r\n"))
	if b.last.Load() == nil || b.last.Load().Family != "buildroot" {
		t.Fatal("missing banner")
	}
}
