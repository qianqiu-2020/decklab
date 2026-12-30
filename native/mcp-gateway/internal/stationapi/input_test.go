package stationapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTerminalInputIndependentSSHRejection(t *testing.T) {
	for _, tt := range []struct {
		code, outcome string
		uncertain     bool
	}{
		{"input-audit-unavailable", "not-issued", false},
		{"input-audit-unavailable", "unknown", true},
		{"input-audit-unconfirmed", "unknown", true},
	} {
		t.Run(tt.code+"/"+tt.outcome, func(t *testing.T) {
			var sends int
			s := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/ssh-connect":
					io.WriteString(w, `{"sid":"ssh1"}`)
				case "/api/session":
					io.WriteString(w, `{"key":"demo","sid":"ssh1","off":2,"alive":true,"data_b64":"IyA="}`)
				case "/api/session-send":
					sends++
					w.WriteHeader(http.StatusServiceUnavailable)
					json.NewEncoder(w).Encode(Object{"ok": false, "code": tt.code, "outcome": tt.outcome})
				case "/api/session-result", "/api/session-close":
					io.WriteString(w, `{"ok":true}`)
				default:
					t.Error(r.URL.Path)
				}
			})).Session("Bearer test", "web", "owner")
			got, err := s.Execute(t.Context(), Attachment{Key: "demo"}, "date", time.Second, nil)
			if err != nil || sends != 1 || got["session_closed"] != true || got["sent"] != tt.uncertain ||
				got["completed"] != false || got["may_still_be_running"] != tt.uncertain {
				t.Fatalf("sends=%d, result=%v, error=%v", sends, got, err)
			}
		})
	}
}

