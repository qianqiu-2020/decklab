//go:build decklab_registry_slice

package stationwindows

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsInstallation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DECKLAB_STATIC", "")
	t.Setenv("DECKLAB_BASE", "")
	app, e := Locate(filepath.Join(root, "decklab.exe"))
	if e != nil || app.Internal != filepath.Join(root, "_internal") || app.Base != filepath.Join(root, "data") {
		t.Fatal(e)
	}
	if e = os.Mkdir(app.Internal, 0700); e != nil {
		t.Fatal(e)
	}
	writeFile := func(file, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(app.Internal, file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("station-defaults.json", `{"DECKLAB_DEVICE_AGENT_URL":"https://example.test"}`)
	if len(packagedDefaults(app.Internal)) != 0 {
		t.Fatal("public package overrides")
	}
	writeFile("release-edition.txt", "internal")
	if len(packagedDefaults(app.Internal)) != 1 {
		t.Fatal("internal defaults missing")
	}
	writeFile("station-defaults.json", `{"DECKLAB_DEVICE_AGENT_URL":"https://example.test","DECKLAB_BIND":"0.0.0.0"}`)
	if len(packagedDefaults(app.Internal)) != 0 {
		t.Fatal("unknown overrides")
	}
}

func TestWindowsLaunchOptions(t *testing.T) {
	env := map[string]string{"BIND": "127.0.0.1", "PORT": "8898", "BACKEND_BIND": "127.0.0.1", "BACKEND_PORT": "8899"}
	saved := func(k string) bool { return k == "BIND" }
	o, e := Parse("station", []string{"--bind", "0.0.0.0", "--port", "0", "--no-browser"}, env, saved)
	if e != nil || o.Bind != "127.0.0.1" || !o.NoBrowser {
		t.Fatal(o, e)
	}
	b, e := o.Prepare()
	if e != nil || b.Backend.Port == b.Port || b.Backend.Port == b.Agent.Port {
		t.Fatal(e)
	}
	for _, args := range [][]string{{"--demo", "unused"}, {"--port", "65536"}, {"--invalid"}, {"--no-browser", "station"}} {
		if _, e := Parse("station", args, env, saved); e == nil {
			t.Fatal(args)
		}
	}
	if _, e = Parse("web", nil, env, saved); e == nil {
		t.Fatal("missing backend")
	}
	env["BACKEND_URL"] = "https://example.test"
	for _, role := range []string{"station", "backend"} {
		if _, e = Parse(role, nil, env, saved); e == nil {
			t.Fatal("opened hardware with a remote backend")
		}
	}
	if _, e = Parse("web", nil, env, saved); e != nil {
		t.Fatal(e)
	}
}

func TestWindowsSplitNodeFlags(t *testing.T) {
	env := map[string]string{"BIND": "127.0.0.1", "PORT": "8898", "BACKEND_BIND": "127.0.0.1", "BACKEND_PORT": "8899"}
	unsaved := func(string) bool { return false }
	o, err := Parse("backend", []string{"--demo"}, env, unsaved)
	if err != nil || !o.Demo || o.Port != 8899 {
		t.Fatal(o, err)
	}
	for _, args := range [][]string{{"--demo=false"}, {"--demo", "--demo=false"}, {"--require-backend"}} {
		if _, err := Parse("backend", args, env, unsaved); err == nil {
			t.Fatal(args)
		}
	}
	for _, role := range []string{"station", "--legacy-single-process"} {
		for _, flag := range []string{"--demo", "--require-backend"} {
			if _, err := Parse(role, []string{flag}, env, unsaved); err == nil {
				t.Fatal(role, flag)
			}
		}
	}
	flags := []string{"--no-browser", "--require-backend"}
	if _, err := Parse("web", flags, env, unsaved); err == nil {
		t.Fatal("missing backend")
	}
	env["BACKEND_URL"] = "https://example.test"
	o, err = Parse("web", flags, env, unsaved)
	if err != nil || o.Demo || !o.NoBrowser || o.Port != 8898 {
		t.Fatal(o, err)
	}
	for _, flag := range []string{"--demo", "--require-backend=false"} {
		if _, err := Parse("web", []string{flag}, env, unsaved); err == nil {
			t.Fatal(flag)
		}
	}
}
