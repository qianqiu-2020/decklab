//go:build decklab_registry_slice

package stationtitanx

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationconfig"
)

type platformFixture struct {
	node             object
	boards           []any
	reports, devices []object
	created          []object
	reject           int
}

func (f *platformFixture) Rows(ctx context.Context, path string, body object) ([]object, error) {
	switch path {
	case "/deviceNamespace/list":
		return []object{{"id": number(3), "name": "lab", "unrelated": "omitted"}}, nil
	case "/deviceNode/list", "/deviceNode/listVO":
		if f.node == nil {
			return nil, nil
		}
		n := stationconfig.Clone(f.node)
		n["deviceBoards"] = f.boards
		return []object{n}, nil
	case "/deviceBoard/unregistered":
		return f.reports, nil
	default:
		return nil, errors.New("unexpected read")
	}
}
func (f *platformFixture) Register(ctx context.Context, path string, body object) error {
	f.created = append(f.created, stationconfig.Clone(body))
	if f.reject != 0 {
		return &stationcases.HTTPError{Status: f.reject, Cause: &stationcases.Error{Status: 502, Message: "fixture"}}
	}
	return errors.New("reply lost")
}
func setup(t *testing.T) (Station, *platformFixture, object) {
	t.Helper()
	root := t.TempDir()
	f := &platformFixture{}
	for _, sn := range []string{"ONE", "TWO"} {
		f.devices = append(f.devices, object{"key": "demo", "serial": sn, "alive": sn == "ONE", "connection_id": "current", "info": object{"identity_status": "confirmed", "soc_id": "k3 demo"}})
	}
	s := Station{Workbench: stationcases.Workbench{GUI: root, Base: root}, client: f, Devices: func(context.Context) ([]object, error) { return f.devices, nil }, State: func(context.Context) string { return "active" }}
	cfg := object{"node_id": "station", "lab_id": number(3), "broker": "ssl://broker.example.test:8883", "api_url": "https://example.test", "api_token": "synthetic-value", "username": "user", "password": "sample-secret", "project": "K3", "slots": object{"1": "ONE"}}
	return s, f, cfg
}
func initialized(t *testing.T) (Station, *platformFixture, object) {
	t.Helper()
	s, f, cfg := setup(t)
	ctx := t.Context()
	initial := object{"action": "titanx-initialize", "configuration": cfg}
	status, e := s.Request(ctx, initial)
	if e != nil || status["revision"] != revision(cfg) {
		t.Fatal("setup failed", e)
	}
	if _, e = s.Request(ctx, initial); e == nil {
		t.Fatal("overwrote original config")
	}
	if e = save(s.state(), object{"slots": cfg["slots"], "tokens": object{}}, configLimit); e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(status)
	for _, secret := range []string{str(cfg["password"]), str(cfg["api_token"])} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("credential in status")
		}
	}
	f.node = object{"id": number(9), "originNodeId": "station", "namespaceId": number(3), "state": "online"}
	f.reports = []object{{"nodeId": "station", "deviceId": "station:1", "remoteComserver": number(100), "remoteCom": number(1), "decklabSerial": "ONE", "decklabSlot": number(1)}}
	return s, f, cfg
}
func TestTitanXEnrollmentLostReply(t *testing.T) {
	s, f, cfg := initialized(t)
	ctx := t.Context()
	node := f.node
	f.node = nil
	if _, e := s.Enroll(ctx, cfg); e == nil || len(f.created) != 1 {
		t.Fatal("expected unknown node outcome")
	}
	retry := object{"action": "titanx-maintain", "operation": "retry", "revision": revision(cfg)}
	if _, e := s.Request(ctx, retry); e != nil {
		t.Fatal(e)
	}
	cfg, _, _ = s.Read()
	if done, e := s.Enroll(ctx, cfg); done || e != nil || len(f.created) != 1 {
		t.Fatal("duplicated node submission", e)
	}
	f.node = node
	if _, e := s.Enroll(ctx, cfg); e == nil || len(f.created) != 2 {
		t.Fatal("expected one board registration", e)
	}
	if done, e := s.Enroll(ctx, cfg); done || e != nil || len(f.created) != 2 {
		t.Fatal("duplicated board registration", e)
	}
	if j := s.pendingStatus(cfg, obj(cfg["slots"])); j["state"] != "awaiting-readback" || j["slot"] != "1" {
		t.Fatal("pending board lost")
	}
	board := f.created[1]
	if board["noDispatch"] != true || board["autoRecoverDisabled"] != true || board["project"] != "K3" {
		t.Fatal("unsafe registration")
	}
	board["state"] = "idle"
	f.boards = []any{board}
	if done, e := s.Enroll(ctx, cfg); !done || e != nil || len(f.created) != 2 {
		t.Fatal("archive did not reconcile", e)
	}
	if _, e := os.Stat(s.journal()); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("journal retained")
	}
}
func TestTitanXDeniedAndUSB(t *testing.T) {
	s, f, cfg := initialized(t)
	ctx := t.Context()
	report := f.reports[0]
	delete(report, "decklabSerial")
	report["serial"] = "usb:2-1"
	port := "2-2"
	s.Binding = func(context.Context, object) (object, error) {
		return object{"serial": "ONE", "connection_id": "current", "usb_port": port}, nil
	}
	if _, e := s.Enroll(ctx, cfg); e == nil || len(f.created) != 0 {
		t.Fatal("wrong USB accepted")
	}
	port = "2-1"
	f.reject = 403
	if _, e := s.Enroll(ctx, cfg); e == nil || len(f.created) != 1 {
		t.Fatal("expected rejection")
	}
	if j := s.pendingStatus(cfg, obj(cfg["slots"])); j["state"] != "permission-denied" {
		t.Fatal("rejection lost")
	}
	retry := object{"action": "titanx-maintain", "operation": "retry", "revision": revision(cfg)}
	report["remoteCom"] = number(2)
	if _, e := s.Request(ctx, retry); e == nil {
		t.Fatal("retried different COM")
	}
	report["remoteCom"] = number(1)
	if _, e := s.Request(ctx, retry); e != nil {
		t.Fatal(e)
	}
	if j, e := s.pending(); j != nil || e != nil {
		t.Fatal("original denial not archived")
	}
	if _, e := os.Stat(filepath.Join(s.Base, "titanx-enroll-last-rejected.json")); e != nil {
		t.Fatal(e)
	}
}
func TestTitanXAddPauseResumeAndConnection(t *testing.T) {
	s, f, cfg := initialized(t)
	ctx := t.Context()
	f.reports = append(f.reports, object{"nodeId": "other", "remoteComserver": number(100), "remoteCom": number(2)})
	status, e := s.Request(ctx, object{"action": "titanx-status"})
	if e != nil || num(status["next_slot"]) != 3 || status["lab_name"] != "lab" || len(status["available_boards"].([]object)) != 1 {
		t.Fatal("missing station status", e)
	}
	add := object{"action": "titanx-add-board", "revision": revision(cfg), "node_id": "station", "lab_id": number(3), "serial": "TWO", "slot": number(3), "com": number(3), "project": "K1"}
	f.devices[1]["busy"] = true
	if _, e = s.Request(ctx, add); e == nil {
		t.Fatal("added busy board")
	}
	f.devices[1]["busy"] = false
	status, e = s.Request(ctx, add)
	if e != nil || obj(status["slots"])["3"] != "TWO" {
		t.Fatal("add failed", e)
	}
	if _, e = s.Request(ctx, add); e == nil {
		t.Fatal("stale revision accepted")
	}
	for _, op := range []string{"pause", "resume"} {
		status, e = s.Request(ctx, object{"action": "titanx-maintain", "operation": op, "revision": status["revision"], "slot": number(1), "serial": "ONE"})
		if e != nil || (len(pausedSlots(status)) == 1) != (op == "pause") {
			t.Fatal(op, e)
		}
	}
	op := object{"action": "titanx-maintain", "operation": "connection", "revision": status["revision"], "connection": object{"broker": "tcp://other.example.test:1883"}}
	if _, e = s.Request(ctx, op); e == nil {
		t.Fatal("redirected broker credential")
	}
	op["connection"] = object{"project": "sample", "accept_dispatch": false}
	status, e = s.Request(ctx, op)
	if e != nil || obj(status["connection"])["project"] != "sample" {
		t.Fatal(e)
	}
	saved, _, e := s.Read()
	if e != nil || obj(saved["projects"])["3"] != "K1" || saved["password"] != cfg["password"] {
		t.Fatal("lost board or credentials")
	}
}
func TestTitanXPrepareGrants(t *testing.T) {
	s, _, cfg := initialized(t)
	ctx := t.Context()
	grants, e := stationaccess.Open(ctx, filepath.Join(s.Base, "agent-grants.sqlite3"))
	if e != nil {
		t.Fatal(e)
	}
	defer grants.Close()
	path := filepath.Join(s.GUI, "edge.yaml")
	run := func() (bool, error) { return s.Prepare(ctx, cfg, "http://127.0.0.1:12345", grants, path) }
	if enabled, e := run(); e != nil || !enabled {
		t.Fatal("prepare", e)
	}
	state, _ := load(s.state())
	token := str(obj(state["tokens"])["ONE"])
	g, e := grants.Lookup(ctx, token, "", nil)
	if e != nil || g.Scope != "device" || g.Serial != "ONE" {
		t.Fatal("wrong grant")
	}
	raw, e := os.ReadFile(path)
	if e != nil || !strings.Contains(string(raw), "    1: \"ONE\"") || !strings.Contains(string(raw), token) || strings.Contains(string(raw), str(cfg["api_token"])) {
		t.Fatal("bad edge config")
	}
	if _, e = run(); e != nil {
		t.Fatal(e)
	}
	if _, e = grants.Revoke(ctx, g.ID, false, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = run(); e == nil {
		t.Fatal("silently renewed revoked grant")
	}
	_, e = s.Request(ctx, object{"action": "titanx-maintain", "operation": "pause", "revision": revision(cfg), "slot": number(1), "serial": "ONE"})
	if e != nil {
		t.Fatal(e)
	}
	cfg, _, _ = s.Read()
	if enabled, e := run(); e != nil || enabled {
		t.Fatal("paused station remained enabled", e)
	}
	if raw, e = os.ReadFile(path); e != nil || len(raw) != 0 {
		t.Fatal("retained worker credentials")
	}
}

func TestTitanXUniqueConfirmedDiscoveryAndRevoke(t *testing.T) {
	s, f, cfg := setup(t)
	ctx := t.Context()
	delete(cfg, "slots")
	if e := save(s.ConfigPath(), cfg, configLimit); e != nil {
		t.Fatal(e)
	}
	grants, e := stationaccess.Open(ctx, filepath.Join(s.Base, "agent-grants.sqlite3"))
	if e != nil {
		t.Fatal(e)
	}
	defer grants.Close()
	path := filepath.Join(s.GUI, "edge.yaml")
	prepare := func() (bool, error) { return s.Prepare(ctx, cfg, "http://[::1]:8888", grants, path) }
	f.devices[0]["alive"] = false
	if _, e = prepare(); !errors.Is(e, ErrPending) {
		t.Fatal("offline board selected", e)
	}
	f.devices[0]["alive"] = true
	f.devices[1]["alive"] = true
	if _, e = prepare(); e == nil {
		t.Fatal("multiple online boards selected")
	}
	f.devices[1]["alive"] = false
	if ok, e := prepare(); e != nil || !ok {
		t.Fatal("confirmed unique board unavailable", e)
	}
	state, e := load(s.state())
	if e != nil {
		t.Fatal(e)
	}
	token := str(obj(state["tokens"])["ONE"])
	if _, e = grants.Lookup(ctx, token, "", nil); e != nil {
		t.Fatal("grant absent")
	}
	if _, e = s.Request(ctx, object{"action": "titanx-maintain", "revision": revision(cfg), "operation": "pause", "slot": number(1), "serial": "ONE"}); e != nil {
		t.Fatal(e)
	}
	cfg, _, e = s.Read()
	if e != nil || obj(cfg["slots"])["1"] != "ONE" {
		t.Fatal("forgot first automatic assignment")
	}
	if ok, e := prepare(); e != nil || ok {
		t.Fatal("paused board still active", e)
	}
	if _, e = grants.Lookup(ctx, token, "", nil); !errors.Is(e, stationaccess.ErrDenied) {
		t.Fatal("removed grant still active")
	}
}
func TestTitanXImmutableConfiguration(t *testing.T) {
	for _, mode := range []string{"duplicate", "port", "credential", "collision", "active", "project", "dispatch", "lab", "identity"} {
		t.Run(mode, func(t *testing.T) {
			s, f, cfg := setup(t)
			switch mode {
			case "duplicate":
				obj(cfg["slots"])["2"] = "ONE"
			case "port":
				cfg["first_com"] = number(65536)
			case "credential":
				cfg["broker"] = "ssl://user@broker.example.test:8883"
			case "collision":
				f.node = object{"id": number(4), "originNodeId": "other"}
				f.boards = []any{object{"remoteComserver": number(100), "remoteCom": number(1)}}
			case "active":
				f.node = object{"id": number(4), "originNodeId": "station", "state": "ONLINE"}
			case "project":
				cfg["projects"] = object{"2": "K3"}
			case "dispatch":
				cfg["accept_dispatch"] = "yes"
			case "lab":
				cfg["lab_id"] = number(4)
			case "identity":
				f.devices[1]["serial"] = "ONE"
			}
			if _, e := s.Request(t.Context(), object{"action": "titanx-initialize", "configuration": cfg}); e == nil {
				t.Fatal("unsafe station setup accepted")
			}
			if _, e := os.Stat(s.ConfigPath()); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("configuration persisted")
			}
		})
	}
}
