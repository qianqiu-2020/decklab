//go:build decklab_registry_slice

package stationtitanx

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationcases"
)

type platformFixture struct {
	reports, devices []object
	reject           int
}

func (f *platformFixture) PersonalDevices(context.Context) ([]object, error) {
	if f.reject != 0 {
		return nil, bad("MCP unavailable")
	}
	return f.reports, nil
}

func personalSetup(t *testing.T) (Station, *platformFixture, object) {
	t.Helper()
	root := t.TempDir()
	f := &platformFixture{}
	for _, sn := range []string{"ONE", "TWO"} {
		f.devices = append(f.devices, object{"key": "demo", "serial": sn, "alive": sn == "ONE", "connection_id": "current", "info": object{"identity_status": "confirmed", "soc_id": "k3 demo"}})
	}
	s := Station{Workbench: stationcases.Workbench{GUI: root, Base: root}, client: f,
		Devices: func(context.Context) ([]object, error) { return f.devices, nil },
		State:   func(context.Context) string { return "active" }}
	return s, f, object{"mode": "personal", "api_url": "https://titanx.example.test", "broker": "ssl://mqtt.example.test:8883",
		"mcp_token": "example-mcp", "agent_key": "example-agent", "slots": object{"1": "ONE"}}
}

func TestPersonalIgnoresLegacyStationAndDisconnects(t *testing.T) {
	s, f, profile := personalSetup(t)
	ctx := t.Context()
	// Preserve legacy settings, grants and an undecided registration exactly
	// as found. None may become active, even when the owner disconnects.
	old := map[string]string{
		"titanx.json":                `{"node_id":"old","lab_id":1,"slots":{"1":"TWO"}}`,
		"titanx-boards.json":         `{"boards":{"2":{"serial":"ONE"}}}`,
		"titanx-worker.json":         `{"slots":{"1":"TWO"},"tokens":{"TWO":"legacy-token"}}`,
		"titanx-enroll-pending.json": `{"record":{"node_id":"old"}}`,
	}
	for name, data := range old {
		writeFixture(t, filepath.Join(s.GUI, name), []byte(data))
	}
	unchanged := func() {
		t.Helper()
		for name, data := range old {
			raw, err := os.ReadFile(filepath.Join(s.GUI, name))
			if err != nil || string(raw) != data {
				t.Fatalf("changed legacy %s: %v", name, err)
			}
		}
	}
	check := func(configured bool) {
		t.Helper()
		r, err := s.Request(ctx, object{"action": "titanx-status"})
		if err != nil || r["configured"] != configured || configured && r["personal"] != true {
			t.Fatal("unexpected station", err)
		}
		for _, key := range []string{"lab_id", "first_com", "has_lab", "personal_setup", "enrollment", "replace_revision"} {
			if _, ok := r[key]; ok {
				t.Fatal("unexpected station field", key)
			}
		}
		if !configured && (r["node_id"] != nil || r["revision"] != nil || r["slots"] != nil) {
			t.Fatal("inherited old station")
		}
		unchanged()
	}
	check(false)
	if _, err := s.Request(ctx, object{"action": "titanx-labs", "use_saved": true}); err == nil {
		t.Fatal("legacy lab query accepted")
	}
	profile["api_url"] = "https://titanx.example.test/open/mcp"
	req := object{"action": "titanx-initialize", "configuration": profile, "revision": "old"}
	if _, err := s.Request(ctx, req); err == nil {
		t.Fatal("stale profile switch accepted")
	}
	delete(req, "revision")
	f.devices[0]["input_owner"] = object{"id": "held"}
	if _, err := s.Request(ctx, req); err == nil {
		t.Fatal("started with a busy board")
	}
	delete(f.devices[0], "input_owner")
	f.devices[1]["busy"] = true
	created, err := s.Request(ctx, req)
	if err != nil || created["personal"] != true || obj(created["connection"])["api_url"] != "https://titanx.example.test" {
		t.Fatal("initialization", err)
	}
	if _, err := s.Request(ctx, req); err == nil {
		t.Fatal("overwrote a personal station on retry")
	}
	check(true)
	store, err := stationaccess.Open(ctx, filepath.Join(s.Base, "agent-grants.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.GUI, "edge.yaml")
	if yes, err := s.Prepare(ctx, cfg, "http://127.0.0.1:12345", store, path); !yes || err != nil {
		t.Fatal("prepare", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), "legacy-token") || !strings.Contains(string(raw), "    1: \"ONE\"") {
		t.Fatal("incorrect worker settings", err)
	}
	saved, err := load(s.personalState())
	if err != nil || str(saved["station_token"]) == "" {
		t.Fatal("worker grant", err)
	}
	key := str(saved["station_token"])
	clear := object{"action": "titanx-maintain", "operation": "disconnect", "revision": created["revision"]}
	s.RevokePersonal = func(ctx context.Context, node string) error { return s.RevokeWorker(ctx, store, node) }
	f.devices[0]["operation"] = "held"
	if _, err = s.Request(ctx, clear); err == nil {
		t.Fatal("cleared busy station")
	}
	delete(f.devices[0], "operation")
	if _, err := store.Lookup(ctx, key, "", nil); err != nil {
		t.Fatal("premature revoke")
	}
	result, err := s.Request(ctx, clear)
	if err != nil || result["configured"] != false {
		t.Fatal("disconnect", err)
	}
	if _, err := store.Lookup(ctx, key, "", nil); !errors.Is(err, stationaccess.ErrDenied) {
		t.Fatal("worker grant not revoked", err)
	}
	if _, err := os.Stat(s.PersonalPath()); !os.IsNotExist(err) {
		t.Fatal("left credentials behind")
	}
	if _, err := s.Prepare(ctx, cfg, "http://[::1]:12345", store, path); !errors.Is(err, changed) {
		t.Fatal("stale preparation", err)
	}
	if _, err = s.Request(ctx, clear); !errors.Is(err, changed) {
		t.Fatal("stale disconnect", err)
	}
	check(false)
}

func TestPersonalSlotChangeRequiresOriginalRevision(t *testing.T) {
	s, f, cfg := personalSetup(t)
	ctx := t.Context()
	created, err := s.Request(ctx, object{"action": "titanx-initialize", "configuration": cfg})
	if err != nil {
		t.Fatal(err)
	}
	add := object{"action": "titanx-add-board", "revision": created["revision"], "serial": "TWO", "node_id": created["node_id"], "slot": number(2)}
	for _, delta := range []object{{"slot": number(3)}, {"node_id": "other"}, {"serial": "ONE"}, {"project": "K3"}, {"lab_id": number(2)}, {"com": number(2)}, {"slot": nil}} {
		bad := maps.Clone(add)
		maps.Copy(bad, delta)
		if _, err := s.Request(ctx, bad); err == nil {
			t.Fatal("accepted conflicting change", delta)
		}
	}
	f.devices[1]["busy"] = true
	if _, err := s.Request(ctx, add); err == nil {
		t.Fatal("added busy board")
	}
	delete(f.devices[1], "busy")
	// A lost response may lead to the same request racing the original.
	// Only one change can consume the original revision.
	begin := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-begin
			_, err := s.Request(ctx, add)
			results <- err
		}()
	}
	close(begin)
	success, conflicts := 0, 0
	for range 2 {
		switch err := <-results; {
		case err == nil:
			success++
		case errors.Is(err, changed):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatal("unexpected competing write results", success, conflicts)
	}
	saved, err := s.Read()
	if err != nil || obj(saved["slots"])["2"] != "TWO" || saved["lab_id"] != nil || saved["first_com"] != nil {
		t.Fatal("readback", err)
	}
}

func TestPersonalRequiresExplicitSlots(t *testing.T) {
	for _, mode := range []string{"missing", "duplicate", "bad-key", "unconfirmed", "ambiguous", "invalid-credentials", "wrong-mode", "legacy", "no-mode"} {
		t.Run(mode, func(t *testing.T) {
			s, f, cfg := personalSetup(t)
			switch mode {
			case "missing":
				delete(cfg, "slots")
			case "duplicate":
				obj(cfg["slots"])["2"] = "ONE"
			case "bad-key":
				cfg["slots"] = object{"01": "ONE"}
			case "unconfirmed":
				f.devices[0]["management_mode"] = "port"
			case "ambiguous":
				f.devices[1]["serial"] = "ONE"
			case "invalid-credentials":
				cfg["broker"] = "ssl://user@broker.example.test:8883"
			case "wrong-mode":
				cfg["mode"] = "lab"
			case "legacy":
				cfg = object{"node_id": "old", "lab_id": number(1), "slots": object{"1": "ONE"}}
			case "no-mode":
				delete(cfg, "mode")
			}
			if _, err := s.Request(t.Context(), object{"action": "titanx-initialize", "configuration": cfg}); err == nil {
				t.Fatal("unsafe station setup accepted")
			}
			if _, err := os.Stat(s.PersonalPath()); !os.IsNotExist(err) {
				t.Fatal("configuration persisted")
			}
		})
	}
}
