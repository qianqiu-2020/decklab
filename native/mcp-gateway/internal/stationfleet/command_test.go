//go:build decklab_registry_slice

package stationfleet

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type simulatedStation struct {
	t                                           *testing.T
	n                                           *Node
	aid                                         string
	row, owner, task                            object
	calls                                       map[string]int
	busy, stale, dropClaim, dropRenew, dropTask bool
	data, archive                               string
}

func simulated(t *testing.T) *simulatedStation {
	t.Helper()
	f := &simulatedStation{t: t, aid: newID(), calls: map[string]int{}, data: "old", row: object{"serial": "A", "key": "board", "connection_id": "attached", "info": object{"identity_status": "confirmed", "model": "Example"}, "input_owner": nil, "links": object{"uart": object{"state": "connected", "capabilities": []any{"serial", "flash"}}, "shell": object{"state": "observed", "capabilities": []any{"ssh"}}}}}
	f.n = testNode(t, t.TempDir(), f.collector)
	checked(t, f.n.save(t.Context(), settings{Enrolled: true, ID: newID(), Token: token(40), Center: "https://center.example.test", Shared: []string{"A"}, Revision: 1}))
	return f
}
func (f *simulatedStation) collector(_ context.Context, route, actor string, q, m object) (object, int, error) {
	f.calls[route]++
	success := func(data object) (object, int, error) { return asJSON(f.t, data), 200, nil }
	if route != "devices" && actor != "fleet/example_/"+f.aid {
		f.t.Error("untrusted actor")
	}
	if m != nil && route != "input-claim" {
		if m["serial"] != "A" || m["key"] != "board" || obj(m["execution_lease"])["id"] != f.owner["id"] {
			f.t.Error("missing original lease proof or selector")
		}
	}
	switch route {
	case "devices":
		return success(object{"devices": []any{f.row}})
	case "input-claim":
		if f.busy {
			return object{"code": "input-owned"}, 423, nil
		}
		p := obj(m["fleet_claim"])
		f.owner = object{"id": p["id"], "serial": "A", "actor": actor, "generation": 1, "state": "active", "expires": time.Now().Unix() + 100}
		if f.dropClaim {
			return nil, 0, io.EOF
		}
		return success(object{"execution_lease": object{"token": p["token"], "id": p["id"], "generation": 1}, "input_owner": f.owner})
	case "input-renew":
		f.owner["expires"] = time.Now().Unix() + 200
		if f.dropRenew {
			return nil, 0, io.EOF
		}
		return success(object{"input_owner": f.owner})
	case "input-owner":
		return success(object{"input_owner": f.owner})
	case "input-release":
		f.owner = nil
		return success(object{"input_owner": nil})
	case "session":
		off := q["off"].(int64)
		if f.stale {
			f.owner["state"] = "recovery"
		}
		return success(object{"sid": "serial", "alive": true, "data_b64": base64.StdEncoding.EncodeToString([]byte(f.data[min(off, int64(len(f.data))):])), "off": len(f.data)})
	case "session-send", "session-close":
		return success(object{"ok": true})
	case "task-start", "image-download", "flash-plan":
		kind := m["kind"]
		switch route {
		case "image-download":
			kind = "image-download"
		case "flash-plan":
			kind = "flash-preview"
		}
		f.task = object{"actor": actor, "id": newID()[:24], "kind": kind, "request_id": m["request_id"], "state": "completed", "result": object{"ok": true, "sid": "ssh01"}, "targets": []any{object{"serial": m["serial"], "connection_id": m["connection_id"]}}}
		if f.dropTask {
			return nil, 0, io.EOF
		}
		return success(object{"task": f.task})
	case "task":
		return success(object{"task": f.task})
	case "logs":
		return success(object{"data": f.archive, "limited": false, "from": 10, "to": 20})
	case "flash-capabilities":
		return success(object{"board_serial": "A", "supported": true, "binding_revision": 2, "target_id": "demo", "target_generation": "generation", "secret": "private"})
	case "flash-selection":
		if m["preview"] == true {
			return success(object{"plan": object{"id": newID()[:24]}})
		}
		f.task["flash"] = object{"selection_request": pick(m, "request_id", "plan_id", "layout_digest")}
		return nil, 0, io.EOF
	default:
		return nil, 0, errors.New("unexpected collector request")
	}
}

