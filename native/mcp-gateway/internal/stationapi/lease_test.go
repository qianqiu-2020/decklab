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
