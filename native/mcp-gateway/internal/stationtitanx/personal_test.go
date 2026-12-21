//go:build decklab_registry_slice

package stationtitanx

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
)

func TestPersonalSetupAndRotation(t *testing.T) {
	s, f, initial := personalSetup(t)
	t.Setenv("DECKLAB_TITANX_API_URL", str(initial["api_url"]))
	ctx := t.Context()
	preview, err := s.Request(ctx, object{"action": "titanx-status"})
	if err != nil {
		t.Fatal(err)
	}
	initial["api_url"] = str(initial["api_url"]) + "/open/mcp/"
	status, e := s.Request(ctx, object{"action": "titanx-initialize", "configuration": initial})
	if e != nil {
		t.Fatal(e)
	}
	node := str(status["node_id"])
	if len(machineIdentity()) == 0 && preview["personal_node_id"] != nil ||
		len(machineIdentity()) != 0 && preview["personal_node_id"] != node {
		t.Fatal("wrong node preview")
	}
	if !strings.HasPrefix(node, "pc-") || status["registered"] != nil {
		t.Fatal("invented registration")
	}
	if info, err := os.Stat(s.PersonalPath()); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("private configuration")
	}
	verify := func(row object) {
		raw, _ := json.Marshal(row)
		for _, secret := range []string{"example-mcp", "example-agent", "next-agent", "next-mcp", "mcp_token", "agent_key"} {
			if strings.Contains(string(raw), secret) {
				t.Fatal("credentials in response")
			}
		}
	}
	verify(status)
	f.reports = []object{{"deviceCode": node + ":1", "boardSn": "OTHER", "state": "idle", "online": true}}
	read := func() object {
		data, e := s.Request(ctx, object{"action": "titanx-status"})
		if e != nil {
			t.Fatal(e)
		}
		verify(data)
		return data
	}
	if read()["platform_error"] == nil {
		t.Fatal("accepted foreign board")
	}
	f.reports[0]["boardSn"], f.reports[0]["state"] = nil, "unbound"
	if r := read(); r["platform_error"] != nil || r["platform_state"] != "unconfirmed" {
		t.Fatal("unbound slot")
	}
	f.reports[0]["boardSn"] = "ONE"
	if r := read(); r["platform_state"] != "unconfirmed" {
		t.Fatal("unbound slot with retained serial")
	}
	delete(f.reports[0], "state")
	delete(f.reports[0], "online")
	if r := read(); r["platform_state"] != "unconfirmed" {
		t.Fatal("missing remote state")
	}
	f.reports[0]["boardSn"], f.reports[0]["state"], f.reports[0]["online"] = "ONE", "offline", false
	if r := read(); r["platform_state"] != "offline" || obj(r["board_states"])["ONE"] != "offline" {
		t.Fatal("explicit offline response", r)
	}
	f.reports[0]["online"] = true
	f.reports[0]["boardSn"], f.reports[0]["state"] = "ONE", "idle"
	if r := read(); r["platform_state"] != "online" || obj(r["board_states"])["ONE"] != "idle" || num(r["next_slot"]) != 2 {
		t.Fatal(r)
	}
	grants, e := stationaccess.Open(ctx, filepath.Join(s.Base, "agent-grants.sqlite3"))
	if e != nil {
		t.Fatal(e)
	}
	defer grants.Close()
	var stationToken string
	prepare := func(secret string) {
		cfg, e := s.Read()
		if e != nil || cfg["node_id"] != node {
			t.Fatal(e)
		}
		path := filepath.Join(s.GUI, "edge.yaml")
		if ok, e := s.Prepare(ctx, cfg, "http://127.0.0.1:12345", grants, path); e != nil || !ok {
			t.Fatal(e)
		}
		state, err := load(s.personalState())
		if err != nil {
			t.Fatal(err)
		}
		token := str(state["station_token"])
		if token == "" || stationToken != "" && token != stationToken || state["tokens"] != nil {
			t.Fatal("expected one stable worker grant")
		}
		stationToken = token
		grant, err := grants.Lookup(ctx, token, "", nil)
		if err != nil || grant.Scope != "all" || grant.Role != "maintainer" || grant.Serial != "" || grant.Issuer != "" {
			t.Fatal("expected one station-issued all-device maintainer grant", err)
		}
		site, err := s.Configured()
		if err != nil || site == nil {
			t.Fatal("personal site not available", err)
		}
		origin := site.Fingerprint()
		if s.PersonalWorker(ctx, grants, grant.Actor, "ONE", node+":1", origin) != (obj(state["slots"])["1"] == "ONE") ||
			s.PersonalWorker(ctx, grants, "shared-agent/0000000000000000", "ONE", node+":1", origin) ||
			s.PersonalWorker(ctx, grants, grant.Actor, "ONE", node+":2", origin) ||
			s.PersonalWorker(ctx, grants, grant.Actor, "ONE", node+":1", "other-site") {
			t.Fatal("visual handoff did not match active worker, site and slot")
		}
		b, _ := os.ReadFile(path)
		if strings.Count(string(b), token) != 1 || strings.Contains(string(b), "slot_tokens") {
			t.Fatal("expected exactly one grant in worker configuration")
		}
		if !strings.Contains(string(b), "backend: decklab-personal") || !strings.Contains(string(b), secret) || strings.Contains(string(b), "mcp") || strings.Contains(string(b), "remote_uart_com") {
			t.Fatal("credential boundary or lab coordinates")
		}
	}
	prepare("example-agent")
	update := func(c object) error {
		r, err := s.Request(ctx, object{"action": "titanx-maintain", "operation": "connection", "revision": status["revision"], "connection": c})
		if err == nil {
			status = r
			verify(r)
		}
		return err
	}
	for _, change := range []object{{"broker": "ssl://other.example.test:8883"}, {"api_url": "https://other.example.test"}, {"api_token": "legacy"}, {"mcp_token": "example-agent"}} {
		if update(change) == nil {
			t.Fatal("unsafe rotation")
		}
	}
	if update(object{"agent_key": "next-agent"}) != nil || update(object{"mcp_token": "next-mcp"}) != nil {
		t.Fatal("rotation")
	}
	prepare("next-agent")
	status, e = s.Request(ctx, object{"action": "titanx-add-board", "node_id": node, "revision": status["revision"], "serial": "TWO", "slot": number(2)})
	if e != nil || obj(status["slots"])["2"] != "TWO" {
		t.Fatal(e)
	}
	prepare("next-agent")
	for _, op := range []string{"pause", "resume"} {
		status, e = s.Request(ctx, object{"action": "titanx-maintain", "operation": op, "revision": status["revision"], "slot": "1", "serial": "ONE"})
		if e != nil || status["node_id"] != node {
			t.Fatal(op, e)
		}
		prepare("next-agent")
	}
	f.devices[0]["busy"] = true
	if update(object{"agent_key": "third-agent"}) == nil {
		t.Fatal("changed while busy")
	}
}

