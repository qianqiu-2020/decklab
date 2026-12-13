//go:build decklab_registry_slice

package stationsettings_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationsettings"
)

type doc = map[string]any
type policy = stationsettings.Policy

func api(t *testing.T, s *stationsettings.Service, p policy, body doc, want int) doc {
	t.Helper()
	status, result, after := s.Request(t.Context(), stationconfig.Clone(body), p)
	if status != want {
		t.Fatalf("settings status %d want %d; error %v", status, want, result["error"])
	}
	if after != nil {
		after()
	}
	return result
}
func patch(env, documents doc) doc {
	p := doc{"version": 1}
	if env != nil {
		p["environment"] = env
	}
	if documents != nil {
		p["documents"] = documents
	}
	return p
}
func edit(rev any, change doc) doc {
	return doc{"action": "save", "revision": rev, "configuration": change}
}

func TestSettingsRedactionAndConcurrency(t *testing.T) {
	d := t.TempDir()
	s := stationcore.NewSettings(d, "web")
	token := strings.Repeat("x", 36)
	initial := patch(doc{"AUTH_TOKEN": "fixture-passphrase", "SSH_PASSWORD": "fixture-other"},
		doc{"agent_tokens": doc{"robot": token}, "profiles": doc{"profiles": doc{"desk": doc{"ssh_password": "fixture-secret"}}}})
	current := s.Revision()
	request := edit(current, initial)
	request["action"] = "preview"
	before := api(t, s, policy{}, request, 200)
	if before["revision"] != current || before["preview"] != true {
		t.Fatal("preview committed configuration")
	}
	if _, e := os.Stat(stationconfig.Path(d)); !os.IsNotExist(e) {
		t.Fatal("preview wrote file")
	}
	request["action"] = "save"
	saved := api(t, s, policy{}, request, 200)
	after := api(t, s, policy{}, nil, 200)
	if after["active_revision"] != current || saved["revision"] != after["revision"] {
		t.Fatal("wrong active revision")
	}
	raw, _ := json.Marshal(after)
	if bytes.Contains(raw, []byte("fixture-")) || bytes.Contains(raw, []byte(token)) {
		t.Fatal("unredacted settings")
	}
	if info, e := os.Stat(stationconfig.Path(d)); e != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("settings not private")
	}
	config := stationconfig.ObjectAt(after, "configuration")
	stationconfig.ObjectAt(config, "environment")["BAUD"] = "9600"
	updated := api(t, s, policy{}, edit(saved["revision"], config), 200)
	data := api(t, s, policy{}, doc{"action": "export", "include_secrets": true}, 200)
	if stationconfig.ObjectAt(data, "configuration", "documents", "profiles", "profiles", "desk")["ssh_password"] != "fixture-secret" || stationconfig.ObjectAt(data, "configuration", "documents", "agent_tokens")["robot"] != token {
		t.Fatal("credentials not retained")
	}
	api(t, s, policy{}, request, 409)
	api(t, s, policy{}, doc{"action": "export", "include_secrets": "true"}, 400)
	results := make(chan int, 2)
	for _, port := range []string{"9801", "9802"} {
		other := stationcore.NewSettings(d, "web")
		go func() {
			status, _, _ := other.Request(t.Context(), edit(updated["revision"], patch(doc{"PORT": port}, nil)), policy{})
			results <- status
		}()
	}
	a, b := <-results, <-results
	if a+b != 609 {
		t.Fatalf("expected one writer, got %d and %d", a, b)
	}
}

