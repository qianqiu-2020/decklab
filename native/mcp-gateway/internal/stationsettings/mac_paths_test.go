package stationsettings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationconfig"
)

func TestMacInstallPathsReadOnly(t *testing.T) {
	base, err := os.MkdirTemp("", "mp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	if len(filepath.Join(base, "decklab.sock")) > MacSocketLimit {
		t.Skip("test directory too long for a macOS socket")
	}
	t.Setenv("DECKLAB_BASE", filepath.Join(base, "other"))
	t.Setenv("DECKLAB_SOCKET", "foreground-only")
	t.Setenv("DECKLAB_BIND", "127.0.0.2")
	t.Setenv("DECKLAB_PORT", "19222")
	t.Setenv("DECKLAB_AUTH_TOKEN", "shell-only")
	settings := stationconfig.Path(base)
	receipt := settings + ".activation-web.json"
	applying := `{"phase":"restarting-web","steps":[{"phase":"restarting-web","at_ms":1}],"mode":"web","state":"applying","revision":"` + strings.Repeat("a", 64) + `"}`
	if err := os.WriteFile(receipt, []byte(applying), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		saved string
		addr  string
	}{
		{"", "127.0.0.1:8898"},
		{`{"version":1}`, "127.0.0.1:8898"},
		{`{"version":1,"environment":{"BIND":"::1","PORT":"10989"}}`, "[::1]:10989"},
		{`{"version":1,"environment":{"BIND":"localhost"}}`, "127.0.0.1:8898"},
		{`{"version":1,"environment":{"BIND":"192.0.2.1","PORT":"18898"}}`, "127.0.0.1:18898"},
		{`{"version":1,"environment":{"BIND":"2001:db8::1"}}`, "127.0.0.1:8898"},
		{`{"version":1,"environment":{"BIND":"127.0.0.2"}}`, "127.0.0.1:8898"},
		{`{"version":1,"environment":{"BIND":"0.0.0.0"}}`, "127.0.0.1:8898"},
		{`{"version":1,"environment":{"BIND":"::"}}`, "127.0.0.1:8898"},
		{`{"version":1,"environment":{"BIND":"0.0.0.0","AUTH_TOKEN":"fixture-only"}}`, "0.0.0.0:8898"},
		{`{"version":1,"environment":{"BIND":"192.0.2.1","PORT":"18898","AUTH_TOKEN":"fixture-only"}}`, "192.0.2.1:18898"},
		{`{"version":1,"environment":{"BIND":"2001:db8::1","AUTH_TOKEN":"fixture-only"}}`, "[2001:db8::1]:8898"},
		{`{"version":1,"environment":{"BIND":"example.test"}}`, ""},
		{`{"version":1,"environment":{"PORT":"0"}}`, ""},
		{`{"version":1,"environment":{"BASE":"other"}}`, ""},
		{`{"version":1,"environment":{"SOCKET":"relative"}}`, ""},
		{`{"version":1,`, ""},
	} {
		if tc.saved != "" {
			if err := os.WriteFile(settings, []byte(tc.saved), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if addr, err := MacInstallAddress(base); addr != tc.addr || (err == nil) != (tc.addr != "") {
			t.Fatalf("saved=%q want=%q, got %q err=%v", tc.saved, tc.addr, addr, err)
		}
	}
	if data, err := os.ReadFile(receipt); err != nil || string(data) != applying {
		t.Fatal("installer consumed the previous activation receipt", err)
	}
}

func TestMacSettingsKeepUnusedOptionsOutOfTheForm(t *testing.T) {
	base := t.TempDir()
	saved := `{"version":1,"environment":{"RESCUE_BIN":"/example/helper","TRUST_LOOPBACK":"1"}}`
	if err := os.WriteFile(stationconfig.Path(base), []byte(saved), 0600); err != nil {
		t.Fatal(err)
	}
	s := New(base, "web")
	for _, paths := range []*MacServicePaths{nil, {Base: base}, {Base: base, Managed: true}} {
		s.MacPaths = paths
		for _, request := range []Object{nil, {"action": "export"}} {
			code, data, _ := s.Request(t.Context(), request, Policy{})
			if code != 200 {
				t.Fatal(code, data["error"])
			}
			env := stationconfig.ObjectAt(data, "configuration", "environment")
			if env["RESCUE_BIN"] != "/example/helper" || env["TRUST_LOOPBACK"] != "1" {
				t.Fatal("saved settings were lost")
			}
			defs := data["fields"].([]Object)
			if len(defs) != len(fields) {
				t.Fatal("field list changed")
			}
			for _, field := range defs {
				name := field["name"]
				want := paths != nil && (name == "TRUST_LOOPBACK" || name == "RESCUE_BIN")
				if (field["hidden"] == true) != want {
					t.Fatalf("field %v hidden, want %t, got %v", name, want, field["hidden"])
				}
			}
		}
	}
}

func TestMacServicePathBoundaries(t *testing.T) {
	root, err := os.MkdirTemp("", "paths-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	// Use short absolute paths for the byte-limit cases even when a test
	// runner places its scratch directory under a long macOS home path.
	volume := filepath.VolumeName(root)
	base := filepath.Join(volume+string(filepath.Separator), "example")
	paths := MacServicePaths{Base: base}
	exact := filepath.Join(base, "通道")
	exact += strings.Repeat("a", MacSocketLimit-len(exact))
	check := func(socket string, valid bool) {
		t.Helper()
		err := paths.Validate(map[string]string{"BASE": paths.Base, "SOCKET": socket})
		if (err == nil) != valid {
			t.Fatalf("socket path %q: expected valid=%v, got %v", socket, valid, err)
		}
	}
	check(exact, true)
	check(exact+"a", false)
	check("relative", false)
	check(filepath.Join(base, "agent.sock"), false)
	check(filepath.Join(base, "AGENT.SOCK"), false)
	check(filepath.Join(base, "agent.sock.lock"), false)
	check(filepath.Join(base, "nested", "agent.sock"), true)
	if len(root)+32 > MacSocketLimit {
		return
	}
	paths.Base = root
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(root, alias); err == nil {
		check(filepath.Join(alias, "agent.sock"), false)
		check(filepath.Join(alias, "collector.sock"), true)
	}
}

// A Web process can die after saving a proposal or after a failed apply.
// Starting a replacement must not move the service to a different database.
func TestMacWebRecoveryUsesCollectorPaths(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "active data")
	socket := filepath.Join(base, "private.sock")
	next := filepath.Join(base, "pending")
	nextSocket := filepath.Join(base, "proposed.sock")
	for _, change := range []struct{ data, socket string }{
		{next, socket}, {data, nextSocket}, {next, nextSocket},
	} {
		path := stationconfig.Path(base)
		raw, err := json.Marshal(Object{"version": 1, "environment": Object{
			"BASE": change.data, "SOCKET": change.socket, "UI_LANGUAGE": "en",
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		saved, err := stationconfig.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		active := NewMacWeb(base, data, socket, nil)
		env := active.Environment()
		if active.Err() != nil || env["BASE"] != data || env["SOCKET"] != socket || env["UI_LANGUAGE"] != "en" || active.Revision() == saved.Revision {
			t.Fatal("replacement accepted the pending path or discarded unrelated settings", active.Err())
		}
		loaded, err := stationconfig.Load(path)
		if err != nil || loaded.Revision != saved.Revision {
			t.Fatal("recovery changed the pending proposal", err)
		}
		applied := NewMacWeb(base, change.data, change.socket, nil)
		if applied.Revision() != saved.Revision {
			t.Fatal("confirmed paths should match the saved revision")
		}
	}
}

func TestMacWebRestartKeepsLastWorkingListener(t *testing.T) {
	base := t.TempDir()
	path := stationconfig.Path(base)
	save := func(env Object) *stationconfig.Snapshot {
		t.Helper()
		raw, err := json.Marshal(Object{"version": 1, "environment": env, "documents": Object{}})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		saved, err := stationconfig.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	socket := filepath.Join(base, "decklab.sock")
	first := save(Object{"PORT": "8898", "BIND": "127.0.0.1"})
	old := NewMacWeb(base, base, socket, nil).MacListenerSettings()
	proposal := save(Object{"BIND": "::1", "HTTPS_PORT": "8448"})
	recovered := NewMacWeb(base, base, socket, &old)
	recovered.OverrideDefaults(map[string]string{"PORT": "0"})
	if recovered.Err() != nil || recovered.Revision() != first.Revision || recovered.MacListenerSettings() != old ||
		recovered.Environment()["PORT"] != "8898" || recovered.Saved("HTTPS_PORT") {
		t.Fatal("lost the prior listener or activated a pending edit", recovered.Err())
	}
	applied := NewMacWeb(base, base, socket, nil)
	if applied.Revision() != proposal.Revision || applied.Saved("PORT") || applied.Environment()["BIND"] != "::1" {
		t.Fatal("recovery rewrote the pending proposal")
	}
	selected := applied.MacListenerSettings()
	save(Object{"BIND": "127.0.0.1", "PORT": "8998"})
	recovered = NewMacWeb(base, base, socket, &selected)
	recovered.OverrideDefaults(map[string]string{"PORT": "0"})
	if recovered.Revision() != proposal.Revision || recovered.Environment()["PORT"] != "0" ||
		recovered.Saved("PORT") || recovered.MacListenerSettings() != selected {
		t.Fatal("a pending edit shadowed the launcher port")
	}
}

func TestMacManagedListenerPreservesEarlierChoices(t *testing.T) {
	for _, tc := range []struct {
		name, saved, key, value string
	}{
		{"new", "", "", ""},
		{"foreground", "", "", ""},
		{"local", `{"version":1,"environment":{"BIND":"127.0.0.1"}}`, "", ""},
		{"earlier-default", `{"version":1,"environment":{"AUTH_TOKEN":"test-only"}}`, "", ""},
		{"disabled", `{"version":1,"environment":{"HTTPS_PORT":"0"}}`, "", ""},
		{"network", `{"version":1,"environment":{"BIND":"192.0.2.3"}}`, "", ""},
		{"env", "", "DECKLAB_BIND", "127.0.0.1"},
		{"separate", "", "DECKLAB_HTTPS_BIND", "192.0.2.3"},
		{"launcher", "", "DECKLAB_AUTH_TOKEN", "test-only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range []string{"DECKLAB_BIND", "DECKLAB_HTTPS_BIND", "DECKLAB_AUTH_TOKEN"} {
				t.Setenv(key, "")
			}
			if tc.key != "" {
				t.Setenv(tc.key, tc.value)
			}
			p := MacServicePaths{Base: t.TempDir(), Managed: tc.name != "foreground"}
			path := stationconfig.Path(p.Base)
			if tc.saved != "" {
				if err := os.WriteFile(path, []byte(tc.saved), 0600); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := p.PrepareListener(); err != nil {
					t.Fatal(err)
				}
			}
			data, err := os.ReadFile(path)
			if tc.name == "new" {
				record, err := stationconfig.Saved(path)
				env := stationconfig.ObjectAt(record, "environment")
				if err != nil || len(env) != 1 || env["BIND"] != "0.0.0.0" {
					t.Fatal("missing initial bind", err)
				}
			} else if tc.saved == "" {
				if !os.IsNotExist(err) {
					t.Fatal("wrote defaults for a custom listener")
				}
			} else if err != nil || string(data) != tc.saved {
				t.Fatal("rewrote earlier settings")
			}
		})
	}
}
