//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationapi"
)

type recipeCommand struct {
	count   atomic.Int32
	pause   chan struct{}
	started chan struct{}
}

func (c *recipeCommand) Engine() string { return "native-adb-shell-v2" }
func (c *recipeCommand) Close() error   { return nil }
func (c *recipeCommand) Run(ctx context.Context, script string, in io.Reader, out, stderr io.Writer) (int, error) {
	if c.count.Add(1) == 1 && c.pause != nil {
		close(c.started)
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-c.pause:
		}
	}
	marker := regexp.MustCompile(`DECKLAB-ADB-[0-9a-f]{24}`).FindString(script)
	fmt.Fprintf(out, "sample\n\x1e%s:0\n", marker)
	return 0, nil
}

func TestPlanAcrossWebAndCollector(t *testing.T) {
	for _, mode := range []string{"web", "device", "all", "multiple", "local", "cancel", "serial", "lost-before-open", "lost-during-open", "reboot", "swapped", "expired", "offline", "revised", "duplicate", "cross-board"} {
		t.Run(mode, func(t *testing.T) {
			channel := newCaseFixture(t, "")
			f := channel.f
			store, server, secret, exec := taskWeb(t, f)
			client, err := stationapi.Local(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			board := stationapi.Attachment{Serial: f.a.serial(), Connection: f.a.id, Key: f.a.key()}
			cmd := new(recipeCommand)
			if mode == "cancel" || mode == "expired" {
				cmd.started = make(chan struct{})
				cmd.pause = make(chan struct{})
			}
			if mode != "local" {
				mock := &simulatedCommand{mode: mode}
				adb := mock.client()
				adb.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) {
					if mode == "lost-during-open" {
						return nil, stationadb.ErrListing
					}
					return cmd, nil
				}
				if mode == "lost-before-open" {
					listing := adb.Listing
					adb.Listing = func(ctx context.Context) (string, error) {
						if mock.probes.Load() > 0 {
							return "", nil
						}
						return listing(ctx)
					}
				}
				if mode == "swapped" {
					identify := adb.Identify
					adb.Identify = func(ctx context.Context, id string) (stationadb.Device, error) {
						device, err := identify(ctx, id)
						if mock.probes.Load() > 1 {
							device.Serial = "BOARD-2"
						}
						return device, err
					}
				}
				if mode == "offline" || mode == "serial" {
					adb.Listing = func(context.Context) (string, error) { return "", nil }
				}
				f.s.config.ADB = adb
			}
			caller := "mcpc-0123456789abcdef"
			s := client.Session("Bearer "+secret, "web", caller)
			token := func(scope, role, sn string) *stationapi.Session {
				proof, _, err := store.Issue(t.Context(), stationaccess.GrantRequest{Name: "cases", Role: role, Scope: scope, Serial: sn, Key: board.Key, Connection: board.Connection})
				if err != nil {
					t.Fatal(err)
				}
				v := client.Session("Bearer "+proof, "decklab-mcp", caller)
				v.CaseMaintainer = true // Server must enforce the boundary independently.
				return v
			}
			commands := []object{{"command": "echo sample"}}
			if mode == "multiple" {
				commands = append(commands, object{"command": "echo sample again"})
			}
			item := child(f.call(t, "board-test-cases", object{"name": "portable", "timeout": 15, "commands": commands}, 200), "case")
			step := stationapi.CaseStep{Kind: "shell", CaseID: text(item, "id"), Revision: 1, Channels: []string{"adb"}}
			uart := mode == "serial" || mode == "lost-before-open" || mode == "lost-during-open"
			if uart || mode == "reboot" || mode == "swapped" {
				step.Channels = []string{"adb", "serial"}
			}
			if mode == "serial" {
				step.Channels = nil
			}
			if mode == "local" {
				step.Kind = "local"
				step.Channels = nil
			}
			plan := stationapi.CasePlan{Name: "two steps", Steps: []stationapi.CaseStep{step, step}}
			args := object{"plan": plan, "connection_id": board.Connection}
			if _, err := s.Post(t.Context(), board, "/api/case-plan-journal", object{"action": "start", "plan": plan}); err == nil {
				t.Fatal("private route exposed")
			}
			if mode == "device" || mode == "all" {
				s = token(mode, "maintainer", board.Serial)
			}
			if mode == "cross-board" {
				for _, v := range []*stationapi.Session{token("device", "maintainer", "other"), token("connection", "maintainer", board.Serial), token("all", "operator", board.Serial)} {
					if _, err := v.Case(t.Context(), board, "run_test_plan", args); err == nil {
						t.Fatal("scope widened")
					}
				}
				return
			}
			review, err := s.Case(t.Context(), board, "run_test_plan", args)
			if err != nil || cmd.count.Load() != 0 || channel.posts.Load() != 0 {
				t.Fatalf("preview: %v", err)
			}
			if mode == "revised" {
				f.call(t, "board-test-cases", object{"id": step.CaseID, "revision": 1, "name": "new", "timeout": 60, "commands": []object{{"command": "new"}}}, 200)
			}
			args["review"], args["request_id"], args["action"] = review["review"], "sample-request", "start"
			ack, err := s.Case(t.Context(), board, "run_test_plan", args)
			if mode == "revised" {
				if err == nil || cmd.count.Load() != 0 {
					t.Fatal("stale definition executed")
				}
				return
			}
			if err != nil {
				t.Fatalf("admission: %v", err)
			}
			id := text(ack, "task_id")
			if uart {
				if probe := f.readWire(t, id, "\r"); probe != "\r" {
					t.Fatal("unexpected probe", probe)
				}
				f.v.feed(t, "\r\n# ")
				for range plan.Steps {
					serialCaseReply(t, f, f.v, id, "echo sample", "sample", 0)
				}
			}
			if cmd.pause != nil {
				select {
				case <-cmd.started:
					if mode == "expired" {
						exec("UPDATE tasks SET updated=0 WHERE id=?", id)
						if err := f.s.registry.ExpirePlans(t.Context()); err != nil {
							t.Error(err)
						}
					} else if _, err := s.Post(t.Context(), board, "/api/task-cancel", object{"id": id}); err != nil {
						t.Error(err)
					}
				case <-time.After(3 * time.Second):
					task := f.call(t, "task?id="+id, nil, 200)
					t.Errorf("command not issued: %v", task)
				}
				close(cmd.pause)
			}
			if mode == "duplicate" {
				replay, e := s.Case(t.Context(), board, "run_test_plan", args)
				if e != nil || replay["task_id"] != id || replay["replayed"] != true {
					t.Fatal("replay", replay, e)
				}
				args["request_id"] = "another-request"
				if _, e = s.Case(t.Context(), board, "run_test_plan", args); e == nil {
					t.Fatal("second parent admitted")
				}
			}
			task, e := s.GetTask(t.Context(), board, object{"request_id": "sample-request", "until": "terminal", "wait_seconds": json.Number("8")})
			if e != nil {
				t.Fatal(e)
			}
			saved := child(task, "task")
			want, n := "completed", int32(2)
			switch mode {
			case "multiple":
				n = 4
				report, _ := child(saved, "result")["report"].([]any)
				if len(report) != 2 {
					t.Fatal("missing report", saved)
				}
				var first string
				for _, step := range report {
					row, _ := step.(object)
					items, _ := row["attempts"].([]any)
					if len(items) != 2 {
						t.Fatal("missing attempts", row)
					}
					session := text(items[0].(object), "command_session_id")
					if session == "" || session == first || session != text(items[1].(object), "command_session_id") {
						t.Fatal("command history did not follow step lease", items)
					}
					first = session
					view, err := s.GetTask(t.Context(), board, object{"task_id": session, "commands_after": json.Number("0")})
					if err != nil || child(view, "task")["state"] != "completed" || fmt.Sprint(child(view, "command_page")["next_after"]) != "2" {
						t.Fatal("incomplete session history", view, err)
					}
				}
			case "cancel":
				want, n = "cancelled", 1
			case "expired":
				want, n = "interrupted", 1
			case "offline", "reboot", "swapped":
				want, n = "failed", 0
				if child(saved, "progress")["degraded"] == true {
					t.Error("identity change allowed fallback")
				}
			case "serial", "lost-before-open", "lost-during-open":
				want, n = "completed", 0
				if child(saved, "progress")["degraded"] != true {
					t.Error("missing fallback disclosure")
				}
			}
			if saved["state"] != want || saved["id"] != id || cmd.count.Load()+channel.posts.Load() != n || child(saved, "result")["case_plan"] == nil {
				t.Fatalf("attempts %d posts %d state %v result %v error %v", cmd.count.Load(), channel.posts.Load(), saved["state"], child(saved, "result"), saved["error"])
			}
			// Browser recovery accepts only the original parent and attachment,
			// even when looking up a lost submission by request ID.
			targets, _ := saved["targets"].([]any)
			serials, _ := saved["board_targets"].([]any)
			if saved["request_id"] != "sample-request" || len(targets) != 1 || len(serials) != 1 || serials[0] != board.Serial {
				t.Fatalf("missing plan identity: request=%v boards=%v targets=%v", saved["request_id"], serials, targets)
			}
			target, _ := targets[0].(object)
			if target["serial"] != board.Serial || target["connection_id"] != board.Connection {
				t.Fatalf("wrong plan target: %v", target)
			}
			b, _ := json.Marshal(saved)
			if strings.Contains(string(b), "echo sample") || strings.Contains(string(b), "execution_lease") {
				t.Error("unexpected command or proof in journal")
			}
			if mode == "offline" && !strings.Contains(string(b), "transport-unavailable") {
				t.Error(string(b))
			}
			compact, e := s.GetTask(t.Context(), board, object{"task_id": id, "compact": true, "until": "terminal", "wait_seconds": json.Number("45")})
			if e != nil || compact["id"] != id || compact["state"] != want || compact["phase"] != "case-plan" ||
				child(compact, "progress")["done"] != child(saved, "progress")["done"] || child(compact, "result")["case_name"] != "two steps" ||
				child(compact, "result")["case_plan"] != nil || child(compact, "result")["report"] != nil {
				t.Fatalf("compact plan progress: %v, %v", compact, e)
			}
			listing, e := s.ListTasks(t.Context(), board, object{"category": "cases"})
			if e != nil || !strings.Contains(fmt.Sprint(listing), id) {
				t.Fatal("missing history", listing, e)
			}
		})
	}
}
