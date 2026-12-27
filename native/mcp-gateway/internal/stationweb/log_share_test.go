//go:build decklab_registry_slice

package stationweb

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
)

func TestPortArchiveLinkScopes(t *testing.T) {
	s := fixture(t, nil, nil)
	const key = "interface-0123456789abcdef"
	for _, scope := range []string{"device", "connection", "all"} {
		g := &stationaccess.Grant{Scope: scope, Role: "observer", Serial: "BOARD-1", Connection: "active"}
		p := principal{grant: g, actor: "shared-agent/1234567890abcdef"}
		for _, route := range []string{"log", "boot-log"} {
			r := request("/api/"+route+"?key=example&view=preview&archive_key="+key+"&archive_connection=0123456789abcdef01234567", "")
			c, issue := s.plan(r, p, nil)
			if scope == "all" {
				if issue != nil || c.q.Get("archive_key") != key {
					t.Fatalf("station reader: %+v", issue)
				}
			} else if issue == nil || issue.status != 403 {
				t.Fatalf("%s reached %s: %+v", scope, route, issue)
			}
		}
		if scope != "all" {
			c := invocation{principal: p}
			row := object{"serial": g.Serial, "connection_id": g.Connection, "alive": true, "archive_keys": []string{key}}
			data, err := c.directory(object{"devices": []any{row}})
			if err != nil || len(data["devices"].([]any)) != 1 || row["archive_keys"] != nil {
				t.Fatalf("scoped directory: %+v %v", data, err)
			}
		}
	}
}

func TestLoginKeepsDocumentFragment(t *testing.T) {
	s := fixture(t, nil, nil)
	for _, path := range []string{"/login", "/login?setup=wiring"} {
		failed := request(path, "password=incorrect")
		failed.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		failed.Header.Set("Origin", "http://"+failed.Host)
		for _, page := range []string{call(t, s, request(path, ""), 200).Body.String(), call(t, s, failed, 401).Body.String()} {
			if !strings.Contains(page, `<form method="post">`) {
				t.Fatal("explicit login form destination discards the browser fragment")
			}
		}
	}
	other := call(t, s, request("/login?return=https://example.test/", ""), 200).Body.String()
	if !strings.Contains(other, `action="/login"`) || strings.Contains(other, "example.test") {
		t.Fatal("unexpected return URL")
	}
}

func TestLogSharingUsesInstalledChannel(t *testing.T) {
	channels := []string{"community", "internal", "incomplete"}
	mac := runtime.GOOS == "darwin" && runtime.GOARCH == "arm64"
	if mac {
		channels = append(channels, "internal-offline")
	} else if runtime.GOARCH != "amd64" || runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("no workstation installation channel")
	}
	for _, channel := range channels {
		t.Run(channel, func(t *testing.T) {
			root := t.TempDir()
			write := func(dir, file, data string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			record := `{"version":"1.2.3","profile":"complete"}`
			if mac {
				record = fmt.Sprintf(`{"version":"1.2.3","profile":"macos-complete","platform":"darwin-arm64","offline_updates":%t,"titanx_worker":%t}`,
					channel == "community" || channel == "internal-offline", channel != "community")
			}
			write(root, "installation.json", record)
			config := root
			if runtime.GOOS == "windows" {
				write(root, "package-version.txt", "1.2.3")
				config = filepath.Join(root, "_internal")
				if err := os.Mkdir(config, 0700); err != nil {
					t.Fatal(err)
				}
			}
			role, edition := "observer", "community"
			if channel != "community" {
				edition = "internal"
			}
			if channel == "internal" {
				write(config, "update-channel.json", `{"nexus_base":"https://example.test/repository/example/packages"}`)
			}
			if channel == "internal" || channel == "internal-offline" {
				role = "operator"
			}
			write(config, "release-edition.txt", edition)
			s := fixture(t, nil, func(c *Config) {
				c.Version = "1.2.3"
				c.internalImageCatalog = channel != "incomplete"
				ConfigureUpdates(c, root, root)
			})
			owner := func(path, body string) *http.Request { return bearer(request(path, body), s.admin()) }
			if access := output(t, call(t, s, owner("/api/access", ""), 200)); access["log_share_role"] != role ||
				access["prefer_internal_images"] != (role == "operator") {
				t.Fatalf("wrong default for %s", channel)
			}
			body := fmt.Sprintf(`{"action":"invite","name":"Log","role":%q,"ttl":604800,"delegate":false}`, role)
			invite := output(t, call(t, s, owner("/api/collaborators", body), 201))
			path := str(invite, "path")
			accepted := call(t, s, request(path, ""), 303)
			cookie := accepted.Result().Cookies()[0]
			if accepted.Header().Get("Location") != "/" || cookie.MaxAge > 604800 || cookie.MaxAge < 604790 || !cookie.HttpOnly {
				t.Fatal("unexpected invitation lifetime or destination")
			}
			guest := func(path, body string) *http.Request {
				r := request(path, body)
				r.AddCookie(cookie)
				return r
			}
			access := output(t, call(t, s, guest("/api/access", ""), 200))
			member := access["collaborator"].(object)
			if member["role"] != role || member["delegate"] != false || access["log_share_role"] != nil || access["agent_share_enabled"] != false {
				t.Fatal("unexpected guest rights")
			}
			call(t, s, guest("/api/collaborators", body), 403)
			call(t, s, owner("/api/collaborators", fmt.Sprintf(`{"action":"revoke","id":%q}`, member["id"])), 200)
			call(t, s, request(path, ""), 403)
			call(t, s, guest("/api/access", ""), 401)
		})
	}
}
