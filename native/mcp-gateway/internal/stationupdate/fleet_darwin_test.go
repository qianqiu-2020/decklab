//go:build arm64 && decklab_registry_slice

package stationupdate

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"decklab/mcp-gateway/internal/stationfleet"
)

func TestMacFleetLifecycle(t *testing.T) {
	h := newMacHarness(t)
	team := func(version, raw string) string {
		return macTeamFixture(t, version, func(dir string) {
			record := installationRecord(dir)
			record["offline_updates"] = true
			data, _ := json.Marshal(record)
			macFile(t, dir, "installation.json", data, 0600)
			macFile(t, dir, "release-edition.txt", []byte("internal\n"), 0600)
			if raw != "" {
				macFile(t, dir, "fleet-center.json", []byte(raw), 0600)
			}
		})
	}
	check := func(version, expected string) string {
		t.Helper()
		row := h.expect(version, true)
		n, err := stationfleet.Open(t.Context(), h.base, h.root, version, "", func(context.Context, string, string, object, object) (object, int, error) {
			t.Error("fresh station contacted collector")
			return nil, 500, os.ErrInvalid
		})
		if err != nil {
			t.Fatal(err)
		}
		defer n.Close()
		data, err := n.Snapshot(t.Context())
		if err != nil || data["center_url"] != expected || data["enrolled"] != false || data["error"] != "" {
			t.Fatal("packaged center", data, err)
		}
		return get(row, "manifest_sha256")
	}
	first := team("1.0.0", `{"url":"https://one.example.test/"}`)
	second := team("1.0.1", `{"url":"https://two.example.test"}`)
	h.commandOK(true, first, "install")
	old := check("1.0.0", "https://one.example.test")
	t.Setenv("DECKLAB_FLEET_CENTER_URL", "https://override.example.test")
	for _, bad := range []string{`{"url":"https://bad.example.test/path"}`, `{"url":"https://bad.example.test","ca_pem":"bad"}`, `{"url":"https://bad.example.test","extra":1}`} {
		if _, err := h.call(h.root, "", h.writeZip(team("1.0.1", bad))...); err == nil || h.stops != 0 {
			t.Fatal("accepted broken defaults or interrupted service", err)
		}
	}
	if err := os.Unsetenv("DECKLAB_FLEET_CENTER_URL"); err != nil {
		t.Fatal(err)
	}
	h.commandOK(true, h.root, h.writeZip(second)...)
	check("1.0.1", "https://two.example.test")
	h.commandOK(true, h.root, "rollback", "--to", old)
	check("1.0.0", "https://one.example.test")
	h.commandOK(true, h.root, h.writeZip(team("1.0.2", ""))...)
	check("1.0.2", "")
}

func TestMacLegacyTeamDefaults(t *testing.T) {
	h := newMacHarness(t)
	h.commandOK(true, macTeamFixture(t, "1.0.0", nil), "install")
	old := get(h.expect("1.0.0", true), "manifest_sha256")
	next := macTeamFixture(t, "1.0.1", func(root string) {
		record := installationRecord(root)
		record["offline_updates"] = true
		data, _ := json.Marshal(record)
		macFile(t, root, "installation.json", data, 0600)
		macFile(t, root, "release-edition.txt", []byte("internal\n"), 0600)
	})
	h.commandOK(true, h.root, h.writeZip(next)...)
	h.expect("1.0.1", true)
	h.commandOK(true, h.root, "rollback", "--to", old)
	h.expect("1.0.0", true)
}
