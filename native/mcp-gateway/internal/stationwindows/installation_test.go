//go:build decklab_registry_slice

package stationwindows

import (
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationrelease"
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
	if len(stationrelease.StationDefaults(app.Internal)) != 0 {
		t.Fatal("public package overrides")
	}
	writeFile("release-edition.txt", "internal")
	if len(stationrelease.StationDefaults(app.Internal)) != 1 {
		t.Fatal("internal defaults missing")
	}
	writeFile("station-defaults.json", `{"DECKLAB_DEVICE_AGENT_URL":"https://example.test","DECKLAB_BIND":"0.0.0.0"}`)
	if len(stationrelease.StationDefaults(app.Internal)) != 0 {
		t.Fatal("unknown overrides")
	}
}

func TestWindowsLaunchOptions(t *testing.T) {
	env := map[string]string{"BIND": "127.0.0.1", "PORT": "8898"}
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
	for _, role := range []string{"backend", "web"} {
		if _, err := Parse(role, nil, env, saved); err == nil {
			t.Fatal("accepted separate role", role)
		}
	}
	unsaved := func(string) bool { return false }
	for _, role := range []string{"station", "--legacy-single-process"} {
		for _, flag := range []string{"--demo", "--require-backend"} {
			if _, err := Parse(role, []string{flag}, env, unsaved); err == nil {
				t.Fatal(role, flag)
			}
		}
	}
}

func TestWindowsSetupRespectsSavedPortAndDefersLAN(t *testing.T) {
	for _, addr := range []string{"0.0.0.0", "::", "192.0.2.1", "127.0.0.1", "::1"} {
		env := map[string]string{"BIND": addr, "PORT": "18898"}
		saved := func(key string) bool { _, ok := env[key]; return ok }
		args := []string{"--bind", "0.0.0.0", "--port", "8898"}
		for _, command := range []string{"station", "--legacy-single-process"} {
			delete(env, "AUTH_TOKEN")
			first, err := Parse(command, args, env, saved)
			want := "127.0.0.1"
			if addr == "::1" {
				want = addr
			}
			if err != nil || first.Bind != want || first.Port != 18898 || env["BIND"] != addr {
				t.Fatalf("local setup on %s: %+v, %v", addr, first, err)
			}
			if (addr != want && first.SetupBind != addr) || (addr == want && first.SetupBind != "") {
				t.Fatalf("incorrect HTTPS setup binding on %s: %+v", addr, first)
			}
			env["AUTH_TOKEN"] = "fixture-password"
			next, err := Parse(command, args, env, saved)
			if err != nil || next.Bind != addr || next.Port != 18898 || next.SetupBind != "" {
				t.Fatalf("configured launch on %s: %+v, %v", addr, next, err)
			}
		}
	}
}

func TestWindowsFirstRunWebBinding(t *testing.T) {
	env := map[string]string{"BIND": "127.0.0.1", "PORT": "8898"}
	options, err := Parse("station", []string{"--bind", "0.0.0.0", "--port", "0"}, env, func(string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	b, err := options.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	if b.Bind != "127.0.0.1" || b.For("web").SetupBind != "0.0.0.0" || b.For("backend").SetupBind != "" || b.For("agent").SetupBind != "" {
		t.Fatal("launcher did not preserve the requested Web binding for HTTPS after setup")
	}
}
