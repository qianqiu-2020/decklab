//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// A private input may have a receipt, but its contents and the intermediate
// frame must never appear in the business trace.
type promptTrace struct {
	Chats
	steps []Object
	saved []string
}

func (p *promptTrace) Event(_ context.Context, _ string, event Object) error {
	p.steps = append(p.steps, event)
	return nil
}

func (p *promptTrace) SaveFrame(_ context.Context, _ string, frame Object, _ string) (bool, error) {
	p.saved = append(p.saved, str(frame, "id"))
	return true, nil
}

func TestSystemPromptOnlyOnPreparedDesktop(t *testing.T) {
	for _, name := range []string{"ok", "manual", "wrong-user", "changed-boot", "changed-session", "not-usb", "locked",
		"no-helper", "changed-helper", "not-empty", "focus-lost", "helper-replaced", "input-lost", "still-open", "relocked"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			b := &testDesktop{simulation: simulate(t), desktop: "no"}
			b.secret = TestUser
			a, _ := b.bind(ctx)
			a.proof = b.proof
			a.usb = &usbDesktop{serial: "example-board", connection: "current", boot: sequenceBoot}
			probes := 0
			a.Request = func(ctx context.Context, path string, d Object, post bool) (Object, error) {
				m, err := b.request(ctx, path, d, post)
				if path == "/api/desktop/reserved-input" && name == "input-lost" {
					return nil, problem(503, "simulated lost reply")
				}
				if path != "/api/task-start" || err != nil {
					return m, err
				}
				c := str(d, "command")
				o := obj(obj(obj(m, "task"), "result"), "adb_receipt")
				switch {
				case strings.Contains(c, "ListCachedUsers"):
					return m, nil
				case strings.Contains(c, "echo closed"):
					o["stdout"] = "closed\n"
					if name == "still-open" {
						o["stdout"] = ""
					}
					if name == "relocked" {
						b.desktop = "yes"
					}
				case strings.Contains(c, promptHelper):
					probes++
					o["stdout"] = "124 221 22789\n"
					if name == "no-helper" {
						o["exit_code"] = 1
					} else if name == "changed-helper" && probes == 2 || name == "helper-replaced" && probes == 3 {
						o["stdout"] = "124 221 22790\n"
					}
				case strings.Contains(c, promptField("124")):
					o["stdout"] = "empty\n"
					if b.secrets != 0 || name == "not-empty" {
						o["stdout"] = "filled\n"
					}
					if b.secrets != 0 && name == "focus-lost" {
						o["exit_code"] = 1
					}
				default:
					t.Fatal("unexpected command")
				}
				return m, nil
			}
			d := a.newDesktop("example-board", "interact", "", false, nil)
			if err := d.OpenReserved(ctx, false, true); err != nil {
				t.Fatal(err)
			}
			trace := &promptTrace{}
			l := loginRun{ctx: ctx, desktopIdentity: desktopIdentity{sequenceBoot, "g2"}, desktop: d, user: TestUser, password: b.secret,
				uid: "1001", chats: trace, initialUser: true, origin: &loginOrigin{boot: sequenceBoot, uid: "1001"},
				backend: &fixtureBoard{backend: a, record: Object{}, checkpoint: func() error { return nil }}}
			session := d.SessionID
			want := 0
			switch name {
			case "manual":
				l.initialUser = false
			case "wrong-user":
				l.user = "other"
			case "changed-boot":
				l.origin.boot = "other"
			case "changed-session":
				session = "other"
			case "not-usb":
				d.Connection["transport"] = "tcp"
			case "locked":
				b.desktop = "yes"
			case "focus-lost", "helper-replaced", "input-lost":
				want = 1
			case "ok", "still-open", "relocked":
				want = 2
			}
			err := l.confirmPrompt(ctx, uid(), session)
			if (err == nil) != (name == "ok") || b.inputs != want || b.secrets != min(1, want) {
				t.Fatalf("inputs=%d secrets=%d expected inputs=%d err=%v", b.inputs, b.secrets, want, err)
			}
			encoded, _ := json.Marshal(trace.steps)
			if strings.Contains(string(encoded), TestUser) || len(trace.saved) > 1 || len(trace.saved) == 1 && trace.saved[0] != "frame-1" {
				t.Fatal("private input leaked")
			}
			if name == "ok" && (len(trace.steps) != 3 || trace.steps[1]["tool"] != "login_secret" || trace.steps[2]["tool"] != "login_submit") {
				t.Fatal("missing private input receipts")
			}
			for _, step := range trace.steps {
				if step["tool"] == "login_secret" || step["tool"] == "login_submit" {
					if has(step, "input") || has(step, "shortcut") || str(step, "request_id") == "" || (step["outcome"] == "acknowledged") != (name != "input-lost") {
						t.Fatal("private executor event was lost or counted as a case input")
					}
				}
			}
			if name == "input-lost" && !d.InputUnconfirmed {
				t.Fatal("unknown outcome was lost")
			}
		})
	}
}
