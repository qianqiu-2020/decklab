//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func (f *apiFixture) identifyParams() object {
	return object{"kind": "identify", "request_id": randomID(), "key": f.a.key(), "serial": f.a.serial(), "connection_id": f.a.id, "client_id": "tab-a"}
}

func TestIdentifyPacesWireAndRechecksAttachment(t *testing.T) {
	f := pendingStation(t)
	line := strings.Repeat("0123456789", 18) + "\r"
	denied := fmt.Errorf("connection changed")
	var calls int
	c := console{ctx: t.Context(), a: f.a, verifyProbe: true, guard: func(context.Context) error {
		calls++
		// One open and one write have been authorized on the PTY.
		if calls > 2 {
			return denied
		}
		return nil
	}}
	if err := c.write(line); err != denied {
		t.Fatalf("expected a second guarded burst, got %v", err)
	}
	f.expect(t, line[:32])
	f.expect(t, "")

	// Regular input keeps its original write boundaries.
	calls = 0
	c.verifyProbe = false
	if err := c.write(line); err != nil {
		t.Fatal(err)
	}
	f.expect(t, line)
}

func (f *apiFixture) stagedProbe(t *testing.T, id string, damage bool) string {
	t.Helper()
	// Match stageProbe's deadline. The full probe includes the boot marker
	// and a lease check per UART burst, which can exceed 9s under -race.
	return f.stagedProbeTimeout(t, id, damage, 30*time.Second)
}
func (f *apiFixture) stagedProbeTimeout(t *testing.T, id string, damage bool, timeout time.Duration) string {
	t.Helper()
	wire := f.readWireTimeout(t, id, "\"$__decklab_command\"\r", timeout)
	lines := strings.Split(strings.TrimSuffix(wire, "\r"), "\r")
	m := regexp.MustCompile(`'__SD_CHECK_' '([0-9a-f]{24}__)' `).FindStringSubmatch(lines[len(lines)-1])
	if m == nil || strings.Contains(wire, "eval ") {
		t.Fatal("missing check before execution")
	}
	var payload strings.Builder
	prefix := "__decklab_command='"
	for _, line := range lines[:len(lines)-1] {
		if len(line) > 190 || !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, "'") {
			t.Fatal("invalid staging line")
		}
		payload.WriteString(line[len(prefix) : len(line)-1])
		prefix = "__decklab_command=${__decklab_command}'"
	}
	value := payload.String()
	if !strings.Contains(value, m[1]) {
		t.Fatal("missing frame nonce")
	}
	reply := value
	if damage {
		reply = value[:50] + "!" + value[51:]
	}
	f.v.feed(t, "\r\n__SD_CHECK_"+m[1]+":"+reply+"\r\n# ")
	if !damage && f.readWire(t, id, "unset __decklab_command\r") != stationshell.RunProbe+"\r" {
		t.Fatal("unexpected probe execution")
	}
	return value
}
func (f *apiFixture) sendProbe(t *testing.T, id, serial string) {
	t.Helper()
	if wire := f.readWire(t, id, "\r"); wire != "\r" {
		t.Fatal("expected initial newline", len(wire))
	}
	f.v.feed(t, "root@fixture:~# ")
	f.answerIdentityProbe(t, id, serial)
}
func (f *apiFixture) answerIdentityProbe(t *testing.T, id, serial string) {
	t.Helper()
	f.returnIdentity(t, f.stagedProbe(t, id, false), serial)
}

func (f *apiFixture) returnIdentity(t *testing.T, wire, serial string) {
	t.Helper()
	m := regexp.MustCompile(`[0-9a-f]{24}__`).FindString(wire)
	if m == "" || !strings.Contains(wire, "HOST=") || strings.Contains(wire, "BOOT_MARKER_STATUS=") {
		t.Fatal("unexpected identification script")
	}
	f.v.feed(t, fmt.Sprintf("\r\n__SD_B_%s\r\nHOST=demo\r\nSERIAL=%s\r\nMODEL=fixture\r\nSSHD=inactive\r\nIP=eth0 192.0.2.1/24\r\n__SD_E_%s\r\n# ", m, serial, m))
}

