package hostsetup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func put(t *testing.T, path, raw string) {
	t.Helper()
	if e := os.WriteFile(path, []byte(raw), 0600); e != nil {
		t.Fatal(e)
	}
}

func TestUpgradeResume(t *testing.T) {
	root := t.TempDir()
	old, newName := filepath.Join(root, "old.env"), filepath.Join(root, "new.env")
	previous, current := filepath.Join(root, "old"), filepath.Join(root, "current")
	if e := os.Mkdir(previous, 0700); e != nil {
		t.Fatal(e)
	}
	put(t, old, "# retain\nSERIALD_PORT=5432\nSERIALD_STATIC='/usr/lib/seriald'\nSERIALD_SOCKET=/custom/socket\n")
	put(t, filepath.Join(previous, "registry.sqlite3"), "marker")
	settings := filepath.Join(previous, "web-settings.json")
	put(t, settings, `{"version":1,"environment":{"BASE":"/data/seriald-data","STATIC":"/usr/lib/seriald","SOCKET":"/custom/socket"},"documents":{"number":9223372036854775807}}`)
	if e := os.Chmod(settings, 0640); e != nil {
		t.Fatal(e)
	}
	interrupted := errors.New("simulated interruption")
	if e := migrate(old, newName, previous, current, func() error { return interrupted }); e != interrupted {
		t.Fatal(e)
	}
	if _, e := os.Stat(newName); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("config published before account migration")
	}
	if e := migrate(old, newName, previous, current, func() error { return nil }); e != nil {
		t.Fatal(e)
	}
	for _, dir := range []string{previous, current} {
		if b, e := os.ReadFile(filepath.Join(dir, "registry.sqlite3")); e != nil || string(b) != "marker" {
			t.Fatal("lost database")
		}
	}
	if link, e := os.Readlink(previous); e != nil || link != current {
		t.Fatal(link, e)
	}
	if st, e := os.Stat(settings); e != nil || st.Mode().Perm() != 0640 {
		t.Fatal(st, e)
	}
	if st, e := os.Stat(newName); e != nil || st.Mode().Perm() != 0600 {
		t.Fatal(st, e)
	}
	b, _ := os.ReadFile(settings)
	for _, value := range []string{"9223372036854775807", "/custom/socket", "/usr/lib/decklab", dataRoot} {
		if !strings.Contains(string(b), value) {
			t.Error("lost settings field")
		}
	}
	want := "# retain\nDECKLAB_PORT=5432\nDECKLAB_STATIC=/usr/lib/decklab\nDECKLAB_SOCKET=/custom/socket\nDECKLAB_BASE=" + dataRoot + "\n"
	if b, _ := os.ReadFile(newName); string(b) != want {
		t.Fatal("incorrect migration")
	}
	put(t, newName, "DECKLAB_BASE="+current+"\nDECKLAB_PORT=9876\n")
	if e := migrate(old, newName, previous, current, func() error { return interrupted }); e != nil {
		t.Fatal(e)
	}
	env, e := ReadEnvironment(newName)
	if e != nil || env["PORT"] != "9876" {
		t.Fatal("overwrote later edits")
	}
}

func TestAmbiguousRootsAndLinks(t *testing.T) {
	root := t.TempDir()
	old, target := filepath.Join(root, "old"), filepath.Join(root, "new")
	if e := os.Mkdir(old, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(target, 0700); e != nil {
		t.Fatal(e)
	}
	if ok, e := moveData(old, target); e == nil || ok {
		t.Fatal("ambiguous roots")
	}
	link := filepath.Join(root, "link")
	if e := os.Symlink(filepath.Join(root, "missing"), link); e != nil {
		t.Fatal(e)
	}
	if ok, e := moveData(link, filepath.Join(root, "missing")); e == nil || ok {
		t.Fatal("missing target")
	}
	if ok, e := moveData(link, target); e != nil || ok {
		t.Fatal("custom target")
	}
	path := filepath.Join(target, "web-settings.json")
	put(t, path, `{"environment":{"BASE":"/data/seriald-data"}}`)
	if e := os.Symlink(path, filepath.Join(old, "web-settings.json")); e != nil {
		t.Fatal(e)
	}
	if e := migrateSettings(old, true); e != nil {
		t.Fatal(e)
	}
	if b, _ := os.ReadFile(path); !bytes.Contains(b, []byte(previousData)) {
		t.Fatal("followed settings link")
	}
	if convertedConfig("SERIALD_BASE='/data/seriald-data'\n", false) != "DECKLAB_BASE='/data/seriald-data'\n" {
		t.Fatal("mount path changed")
	}
}

func TestConfiguration(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "settings.env")
	put(t, file, "\ufeffDECKLAB_PORT=1278 # comment\nDECKLAB_VAR='$(no-command)'\nDECKLAB_QUOTED=\"has space #\"\nexport DECKLAB_PORT=1\nDECKLAB_BASE="+root+"\n")
	env, e := ReadEnvironment(file)
	if e != nil || env["VAR"] != "$(no-command)" || env["QUOTED"] != "has space #" || env["PORT"] != "1278" {
		t.Fatal("shell expansion or incorrect quoting")
	}
	put(t, filepath.Join(root, "web-settings.json"), `{"version":1,"environment":{"BIND":"::1","PORT":"1235"},"documents":{}}`)
	c, e := env.web("127.0.0.1")
	if e != nil || c.address() != "http://[::1]:1235" {
		t.Fatal("saved port not selected")
	}
	put(t, file, "DECKLAB_VALUE='unfinished")
	if _, e := ReadEnvironment(file); e == nil {
		t.Fatal("broken config")
	}
	for _, v := range []string{"http://example.test", "https://example.test/a", "https://x..test", "https://example.test:0", "https://example.test:65536", "https://example.0xab", "https://user@example.test", "https://127.1", "https://[127.0.0.1]"} {
		if _, e := origin(v); e == nil {
			t.Error(v)
		}
	}
	for v, want := range map[string]string{"https://STATION.example.test:443/": "https://station.example.test", "https://[2001:db8::1]:456/": "https://[2001:db8::1]:456"} {
		if got, e := origin(v); e != nil || got != want {
			t.Fatal(v, got, e)
		}
	}
}

