//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
)

func TestWirelessScriptPreviewBeforeTruncation(t *testing.T) {
	prefix := strings.Repeat("# sample\n", 8000)
	if preview := commandPreview([]byte(prefix)); preview != prefix[:65536] {
		t.Fatal("ordinary script preview changed")
	}
	if commandPreview([]byte(prefix+"nmcli d wifi connect sample password fixture")) != stationshell.HiddenWirelessCommand {
		t.Fatal("credential beyond preview limit missed")
	}
}

func TestWirelessWindowsFollowOriginalSerialAndFinishTime(t *testing.T) {
	f := apiStation(t, false)
	db, err := openFixtureRegistry(f.s)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Synthetic pre-upgrade receipts in the test database. Recovery can
	// update a task much later than the command that caused the echo.
	for _, tc := range []struct {
		serial, command, state string
		start, finish          float64
	}{
		{"BOARD-1", "nmcli d wifi connect demo password example", "failed", 101.5, 102.8},
		{"BOARD-2", "nmcli d wifi connect demo password example", "completed", 104, 106},
		{"BOARD-1", "nmcli device status", "completed", 107, 108},
		{"BOARD-1", stationshell.HiddenWirelessCommand, "running", 120, 0},
	} {
		receipt := object{"command": tc.command}
		if tc.finish != 0 {
			receipt["finished_at"] = tc.finish
		}
		raw, _ := json.Marshal(object{"serial_receipt": receipt})
		id := randomID()
		if _, err := db.Exec(`INSERT INTO tasks(id,kind,actor,client_id,state,progress,result,error,created,updated)
			VALUES(?,'serial-command','web','test',?,'{}',?,'',?,125)`, id, tc.state, string(raw), tc.start); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO task_targets(task_id,serial,connection_id) VALUES(?,?,?)", id, tc.serial, randomID()); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		from, to float64
		want     [][2]float64
	}{
		{100, 101, [][2]float64{{101.5, 102.8}}},
		{103, 115, nil},
		{126, 130, [][2]float64{{120, 130}}},
	} {
		spans, e := f.s.registry.PrivateSerialWindows(t.Context(), "BOARD-1", test.from, test.to)
		if e != nil || !slices.Equal(spans, test.want) {
			t.Fatal("unexpected sensitive spans", spans, e)
		}
	}
}