func TestPersonalReadbackSeparatesLocalAndRemoteState(t *testing.T) {
	s, f, cfg := personalSetup(t)
	cfg["slots"] = object{"1": "ONE", "2": "TWO"}
	f.devices[0]["usb_wiring"] = object{"adb": object{"current": true}}
	f.devices[0]["desktop_access"] = "allowed"
	f.devices[1]["desktop_access"] = "unrecognized"
	ctx := t.Context()
	if _, err := s.Request(ctx, object{"action": "titanx-initialize", "configuration": cfg}); err != nil {
		t.Fatal(err)
	}
	check := func(platform, one, two string) {
		t.Helper()
		r, err := s.Request(ctx, object{"action": "titanx-status"})
		local := obj(r["local_board_states"])
		if desktop := obj(r["desktop_access"]); len(desktop) != 1 || desktop["ONE"] != "allowed" {
			t.Fatal("desktop policy does not match active settings", desktop)
		}
		if err != nil || str(r["platform_state"]) != platform || str(local["ONE"]) != one || str(local["TWO"]) != two {
			t.Fatal(platform, local, err)
		}
		if (r["platform_error"] != nil) != (f.reject != 0) {
			t.Fatal("wrong platform error", r)
		}
	}
	check("unconfirmed", "adb_verified", "disconnected")
	f.devices[1]["alive"] = true
	f.devices[1]["usb_wiring"] = object{"adb": object{"current": false, "state": "last_verified"}}
	f.reports = []object{{"deviceCode": "pc-another:1", "boardSn": "ONE", "online": true, "state": "idle"}}
	check("unconfirmed", "adb_verified", "adb_unverified")
	f.reject = 401
	check("", "adb_verified", "adb_unverified")
	f.reject = 0
	saved, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	f.reports[0]["deviceCode"] = str(saved["node_id"]) + ":1"
	check("online", "adb_verified", "adb_unverified")
	for _, b := range f.devices {
		obj(b["usb_wiring"])["serial"] = object{"current": true}
		b["links"] = object{"serial": object{"state": "connected"}}
	}
	f.reports[0]["hasSerial"] = false
	f.reports[0]["channels"] = []any{"adb", "uart", "unexpected"}
	f.reports = append(f.reports, object{"deviceCode": str(saved["node_id"]) + ":2", "boardSn": "TWO", "online": true, "state": "idle", "hasSerial": true})
	check("online", "serial_adb", "serial_connected")
	r, err := s.Request(ctx, object{"action": "titanx-status"})
	channels := obj(r["reported_channels"])
	if err != nil || fmt.Sprint(channels["ONE"]) != "[adb]" || fmt.Sprint(channels["TWO"]) != "[uart]" {
		t.Fatal("reported channels were inferred from local cabling", channels, err)
	}
	saved["paused_slots"] = []any{"1", "2"}
	f.devices[0]["desktop_access"], f.devices[1]["desktop_access"] = "disabled", "unconfigured"
	if r, e := s.status(ctx, saved, true); e != nil || r["platform_state"] != "paused" || len(obj(r["local_board_states"])) != 0 ||
		obj(r["desktop_access"])["ONE"] != "disabled" || obj(r["desktop_access"])["TWO"] != "unconfigured" {
		t.Fatal("paused station", r, e)
	}
}

