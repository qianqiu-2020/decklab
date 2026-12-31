package stationapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLeaseCredentialIsolationAndUnconfirmed(t *testing.T) {
	var renew, post atomic.Int32
	var now atomic.Int64
	now.Store(2000)
	a := Attachment{Key: "demo-a", Connection: "here", Serial: "first"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p Object
		if r.Method == "POST" {
			if e := json.NewDecoder(r.Body).Decode(&p); e != nil {
				t.Error(e)
			}
			post.Add(1)
		}
		switch r.URL.Path {
		case "/api/capabilities":
			io.WriteString(w, strings.TrimSuffix(durable, "}")+`,"execution_lease":{"supported":true,"scope":"collector","resource":"board"}}`)
			return
		case "/api/input-owner":
			io.WriteString(w, `{"ok":true,"input_owner":null}`)
			return
		case "/api/input-claim":
			if p["scope"] != "board" || p["connection_id"] != "here" || p["ttl"] != 300.0 || has(p, "execution_lease") {
				t.Error("wrong claim")
			}
		case "/api/input-renew":
			if str(obj(p, "execution_lease"), "token") != "fixture" || has(p, "connection_id") {
				t.Error("lost proof or tracked transient connection")
			}
			if renew.Add(1) == 1 {
				c, _, _ := w.(http.Hijacker).Hijack()
				c.Close()
				return
			}
		case "/api/input-release":
			if p["expected_generation"] == nil && str(obj(p, "execution_lease"), "token") != "fixture" {
				t.Error("lost release proof")
			}
			io.WriteString(w, `{"ok":true,"input_owner":null}`)
			return
		case "/api/task-cancel":
			if p["id"] != taskID || has(p, "serial") || has(p, "connection_id") || str(obj(p, "execution_lease"), "token") != "fixture" {
				t.Error("cancellation lost task scope")
			}
			io.WriteString(w, `{"ok":true}`)
			return
		case "/api/session-send":
			need := r.Header.Get("Authorization") == "Bearer first" && p["serial"] == "first"
			if need != (str(obj(p, "execution_lease"), "token") == "fixture") {
				t.Error("proof crossed credentials or devices")
			}
			io.WriteString(w, `{"ok":true}`)
			return
		default:
			t.Error(r.URL.Path)
			return
		}
		fmt.Fprintf(w, `{"ok":true,"input_owner":{"id":"example","scope":"board","serial":"first","generation":1,"state":"active","expires":%d,"token":"fixture"},"execution_lease":{"id":"example","generation":1,"token":"fixture"}}`, now.Load()+300)
	}))
	defer srv.Close()
	server, e := Local(srv.URL)
	if e != nil {
		t.Fatal(e)
	}
	server.writes.now = func() time.Time { return time.Unix(now.Load(), 0) }
	ctx := context.Background()
	session := server.Session("Bearer first", "web", "original")
	lease := func(action string, args Object, want bool) {
		t.Helper()
		receipt, err := session.Lease(ctx, a, action, args)
		if (err == nil) != want {
			t.Fatalf("%s result %v", action, err)
		}
		b, _ := json.Marshal(receipt)
		if strings.Contains(string(b), "fixture") || strings.Contains(string(b), "execution_lease") {
			t.Fatal("lease proof leaked")
		}
	}
	lease("claim_board", Object{"ttl": json.Number("29")}, false)
	lease("claim_board", nil, true)
	lease("claim_board", nil, false)
	send := func(s *Session, target Attachment, want bool) {
		t.Helper()
		_, err := s.Action(ctx, target, "send_input", Object{"data": "hello"})
		if (err == nil) != want {
			t.Fatalf("input receipt %v", err)
		}
	}
	send(server.Session("Bearer first", "web", "other"), a, true)
	send(server.Session("Bearer second", "web", "original"), a, true)
	send(session, Attachment{Key: "demo-b", Connection: "there", Serial: "second"}, true)
	lease("renew_board", nil, false)
	n := post.Load()
	send(session, a, false)
	if post.Load() != n || renew.Load() != 1 {
		t.Error("unconfirmed operation replayed")
	}
	lease("renew_board", nil, true)
	_, done, e := session.Write(a, nil)
	if e != nil {
		t.Fatal(e)
	}
	_, e = session.Action(ctx, a, "cancel_task", Object{"task_id": taskID})
	done()
	if e != nil {
		t.Fatal(e)
	}
	lease("release_board", nil, true)
	lease("claim_board", nil, true)
	now.Add(301)
	send(session, a, false)
	lease("release_board", nil, false)
	lease("recover_board_lease", Object{"expected_generation": json.Number("1"), "process_stopped_confirmed": true, "reason": "demo stopped"}, true)
}
func TestChannelLeaseLegacyAndLostRenewal(t *testing.T) {
	var modern atomic.Bool
	var writes, renews atomic.Int32
	a := Attachment{Key: "demo", Connection: "here", Serial: "first"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/capabilities":
			extra := ""
			if modern.Load() {
				extra = `,"channel_lease":{"version":1,"scope":"channel","bound_to":"connection_id","commands_only":true,"channels":["serial","adb","ssh"],"parallel_channels":["adb","ssh"],"session_parameter":"session_name"}`
			}
			io.WriteString(w, strings.TrimSuffix(durable, "}")+`,"execution_lease":{"supported":true,"scope":"collector","resource":"board"`+extra+"}}")
			return
		case "/api/input-owner":
			io.WriteString(w, `{"ok":true,"input_owner":null}`)
			return
		}
		writes.Add(1)
		var p Object
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Error(err)
			return
		}
		ch := str(p, "channel")
		if p["scope"] != "channel" || ch != "serial" && ch != "adb" {
			t.Error("unexpected scope")
		}
		if r.URL.Path != "/api/input-claim" {
			proof := obj(p, "execution_lease")
			if proof["channel"] != ch || proof["token"] != "fixture-"+ch {
				t.Error("missing or crossed proof")
			}
		}
		switch r.URL.Path {
		case "/api/input-renew":
			if p["connection_id"] != "here" {
				t.Error("missing connection binding")
			}
			if renews.Add(1) == 1 {
				c, _, _ := w.(http.Hijacker).Hijack()
				c.Close()
				return
			}
		case "/api/input-release":
			fmt.Fprintf(w, `{"ok":true,"input_owner":null,"channel":%q}`, ch)
			return
		case "/api/input-claim":
		default:
			t.Error(r.URL.Path)
		}
		fmt.Fprintf(w, `{"ok":true,"channel":%[1]q,"input_owner":{"id":%[1]q,"scope":"channel","serial":"first","channel":%[1]q,"connection_id":"here","generation":1,"state":"active","expires":2300},"execution_lease":{"id":%[1]q,"generation":1,"token":"fixture-%[1]s","channel":%[1]q}}`, ch)
	}))
	defer srv.Close()
	server, err := Local(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	server.writes.now = func() time.Time { return time.Unix(2000, 0) }
	s := server.Session("Bearer first", "web", "original")
	args := Object{"channel": "adb", "expected_generation": json.Number("1"), "process_stopped_confirmed": true, "reason": "stopped"}
	for _, action := range []string{"claim_board", "recover_board_lease"} {
		if _, err = s.Lease(t.Context(), a, action, args); err == nil || writes.Load() != 0 {
			t.Fatal("unsupported scope reached a legacy writer", action, err)
		}
	}
	modern.Store(true)
	for _, invalid := range []any{nil, "", "board", "ADB", 1} {
		if _, err = s.Lease(t.Context(), a, "claim_board", Object{"channel": invalid}); err == nil || writes.Load() != 0 {
			t.Fatal("invalid channel silently selected board", invalid, err)
		}
	}
	lease := func(action, ch string) error {
		receipt, err := s.Lease(t.Context(), a, action, Object{"channel": ch})
		if err == nil && (receipt["channel"] != ch || has(receipt, "execution_lease")) {
			t.Fatal("invalid public receipt")
		}
		return err
	}
	for _, ch := range []string{"adb", "serial"} {
		if err := lease("claim_board", ch); err != nil {
			t.Fatal(err)
		}
	}
	stale := a
	stale.Connection = "changed"
	if _, _, err = s.write(stale, nil, "adb", "", true); err == nil {
		t.Fatal("stale connection accepted")
	}
	if err = lease("renew_board", "adb"); err == nil || renews.Load() != 1 {
		t.Fatal("lost renewal replayed or assumed successful")
	}
	if _, _, err = s.write(a, nil, "adb", "", true); err == nil {
		t.Fatal("unconfirmed reservation used")
	}
	v, done, err := s.write(a, nil, "serial", "", true)
	if err != nil || v.proof["channel"] != "serial" {
		t.Fatal("other channel blocked", err)
	}
	done()
	if err = lease("release_board", "adb"); err != nil {
		t.Fatal("lost original proof", err)
	}
	if err = lease("renew_board", "serial"); err != nil {
		t.Fatal("release cleared unrelated reservation", err)
	}
}