func TestWirelessCommandReceipts(t *testing.T) {
	for _, mode := range []string{"adb", "ssh", "serial", "session-adb", "session-ssh", "session-serial"} {
		t.Run(mode, func(t *testing.T) {
			channel, grouped := strings.CutPrefix(mode, "session-")
			f := apiStation(t, false)
			secret := randomID() + " sample"
			command := "nmcli device wifi connect sample password \"" + secret + "\""
			checked := func(data any) {
				t.Helper()
				raw, err := json.Marshal(data)
				if err != nil || strings.Contains(string(raw), secret) {
					t.Fatal("private data in public receipt", err)
				}
			}
			args := f.serialArgs(t)
			args["kind"], args["command"], args["timeout"] = channel+"-command", command, 10
			if grouped {
				args["command_session"] = true
			}
			args["titanx"] = object{"job_id": "job-1", "command_id": "step", "round": 1, "case_code": "TC-1"}
			issued, finish := make(chan string, 1), make(chan struct{})
			remote := remoteSample{func(script string, out io.Writer) error {
				marker := regexp.MustCompile("DECKLAB-(?:ADB|SSH)-[0-9a-f]{24}").FindString(script)
				io.WriteString(out, strings.Repeat(secret, 160)+"\n")
				issued <- script
				select {
				case <-finish:
				case <-time.After(5 * time.Second):
					return context.DeadlineExceeded
				}
				_, e := fmt.Fprintf(out, "\x1e%s:7\n", marker)
				return e
			}, "native-adb-shell-v2"}
			adb := (&simulatedCommand{}).client()
			adb.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) {
				if channel == "ssh" {
					return remoteSample{func(_ string, w io.Writer) error {
						_, e := io.WriteString(w, "serial=BOARD-1\nboot_id="+sampleBoot+"\nssh-ed25519 synthetic\n")
						return e
					}, "native-adb-shell-v2"}, nil
				}
				return remote, nil
			}
			f.s.config.ADB = adb
			if channel == "ssh" {
				f.v.feed(t, "Debian GNU/Linux 13 fixture\r\n")
				awaitBytes(t, f.a, "Debian GNU/Linux 13 fixture\r\n")
				f.ip()
				args["ssh_login"] = object{"user": "fixture", "password": randomID()}
				f.s.config.OpenSSH = func(context.Context, stationadb.SSHOptions, string) (stationadb.Channel, error) {
					remote.engine = "native-ssh-exec"
					return remote, nil
				}
			}
			reply := f.call(t, "task-start", args, 202)
			checked(reply)
			id := text(child(reply, "task"), "id")
			var frame, rc string
			if channel == "serial" {
				f.readWire(t, id, "\r")
				f.v.feed(t, "\r\nroot@fixture:~# ")
				wire := f.readWire(t, id, "}\r")
				issued <- wire
				begin := regexp.MustCompile("__SD_B_' '([0-9a-f]{24})__").FindStringSubmatch(wire)
				exit := regexp.MustCompile("__DECKLAB_SERIAL_RC_' '([0-9a-f]{24})__").FindStringSubmatch(wire)
				if len(begin) != 2 || len(exit) != 2 {
					t.Fatal("missing UART frame")
				}
				frame, rc = begin[1], exit[1]
				f.v.feed(t, "__SD_B_"+frame+"__\r\n"+secret+"\r\n")
			}
			select {
			case data := <-issued:
				if !strings.Contains(data, command) {
					t.Fatal("transport command changed")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("command not issued")
			}
			lookup := "task?request_id=" + text(args, "request_id") + "&stdout_offset=0&stderr_offset=0"
			checkPage := func() {
				t.Helper()
				page := f.call(t, lookup, nil, 200)
				checked(page)
				for _, name := range []string{"stdout", "stderr"} {
					if commandBytes(t, page, name) != "" {
						t.Fatal("echo in command output")
					}
				}
			}
			checkPage()
			close(finish)
			if channel == "serial" {
				f.v.feed(t, "__DECKLAB_SERIAL_RC_"+rc+"__:7\r\n\r\n__SD_E_"+frame+"__\r\n# ")
			}
			row := f.waitJob(t, id)
			checked(row)
			receipt := child(child(row, "result"), channel+"_receipt")
			if row["state"] != "completed" || row["outcome"] != "observed" || receipt["exit_code"] != float64(7) ||
				receipt["command_redacted"] != true || receipt["output_redacted"] != true ||
				len(text(receipt, "command_hmac")) != 64 || receipt["stdout_artifact_id"] != nil {
				t.Fatal("receipt lost exit or protection", row["state"], row["outcome"])
			}
			checkPage()
			checked(f.call(t, "tasks?serial=BOARD-1", nil, 200))
			replay := f.call(t, "task-start", args, 202)
			checked(replay)
			if child(replay, "task")["id"] != id {
				t.Fatal("duplicate command")
			}
			args["command"] = command + " "
			f.call(t, "task-start", args, 409)
			db, e := openFixtureRegistry(f.s)
			if e != nil {
				t.Fatal(e)
			}
			defer db.Close()
			var stored string
			query := "SELECT result FROM tasks WHERE id=?"
			if grouped {
				query = "SELECT result FROM command_steps WHERE id=?"
				parent := text(child(reply, "task"), "command_session_id")
				checked(f.call(t, "task?id="+parent+"&commands_after=0", nil, 200))
			}
			if err := db.QueryRow(query, id).Scan(&stored); err != nil || strings.Contains(stored, secret) {
				t.Fatal("private data in journal", err)
			}
			// An echoed argument can occupy its own UART line, outside the
			// line containing the original network command.
			if channel == "serial" {
				window := f.call(t, "logs?key="+f.a.key()+"&serial=BOARD-1&task_window="+id, nil, 200)
				checked(window)
				if !strings.Contains(text(window, "data"), stationshell.HiddenWirelessCommand) {
					t.Fatal("missing filtered command window")
				}
			}
			now := time.Now()
			round := object{"job_id": "job-1", "round": 1, "started_at": now.Add(-5 * time.Second).Format(time.DateTime), "ended_at": now.Format(time.DateTime)}
			evidence, e := f.s.teamRound(request{ctx: t.Context(), actor: "web", owner: true}, view{f.a, f.a.board},
				&stationtask.TaskReceipt{ID: randomID(), Created: float64(now.Unix() - 6), Updated: float64(now.Unix())}, object{"case_code": "TC-1"}, round, 1)
			if e != nil {
				t.Fatal(e)
			}
			checked(evidence)
			if channel == "serial" && !strings.Contains(text(child(evidence, "serial"), "data"), stationshell.HiddenWirelessCommand) {
				t.Fatal("missing filtered round preview")
			}
			steps := evidence["commands"].([]object)
			if len(steps) != 1 || steps[0]["phase"] != "network" || steps[0]["command_redacted"] != true || steps[0]["id"] != id {
				t.Fatal("missing scoped network preparation")
			}
			f.expect(t, "")
		})
	}
}
