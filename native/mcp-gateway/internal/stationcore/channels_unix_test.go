//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
)

// Use the documented, hardware-free adapter and the real collector/SQLite
// path. A synthetic USB enumeration prevents accidental host USB access.
func TestExtensionChannels(t *testing.T) {
	dir := stationTestBase(t)
	bin := filepath.Join(dir, "channel-probe")
	cmd := exec.Command("go", "build", "-o", bin, "../../examples/channel-probe")
	if msg, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("probe: %v %s", e, msg)
	}
	if e := os.Chmod(bin, 0755); e != nil {
		t.Fatal(e)
	}
	makeSpec := func(id, protocol, resource, binding string) object {
		argv := []string{bin, "-resource", resource, "-protocol", protocol}
		if binding == "auto" {
			argv = append(argv, "-serial", "BOARD-1")
		}
		if resource == "probe-1" {
			argv = append(argv, "-usb-path", "2-3.1")
		}
		return object{"id": id, "label": "JTAG " + id, "type": "debug", "protocol": protocol, "resource": resource,
			"mode": "exclusive", "board_policy": "independent", "conflicts": []string{"control"}, "display": "device", "binding": binding,
			"allow_agent": true, "actions": []object{{"id": "status", "label": "Status"}}, "argv": argv}
	}
	const a, b = "probe-rsp", "probe-dap"
	manual := makeSpec(a, "rsp", "probe-1", "manual")
	alias := makeSpec(b, "cmsis-dap", "probe-1", "manual")
	auto := makeSpec("automatic", "rsp", "probe-2", "auto")
	auto["mode"] = "shared"
	auto["conflicts"] = []string{"serial"}
	hidden := makeSpec("hidden", "rsp", "probe-3", "manual")
	hidden["serial"], hidden["display"], hidden["allow_agent"], hidden["board_policy"] = "BOARD-1", "station", false, "respect"
	hidden["conflicts"] = []string{"serial"}
	solo := makeSpec("bench", "rsp", "probe-4", "standalone")
	solo["display"], solo["conflicts"] = "station", []string{}
	manifest := filepath.Join(dir, "channels.json")
	buf, e := json.Marshal(object{"version": 1, "channels": []object{manual, alias, auto, hidden, solo}})
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(manifest, buf, 0600); e != nil {
		t.Fatal(e)
	}
	fixture := func(t *testing.T) (*apiFixture, *atomic.Value) {
		t.Helper()
		opts, v := prepareAPIStation(t, false, 0)
		virtualPort(t, opts.Directory, "COM17")
		opts.ChannelPlugins = manifest
		f := openAPIStation(t, opts, v)
		if f.s.links == nil || f.s.links.disabled {
			t.Fatal("manifest rejected")
		}
		var usb atomic.Value
		usb.Store("100:1")
		f.s.links.usb = func(_ context.Context, path string) string {
			if path != "2-3.1" {
				return ""
			}
			return usb.Load().(string)
		}
		return f, &usb
	}
	t.Run("ordinary board shared wiring across protocols and receipt replay", func(t *testing.T) {
		f, _ := fixture(t)
		sn, conn := f.a.serial(), f.a.id
		initial := f.extension(t, a)
		if initial["state"] != "unbound" || initial["serial"] != nil || initial["allow_agent"] != true {
			t.Fatal(initial)
		}
		bind := object{"action": "bind", "channel": a, "serial": sn, "connection_id": conn, "revision": initial["revision"], "request_id": randomID()}
		f.call(t, "channels", bind, 200)
		bind["request_id"] = randomID()
		f.call(t, "channels", bind, 409)
		picked, other := f.extension(t, a), f.extension(t, b)
		for _, row := range []object{picked, other} {
			if row["management_mode"] != "board" || row["serial"] != sn || row["connection_id"] != conn || row["usb_path"] != "2-3.1" || row["state"] != "available" {
				t.Fatal(row)
			}
		}
		open := extensionOpen(picked)
		out := f.call(t, "channels", open, 200)
		sid := text(out, "session_id")
		if sid == "" || out["state"] != "completed" {
			t.Fatal(out)
		}
		if again := f.call(t, "channels", open, 200); again["session_id"] != sid {
			t.Fatal(again)
		}
		f.call(t, "channels", extensionOpen(other), 423)
		if row := f.extension(t, b); row["state"] != "busy" || len(row["sessions"].([]any)) != 1 {
			t.Fatal(row)
		}
		bind["revision"] = picked["revision"]
		bind["request_id"] = randomID()
		f.call(t, "channels", bind, 423)
		f.call(t, "switch-mode", modeChange(f.a, "port"), 423)
		d := f.deviceExtensions(t, conn)
		// The first inventory starts discovery in the background. It should
		// eventually include the auto probe without an explicit /channels query.
		for deadline := time.Now().Add(3 * time.Second); len(d["extension_channels"].([]any)) == 2 && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
			d = f.deviceExtensions(t, conn)
		}
		if slices.Contains(d["extension_blocks"].([]any), "serial") || !slices.Contains(d["extension_blocks"].([]any), "control") {
			t.Fatal(d["extension_blocks"])
		}
		channels := d["extension_channels"].([]any)
		blob, _ := json.Marshal(channels)
		if len(channels) != 3 || bytes.Contains(blob, []byte(sid)) || bytes.Contains(blob, []byte(bin)) || bytes.Contains(blob, []byte("hidden")) {
			t.Fatalf("passive links: %s", blob)
		}
		if child(d, "usb_wiring", "channel:"+a)["path"] != "2-3.1" {
			t.Fatal(d["usb_wiring"])
		}
		call := object{"action": "call", "operation": "status", "params": object{}, "session_id": sid, "request_id": randomID()}
		f.call(t, "channels", object{"action": "call", "session_id": sid, "request_id": randomID(), "operation": "shell"}, 400)
		raw, _ := json.Marshal(call)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				req, _ := http.NewRequest("POST", f.server.URL+"/api/channels", bytes.NewReader(raw))
				req.Header.Set("X-DeckLab-Owner", "1")
				response, err := f.client.Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				defer response.Body.Close()
				var out object
				if json.NewDecoder(response.Body).Decode(&out) != nil || response.StatusCode != 200 || out["state"] != "running" && child(out, "result")["calls"] != float64(1) {
					t.Error(response.StatusCode, out)
				}
			})
		}
		wg.Wait()
		status := object{"action": "status", "request_id": call["request_id"]}
		got := f.call(t, "channels", status, 200)
		if child(got, "result")["calls"] != float64(1) || child(got, "result")["protocol"] != "rsp" || got["state"] != "completed" {
			t.Fatal(got)
		}
		call["operation"] = "other"
		f.call(t, "channels", call, 409)
		call["operation"], call["request_id"] = "status", randomID()
		if res := f.call(t, "channels", call, 200); child(res, "result")["calls"] != float64(2) {
			t.Fatal(res)
		}
		f.call(t, "channels", object{"action": "renew", "request_id": randomID(), "session_id": sid, "ttl": 50}, 200)
		f.closeExtension(t, sid)
		f.call(t, "channels", status, 200)
		call["request_id"] = randomID()
		f.call(t, "channels", call, 404)
		dap := f.call(t, "channels", extensionOpen(other), 200)
		call["session_id"], call["request_id"] = dap["session_id"], randomID()
		if out := f.call(t, "channels", call, 200); child(out, "result")["protocol"] != "cmsis-dap" {
			t.Fatal(out)
		}
		f.closeExtension(t, text(dap, "session_id"))
	})
	t.Run("managed interface topology and USB generation", func(t *testing.T) {
		f, usb := fixture(t)
		port := f.changeMode(t, f.s.ports["COM17"], "port")
		first := f.extension(t, a)
		f.call(t, "channels", object{"action": "bind", "channel": a, "connection_id": port.id, "revision": first["revision"], "request_id": randomID()}, 200)
		picked := f.extension(t, b)
		if picked["connection_id"] != port.id || picked["serial"] != nil || picked["management_mode"] != "port" || picked["device"] != port.key() {
			t.Fatal(picked)
		}
		d := f.deviceExtensions(t, port.id)
		if rows, ok := d["extension_channels"].([]any); !ok || len(rows) != 2 {
			t.Fatal(d["extension_channels"])
		}
		topology := func(instance string) []object {
			node := object{"path": "2-3.1", "instance": instance, "bindings": []object{}}
			tree := object{"available": true, "buses": []object{{"children": []object{{"path": "2-3", "children": []object{node}}}}}}
			f.s.addTopologyLinks(t.Context(), tree)
			return node["bindings"].([]object)
		}
		if got := topology("100:2"); len(got) != 0 {
			t.Fatal(got)
		}
		if got := topology("100:1"); len(got) != 2 || got[0]["connection_id"] != port.id || got[0]["serial"] != "" || got[0]["key"] != port.key() {
			t.Fatal(got)
		}
		opened := f.call(t, "channels", extensionOpen(picked), 200)
		f.call(t, "switch-mode", modeChange(port, "board"), 423)
		usb.Store("100:2")
		f.call(t, "channels", object{"action": "call", "session_id": opened["session_id"], "operation": "status", "request_id": randomID()}, 409)
		f.call(t, "channels", extensionOpen(picked), 409)
		fresh := f.extension(t, b)
		if fresh["generation"] == picked["generation"] || fresh["state"] != "available" {
			t.Fatal(fresh)
		}
		old, _ := f.s.links.channel(b)
		f.changeMode(t, port, "board")
		f.call(t, "channels", extensionOpen(fresh), 409)
		f.call(t, "channels", object{"action": "bind", "channel": b, "revision": fresh["revision"], "serial": f.a.serial(), "request_id": randomID()}, 200)
		if got := f.s.links.reference(old, f.s.links.last(old)); got != "" {
			t.Fatal("old port inherited new board", got)
		}
		if f.s.links.observe(t.Context(), old).err == nil {
			t.Fatal("accepted observation from an obsolete port binding")
		}
		if current := f.extension(t, b); current["serial"] != f.a.serial() || current["management_mode"] != "board" {
			t.Fatal(current)
		}
	})
	t.Run("auto and standalone shared TTL and hidden conflicts", func(t *testing.T) {
		f, _ := fixture(t)
		detected := f.extension(t, "automatic")
		if detected["state"] != "available" || detected["serial"] != f.a.serial() {
			t.Fatal(detected)
		}
		open := func(row object) string { return text(f.call(t, "channels", extensionOpen(row), 200), "session_id") }
		s1, s2 := open(detected), open(detected)
		if s1 == s2 {
			t.Fatal("shared session collision")
		}
		f.closeExtension(t, s2)
		other := open(f.extension(t, "bench"))
		f.closeExtension(t, other)
		sid := open(f.extension(t, "hidden"))
		d := f.deviceExtensions(t, f.a.id)
		if !slices.Contains(d["extension_blocks"].([]any), "board") || !slices.Contains(d["extension_blocks"].([]any), "serial") {
			t.Fatal(d["extension_blocks"])
		}
		f.closeExtension(t, sid)
		f.s.links.mu.Lock()
		active := f.s.links.sessions[s1]
		f.s.links.mu.Unlock()
		past := time.Now().Add(-time.Second)
		active.deadline.Store(&past)
		select {
		case <-active.driver.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("expired probe did not stop")
		}
		if e := f.s.finishLink(active, false); e != nil {
			t.Fatal(e)
		}
		if leases, e := f.s.registry.LinkLeases(t.Context()); e != nil || len(leases) != 0 {
			t.Fatal(leases, e)
		}
	})
	t.Run("device status includes live input and redacted conflicts", func(t *testing.T) {
		f, _ := fixture(t)
		f.extension(t, "automatic")
		check := func(want string) {
			t.Helper()
			preview := f.deviceExtensions(t, f.a.id)["extension_channels"].([]any)[0].(object)
			list := f.extension(t, "automatic")
			if preview["state"] != want || list["state"] != want {
				t.Fatalf("device=%v list=%v want=%s", preview["state"], list["state"], want)
			}
		}
		q := object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": "preview"}
		claim := f.call(t, "input-claim", q, 200)
		check("busy")
		q["id"] = text(child(claim, "input_owner"), "id")
		f.call(t, "input-release", q, 200)
		check("available")
		sid := text(f.call(t, "channels", extensionOpen(f.extension(t, "hidden")), 200), "session_id")
		defer f.closeExtension(t, sid)
		r := request{ctx: t.Context(), actor: "viewer"}
		inventory := f.s.serialDirectory(r)
		if inventory["extension_channels_enabled"] != nil {
			t.Fatal("viewer saw plugin management")
		}
		for _, d := range inventory["devices"].([]object) {
			if d["extension_channels"] != nil {
				t.Fatal("viewer saw driver information")
			}
			if d["connection_id"] == f.a.id {
				paths, _ := d["extension_blocks"].([]string)
				if !slices.Contains(paths, "serial") {
					t.Fatal("anonymous blocked path missing")
				}
				return
			}
		}
		t.Fatal("missing connection")
	})
	t.Run("agent permissions and client isolation", func(t *testing.T) {
		f, _ := fixture(t)
		testChannelAgentAccess(t, f)
	})
	t.Run("recovery for removed driver", func(t *testing.T) {
		f, _ := fixture(t)
		l := stationtask.LinkLease{ID: randomID(), Channel: a, Actor: "web", Resource: "old-probe", Mode: "shared", BoardPolicy: "independent", Generation: "g1", Expires: epoch() + 30}
		if e := f.s.registry.AcquireLink(t.Context(), l); e != nil {
			t.Fatal(e)
		}
		second := l
		second.ID = randomID()
		if e := f.s.registry.AcquireLink(t.Context(), second); e != nil {
			t.Fatal(e)
		}
		restore := object{"action": "recover", "session_id": l.ID, "process_stopped_confirmed": true, "request_id": randomID()}
		f.call(t, "channels", restore, 423)
		if e := f.s.registry.FenceLink(t.Context(), l.ID); e != nil {
			t.Fatal(e)
		}
		if e := f.s.registry.FenceLink(t.Context(), second.ID); e != nil {
			t.Fatal(e)
		}
		list := f.call(t, "channels", object{"action": "list"}, 200)["channels"].([]any)
		if item := list[len(list)-1].(object); item["id"] == a || item["state"] != "recovery" || len(item["sessions"].([]any)) != 2 {
			t.Fatal(item)
		}
		restore["request_id"] = randomID()
		f.call(t, "channels", restore, 200)
		if held, e := f.s.registry.LinkLeases(t.Context()); e != nil || len(held) != 1 || held[0].ID != second.ID {
			t.Fatal(held, e)
		}
		restore["session_id"], restore["request_id"] = second.ID, randomID()
		f.call(t, "channels", restore, 200)
	})
}