func TestPersonalInvalidConfigDoesNotPersist(t *testing.T) {
	for _, mutation := range []object{{"agent_key": ""}, {"mcp_token": ""}, {"agent_key": "example-mcp"}, {"agent_key": "bad\nkey"}, {"api_token": "legacy"}, {"lab_id": number(3)}, {"node_id": "collision"}, {"broker": "tcp://mqtt.example.test:1883"}, {"slots": object{"1": "OTHER"}}, {"api_url": "https://titanx.example.test/other/open/mcp"}, {}} {
		s, f, c := personalSetup(t)
		if len(mutation) == 0 {
			f.reject = 401
		}
		for k, v := range mutation {
			c[k] = v
		}
		if _, e := s.Request(t.Context(), object{"action": "titanx-initialize", "configuration": c}); e == nil {
			t.Fatal("invalid config accepted")
		}
		if _, e := os.Stat(s.PersonalPath()); !os.IsNotExist(e) {
			t.Fatal("wrote rejected config")
		}
	}
}

func TestPersonalIdentity(t *testing.T) {
	id := personalID([]byte("fixture-machine"), "site")
	if !nodeID.MatchString(id) || len(id) != 39 || id != personalID([]byte("fixture-machine"), "site") ||
		id == personalID([]byte("fixture-machine"), "other") || id == personalID([]byte("other"), "site") ||
		personalID(nil, "site") == personalID(nil, "site") || strings.Contains(id, "fixture-machine") {
		t.Fatal("invalid host binding")
	}
	_, _, cfg := personalSetup(t)
	cfg["node_id"] = id
	cfg["broker"] = "TCP://mqtt.example.test:1883"
	if _, err := connection(cfg); err == nil {
		t.Fatal("unencrypted MQTT without explicit consent")
	}
}