func (f *simulatedStation) command(kind string, args object) object {
	return asJSON(f.t, object{"command_id": newID(), "allocation_id": f.aid, "resource_id": "A", "serial": "A", "connection_id": "attached", "kind": kind, "args": args, "valid_until": time.Now().Unix() + 60})
}
func (f *simulatedStation) claim() object {
	return f.command("claim", object{"ttl": 120, "capabilities": []string{"serial", "ssh", "serial-command", "flash", "board-test"}, "project": "example!"})
}
func (f *simulatedStation) send(m object, want string) object {
	f.t.Helper()
	ready, err := f.n.process(f.t.Context(), f.n.db, m)
	checked(f.t, err)
	if !ready && want == "" {
		return nil
	}
	var receipt string
	checked(f.t, f.n.db.QueryRow("SELECT receipt FROM commands WHERE id=?", m["command_id"]).Scan(&receipt))
	reply, err := decode([]byte(receipt))
	checked(f.t, err)
	if reply["status"] != want || reply["command_id"] != m["command_id"] {
		f.t.Fatalf("command %s: got %s, code %s, want %s", m["kind"], reply["status"], str(obj(reply["result"]), "code"), want)
	}
	return obj(reply["result"])
}
func (f *simulatedStation) lose(m object) {
	_, err := f.n.db.Exec("UPDATE commands SET receipt=NULL WHERE id=?", m["command_id"])
	checked(f.t, err)
}

func TestFleetCommandRecovery(t *testing.T) {
	f := simulated(t)
	f.busy = true
	f.send(f.claim(), "busy")
	a, err := lookup(t.Context(), f.n.db, f.aid)
	checked(t, err)
	if a.id != "" {
		t.Fatal("busy attempt retained a lease")
	}
	f.busy = false
	expired := f.claim()
	expired["valid_until"] = json.Number("1")
	if f.send(expired, "failed")["code"] != "not-issued" {
		t.Fatal("expired command was issued")
	}
	f.dropClaim = true
	claim := f.claim()
	first := f.send(claim, "ok")
	f.lose(claim)
	if !maps.Equal(first, f.send(claim, "ok")) || f.calls["input-claim"] != 2 {
		t.Fatal("claim was issued twice")
	}
	_, err = f.n.process(t.Context(), f.n.db, extend(claim, object{"serial": "B"}))
	wantStatus(t, err, 409)
	f.dropRenew = true
	renew := f.command("renew", object{"ttl": 240})
	f.send(renew, "")
	f.send(renew, "ok")
	if f.calls["input-renew"] != 1 {
		t.Fatal("renewed twice")
	}
	f.send(f.command("terminal-open", object{"channel": "serial"}), "ok")
	f.data += "new"
	read := f.command("terminal-read", object{"session_id": "serial", "offset": 0})
	page := f.send(read, "ok")
	if page["data_b64"] != base64.StdEncoding.EncodeToString([]byte("new")) || page["off"] != json.Number("3") {
		t.Fatal("allocation could see old terminal output")
	}
	f.send(f.command("release", object{}), "busy")
	write := f.command("terminal-write", object{"session_id": "serial", "text": "hello"})
	f.send(write, "ok")
	f.lose(write)
	f.send(write, "unknown")
	if f.calls["session-send"] != 1 {
		t.Fatal("replayed unconfirmed input")
	}
	f.send(f.command("renew", object{"ttl": 90}), "unknown")
	f.send(f.command("terminal-close", object{"session_id": "serial"}), "ok")
	f.send(f.command("release", object{}), "busy")
	if f.calls["input-release"] != 0 {
		t.Fatal("uncertain allocation was released")
	}
	checked(t, acknowledge(t.Context(), f.n.db, []object{{"command_id": read["command_id"]}}))
	_, err = f.n.db.Exec("UPDATE commands SET acknowledged=1 WHERE id=?", read["command_id"])
	checked(t, err)
	checked(t, acknowledge(t.Context(), f.n.db, nil))
	if f.send(read, "ok")["expired"] != true || f.calls["session"] != 2 {
		t.Fatal("read tombstone lost")
	}
}