func TestChannelLeaseLostReleaseReconciliation(t *testing.T) {
	var receipt Object
	api := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/api/input-owner" || q.Get("scope") != "channel" ||
			q.Get("channel") != "ssh" || q.Get("session_name") != "worker" || q.Get("check_release") != "1" {
			t.Error("expected one scoped read")
		}
		json.NewEncoder(w).Encode(Object{"ok": true, "input_owner": nil, "channel": "ssh", "released_lease": receipt})
	}))
	s := api.Session("Bearer fixture", "web", "worker")
	a := Attachment{Key: "fixture", Serial: "original", Connection: "attached"}
	key := s.leaseKey(a.Serial, "ssh")
	key.name = "worker"
	peer := key
	peer.name = "monitor"
	_, unlock, err := api.writes.beginLease(key, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	seed := func(k operationKey, id, gen string) {
		api.writes.save(k, heldLease{uncertain: true, proof: Object{
			"channel": k.channel, "id": id, "generation": json.Number(gen), "token": "fixture",
		}})
	}
	seed(key, "original", "3")
	seed(peer, "other", "4")
	check := func(want bool) {
		t.Helper()
		res, err := s.InputOwner(t.Context(), a, Object{"channel": key.channel, "session_name": key.name})
		actual := obj(res, "released_lease")
		_, retained := api.writes.get(key)
		other, exists := api.writes.get(peer)
		if err != nil || want == retained || want != (actual != nil) || want && len(actual) != 3 ||
			!exists || !other.uncertain || other.proof["id"] != "other" {
			t.Fatal("wrong session or unconfirmed release", want, err)
		}
	}
	receipt = Object{"id": "original", "serial": a.Serial, "generation": 3, "token": "redact"}
	check(false) // a pending lease mutation still owns the cache entry
	unlock()
	for _, receipt = range []Object{
		nil, {"id": "other", "serial": a.Serial, "generation": 4},
		{"id": "original", "serial": "different", "generation": 3},
		{"id": "original", "serial": a.Serial, "generation": 4},
		{"id": "different", "serial": a.Serial, "generation": 3},
	} {
		check(false)
	}
	receipt = Object{"id": "original", "serial": a.Serial, "generation": 3, "token": "redact"}
	check(true)
}