func TestSettingsInvalidPatchesNeverPersist(t *testing.T) {
	d := t.TempDir()
	s := stationcore.NewSettings(d, "web")
	for _, env := range []doc{
		{"UNKNOWN": "x"}, {"PORT": "0"}, {"HTTPS_PORT": "65536"}, {"BAUD": "49"}, {"BASE": "relative"},
		{"PROFILES": filepath.Join(d, "missing.json")}, {"MCP_ENABLED": "no"}, {"STOP_BITS": "3"},
		{"PROBE": "custom", "PROBE_COMMAND": "echo x", "AUTO_CONFIGURE_SSH": "1"}, {"SSH_USER": "-bad"},
		{"TRANSFER_MAX_FILES": "0"}, {"LOG_RETENTION_DAYS": "36501"}, {"FLASH_USB2_PORTS": "1.2,bad"},
		{"HTTPS_CERT_MODE": "provided"}, {"PUBLIC_ORIGIN": "http://example.test"}, {"TEAM_CATALOGUE_URL": "https://example.test"},
		{"BIND": "0.0.0.0", "HTTPS_LISTEN_ADDRESSES": "192.0.2.1,192.0.2.1"},
	} {
		api(t, s, policy{Private: true}, edit(s.Revision(), patch(env, nil)), 400)
	}
	for _, docs := range []doc{
		{"hardware": doc{"boards": doc{"bad": doc{"unknown": doc{}}}}},
		{"hardware": doc{"home_assistant": doc{"https://example.test": doc{"slots": doc{"bad": doc{}}}}}},
		{"flash": doc{"boards": doc{"bad": doc{}}}}, {"profiles": doc{"default": "missing"}},
		{"profiles": doc{"profiles": doc{"new": doc{"ssh_password": doc{"$redacted": true}}}}},
		{"desktop": doc{"unexpected": true}}, {"agent_tokens": doc{"web": "bad"}},
	} {
		api(t, s, policy{}, edit(s.Revision(), patch(nil, docs)), 400)
	}
	api(t, s, policy{}, edit(s.Revision(), patch(doc{"PROBE": "manual", "AUTO_CONFIGURE_SSH": "0"}, doc{"profiles": doc{"profiles": doc{"other": doc{"auto_configure_ssh": true}}}})), 400)
	api(t, s, policy{}, edit(s.Revision(), patch(doc{"PUBLIC_ORIGIN": "https://example.test"}, nil)), 403)
	api(t, s, policy{RequireLogin: true}, edit(s.Revision(), patch(doc{"AUTH_TOKEN": ""}, nil)), 400)
	if _, e := os.Stat(stationconfig.Path(d)); !os.IsNotExist(e) {
		t.Fatal("invalid configuration was written")
	}
}

func TestSettingsExternalDocumentsAndLiveChanges(t *testing.T) {
	d := t.TempDir()
	path := filepath.Join(d, "profiles.json")
	if e := os.WriteFile(path, []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("DECKLAB_PROFILES", path)
	s := stationcore.NewSettings(d, "web")
	change := patch(doc{"TEAM_CATALOGUE_URL": "https://example.test", "TEAM_CATALOGUE_TOKEN": "fixture-token", "FLASH_K3_USB_SPEED": "usb2"}, nil)
	saved := api(t, s, policy{}, edit(s.Revision(), change), 200)
	snapshot := api(t, s, policy{}, nil, 200)
	if snapshot["active_revision"] != saved["revision"] || snapshot["revision"] != saved["revision"] {
		t.Fatal("live changes need no restart")
	}
	api(t, s, policy{}, edit(saved["revision"], patch(doc{"TEAM_CATALOGUE_URL": "https://new.example.test", "TEAM_CATALOGUE_TOKEN": doc{"$redacted": true}}, nil)), 400)
	record, e := stationconfig.Saved(stationconfig.Path(d))
	if e != nil || len(stationconfig.ObjectAt(record, "documents")) != 0 {
		t.Fatal("imported an external file")
	}
	if e = os.WriteFile(path, []byte(`{"profiles":{"new":{}}}`), 0600); e != nil {
		t.Fatal(e)
	}
	api(t, s, policy{}, edit(saved["revision"], patch(doc{"PORT": "9123"}, nil)), 409)
}

func TestSettingsScopeAndStartup(t *testing.T) {
	d := t.TempDir()
	s := stationcore.NewSettings(d, "web")
	state := api(t, s, policy{}, nil, 200)
	env := stationconfig.ObjectAt(state, "configuration", "environment")
	if env["AUTH_TOKEN"] == nil || env["BAUD"] == nil || state["node_role"] != nil || state["remote_backend"] != nil {
		t.Fatal("not a single local configuration")
	}
	api(t, s, policy{}, edit(s.Revision(), patch(doc{"BAUD": "9600", "SSH_USER": "guest"}, doc{"profiles": doc{"default": "custom", "profiles": doc{"custom": doc{"serial": doc{"baud": 57600}}}}})), 200)
	opts := stationcore.Options{Base: d}
	if e := opts.LoadSettings(); e != nil || opts.Profiles == nil || opts.Settings.Environment()["CONSOLE_USER"] != "guest" {
		t.Fatal("collector startup ignored settings")
	}
}

func TestUnknownSettingsAreRejected(t *testing.T) {
	d := t.TempDir()
	path := stationconfig.Path(d)
	incoming := patch(doc{"UNKNOWN_FIELD": "unused"}, doc{})
	svc := stationcore.NewSettings(d, "web")
	for _, action := range []string{"preview", "save"} {
		body := edit(svc.Revision(), incoming)
		body["action"] = action
		api(t, svc, policy{}, body, 400)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("invalid settings were saved")
	}
	if err := os.WriteFile(path, stationconfig.Canonical(incoming), 0600); err != nil {
		t.Fatal(err)
	}
	if stationcore.NewSettings(d, "web").Err() == nil {
		t.Fatal("startup accepted unknown settings")
	}
}
