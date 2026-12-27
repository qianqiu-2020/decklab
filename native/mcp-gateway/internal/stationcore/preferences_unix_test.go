//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationtask"
	"encoding/json"
	"net/url"
	"testing"
	"time"
)

func TestPreferenceCompatibility(t *testing.T) {
	cmd, _ := json.Marshal(object{"mode": "custom", "command": "%: \",\u2028\\u2028<>"})
	p := preferences{config: stationtask.PreferenceConfig{Version: 1, Boards: map[string]stationtask.PreferenceBoard{"A": {Label: "B"}}, Ports: map[string]stationtask.PreferencePort{"D:&": {Probe: cmd}}}, connections: map[string]stationtask.PreferenceConnection{"D:&": {ConnectionID: "c"}}, conflicts: []string{}}
	if p.revision() != "9c86777aa1e48e6ec5ef5eda0ed3d7ceb4acb18cb66418c96f1ca21ac1429b04" {
		t.Fatal(p.revision())
	}
}
func TestPreferenceEditGuard(t *testing.T) {
	f := apiStation(t, false)
	call := func(data object, want int) object { return f.call(t, "device-preferences", data, want) }
	first := call(nil, 200)
	id := f.a.serial()
	orig := f.a.key()
	patch := object{"version": 1, "boards": object{id: object{"label": "New-name"}}, "ports": object{"demo": object{"label": "Path", "probe": object{"mode": "manual"}}}}
	edit := object{"action": "preview", "revision": first["revision"], "configuration": patch}
	preview := call(edit, 200)
	if len(preview["changes"].([]any)) != 2 || preview["revision"] != first["revision"] || orig != f.a.key() {
		t.Fatal(preview)
	}
	edit["action"] = "save"
	f.a.write.Lock()
	call(edit, 423)
	f.a.write.Unlock()
	if call(nil, 200)["revision"] != first["revision"] {
		t.Fatal("mutation before commit")
	}
	result := call(edit, 200)
	if result["revision"] == first["revision"] || f.a.key() != "New-name" || f.a.attachmentName() != "Path" || !f.a.probeEdited.Load() {
		t.Fatal(result, f.a.key())
	}
	if call(nil, 200)["revision"] != result["revision"] {
		t.Fatal("stale view")
	}
	call(edit, 409)
	edit["revision"] = result["revision"]
	if r := call(edit, 200); len(r["changes"].([]any)) > 0 {
		t.Fatal(r)
	}
	current := f.call(t, "probe-settings?serial="+id, nil, 200)
	if current["mode"] != "manual" || current["default_command"] == nil || current["connection_id"] != f.a.id {
		t.Fatal("incorrect settings")
	}
	f.call(t, "probe-settings", object{"serial": id, "mode": "custom", "command": "new"}, 409)
	f.call(t, "probe-settings", object{"serial": id, "connection_id": f.a.id, "mode": "custom", "command": " "}, 400)
	override := f.call(t, "probe-settings", object{"serial": id, "connection_id": f.a.id, "mode": "custom", "command": "echo OK"}, 200)
	if override["command"] != "echo OK" || f.a.attachmentName() != "Path" {
		t.Fatal("probe changed port name")
	}
	call(edit, 409)
	// Reopen the same fixture with no in-memory preferences. The saved
	// labels and probe survive, but a stale editor must reload its revision.
	edit["revision"] = call(nil, 200)["revision"]
	f.server.Close()
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f = openAPIStation(t, Options{Base: f.s.config.Base, Directory: f.s.config.Directory}, f.v)
	reopened := f.call(t, "probe-settings?serial="+id, nil, 200)
	if f.a.key() != "New-name" || f.a.attachmentName() != "Path" || reopened["mode"] != "custom" ||
		reopened["command"] != "echo OK" || reopened["connection_id"] != f.a.id || f.a.id == override["connection_id"] {
		t.Fatal("preferences did not follow the new connection")
	}
	call(edit, 409)
	patch["ports"] = object{"demo": object{"label": nil, "probe": nil}}
	edit["revision"] = call(nil, 200)["revision"]
	restored := call(edit, 200)
	if restored["revision"] != call(nil, 200)["revision"] || f.a.attachmentName() != "" || f.a.profile.Load().probe != "linux" {
		t.Fatal(restored)
	}
}
func TestPreferenceInvalid(t *testing.T) {
	f := apiStation(t, false)
	first := f.call(t, "device-preferences", nil, 200)
	for _, patch := range []object{
		{"version": 2}, {"version": "1"}, {"version": 1, "other": []any{}}, {"version": 1, "boards": object{"missing": object{}}},
		{"version": 1, "ports": object{"demo": object{"label": "pending-test"}}},
		{"version": 1, "ports": object{"demo": object{"probe": object{"extra": true}}}},
		{"version": 1, "ports": object{"demo": object{"probe": object{"mode": "linux", "command": "test"}}}},
		{"version": 1, "ports": object{"demo": object{"probe": object{"mode": "custom", "command": nil}}}},
		{"version": 1, "ports": object{"demo": object{"probe": object{"mode": "custom", "command": "\x00"}}}},
	} {
		f.call(t, "device-preferences", object{"action": "save", "revision": first["revision"], "configuration": patch}, 400)
	}
	if first["revision"] != f.call(t, "device-preferences", nil, 200)["revision"] {
		t.Fatal("invalid patch saved")
	}
}