func TestWelcome(t *testing.T) {
	addresses := func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("2001:db8::1")} }
	for _, tc := range []struct {
		bind, public, want string
		local              bool
	}{
		{"::", "", "http://[2001:db8::1]:8898/", true},
		{"127.0.0.1", "", "http://127.0.0.1:8898/", true},
		{"::1", "", "http://[::1]:8898/", true},
		{"192.0.2.4", "", "http://192.0.2.4:8898/", false},
		{"::", "https://Example.test", "https://example.test/", false},
	} {
		c := webConfig{tc.bind, 8898, tc.public, "private-value"}
		var buf bytes.Buffer
		local, e := showAddresses(&buf, c, addresses)
		if e != nil || local != tc.local || !strings.Contains(buf.String(), tc.want) || strings.Contains(buf.String(), c.token) {
			t.Error("invalid installer message")
		}
	}
}

func TestAccess(t *testing.T) {
	for _, mode := range []string{"open", "share", "external", "setup", "bad", "denied", "redirect", "late", "ambiguous"} {
		t.Run(mode, func(t *testing.T) {
			var calls, writes atomic.Int32
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if mode == "setup" {
					w.WriteHeader(428)
					return
				}
				if mode == "redirect" {
					http.Redirect(w, r, "/other", 302)
					return
				}
				if mode == "denied" {
					w.WriteHeader(403)
					return
				}
				if mode == "late" && n == 1 {
					w.WriteHeader(503)
					return
				}
				if r.Header.Get("Authorization") != "Bearer private-value" {
					t.Error("authorization missing")
				}
				if r.URL.Path == "/api/access" && r.Method == "GET" {
					origin := ""
					if mode == "external" {
						origin = "https://station.example.test"
					}
					json.NewEncoder(w).Encode(map[string]any{"open_access": mode == "open" || mode == "late", "public_origin": origin,
						"share_https_port": 8443, "lan_hosts": []string{"192.0.2.1", "::1", "192.0.2.1", "invalid", "2001:db8::7"}})
					return
				}
				if r.Method != "POST" || r.URL.Path != "/api/share-link" {
					t.Error("wrong API")
				}
				writes.Add(1)
				if mode == "ambiguous" {
					w.WriteHeader(502)
					return
				}
				path := "/share/example"
				if mode == "bad" {
					path = "//other.example.test/"
				}
				json.NewEncoder(w).Encode(map[string]any{"path": path, "expires_in": 3600})
			})
			server := httptest.NewServer(handler)
			defer server.Close()
			u, _ := url.Parse(server.URL)
			port, _ := strconv.Atoi(u.Port())
			c := webConfig{"0.0.0.0", port, "", "private-value"}
			if mode == "setup" {
				c.token = ""
			}
			got, e := c.links(context.Background(), time.Second)
			if writes.Load() > 1 {
				t.Fatal("POST repeated")
			}
			switch mode {
			case "setup":
				if e != nil || !got.Setup || got.URLs[0] != server.URL+"/" {
					t.Error(e)
				}
			case "denied", "redirect":
				if e == nil || calls.Load() != 1 {
					t.Error(mode)
				}
			case "bad", "ambiguous":
				if e == nil || writes.Load() != 1 {
					t.Error(mode)
				}
			case "external":
				if e != nil || !reflect.DeepEqual(got.URLs, []string{"https://station.example.test/share/example"}) {
					t.Error(mode, e)
				}
			default:
				path := "/share/example"
				if mode != "share" {
					path = "/"
				}
				expected := []string{server.URL + path, "https://192.0.2.1:8443" + path, "https://[2001:db8::7]:8443" + path}
				if e != nil || !reflect.DeepEqual(got.URLs, expected) || strings.Contains(fmt.Sprint(got), c.token) {
					t.Error("incorrect access URLs")
				}
			}
		})
	}
}

func TestMigrationUsesLauncherBasePrecedence(t *testing.T) {
	const current = "DECKLAB_BASE=\"/new data\"\n"
	const legacy = "SERIALD_BASE=\"/old data\"\n"
	for _, raw := range []string{current + legacy, legacy + current, "\uFEFF" + current + legacy, "DECKLAB_BASE=/unused\n" + current + legacy} {
		if configuredBase(raw, "/default") != "/new data" || convertedConfig(raw, false) != current {
			t.Fatal("migration and launcher selected different data directories")
		}
	}
}