func TestChannelLeaseResponseOrder(t *testing.T) {
	server, err := Local("http://127.0.0.1:8888")
	if err != nil {
		t.Fatal(err)
	}
	first := server.Session("Bearer first", "web", "first")
	peer := server.Session("Bearer peer", "web", "peer")
	w := &server.writes
	board := first.operationKey("board-a")
	adb := first.leaseKey("board-a", "adb")
	hold := func(key operationKey) func() {
		t.Helper()
		_, finish, err := w.beginLease(key, 0)
		if err != nil {
			t.Fatal(err)
		}
		return finish
	}
	denied := func(key operationKey) {
		t.Helper()
		if _, _, err := w.beginLease(key, 0); err == nil {
			t.Fatal("overlapping lease response could invalidate another claim")
		}
	}
	release := hold(adb)
	denied(board)
	denied(adb)
	hold(first.leaseKey("board-a", "serial"))()
	hold(first.operationKey("board-b"))()
	hold(peer.operationKey("board-a"))()
	release()
	release = hold(board)
	denied(adb)
	release()
	named := adb
	named.name = "worker"
	w.save(named, heldLease{proof: Object{"generation": json.Number("9")}, expires: w.clock() + 60})
	lock, release, err := w.beginLease(adb, 9)
	if err != nil || lock != named {
		t.Fatal("recovery failed to select the original session", err)
	}
	denied(named)
	hold(adb)()
	release()
	lock, release, err = w.beginLease(adb, 10)
	if err != nil || lock == named || lock == adb {
		t.Fatal("recovering a peer must not touch either of our sessions", err)
	}
	hold(adb)()
	hold(named)()
	release()
}

