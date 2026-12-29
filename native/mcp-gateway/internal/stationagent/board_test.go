//go:build decklab_registry_slice

package stationagent

import (
	"context"
	"encoding/base64"
	"regexp"
	"strings"
	"testing"
)

func TestSerialWaitWarningInAgentStatus(t *testing.T) {
	b := Board{Key: "fixture", ConnectionID: "current"}
	b.Request = func(_ context.Context, path string, _ Object, post bool) (Object, error) {
		if post || path != "/api/devices" {
			t.Fatal("unexpected input or probe")
		}
		return Object{"devices": []Object{{"key": b.Key, "connection_id": b.ConnectionID, "alive": true,
			"serial_conflict": Object{"kind": "reader", "pid": 123, "process": "local"},
			"serial_health":   Object{"no_rx_since": 10, "last_success": 5, "wiring_hint": "no-response", "wiring_off": 400}}}}, nil
	}
	row, err := b.Call(t.Context(), "get_device_status", nil)
	if c := obj(row["serial_conflict"]); len(c) != 1 || c["kind"] != "reader" {
		t.Fatal(row)
	}
	if err != nil || row["online"] != true || obj(row["serial_health"])["no_rx_since"] != 10 {
		t.Fatal(row, err)
	}
}

func TestAgentBoardCommandNeverRetriesUnknown(t *testing.T) {
	for _, mode := range []string{"lost", "receipt", "handoff", "not-issued"} {
		t.Run(mode, func(t *testing.T) {
			b := Board{Actor: "device-agent/" + NewID(), Serial: "sample", ConnectionID: "conn", Key: "key", Commands: true, ShareTerminal: true, ShareSerial: true}
			secret := NewID()
			starts, releases, sends := 0, 0, 0
			var request, nonce string
			b.Request = func(ctx context.Context, path string, v Object, post bool) (Object, error) {
				if path != "/api/devices" && (v["key"] != b.Key || v["serial"] != b.Serial || path != "/api/input-release" && v["connection_id"] != b.ConnectionID) {
					t.Fatal("selection changed")
				}
				switch path {
				case "/api/devices":
					return Object{"devices": []Object{{"key": b.Key, "connection_id": b.ConnectionID, "serial": b.Serial, "alive": true}}}, nil
				case "/api/sessions":
					return Object{"sessions": []Object{}}, nil
				case "/api/input-claim":
					if !post || v["scope"] != "board" {
						t.Fatal("no lease claim")
					}
					if mode == "handoff" {
						return nil, fail(423, "busy")
					}
					return Object{"execution_lease": Object{"token": secret}}, nil
				case "/api/input-owner":
					return Object{"input_owner": Object{"actor": "web", "scope": "serial"}}, nil
				case "/api/input-release":
					releases++
					if obj(v["execution_lease"])["token"] != secret || v["connection_id"] != "" {
						t.Fatal("invalid release")
					}
					return Object{}, nil
				case "/api/task-start":
					starts++
					if !post || v["kind"] != "ssh-command" || obj(v["execution_lease"])["token"] != secret {
						t.Fatal("unexpected fallback")
					}
					if mode == "not-issued" {
						return nil, fail(404, "unavailable")
					}
					request = str(v["request_id"])
					return nil, fail(503, "lost reply")
				case "/api/task":
					if post || v["request_id"] != request {
						t.Fatal("replaced task")
					}
					if mode == "lost" {
						return nil, fail(404, "unknown")
					}
					return Object{"task": Object{"id": "id", "kind": "ssh-command", "request_id": request, "state": "completed", "outcome": "observed", "result": Object{"cleanup_confirmed": true, "ssh_receipt": Object{"exit_code": 0, "stdout": "done"}}}}, nil
				case "/api/adb-connect":
					if mode != "not-issued" {
						t.Fatal("second channel after unconfirmed command")
					}
					return Object{"sid": "adb123"}, nil
				case "/api/session-send":
					sends++
					if obj(v["execution_lease"])["token"] != secret || v["sid"] != "adb123" {
						t.Fatal("wrong session")
					}
					nonce = regexp.MustCompile("[0-9a-f]{24}").FindString(str(v["data"]))
					return Object{"ok": true}, nil
				case "/api/session":
					packet := Object{"key": "key", "sid": "adb123", "alive": true, "off": 0, "terminal_writable": true}
					if sends > 0 {
						raw := "\n__SD_AGENT_B_" + nonce + "__\ndone\n__SD_AGENT_E_" + nonce + "__:0\n"
						packet["off"] = len(raw)
						packet["data_b64"] = base64.StdEncoding.EncodeToString([]byte(raw))
					}
					return packet, nil
				}
				t.Fatal("unknown path", path)
				return nil, nil
			}
			out, e := b.Call(t.Context(), "run_board_command", Object{"command": "printf done"})
			if e != nil || strings.Contains(jsonText(out), secret) {
				t.Fatal("lease leak", e)
			}
			switch mode {
			case "handoff":
				if starts+sends+releases != 0 || out["outcome"] != "not-issued" || out["terminal_access"] != "observe" {
					t.Fatal("operator control bypassed")
				}
			case "lost":
				if starts != 1 || sends+releases != 0 || out["outcome"] != "unknown" || out["request_id"] != request {
					t.Fatal("unknown outcome retried")
				}
			default:
				if starts != 1 || releases != 1 || out["outcome"] != "observed" || out["exit_code"] != 0 || out["stdout"] != "done" || mode == "not-issued" && sends != 1 {
					t.Fatalf("receipt mismatch %v", out)
				}
			}
		})
	}
}
func TestAgentTerminalScopeAndHandoff(t *testing.T) {
	b := Board{Actor: "device-agent/" + NewID(), Serial: "sample", ConnectionID: "conn", Key: "key", Commands: true, ShareTerminal: true}
	owner, revision := "web", 1
	b.Request = func(ctx context.Context, path string, v Object, post bool) (Object, error) {
		state := Object{"controller": Object{"actor": owner, "client_id": "abcdef123456"}, "control_revision": revision}
		if owner == b.Actor {
			state["controller"] = Object{"actor": owner}
		}
		switch path {
		case "/api/devices":
			return Object{"devices": []Object{{"key": b.Key, "connection_id": b.ConnectionID, "serial": b.Serial, "alive": true}, {"key": "other", "serial": "ungranted", "alive": true}}}, nil
		case "/api/sessions":
			return Object{"sessions": []Object{{"sid": "ssh123", "kind": "ssh", "alive": true, "terminal_state": state}}}, nil
		case "/api/session":
			return Object{"key": b.Key, "sid": "ssh123", "alive": true, "terminal_state": state, "off": 4, "start_off": 0, "head_off": 4, "data_b64": base64.StdEncoding.EncodeToString([]byte("test"))}, nil
		case "/api/session-takeover":
			if v["control_revision"] != revision {
				t.Fatal("stale revision")
			}
			owner = b.Actor
			revision++
			return nil, fail(503, "lost response")
		case "/api/session-release":
			if owner != b.Actor || v["control_revision"] != revision {
				t.Fatal("foreign release")
			}
			owner = "web"
			return Object{}, nil
		}
		t.Fatal("unexpected request", path)
		return nil, nil
	}
	ctx := t.Context()
	all, e := b.Call(ctx, "list_devices", nil)
	if e != nil || all["total"] != 1 {
		t.Fatal("cross-device listing")
	}
	tail, e := b.Call(ctx, "read_shared_terminal", Object{"session_id": "serial"})
	if e != nil || tail["error"] == nil {
		t.Fatal("serial opt-in")
	}
	tail, e = b.Call(ctx, "read_shared_terminal", Object{"session_id": "ssh123"})
	if e != nil || tail["output"] != "test" || tail["terminal_access"] != "observe" || obj(tail["controller"])["client"] != "123456" {
		t.Fatal("terminal visibility", e)
	}
	args := Object{"session_id": "ssh123", "action": "claim"}
	r, e := b.Call(ctx, "manage_terminal_input", args)
	if e != nil || r["error"] == nil {
		t.Fatal("missing reason")
	}
	args["reason"] = "inspect"
	r, e = b.Call(ctx, "manage_terminal_input", args)
	if e != nil || r["confirmation"] != "observed" || r["terminal_access"] != "write" {
		t.Fatal("claim recovery", e)
	}
	b.ReturnInputs(ctx)
	if owner != "web" {
		t.Fatal("control not returned")
	}
	b.Check = func(context.Context) error { return fail(403, "revoked") }
	if _, e = b.Call(ctx, "read_shared_terminal", nil); !statusIs(e, 403) {
		t.Fatal("revoked credential reused")
	}
}