func TestSharedShellFramingAndLoss(t *testing.T) {
	for _, mode := range []string{"ok", "readonly", "wrong", "lost", "gap", "closed", "audit-blocked", "audit-unknown"} {
		t.Run(mode, func(t *testing.T) {
			var writes atomic.Int32
			var nonce atomic.Value
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/session":
					q := r.URL.Query()
					if q.Get("connection_id") != "attach" || q.Get("sid") != "adb1" || q.Get("key") != "demo" || q.Get("window") != "page" || !strings.HasPrefix(q.Get("client_id"), "mcp-") {
						t.Error("incorrect read scope")
					}
					if q.Get("off") == "9223372036854775807" {
						fmt.Fprintf(w, `{"off":23,"key":"demo","sid":"adb1","alive":true,"terminal_writable":%t}`, mode != "readonly")
						return
					}
					id := nonce.Load().(string)
					data := "__SD_AGENT_B_" + id + "__\r\nexample\r\n__SD_AGENT_E_" + id + "__:3\r\n"
					p := Object{"key": "demo", "sid": "adb1", "alive": false, "data_b64": base64.StdEncoding.EncodeToString([]byte(data)), "off": 23 + len(data), "head_off": 23 + len(data), "start_off": 23}
					switch mode {
					case "wrong":
						p["key"] = "another"
					case "gap":
						p["start_off"] = 24
					case "closed":
						p["data_b64"] = ""
						p["off"] = 23
					}
					json.NewEncoder(w).Encode(p)
				case "/api/session-send":
					writes.Add(1)
					var data Object
					json.NewDecoder(r.Body).Decode(&data)
					if !strings.HasPrefix(str(data, "client_id"), "mcp-") || data["sid"] != "adb1" || data["connection_id"] != "attach" {
						t.Error("unscoped input")
					}
					nonce.Store(regexp.MustCompile("[0-9a-f]{24}").FindString(str(data, "data")))
					if mode == "audit-blocked" || mode == "audit-unknown" {
						w.WriteHeader(503)
						if mode == "audit-blocked" {
							io.WriteString(w, `{"ok":false,"code":"input-audit-unavailable","outcome":"not-issued"}`)
						} else {
							io.WriteString(w, `{"ok":false,"code":"input-audit-unconfirmed","outcome":"unknown"}`)
						}
						return
					}
					if mode == "lost" {
						c, _, _ := w.(http.Hijacker).Hijack()
						c.Close()
						return
					}
					io.WriteString(w, `{"ok":true}`)
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer srv.Close()
			server, err := Local(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			session := server.Session("Bearer test", "web", "owner")
			result, err := session.Action(context.Background(), Attachment{Key: "demo", Serial: "board", Connection: "attach"}, "execute_terminal_command", Object{"connection_id": "attach", "sid": "adb1", "control_id": strings.Repeat("b", 32), "command": "printf example", "timeout": json.Number("1")})
			if err != nil {
				t.Fatal(err)
			}
			want := "unknown"
			if mode == "ok" {
				want = "observed"
				if result["exit_code"] != 3 || result["stdout"] != "example" {
					t.Errorf("frame: %v", result)
				}
			}
			if mode == "audit-blocked" {
				want = "not-issued"
			}
			if mode == "readonly" {
				want = "not-issued"
				if result["terminal_access"] != "observe" {
					t.Error(result)
				}
			}
			if result["outcome"] != want || writes.Load() != map[bool]int32{true: 0, false: 1}[mode == "readonly"] {
				t.Error(result, writes.Load())
			}
		})
	}
}

func TestTerminalActionPolicies(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posts.Add(1)
		}
		var p Object
		json.NewDecoder(r.Body).Decode(&p)
		switch r.URL.Path {
		case "/api/session-close":
			switch p["sid"] {
			case "ssh1":
				io.WriteString(w, `{"ok":true}`)
			case "adb2":
				w.WriteHeader(403)
				io.WriteString(w, `{"error":"denied"}`)
			case "ssh3":
				w.WriteHeader(503)
				io.WriteString(w, `{"error":"lost"}`)
			default:
				t.Error("continued closing after unknown")
			}
		case "/api/session-takeover":
			if p["control_revision"] != 3.0 || p["sid"] != "ssh1" {
				t.Error(p)
			}
			w.WriteHeader(503)
			io.WriteString(w, `{"error":"lost"}`)
		case "/api/sessions":
			control, _ := (&Session{actor: "web"}).controller(Object{"control_id": strings.Repeat("e", 32)})
			fmt.Fprintf(w, `{"sessions":[{"sid":"ssh1","alive":true,"terminal_state":{"control_revision":4,"controller":{"actor":"web","client_id":%q}}}]}`, control["client_id"])
		default:
			t.Error("unexpected " + r.URL.Path)
		}
	}))
	defer srv.Close()
	server, e := Local(srv.URL)
	if e != nil {
		t.Fatal(e)
	}
	session := server.Session("Bearer demo", "web", "example")
	action := func(name string, args Object) (Object, error) {
		return session.Action(context.Background(), Attachment{Key: "demo", Serial: "board", Connection: "current"}, name, args)
	}
	for name, args := range map[string]Object{
		"close_adb": {"sid": "ssh1"}, "close_ssh": {"sid": "serial"},
		"start_task":              {"kind": "adb-connect", "connection_id": "current", "recover_from": "invalid"},
		"send_input":              {"data": strings.Repeat("长", 12000)},
		"resize_terminal":         {"sid": "serial", "connection_id": "current", "cols": json.Number("101"), "rows": json.Number("30")},
		"close_terminal_sessions": {"sids": []any{"ssh1", "serial"}, "connection_id": "current"},
		"manage_terminal_input":   {"sid": "adb1", "connection_id": "current", "observed": json.Number("10"), "action": "claim"},
	} {
		if _, e := action(name, args); e == nil {
			t.Error(name)
		}
	}
	if posts.Load() != 0 {
		t.Fatal("preflight failure dispatched")
	}
	r, e := action("close_terminal_sessions", Object{"connection_id": "current", "sids": []any{"ssh1", "adb2", "ssh1", "ssh3", "ssh4"}})
	if e != nil {
		t.Fatal(e)
	}
	rows := r["sessions"].([]Object)
	for i, out := range []string{"closed", "rejected", "unknown", "not-issued"} {
		if rows[i]["outcome"] != out {
			t.Error(rows)
		}
	}
	r, e = action("manage_terminal_input", Object{"sid": "ssh1", "connection_id": "current", "control_id": strings.Repeat("e", 32), "action": "claim", "observed": json.Number("3")})
	if e != nil || r["confirmation"] != "observed" || posts.Load() != 4 {
		t.Error(r, e, posts.Load())
	}
}