func TestLeaseWriteInterlock(t *testing.T) {
	server, e := Local("http://127.0.0.1:8888")
	if e != nil {
		t.Fatal(e)
	}
	session := server.Session("Bearer simulated", "web", "example")
	a := Attachment{Key: "demo", Serial: "a", Connection: "live"}
	_, done, e := session.Write(a, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer done()
	if _, _, e := session.Write(a, nil); e == nil {
		t.Fatal("concurrent side effect")
	}
	if _, e := session.Lease(context.Background(), a, "release_board", nil); e == nil || !strings.Contains(e.Error(), "busy") {
		t.Fatal("release not guarded", e)
	}
	done()
	for _, args := range []Object{{"execution_lease": Object{}}, {"connection_id": "old"}} {
		if _, _, err := session.Write(a, args); err == nil {
			t.Error("invalid proof or connection accepted")
		}
	}
}

func TestBoardReleaseReceiptAndReadOnlyReconciliation(t *testing.T) {
	for _, mode := range []string{"ok", "lost", "wrong-id", "wrong-serial", "wrong-generation", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			a := Attachment{Key: "device", Serial: "original", Connection: "here"}
			var releases, reads int
			api := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				receipt := Object{"serial": a.Serial, "id": "ours", "generation": 7, "token": "never-return"}
				response := Object{"ok": true, "input_owner": nil, "released_lease": receipt}
				switch r.Method + " " + r.URL.Path {
				case "POST /api/input-release":
					releases++
					switch mode {
					case "lost":
						w.WriteHeader(http.StatusBadGateway)
						return
					case "wrong-id":
						receipt["id"] = "other"
					case "wrong-serial":
						receipt["serial"] = "another"
					case "wrong-generation":
						receipt["generation"] = 8
					case "legacy":
						delete(response, "released_lease")
					}
				case "GET /api/input-owner":
					reads++
					if q := r.URL.Query(); q.Get("scope") != "board" || q.Get("check_release") != "1" || q.Has("channel") {
						t.Error("missing board release check")
					}
					if reads == 1 {
						delete(response, "released_lease")
					}
					if reads == 2 {
						receipt["id"] = "later"
					}
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
				json.NewEncoder(w).Encode(response)
			}))
			s := api.Session("Bearer fixture", "web", "worker")
			key := s.leaseKey(a.Serial, "")
			_, unlock, beginErr := api.writes.beginLease(key, 0)
			if beginErr != nil {
				t.Fatal(beginErr)
			}
			api.writes.save(key, heldLease{expires: api.writes.clock() + 300, proof: Object{"id": "ours", "generation": json.Number("7"), "token": "fixture"}})
			unlock()
			out, err := s.Lease(t.Context(), a, "release_board", nil)
			if mode != "ok" && mode != "legacy" {
				if err == nil {
					t.Fatal("ambiguous release acknowledged")
				}
				for i := 0; i < 3; i++ {
					v, ok := api.writes.get(key)
					if !ok || !v.uncertain {
						t.Fatal("lost original proof")
					}
					out, err = s.InputOwner(t.Context(), a, nil)
					if err != nil || i < 2 && has(out, "released_lease") {
						t.Fatal("incorrect release confirmation", err)
					}
				}
			}
			if _, ok := api.writes.get(key); err != nil || ok || releases != 1 || out["ok"] != true || out["input_owner"] != nil {
				t.Fatal("release not reconciled", err)
			}
			receipt := obj(out, "released_lease")
			if mode == "legacy" {
				if receipt != nil {
					t.Fatal("invented confirmation")
				}
			} else if len(receipt) != 3 || receipt["id"] != "ours" || receipt["serial"] != a.Serial || receipt["generation"] != json.Number("7") {
				t.Fatal("wrong or unsafe receipt")
			}
		})
	}
}