func TestFleetIdentificationRequiresStationOwner(t *testing.T) {
	for _, mode := range []string{"links", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			f := simulated(t)
			if mode == "legacy" {
				delete(f.row, "links")
				f.row["alive"] = true
			} else {
				obj(obj(f.row["links"])["uart"])["capabilities"] = []any{"serial", "identify"}
			}
			caps, online := features(f.row)
			if !online || caps["identify"] || !caps["serial"] || !caps["serial-command"] || !caps["board-test"] || !caps["task-serial-log"] {
				t.Fatalf("unexpected serial capabilities: %v", caps)
			}
			stale := f.claim()
			obj(stale["args"])["capabilities"] = []any{"serial", "identify"}
			if f.send(stale, "failed")["code"] != "not-issued" || f.calls["input-claim"] != 0 {
				t.Fatal("stale capabilities reached the collector")
			}
		})
	}
}

func TestFleetLegacyIdentificationRecovery(t *testing.T) {
	f := simulated(t)
	claim := func(names ...string) object {
		return f.command("claim", object{"ttl": 120, "capabilities": names, "project": "example!"})
	}
	f.send(claim("serial"), "ok")
	// Model a pre-upgrade lease whose original claim receipt was lost.
	_, err := f.n.db.Exec(`UPDATE allocations SET capabilities='["identify", "serial"]',state='claiming',generation=0 WHERE id=?`, f.aid)
	checked(t, err)
	otherProject := claim("identify", "serial")
	obj(otherProject["args"])["project"] = "different"
	for _, altered := range []object{claim("serial"), claim("identify", "serial", "ssh"), otherProject} {
		if f.send(altered, "unknown")["code"] != "lease-recovery" {
			t.Fatal("changed project or grant recovered the allocation")
		}
	}
	f.send(claim("serial", "identify"), "ok")
	if f.calls["input-claim"] != 1 {
		t.Fatal("lease recovery issued a second claim")
	}
	start := f.command("task-start", object{"kind": "identify"})
	f.send(start, "failed")
	if f.calls["task-start"] != 0 {
		t.Fatal("old grant started a new identification")
	}
	// Simulate a matching historical command with no saved mailbox reply.
	f.lose(start)
	id := newID()[:24]
	f.task = object{"actor": f.owner["actor"], "id": id, "kind": "identify", "request_id": start["command_id"], "state": "completed"}
	if f.send(start, "ok")["task_id"] != id || f.calls["task-start"] != 0 || f.calls["task"] != 1 {
		t.Fatal("historical command did not resolve by read-only lookup")
	}
	if f.send(f.command("task-get", object{"task_id": id}), "ok")["kind"] != "identify" {
		t.Fatal("original identification receipt unavailable")
	}
	f.send(f.command("release", object{}), "ok")
}

