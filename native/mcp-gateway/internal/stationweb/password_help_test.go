//go:build decklab_registry_slice

package stationweb

import (
	"crypto/tls"
	"net/url"
	"strings"
	"testing"
)

func TestPasswordSetupAndLoginAtUnicodeLimit(t *testing.T) {
	var saved string
	s := fixture(t, nil, func(c *Config) {
		c.Password = ""
		c.SavePassword = func(value string) error { saved = value; return nil }
	})
	value := strings.Repeat("🔑", 256)
	for _, path := range []string{"/setup", "/login"} {
		want := 1
		values := url.Values{"password": {value}}
		if path == "/setup" {
			want = 2
			values.Set("confirm", value)
		}
		page := call(t, s, request(path, ""), 200).Body.String()
		if strings.Count(page, `maxlength="512"`) != want {
			t.Error(path, "input limit must allow 256 supplementary characters")
		}
		for _, extra := range []string{"x", ""} {
			values.Set("password", value+extra)
			code := 303
			if path == "/setup" {
				values.Set("confirm", value+extra)
			}
			if extra != "" {
				code = 401
				if path == "/setup" {
					code = 400
				}
			}
			r := request(path, values.Encode())
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", "http://"+r.Host)
			call(t, s, r, code)
		}
		if saved != value {
			t.Fatal("password not preserved")
		}
	}
}

func TestPasswordHelpIsInformationalOnAllPlatforms(t *testing.T) {
	for _, platform := range []string{"linux", "windows", "darwin", "darwin-managed"} {
		var page strings.Builder
		if err := loginTemplate.Execute(&page, object{"windows": platform == "windows", "macos": strings.HasPrefix(platform, "darwin"), "managedMac": platform == "darwin-managed", "local": true, "setup": false}); err != nil {
			t.Fatal(err)
		}
		html := strings.NewReplacer("<span>", "", "</span>", "").Replace(page.String())
		if !strings.Contains(html, "忘记管理员密码") || strings.Count(html, "<form ") != 1 ||
			strings.Contains(html, "复制当前访问密码") || strings.Contains(html, "name=\"confirm\"") {
			t.Fatal("invalid password help")
		}
		steps := []string{"sudo systemctl stop decklab.service", "sudo -u decklab decklab-admin reset-password --apply", "sudo systemctl start decklab.service"}
		if platform == "darwin-managed" {
			steps = []string{"$HOME/Applications/DeckLab Station", "./decklab service stop", `./decklab admin --base "$HOME/Library/Application Support/DeckLab" reset-password --apply`, "./decklab service start --open"}
			if strings.Contains(html, "Control-C") || strings.Contains(html, "systemctl") || strings.Contains(html, "./decklab admin reset-password") {
				t.Fatal("incorrect background station help")
			}
		} else if platform == "darwin" {
			steps = []string{"Control-C", "./decklab admin reset-password --apply", "重新打开工位"}
			if strings.Contains(html, "./decklab service") || strings.Contains(html, "systemctl") || strings.Contains(html, "PowerShell") {
				t.Fatal("incorrect macOS reset instructions")
			}
		} else if platform == "windows" {
			steps = []string{`.\decklab.exe station-stop`, `.\decklab-admin.cmd reset-password --apply`, "从开始菜单重新打开"}
		}
		for _, step := range steps {
			_, after, ok := strings.Cut(html, step)
			if !ok {
				t.Fatal("missing or out-of-order step", step)
			}
			html = after
		}
	}
	s := fixture(t, nil, func(c *Config) { c.Password = "" })
	if page := call(t, s, request("/setup", ""), 200).Body.String(); strings.Contains(page, "reset-password") {
		t.Fatal("showed reset to a user setting up a new station")
	}
}

func TestPasswordHelpNeverEnablesRemoteReset(t *testing.T) {
	s := fixture(t, nil, nil)
	for _, secure := range []bool{false, true} {
		for _, remote := range []bool{false, true} {
			for path, code := range map[string]int{"/setup": 403, "/api/access-password": 401, "/api/reset-password": 401} {
				r := request(path, "password=fixture+replacement")
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				scheme := "http"
				if secure {
					r.TLS = &tls.ConnectionState{}
					scheme = "https"
				}
				r.Header.Set("Origin", scheme+"://"+r.Host)
				if remote {
					r.RemoteAddr = "192.0.2.42:12345"
				}
				call(t, s, r, code)
			}
		}
	}
}