func TestPreferenceRename(t *testing.T) {
	for _, pending := range []bool{false, true} {
		var f *apiFixture
		if pending {
			f = pendingStation(t)
		} else {
			f = apiStation(t, false)
		}
		before, key := f.a.serial(), f.a.key()
		payload := object{"label": "PathName", "key": key, "connection_id": f.a.id, "serial": before}
		if pending {
			delete(payload, "serial")
			f.call(t, "label", payload, 409)
			payload["serial"] = before
		}
		r := request{data: payload, actor: "web:guest", ctx: t.Context()}
		if _, e := f.s.rename(r); e == nil {
			t.Fatal("accepted unauthorized change")
		}
		payload["label"] = "pending-invalid"
		f.call(t, "label", payload, 409)
		payload["label"] = "Next"
		reply := f.call(t, "label", payload, 200)
		if reply["key"] != key {
			t.Fatalf("rename response omitted original key: %v", reply)
		}
		if pending {
			if f.a.key() != key || reply["attachment_label"] != "Next" {
				t.Fatal(reply)
			}
		} else if f.a.key() != "Next" || reply["device_key"] != "Next" || reply["attachment_label"] != "" || reply["serial"] != before {
			t.Fatal(reply)
		}
	}
}

func TestProbeSettingsDuringScan(t *testing.T) {
	f := apiStation(t, false)
	data := object{"serial": f.a.serial(), "connection_id": f.a.id, "mode": "manual"}
	f.call(t, "probe-settings", data, 200)
	f.s.scan.Lock()
	defer f.s.scan.Unlock()
	data["mode"] = "linux"
	f.call(t, "probe-settings", data, 423)
	got := f.call(t, "probe-settings?connection_id="+f.a.id, nil, 200)
	if got["mode"] != "manual" || got["connection_id"] != f.a.id {
		t.Fatal("read must return the last committed settings for the same connection")
	}
}

func TestProbeSettingsReadDeadline(t *testing.T) {
	f := apiStation(t, false)
	ctx, cancel := context.WithTimeout(t.Context(), -time.Second)
	defer cancel()
	data, err := f.s.preferences(request{ctx: ctx, actor: "web", path: "probe-settings", q: url.Values{"connection_id": {f.a.id}}})
	failure, ok := err.(*stationtask.QueueFailure)
	if data != nil || !ok || failure.Status != 503 || failure.Detail != "工位读取探测设置超时，请稍后重新读取。" {
		t.Fatalf("expected read timeout, got %v", err)
	}
}

func TestProbeSettingsAfterShortScan(t *testing.T) {
	f := apiStation(t, false)
	// A regular poll may be updating other ports when the user clicks Save.
	// Select the connection only after the scan has released its snapshot.
	save := func(id, mode string, want int) {
		t.Helper()
		f.s.scan.Lock()
		time.AfterFunc(25*time.Millisecond, f.s.scan.Unlock)
		f.call(t, "probe-settings", object{"serial": f.a.serial(), "connection_id": id, "mode": mode}, want)
	}
	save(f.a.id, "manual", 200)
	save("old-"+f.a.id, "linux", 404)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	change := object{"serial": f.a.serial(), "connection_id": f.a.id, "mode": "linux"}
	if _, err := f.s.preferences(request{ctx: ctx, actor: "web", path: "probe-settings", data: change}); err == nil {
		t.Fatal("accepted a cancelled settings change")
	}
	got := f.call(t, "probe-settings?connection_id="+f.a.id, nil, 200)
	if got["mode"] != "manual" || got["connection_id"] != f.a.id {
		t.Fatal("a stale or cancelled change overwrote the current settings")
	}
}