func TestFleetTasksLogsAndRelease(t *testing.T) {
	f := simulated(t)
	f.send(f.claim(), "ok")
	f.send(f.command("task-start", object{"kind": "board-test", "params": object{"serial": "replacement"}}), "failed")
	f.send(f.command("task-start", object{"kind": "hardware-reset"}), "failed")
	f.send(f.command("task-start", object{"kind": "hardware-driver", "params": object{"driver_action": "read-v", "wiring_revision": strings.Repeat("a", 64)}}), "failed")
	if f.calls["task-start"] != 0 {
		t.Fatal("untrusted operation reached collector")
	}
	f.dropTask = true
	start := f.command("task-start", object{"kind": "board-test", "params": object{"case": "fixture", "rounds": 2}})
	task := f.send(start, "ok")
	f.lose(start)
	f.send(start, "ok")
	if f.calls["task-start"] != 1 {
		t.Fatal("task was submitted twice")
	}
	args := pick(task, "task_id")
	f.send(f.command("task-get", object{"task_id": newID()[:24]}), "failed")
	f.send(f.command("task-get", args), "ok")
	f.archive = strings.Repeat("板", 11000)
	page := f.send(f.command("task-serial-log", args), "ok")
	if len(str(page, "data")) != 32766 {
		t.Fatal("archive did not stop at UTF-8 boundary")
	}
	next := extend(args, object{"cursor": page["next"]})
	tail := f.send(f.command("task-serial-log", next), "ok")
	if str(page, "data")+str(tail, "data") != f.archive || tail["next"] != nil {
		t.Fatal("archive lost a page")
	}
	f.archive += "x"
	if f.send(f.command("task-serial-log", next), "failed")["code"] != "archive-changed" {
		t.Fatal("stale cursor accepted")
	}
	f.task["state"] = "running"
	f.send(f.command("release", object{}), "busy")
	f.task["state"] = "completed"
	f.task["outcome"] = "unknown"
	f.send(f.command("release", object{}), "unknown")
	f.task["outcome"] = "completed"
	leave := f.command("release", object{})
	f.send(leave, "ok")
	f.lose(leave)
	f.send(leave, "ok")
	if f.calls["input-release"] != 1 {
		t.Fatal("replayed release")
	}
	a, err := lookup(t.Context(), f.n.db, f.aid)
	checked(t, err)
	if a.token != "" || a.state != "released" {
		t.Fatal("released allocation retained proof")
	}
}

func TestFleetFlashPreviewAndCommit(t *testing.T) {
	f := simulated(t)
	f.send(f.claim(), "ok")
	if f.send(f.command("flash-capabilities", object{}), "ok")["secret"] != nil {
		t.Fatal("private capability leaked")
	}
	plan := newID()[:24]
	commit := func() object {
		return f.command("task-start", object{"kind": "flash", "params": object{"plan_id": plan, "binding_revision": 2}})
	}
	f.send(commit(), "failed")
	preview := f.send(f.command("task-start", object{"kind": "flash-preview", "params": object{"artifact_id": "fixture"}}), "ok")
	f.task["result"] = object{"plan": object{"id": plan, "binding_revision": 2, "target_id": "demo", "target_generation": "generation"}}
	f.send(commit(), "failed")
	f.send(f.command("task-get", pick(preview, "task_id")), "ok")
	started := f.send(commit(), "ok")
	selection := object{"task_id": started["task_id"], "preview": true, "layout_digest": hash("layout")}
	result := f.send(f.command("flash-selection", selection), "ok")
	selection["preview"], selection["plan_id"] = false, obj(result["plan"])["id"]
	confirm := f.command("flash-selection", selection)
	f.send(confirm, "ok")
	f.lose(confirm)
	f.send(confirm, "ok")
	if f.calls["flash-selection"] != 2 || f.calls["task-start"] != 1 {
		t.Fatal("reissued flash operation")
	}
}

func TestFleetTerminalReadFenceAndSSHReplay(t *testing.T) {
	f := simulated(t)
	f.send(f.claim(), "ok")
	f.dropTask = true
	open := f.command("terminal-open", object{"channel": "ssh"})
	f.send(open, "")
	sid := f.send(open, "ok")["session_id"]
	if sid != "ssh01" || f.calls["task-start"] != 1 {
		t.Fatal("SSH session not recovered")
	}
	f.send(f.command("terminal-close", object{"session_id": sid}), "ok")
	f.send(f.command("terminal-open", object{"channel": "serial"}), "ok")
	f.data += "hidden"
	f.stale = true
	if m := f.send(f.command("terminal-read", object{"session_id": "serial"}), "unknown"); m["data_b64"] != nil || m["code"] != "stale-lease" {
		t.Fatal("stale read returned board data")
	}
}