func TestPortCommandGuards(t *testing.T) {
	for _, mode := range []string{"sent", "pending", "reconnected", "identified", "busy", "revoked", "cancelled", "lost", "partial", "wrong-key", "locked", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			b := Board{Actor: "device-agent/" + NewID(), Key: "port", ConnectionID: "link", Commands: mode != "disabled"}
			sends, checks := 0, 0
			b.Check = func(context.Context) error {
				checks++
				if mode == "revoked" && checks > 1 {
					return fail(403, "revoked")
				}
				return nil
			}
			b.Request = func(_ context.Context, path string, d Object, post bool) (Object, error) {
				if path == "/api/devices" && !post {
					row := Object{"key": b.Key, "connection_id": b.ConnectionID, "management_mode": "port", "serial": "", "alive": true}
					switch mode {
					case "pending":
						row["management_mode"] = "board"
					case "reconnected":
						row["connection_id"] = "replacement"
					case "identified":
						row["serial"] = "board"
					case "busy":
						row["input_owner"] = Object{"actor": "web"}
					case "cancelled":
						cancel()
					}
					return Object{"devices": []Object{row}}, nil
				}
				if path != "/api/session-send" || !post || d["key"] != b.Key || d["connection_id"] != b.ConnectionID || d["serial"] != "" || d["sid"] != "serial" || d["data"] != "version\r" {
					t.Fatal("unexpected request", path, d)
				}
				sends++
				reply := Object{"key": b.Key, "ok": true, "written": 8}
				switch mode {
				case "lost":
					return nil, fail(503, "lost")
				case "locked":
					return nil, fail(423, "busy")
				case "partial":
					reply["written"] = 1
				case "wrong-key":
					reply["key"] = "other"
				}
				return reply, nil
			}
			send := func() Object {
				out, e := b.Call(ctx, "run_board_command", Object{"command": "version", "channel": "serial"})
				if e != nil {
					t.Fatal(e)
				}
				return out
			}
			out := send()
			switch mode {
			case "sent":
				if sends != 1 || out["outcome"] != "acknowledged" || out["written"] != 8 || out["exit_code"] != nil || out["output"] != nil {
					t.Fatal(out)
				}
				for _, args := range []Object{{"command": "version", "channel": "ssh"}, {"command": "version", "channel": "adb"}, {"command": "version\nhelp"}, {"command": "version\r"}} {
					if v := b.command(ctx, args); v["outcome"] != "not-issued" || sends != 1 {
						t.Fatal(v)
					}
				}
			case "lost", "partial", "wrong-key":
				if out["outcome"] != "unknown" || send()["outcome"] != "not-issued" || sends != 1 {
					t.Fatal(out, sends)
				}
			case "locked":
				if sends != 1 || out["outcome"] != "not-issued" {
					t.Fatal(out)
				}
			default:
				if sends != 0 || out["outcome"] != "not-issued" {
					t.Fatal(mode, out)
				}
			}
		})
	}
}