func TestIndependentSerialIdentificationQueue(t *testing.T) {
	for _, other := range []string{"BOARD-2", "BOARD-1"} {
		t.Run(other, func(t *testing.T) {
			f := pendingStation(t)
			v := virtualPort(t, f.s.config.Directory, "peer")
			if err := f.s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			ports := []*apiFixture{f, {f.s, v, f.s.ports["peer"], f.server, f.client}}
			var ids, requests []string
			check := func(task object, port *apiFixture, request string) {
				t.Helper()
				targets, _ := task["targets"].([]any)
				if task["kind"] != "identify" || task["request_id"] != request || len(targets) != 1 ||
					targets[0].(object)["connection_id"] != port.a.id {
					t.Fatal("identification receipt lost its original UART or request", task)
				}
			}
			// Both consoles must receive the prompt probe before either answers.
			for _, port := range ports {
				args := port.identifyParams()
				args["actor"] = "web"
				task := port.call(t, "task-start", args, 202)["task"].(object)
				check(task, port, text(args, "request_id"))
				ids = append(ids, text(task, "id"))
				requests = append(requests, text(args, "request_id"))
				if port.readWire(t, text(task, "id"), "\r") != "\r" {
					t.Fatal("unexpected serial operation")
				}
			}
			for _, port := range ports {
				port.v.feed(t, "root@fixture:~# ")
			}
			for i, serial := range []string{"BOARD-1", other} {
				port := ports[i]
				port.answerIdentityProbe(t, ids[i], serial)
				row := port.waitJob(t, ids[i])
				check(row, port, requests[i])
				recovered := port.call(t, "task?request_id="+requests[i]+"&connection_id="+port.a.id, nil, 200)["task"].(object)
				if recovered["id"] != ids[i] {
					t.Fatal("lookup returned another task")
				}
				if i == 1 && other == "BOARD-1" {
					if row["state"] != "failed" || port.a.serial() != "" || f.a.serial() != serial {
						t.Fatal("duplicated serial changed board ownership", row)
					}
				} else if row["state"] != "completed" || row["result"].(object)["serial"] != serial || port.a.serial() != serial {
					t.Fatal("identification failed", row)
				}
				port.expect(t, "")
			}
		})
	}
}

func TestIdentifyDamagedProbeHeldUntilExplicitRecovery(t *testing.T) {
	f := pendingStation(t)
	args := f.identifyParams()
	id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	f.readWire(t, id, "\r")
	f.v.feed(t, "root@fixture:~# ")
	f.stagedProbe(t, id, true)
	row := f.waitJob(t, id)
	if row["state"] != "failed" || row["outcome"] != "unknown" || row["result"].(object)["cleanup_confirmed"] != false {
		t.Fatal("uncertain probe was not retained", row["state"], row["outcome"])
	}
	f.expect(t, "")
	input := object{"key": f.a.key(), "connection_id": f.a.id, "sid": "serial", "client_id": "tab-a", "data": "\x03"}
	reply := f.call(t, "session-send", input, 423)
	if reply["blocking_task_id"] != id || reply["error"] != "UART identification requires recovery" {
		t.Fatal("missing pending UART recovery details", reply)
	}
	f.expect(t, "")
	f.call(t, "task-recovery", object{"id": id, "expected_updated": row["updated"], "process_stopped_confirmed": true, "reason": "fixture command was never executed"}, 200)
	f.expect(t, "")
	f.call(t, "session-send", input, 200)
	f.expect(t, "\x03")
}