func TestPersonalGrantLifetime(t *testing.T) {
	s, _, cfg := personalSetup(t)
	ctx := t.Context()
	grants, e := stationaccess.Open(ctx, filepath.Join(s.Base, "agent-grants.sqlite3"))
	if e != nil {
		t.Fatal(e)
	}
	defer grants.Close()
	node := "pc-fixture"
	first, e := s.personalGrant(ctx, grants, node, obj(cfg["slots"]), nil)
	if e != nil {
		t.Fatal(e)
	}
	state, e := load(s.personalState())
	if e != nil {
		t.Fatal(e)
	}
	grant, e := grants.Lookup(ctx, first, "", nil)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = grants.Revoke(ctx, grant.ID, false, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = s.personalGrant(ctx, grants, node, object{"1": "ONE", "2": "TWO"}, state); e == nil {
		t.Fatal("replaced a revoked grant")
	}
	rows, e := grants.List(ctx, nil)
	if e != nil || len(rows) != 1 {
		t.Fatal("unexpected new grant", e)
	}
	if token, err := s.personalGrant(ctx, grants, node, object{}, state); err != nil || token != "" {
		t.Fatal("could not pause revoked worker", err)
	}
	state, e = load(s.personalState())
	if e != nil {
		t.Fatal(e)
	}
	token, e := s.personalGrant(ctx, grants, node, object{"2": "TWO"}, state)
	if e != nil || token == "" || token == first {
		t.Fatal("resume", e)
	}
	state, e = load(s.personalState())
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.personalGrant(ctx, grants, "pc-other", object{"1": "ONE"}, state); e == nil {
		t.Fatal("carried an active grant to another site")
	}
	if _, e = s.personalGrant(ctx, grants, node, object{}, state); e != nil {
		t.Fatal(e)
	}
	if _, e = grants.Lookup(ctx, token, "", nil); e == nil {
		t.Fatal("worker grant still active after last slot paused")
	}
	state, e = load(s.personalState())
	if e != nil {
		t.Fatal(e)
	}
	if next, e := s.personalGrant(ctx, grants, "pc-other", object{"1": "ONE"}, state); e != nil || next == token || next == "" {
		t.Fatal("old empty state blocked a new site", e)
	}
}

func TestPersonalWorkerCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "edge")
	for _, suffix := range []string{"decklab", "decklab-personal"} {
		if err := os.WriteFile(path, []byte(strings.Repeat("x", (64<<10)-7)+suffix), 0600); err != nil {
			t.Fatal(err)
		}
		if SupportsPersonal(path) != (suffix == "decklab-personal") {
			t.Fatal(suffix)
		}
	}
}

func TestPersonalRestartWaitsOnlyForParticipatingBoards(t *testing.T) {
	s, f, cfg := personalSetup(t)
	f.devices[1]["busy"] = true
	if err := s.Idle(t.Context(), cfg); err != nil {
		t.Fatal("unrelated busy board blocked the worker", err)
	}
	for _, field := range []string{"busy", "session_active", "input_owner", "operation"} {
		f.devices[0][field] = true
		if err := s.Idle(t.Context(), cfg); err == nil {
			t.Fatal("selected busy board ignored", field)
		}
		delete(f.devices[0], field)
		if err := s.Idle(t.Context(), cfg); err != nil {
			t.Fatal("released board still blocked", field, err)
		}
	}
	// A slot paused since the last worker start must still block a restart
	// if the old worker had a lease on it.
	cfg["node_id"] = "pc-fixture"
	if err := save(s.personalState(), object{"slots": object{"2": "TWO"}, "node_id": cfg["node_id"], "station_token": "old-grant"}, configLimit); err != nil {
		t.Fatal(err)
	}
	if err := s.Idle(t.Context(), cfg); err == nil {
		t.Fatal("ignored old worker assignment")
	}
}
