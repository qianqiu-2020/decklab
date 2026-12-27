//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
)

func TestAliasRevisionAndGuard(t *testing.T) {
	if aliasRevision(map[string]string{"Z": "ß", `板\A":"<`: ">&\u2028X"}) != "0f59e35e7d769574ff6eb96e8a681a3b31693ca7a608fcdbe6e2e99d90e963c3" {
		t.Fatal("revision incompatible with installed client")
	}
	f := apiStation(t, false)
	call := func(data object, want int) object { return f.call(t, "port-aliases", data, want) }
	for _, payload := range []object{nil, {"port": "demo", "alias": "x"}} {
		_, _, e := f.s.aliases(request{ctx: t.Context(), data: payload})
		var fail *stationtask.QueueFailure
		if !errors.As(e, &fail) || fail.Status != 403 {
			t.Fatal(e)
		}
	}
	call(object{"actor": nil, "port": "demo", "alias": "x"}, 403)
	before := call(nil, 200)
	if before["guarded"] != true {
		t.Fatal(before)
	}
	first := call(object{"port": "demo", "alias": "  Straße "}, 200)
	call(object{"port": "other", "alias": "strasse"}, 409)
	call(object{"port": "demo", "alias": "a", "revision": before["revision"], "connection_id": f.a.id}, 409)
	call(object{"port": "demo", "alias": "a", "revision": first["revision"], "connection_id": "old"}, 409)
	call(object{"port": "demo", "alias": "a", "revision": first["revision"]}, 400)
	call(object{"port": "demo", "alias": "ab\u0099d"}, 400)
	for _, keys := range [][]string{{"COM12"}, {"demo", "demo"}} {
		call(object{"action": "number", "revision": first["revision"], "ports": keys, "remove_ports": []string{}, "connection_ids": []string{f.a.id}}, 400)
	}
	if r := call(nil, 200); r["revision"] != first["revision"] || r["ports"].(object)["demo"] != "Straße" {
		t.Fatal(r)
	}
	second := call(object{"port": "past", "alias": "0", "connection_id": "", "revision": first["revision"]}, 200)
	number := object{"action": "number", "revision": second["revision"], "ports": []string{"demo"}, "connection_ids": []string{f.a.id}, "remove_ports": []string{}}
	call(number, 409)
	number["remove_ports"] = []string{"past"}
	call(number, 409)
	f.s.mu.Lock()
	f.s.boards["OLD"] = &board{record: stationtask.BoardRecord{Serial: "OLD", LastPath: "past"}}
	f.s.mu.Unlock()
	result := call(number, 200)
	if p := result["ports"].(object); len(p) != 1 || p["demo"] != "0" {
		t.Fatal(p)
	}
	f.s.degraded.Store(true)
	call(object{"port": "demo", "alias": "x"}, 503)
	if r := call(nil, 200); r["revision"] != result["revision"] {
		t.Fatal(r)
	}
	f.s.degraded.Store(false)
	call(object{"port": "demo", "alias": "", "revision": result["revision"], "connection_id": f.a.id}, 200)
	if r := call(nil, 200); r["revision"] != before["revision"] {
		t.Fatal(r)
	}
}

func TestAliasStaleConcurrentAndDamaged(t *testing.T) {
	f := apiStation(t, false)
	s := f.s
	var wg sync.WaitGroup
	for _, name := range []string{"First", "Second"} {
		wg.Go(func() {
			_, _, e := s.aliases(request{ctx: t.Context(), owner: true, data: object{"port": "demo", "connection_id": f.a.id, "revision": aliasRevision(nil), "alias": name}})
			var fail *stationtask.QueueFailure
			if e != nil && (!errors.As(e, &fail) || fail.Status != 409) {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	if s.portAliases()["demo"] == "" {
		t.Fatal("missing change")
	}
	old, _ := os.ReadFile(s.aliasPath())
	if err := stationowner.ReplacePrivate(s.aliasPath(), []byte("{}"), func() error { return stationtask.ErrRegistryLost }); !errors.Is(err, stationtask.ErrRegistryLost) {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(s.aliasPath()); err != nil || string(raw) != string(old) {
		t.Fatal("overwrote after late degradation")
	}
	if e := os.WriteFile(s.aliasPath(), []byte(`{"version":1,"ports":{"a":" "}}`), 0600); e != nil {
		t.Fatal(e)
	}
	f.call(t, "port-aliases", nil, 503)
	f.call(t, "port-aliases", object{"port": "demo", "alias": "reset"}, 503)
	other := filepath.Join(s.config.Base, "other")
	if e := os.Rename(s.aliasPath(), other); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(other, s.aliasPath()); e != nil {
		t.Fatal(e)
	}
	f.call(t, "port-aliases", nil, 503)
}

func TestAliasHistoryRequiresScope(t *testing.T) {
	f := apiStation(t, false)
	f.call(t, "port-aliases", object{"port": "demo", "alias": "Straße"}, 200)
	f.call(t, "port-history?port=demo&serial=wrong", nil, 400)
	f.call(t, "port-history?alias=unknown&limit=501", nil, 400)
	f.call(t, "port-history?alias=unknown", nil, 200)
	f.call(t, "port-history?serial="+f.a.serial()+"&limit=1", nil, 200)
	direct := f.call(t, "port-history?port=demo", nil, 200)["intervals"].([]any)
	byAlias := f.call(t, "port-history?alias=STRASSE", nil, 200)["intervals"].([]any)
	if len(direct) != len(byAlias) {
		t.Fatal(direct, byAlias)
	}
	r := request{actor: "web", ctx: t.Context(), q: map[string][]string{"serial": {f.a.serial()}}}
	denied := func() {
		_, e := f.s.portHistory(r)
		var fail *stationtask.QueueFailure
		if !errors.As(e, &fail) || fail.Status != 403 {
			t.Fatal(e)
		}
	}
	denied()
	r.scoped = true
	denied()
	r.connection = "wrong"
	denied()
	r.connection = f.a.id
	if _, err := f.s.portHistory(r); err != nil {
		t.Fatal(err)
	}
	r.connection = ""
	r.actor = "agent"
	if _, err := f.s.portHistory(r); err != nil {
		t.Fatal(err)
	}
	r.q = map[string][]string{"port": {"demo"}}
	denied()
}

func TestAliasHistoryByteLimitDoesNotBlockIdentification(t *testing.T) {
	for _, tc := range []struct{ alias, want string }{
		{"一二三四五六七八九十AB", "一二三四五六七八九十AB"},
		{"一二三四五六七八九十甲", ""},
	} {
		t.Run(tc.alias, func(t *testing.T) {
			f := pendingStation(t)
			f.call(t, "port-aliases", object{"port": "demo", "alias": tc.alias}, 200)
			id := text(f.call(t, "task-start", f.identifyParams(), 202)["task"].(object), "id")
			f.sendProbe(t, id, "BOARD-1")
			if row := f.waitJob(t, id); row["state"] != "completed" {
				t.Fatal("alias blocked binding", row["state"], row["error"])
			}
			if dev := f.call(t, "devices", nil, 200)["devices"].([]any)[0].(object); dev["serial"] != "BOARD-1" || dev["port_alias"] != tc.alias {
				t.Fatalf("wrong device or display alias %v / %v", dev["serial"], dev["port_alias"])
			}
			history := f.call(t, "port-history?port=demo", nil, 200)["intervals"].([]any)
			if len(history) != 1 || history[0].(object)["alias"] != tc.want {
				t.Fatalf("historical alias %v", history)
			}
		})
	}
}
