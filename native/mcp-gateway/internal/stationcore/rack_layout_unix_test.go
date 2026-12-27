//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"os"
	"reflect"
	"testing"
)

func TestRackLayoutPersistenceAndConflict(t *testing.T) {
	f := apiStation(t, false)
	list := func() object { return f.call(t, "control-slots", object{"action": "list"}, 200) }
	start := list()
	if start["rack_layout"] != nil || text(start, "rack_revision") == "" {
		t.Fatal("expected a new rack")
	}
	layout := object{"bays": []any{"empty", "K1 MUSE Pi Pro", "Pico", "CoM260"}, "acrylic": []any{false, false, true, false}, "slot0": 3}
	body := object{"action": "save-rack-layout", "rack_layout": layout, "rack_revision": start["rack_revision"]}
	for _, r := range []request{{data: body, actor: "web", client: "browser"}, {data: body, owner: true, actor: "agent", client: "browser"}} {
		if _, err := f.s.slots(r); err == nil {
			t.Fatal("unprivileged save")
		}
	}
	write := func(code int) object { return f.call(t, "control-slots", body, code) }
	saved := write(200)
	if !reflect.DeepEqual(saved, write(200)) {
		t.Fatal("identical replay changed the result")
	}
	next := list()
	if saved["rack_revision"] == start["rack_revision"] || saved["rack_revision"] != next["rack_revision"] ||
		!reflect.DeepEqual(next["rack_layout"], saved["rack_layout"]) || start["revision"] != next["revision"] ||
		!reflect.DeepEqual(start["serial_bindings"], next["serial_bindings"]) || !reflect.DeepEqual(start["bindings"], next["bindings"]) {
		t.Fatal("drawing did not round-trip independently of wiring")
	}
	reopened := &Station{config: f.s.config}
	disk, err := reopened.rackLayout()
	if err != nil || !validRack(disk) || !reflect.DeepEqual(disk["bays"], layout["bays"]) || !reflect.DeepEqual(disk["acrylic"], layout["acrylic"]) {
		t.Fatal("layout not available after restart", err)
	}
	layout["slot0"] = 2
	write(409)
	body["rack_revision"] = saved["rack_revision"]
	for _, bad := range []any{-1, 5, 1, 1.5, "2", nil} {
		layout["slot0"] = bad
		write(400)
	}
	layout["slot0"] = 0
	layout["serial"] = "BOARD-1"
	write(400)
	delete(layout, "serial")
	for _, field := range []string{"bays", "acrylic"} {
		before := layout[field]
		for _, bad := range []any{nil, []any{}, []any{false, "unknown", nil, false}} {
			layout[field] = bad
			write(400)
		}
		layout[field] = before
	}
	if list()["rack_revision"] != saved["rack_revision"] {
		t.Fatal("invalid edit changed the saved layout")
	}
	final := write(200)
	if list()["rack_revision"] != final["rack_revision"] || final["rack_revision"] == saved["rack_revision"] {
		t.Fatal("revision did not advance")
	}
	if err := os.WriteFile(f.s.rackPath(), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	unavailable := list()
	if unavailable["rack_unavailable"] != true || unavailable["rack_revision"] != nil || unavailable["revision"] != start["revision"] {
		t.Fatal("unreadable layout must not block slot listing or be treated as empty")
	}
	body["rack_revision"] = final["rack_revision"]
	write(503)
}