func TestFleetInventoryAndMailbox(t *testing.T) {
	f := simulated(t)
	claim := f.claim()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := fixtureBody(t, r)
		resources, _ := body["resources"].([]any)
		if len(resources) != 1 {
			t.Error("incorrect resource list")
			w.WriteHeader(500)
			return
		}
		item := obj(resources[0])
		caps, _ := item["capabilities"].([]any)
		if item["serial"] != "A" || !slices.Contains(caps, any("board-test")) || !slices.Contains(caps, any("task-serial-log")) {
			t.Error("missing serial capabilities")
		}
		step := calls.Add(1)
		if step == 1 {
			if item["present"] != true {
				t.Error("missing presence")
			}
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"invalid-fields"}`)
			return
		}
		if item["present"] != nil {
			t.Error("legacy center received presence")
		}
		if step == 2 {
			json.NewEncoder(w).Encode(object{"commands": []object{claim}})
			return
		}
		receipts, _ := body["receipts"].([]any)
		if len(receipts) != 1 || obj(receipts[0])["command_id"] != claim["command_id"] || obj(receipts[0])["status"] != "ok" {
			t.Error("missing claim receipt")
		}
		io.WriteString(w, `{"commands":[]}`)
	}))
	defer server.Close()
	cfg, err := f.n.config(t.Context())
	checked(t, err)
	cfg.Center = server.URL
	checked(t, f.n.save(t.Context(), cfg))
	ready, err := f.n.sync(t.Context())
	checked(t, err)
	if !ready {
		t.Fatal("claim missing")
	}
	_, err = f.n.sync(t.Context())
	checked(t, err)
	var pending int
	checked(t, f.n.db.QueryRow("SELECT pending FROM commands WHERE id=?", claim["command_id"]).Scan(&pending))
	if pending != 0 || calls.Load() != 3 {
		t.Fatal("receipt not acknowledged")
	}
	f.lose(claim)
	f.row["connection_id"] = "other"
	if f.send(claim, "unknown")["code"] != "lease-recovery" || f.calls["input-claim"] != 1 {
		t.Fatal("lost claim repeated on changed board")
	}
}

func TestFleetInventoryIdentityAndFields(t *testing.T) {
	f := simulated(t)
	cfg := settings{ShareAll: true}
	for i, other := range []object{f.row, extend(f.row, object{"identity_error": "ambiguous"}), extend(f.row, object{"links": "bad", "alive": true}), extend(f.row, object{"info": object{"identity_status": "provisional"}})} {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			n := testNode(t, t.TempDir(), func(_ context.Context, route, actor string, q, m object) (object, int, error) {
				rows := []any{other}
				if i < 2 {
					rows = append(rows, f.row)
				}
				return object{"devices": rows}, 200, nil
			})
			rows, err := n.inventory(t.Context(), cfg)
			checked(t, err)
			if len(rows) != 0 {
				t.Fatal("ambiguous or invalid board was shared")
			}
		})
	}
	legacy := extend(f.row, object{"alive": true, "ssh_settings": object{"saved": true}})
	delete(legacy, "links")
	caps, online := features(legacy)
	if !online || !caps["serial"] || !caps["ssh-command"] {
		t.Fatal("legacy capabilities lost")
	}
}

func TestFleetLegacySchema(t *testing.T) {
	base := t.TempDir()
	n := testNode(t, base, nil)
	db, err := n.database(t.Context(), true)
	checked(t, err)
	_, err = db.Exec("DROP INDEX commands_expiring; ALTER TABLE commands DROP COLUMN acknowledged; ALTER TABLE commands DROP COLUMN lease_expires_before; ALTER TABLE terminals DROP COLUMN start_offset")
	checked(t, err)
	checked(t, n.closeDB())
	replica := testNode(t, base, nil)
	db, err = replica.database(t.Context(), false)
	checked(t, err)
	var offset sql.NullInt64
	if err = db.QueryRow("SELECT start_offset FROM terminals").Scan(&offset); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("terminal schema upgrade failed")
	}
	checked(t, acknowledge(t.Context(), db, nil))
}