// A serial input reservation is independent of a board lease. Its owner
// must be able to give it back even when the lease proof cannot be used.
func TestExpiredBoardAllowsOnlyReturningSerialInput(t *testing.T) {
	const id = "abcdef0123456789abcdef01"
	a := Attachment{Key: "fixture", Serial: "board", Connection: "wire"}
	var posts atomic.Int32
	station := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/access" {
			io.WriteString(w, `{"grant_actor":"shared-agent/0123456789abcdef"}`)
			return
		}
		posts.Add(1)
		var p Object
		if r.URL.Path != "/api/input-release" || json.NewDecoder(r.Body).Decode(&p) != nil || p["id"] != id ||
			p["connection_id"] != a.Connection || p["serial"] != a.Serial || has(p, "scope") || has(p, "execution_lease") || has(p, "takeover") {
			t.Error("unexpected action or proof", r.URL.Path)
		}
		io.WriteString(w, `{"ok":true,"input_owner":null}`)
	})
	server := station.server
	ctx := t.Context()
	now := time.Unix(10_000, 0)
	server.writes.now = func() time.Time { return now }
	for _, uncertain := range []bool{false, true} {
		s := server.Session("Bearer agent", "shared-agent/0123456789abcdef", "")
		key := s.operationKey(a.Serial)
		release := func(connection string) (Object, error) {
			return s.Action(ctx, a, "manage_terminal_input", Object{"action": "release", "sid": "serial", "connection_id": connection, "observed": id})
		}
		if _, err := release("old"); err == nil {
			t.Fatal("accepted stale connection")
		}
		unlock, err := server.writes.try(key)
		if err != nil {
			t.Fatal(err)
		}
		server.writes.save(key, heldLease{expires: server.writes.clock() - 2, proof: Object{"id": "reserved"}, uncertain: uncertain})
		if _, err := release(a.Connection); err == nil {
			t.Error("crossed an in-flight write")
		}
		unlock()
		if _, err := s.Action(ctx, a, "manage_terminal_input", Object{"sid": "serial", "action": "release", "connection_id": a.Connection, "observed": ""}); err == nil {
			t.Fatal("returned serial input without an observation")
		}
		original := posts.Load()
		got, err := release(a.Connection)
		if err != nil || got["ok"] != true || got["input_owner"] != nil {
			t.Fatalf("serial return after expiry (uncertain=%v): %v", uncertain, err)
		}
		for op, args := range map[string]Object{
			"manage_terminal_input":    {"action": "claim", "sid": "serial", "connection_id": a.Connection, "observed": id},
			"send_input":               {"data": "text", "sid": "serial", "connection_id": a.Connection},
			"execute_terminal_command": {"command": "pwd", "sid": "serial", "connection_id": a.Connection},
		} {
			if _, e := s.Action(ctx, a, op, args); e == nil || !strings.Contains(e.Error(), "unconfirmed") {
				t.Fatalf("%s did not retain the board fence: %v", op, e)
			}
		}
		if posts.Load() != original+1 {
			t.Error("unexpected request count")
		}
		entry, ok := server.writes.get(key)
		if !ok || entry.uncertain != uncertain || (entry.proof != nil) != uncertain {
			t.Error("serial return corrupted the board fence")
		}
		now = now.Add(time.Hour - 3*time.Second)
		if _, ok := server.writes.get(key); !ok {
			t.Error("retired the write fence too early")
		}
		now = now.Add(time.Second)
		if _, ok := server.writes.get(key); ok != uncertain {
			t.Error("only the ordinary expiry fence should age out")
		}
		server.writes.save(key, heldLease{})
	}
}

func TestExpiredLeaseReceiptDropsGuardWithoutWaiting(t *testing.T) {
	for _, channel := range []string{"", "ssh"} {
		t.Run("scope-"+channel, func(t *testing.T) {
			a := Attachment{Key: "device", Serial: "original", Connection: "here"}
			var reads int
			api := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/api/input-owner" || r.URL.Query().Get("check_release") != "1" {
					t.Errorf("unexpected query %s", r.URL)
					return
				}
				reads++
				response := Object{"ok": true, "input_owner": nil}
				if channel != "" {
					response["channel"] = channel
				}
				receipt := Object{"serial": a.Serial, "id": "ours", "generation": 7}
				if reads == 2 {
					receipt["generation"] = 11
				}
				if reads > 1 {
					response["released_lease"] = receipt
				}
				json.NewEncoder(w).Encode(response)
			}))
			s := api.Session("Bearer fixture", "web", "worker")
			args := Object{}
			if channel != "" {
				args["channel"] = channel
			}
			key := s.leaseKey(a.Serial, channel)
			unlock, e := api.writes.try(key)
			if e != nil {
				t.Fatal(e)
			}
			api.writes.save(key, heldLease{proof: Object{"id": "ours", "generation": json.Number("7"), "token": "sensitive"}, expires: api.writes.clock() - 1})
			unlock()
			for i := 0; i < 3; i++ {
				guard, ok := api.writes.get(key)
				if !ok || guard.proof != nil || len(guard.expired) != 2 || guard.expired["token"] != nil {
					t.Fatal("missing guard or token retained")
				}
				result, e := s.InputOwner(t.Context(), a, args)
				if e != nil || has(result, "released_lease") != (i == 2) {
					t.Fatal("missing or mismatched receipt", e)
				}
			}
			if _, held := api.writes.get(key); held {
				t.Fatal("exact release was confirmed but writes still fenced")
			}
		})
	}
}