func TestSwitchBlockedByFailedIdentify(t *testing.T) {
	f := apiStation(t, false)
	args := f.identifyParams()
	id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	f.readWire(t, id, "\r")
	f.v.feed(t, "root@fixture:~# ")
	f.stagedProbe(t, id, true)
	row := f.waitJob(t, id)
	if row["state"] != "failed" || row["outcome"] != "unknown" {
		t.Fatalf("unexpected probe result: %v", row["state"])
	}
	original := f.a.serial()
	blocked := f.call(t, "switch-mode", f.switchBody(), 423)
	if blocked["blocking_task_id"] != id || original == "" || f.a.serial() != original {
		t.Fatalf("missing original identification task %s: %v", id, blocked)
	}
	if _, ok := f.call(t, "health", nil, 200)["holds"]; ok {
		t.Fatal("normal health response exposed holds")
	}
	supportHolds := func() []object {
		t.Helper()
		req, err := http.NewRequest("GET", f.server.URL+"/api/health", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-DeckLab-Support-Holds", "1")
		resp, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var report struct{ Holds []object }
		if err := json.NewDecoder(resp.Body).Decode(&report); err != nil || report.Holds == nil {
			t.Fatalf("missing support holds: %d, %v", resp.StatusCode, err)
		}
		return report.Holds
	}
	if holds := supportHolds(); len(holds) != 1 || len(holds[0]) != 3 || holds[0]["id"] != id || holds[0]["kind"] != "identify" || holds[0]["state"] != "recovery" {
		t.Fatal("expected one sanitized recovery task", holds)
	}
	f.expect(t, "")
	f.call(t, "task-recovery", object{"id": id, "expected_updated": row["updated"], "process_stopped_confirmed": true, "reason": "fixture probe stopped"}, 200)
	if holds := supportHolds(); len(holds) != 0 {
		t.Fatal("stale support holds", holds)
	}
	f.expect(t, "")
	f.call(t, "switch-mode", f.switchBody(), 200)
	f.expect(t, "")
}

func TestIdentifyTransaction(t *testing.T) {
	for _, which := range []string{"pending", "known", "different", "occupied", "missing"} {
		t.Run(which, func(t *testing.T) {
			var f *apiFixture
			if which == "known" || which == "different" {
				f = apiStation(t, false)
			} else {
				f = pendingStation(t)
			}
			f.v.feed(t, "old line\r\n")
			awaitBytes(t, f.a, "old line\r\n")
			args := f.identifyParams()
			path := filepath.Join(f.s.config.Base, "logs", "BOARD-1")
			if which == "occupied" {
				if e := os.WriteFile(path, []byte("preserve"), 0600); e != nil {
					t.Fatal(e)
				}
			}
			serial := "BOARD-1"
			if which == "different" {
				serial = "BOARD-2"
			}
			if which == "missing" {
				serial = "unknown"
			}
			id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
			f.sendProbe(t, id, serial)
			row := f.waitJob(t, id)
			replay := f.call(t, "task-start", args, 202)["task"].(object)
			if replay["id"] != id {
				t.Fatal("request did not retain original id")
			}
			f.expect(t, "")
			if which == "pending" || which == "known" {
				delete(args, "kind")
				legacy := f.call(t, "identify", args, 200)
				if legacy["serial"] != serial || legacy["task_id"] != id {
					t.Fatal("did not reuse original request")
				}
				f.expect(t, "")
			}
			board := f.call(t, "devices", nil, 200)["devices"].([]any)[0].(object)
			result, _ := row["result"].(object)
			if which == "pending" || which == "known" {
				if row["state"] != "completed" || board["serial"] != serial || board["connection_id"] != f.a.id || board["hostname"] != "demo" {
					t.Fatal("identity failed", row["state"], row["error"], row["progress"], board["serial"])
				}
				if which == "pending" {
					paths, e := filepath.Glob(filepath.Join(path, "serial-"+f.a.id+"-*.log"))
					if e != nil || len(paths) != 1 {
						t.Fatal("missing pre-identification archive")
					}
					if b, e := os.ReadFile(paths[0]); e != nil || !strings.Contains(string(b), "old line") {
						t.Fatal("archive not committed")
					}
				}
				return
			}
			if row["state"] != "failed" || board["serial"] != args["serial"] {
				t.Fatal("accepted wrong identity")
			}
			if which == "different" && result["code"] != "identity-mismatch" {
				t.Fatal("missing mismatch", row["progress"])
			}
			if which == "occupied" {
				if b, e := os.ReadFile(path); e != nil || string(b) != "preserve" {
					t.Fatal("overwrote occupied archive")
				}
				q, e := f.s.registry.Directory(t.Context(), stationtask.DirectoryRequest{Action: "lookup", Serial: &serial})
				if e != nil || q.Record.Board != nil {
					t.Fatal("stored identity despite log conflict")
				}
			}
		})
	}
}

func TestIdentifyPendingCardReportsOriginalLeaseRecovery(t *testing.T) {
	f := pendingStation(t)
	old := randomID()
	_, err := f.s.registry.Identity(t.Context(), stationtask.IdentityRequest{Action: "bind", Serial: "BOARD-1",
		Path: "fixture-old", Device: "tty-old", ConnectionID: &old,
		Info: []byte(`{"serial":"BOARD-1","serial_source":"device-tree","identity_status":"confirmed"}`)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.s.registry.Lease(t.Context(), stationtask.LeaseRequest{Action: "claim", Serial: "BOARD-1", Actor: "web", ClientID: "old-tab", ConnectionID: old, TTL: 60})
	if err != nil {
		t.Fatal(err)
	}
	db, err := openFixtureRegistry(f.s)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("UPDATE board_input_owners SET state='recovery' WHERE serial='BOARD-1'"); err != nil {
		t.Fatal(err)
	}
	id := text(f.call(t, "task-start", f.identifyParams(), 202)["task"].(object), "id")
	f.sendProbe(t, id, "BOARD-1")
	row := f.waitJob(t, id)
	if row["state"] != "failed" || row["result"].(object)["code"] != "board-identity-lease-recovery" {
		t.Fatal("missing lease recovery result", row["error"])
	}
	for _, device := range f.call(t, "devices", nil, 200)["devices"].([]any) {
		d := device.(object)
		if d["connection_id"] == f.a.id && d["reported_serial"] == "BOARD-1" && text(d, "serial") == "" &&
			d["identity_error"] == row["error"] && strings.Contains(text(d, "identity_error"), "恢复执行占用") {
			return
		}
	}
	t.Fatal("pending card did not preserve the safe lease explanation")
}

func TestIdentifyExplicitAssociation(t *testing.T) {
	f := pendingStation(t)
	id := "BOARD-1"
	_, e := f.s.registry.Identity(t.Context(), stationtask.IdentityRequest{Action: "bind", Serial: id, Info: []byte(`{"serial":"BOARD-1","hostname":"demo","serial_source":"device-tree","identity_status":"confirmed"}`), Path: "path-old", Device: "tty-old"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.registry.Identity(t.Context(), stationtask.IdentityRequest{Action: "mark-conflict", Serial: id}); e != nil {
		t.Fatal(e)
	}
	args := f.identifyParams()
	task := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	f.sendProbe(t, task, id)
	first := f.waitJob(t, task)
	out, _ := first["result"].(object)
	offer, _ := out["identity_confirmation"].(object)
	if offer["serial"] != id || out["code"] != "identity-confirmation-required" || first["state"] != "failed" {
		t.Fatal("missing association prompt", out["code"], first["error"])
	}
	args["association"] = object{"serial": id, "nonce": offer["nonce"], "reason": "fixture confirmation"}
	args["request_id"], args["client_id"] = randomID(), "other-tab"
	f.call(t, "task-start", args, 409)
	f.expect(t, "")
	args["client_id"] = "tab-a"
	task = text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	// The already-established shell does not require a second login.
	f.v.feed(t, "\r\nroot@fixture:~# ")
	wire := f.stagedProbe(t, task, false)
	marker := regexp.MustCompile(`[0-9a-f]{24}__`).FindString(wire)
	f.v.feed(t, "__SD_B_"+marker+"\r\nHOST=demo\r\nSERIAL=BOARD-1\r\nMODEL=fixture\r\nSSHD=inactive\r\n__SD_E_"+marker+"\r\n# ")
	if row := f.waitJob(t, task); row["state"] != "completed" {
		t.Fatal("verified confirmation refused", row["error"])
	}
}
func TestIdentifyMarkerNoReplay(t *testing.T) {
	f := pendingStation(t)
	args := f.identifyParams()
	delete(args, "request_id")
	args["init_boot_marker"] = true
	id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	f.readWire(t, id, "\r")
	f.v.feed(t, "root@fixture:~# ")
	wire := f.stagedProbe(t, id, false)
	frame := regexp.MustCompile(`[0-9a-f]{24}__`).FindString(wire)
	marker := regexp.MustCompile(`boot-[0-9a-f-]{36}`).FindString(wire)
	if marker == "" || frame == "" {
		t.Fatal("missing marker metadata")
	}
	f.v.feed(t, "__SD_B_"+frame+"\r\nBOOT_MARKER_STATUS=created\r\nBOOT_MARKER_RECEIPT="+marker+"\r\nHOST=demo\r\nSERIAL=\r\nMODEL=fixture\r\nSSHD=inactive\r\nBOOT_MARKER="+marker+"\r\n__SD_E_"+frame+"\r\n# ")
	row := f.waitJob(t, id)
	if row["state"] != "completed" {
		t.Fatal("did not close marker", row["error"], row["progress"])
	}
	if replay := f.call(t, "task-start", args, 202)["task"].(object); replay["id"] != id {
		t.Fatal("changed id")
	}
	f.expect(t, "")
}

func TestIdentifyDisabledProbe(t *testing.T) {
	f := pendingStation(t)
	f.call(t, "probe-settings", object{"key": f.a.key(), "connection_id": f.a.id, "mode": "manual"}, 200)
	id := text(f.call(t, "task-start", f.identifyParams(), 202)["task"].(object), "id")
	job := f.waitJob(t, id)
	result, _ := job["result"].(object)
	if job["state"] != "failed" || job["outcome"] != "not-issued" || result["code"] != "probe-disabled" ||
		result["cleanup_confirmed"] != true || !strings.Contains(text(job, "error"), "已禁用设备识别") {
		t.Fatal(job)
	}
	f.expect(t, "")
}