func (f *apiFixture) extension(t *testing.T, id string) object {
	t.Helper()
	rows := f.call(t, "channels", object{"action": "list", "channel": id}, 200)["channels"].([]any)
	if len(rows) != 1 {
		t.Fatalf("%s: %v", id, rows)
	}
	return rows[0].(object)
}
func (f *apiFixture) closeExtension(t *testing.T, id string) {
	t.Helper()
	f.call(t, "channels", object{"action": "close", "session_id": id, "request_id": randomID()}, 200)
}
func (f *apiFixture) deviceExtensions(t *testing.T, conn string) object {
	t.Helper()
	out := f.call(t, "devices", nil, 200)
	if out["extension_channels_enabled"] != true {
		t.Fatal("device capability missing")
	}
	for _, v := range out["devices"].([]any) {
		if d := v.(object); d["connection_id"] == conn {
			return d
		}
	}
	t.Fatal("device missing")
	return nil
}
func extensionOpen(current object) object {
	m := object{"action": "open", "request_id": randomID(), "channel": current["id"], "revision": current["revision"], "generation": current["generation"]}
	for _, k := range []string{"serial", "connection_id"} {
		if v, ok := current[k]; ok {
			m[k] = v
		}
	}
	return m
}
func testChannelAgentAccess(t *testing.T, f *apiFixture) {
	const actor = "shared-agent/0123456789abcdef"
	principal, _ := json.Marshal(object{"actor": actor, "serial": f.a.serial()})
	invoke := func(client string, m object, want int) object {
		t.Helper()
		m = maps.Clone(m)
		m["serial"] = f.a.serial()
		buf, _ := json.Marshal(m)
		req, e := http.NewRequest("POST", f.server.URL+"/api/channels", bytes.NewReader(buf))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("X-DeckLab-Client-Id", client)
		req.Header.Set("X-DeckLab-Actor", actor)
		req.Header.Set("X-DeckLab-Channel-Agent", "1")
		req.Header.Set("X-DeckLab-Grant-Generation", "0")
		req.Header.Set("X-DeckLab-Owner", "0")
		req.Header.Set("X-DeckLab-Device-Maintainer", "1")
		req.Header.Set("X-DeckLab-Recovery-Maintainer", string(principal))
		resp, e := f.client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		var out object
		if json.NewDecoder(resp.Body).Decode(&out) != nil || resp.StatusCode != want {
			t.Fatalf("agent %v: HTTP %d want %d: %v", m["action"], resp.StatusCode, want, out)
		}
		return out
	}
	list := invoke("mcpc-a", object{"action": "list"}, 200)
	b, _ := json.Marshal(list)
	if strings.Contains(string(b), "hidden") || strings.Contains(string(b), "bench") || strings.Contains(string(b), "allow_agent") {
		t.Fatal(list)
	}
	rows := list["channels"].([]any)
	if len(rows) != 1 || rows[0].(object)["id"] != "automatic" {
		t.Fatal(rows)
	}
	picked := rows[0].(object)
	invoke("mcpc-a", object{"action": "bind", "channel": picked["id"], "revision": picked["revision"], "request_id": randomID()}, 403)
	open := extensionOpen(picked)
	result := invoke("mcpc-a", open, 200)
	invoke("mcpc-b", object{"action": "status", "request_id": open["request_id"]}, 404)
	sid := text(result, "session_id")
	call := object{"action": "call", "session_id": sid, "operation": "status", "request_id": randomID()}
	invoke("mcpc-b", call, 404)
	invoke("mcpc-a", call, 200)
	invoke("mcpc-a", object{"action": "close", "session_id": sid, "request_id": randomID()}, 200)
}
