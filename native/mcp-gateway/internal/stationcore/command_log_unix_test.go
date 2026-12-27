//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationtask"
)

type delayedCase struct {
	*simulatedCommand
	ready  chan struct{}
	resume chan struct{}
}

const caseStart = "阶段一\n"

func (s *delayedCase) Run(ctx context.Context, script string, _ io.Reader, out, stderr io.Writer) (int, error) {
	s.count.Add(1)
	marker := regexp.MustCompile(`DECKLAB-ADB-[0-9a-f]{24}`).FindString(script)
	io.WriteString(out, caseStart)
	io.WriteString(stderr, "warning\n")
	close(s.ready)
	select {
	case <-s.resume:
	case <-ctx.Done():
		return -1, ctx.Err()
	}
	io.WriteString(out, strings.Repeat("中", commandPageSize/2))
	fmt.Fprintf(out, "\x1e%s:", marker)
	io.WriteString(out, "7\n")
	return 0, nil
}

func commandBytes(t *testing.T, reply object, name string) string {
	t.Helper()
	page := child(child(reply, "command_output"), name)
	data, e := base64.StdEncoding.DecodeString(text(page, "data"))
	if e != nil || page["incomplete"] != false {
		t.Fatal("invalid command page", e)
	}
	return string(data)
}

func TestTitanXCommandLog(t *testing.T) {
	for _, session := range []bool{false, true} {
		t.Run(fmt.Sprintf("session=%t", session), func(t *testing.T) { testTitanXCommandLog(t, session) })
	}
}

func testTitanXCommandLog(t *testing.T, session bool) {
	f := apiStation(t, false)
	channel := &delayedCase{simulatedCommand: &simulatedCommand{}, ready: make(chan struct{}), resume: make(chan struct{})}
	f.s.config.ADB = channel.client()
	f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return channel, nil }
	args := f.serialArgs(t)
	args["kind"], args["timeout"] = "adb-command", 15
	if session {
		args["command_session"] = true
	}
	args["titanx"] = object{"job_id": "job-1", "command_id": "command-1", "round": 1, "case_code": "TC-1"}
	id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	select {
	case <-channel.ready:
	case <-time.After(5 * time.Second):
		t.Fatal("not issued")
	}
	url := "task?id=" + id + "&stdout_offset="
	live := f.call(t, url+"0", nil, 200)
	if child(live, "task")["state"] != "running" || commandBytes(t, live, "stdout") != caseStart || commandBytes(t, live, "stderr") != "warning\n" {
		t.Fatal("live command output")
	}
	f.call(t, url+"-1", nil, 400)
	f.call(t, url+"0&serial=OTHER", nil, 404)
	close(channel.resume)
	row := f.waitJob(t, id)
	if (row["command_session_id"] != nil) != session {
		t.Fatal("wrong session binding")
	}
	receipt := child(child(row, "result"), "adb_receipt")
	if row["state"] != "completed" || receipt["exit_code"] != float64(7) || len(text(receipt, "stdout_artifact_id")) != 24 || receipt["stderr_artifact_id"] != nil {
		t.Fatal("archive or exit lost", row["error"], receipt["state"])
	}
	// The original team round looks up evidence using the individual
	// command ID even when the archived output shares a session target.
	for _, round := range []int{1, 2} {
		got, err := f.s.registry.Evidence(t.Context(), stationtask.TeamEvidence{
			Action: "receipts", Serial: f.a.serial(), Kind: "adb-command", JobID: "job-1", CaseCode: "TC-1", Round: round,
		})
		if err != nil || got.Receipts == nil || len(*got.Receipts) != 2-round {
			t.Fatal("team round visibility", round, err)
		}
		if round == 1 {
			item := (*got.Receipts)[0]
			if item.ID != id || item.CommandID == nil || *item.CommandID != "command-1" || item.ExitCode == nil || *item.ExitCode != 7 {
				t.Fatal("wrong evidence for original team command")
			}
		}
	}
	var data string
	for {
		reply := f.call(t, url+fmt.Sprint(len(data)), nil, 200)
		part := commandBytes(t, reply, "stdout")
		if part == "" || len(part) > commandPageSize || len(data) > commandLogLimit {
			t.Fatal("invalid output boundary")
		}
		data += part
		if child(child(reply, "command_output"), "stdout")["more"] != true {
			break
		}
	}
	if data != caseStart+strings.Repeat("中", commandPageSize/2) || channel.count.Load() != 1 {
		t.Fatal("cursor split, leaked transport frame or duplicate command", len(data))
	}
	if end := f.call(t, "task?request_id="+text(args, "request_id")+"&stderr_offset=8", nil, 200); commandBytes(t, end, "stderr") != "" {
		t.Fatal("stderr replay")
	}
}

func TestTitanXOutputFraming(t *testing.T) {
	log := &commandLog{}
	log.stdout.append([]byte("before\x1eDECK"))
	if string(log.stdout.live(0, true)["data"].([]byte)) != "before" {
		t.Fatal("partial transport frame")
	}
	l := &commandLog{}
	observe := l.serialObserver("rc")
	data := "unrelated\r\n__SD_B_frame__\r\nfirst\r\nsecond\r\n__DECKLAB_SERIAL_RC_rc__:2\r\n\r\n__SD_E_frame__\r\nother\r\n"
	for i := range data {
		observe([]byte(data[:i+1]), "frame")
	}
	if string(l.stdout.data) != "first\nsecond" {
		t.Fatal("invalid serial output")
	}
	l.stdout.append(make([]byte, commandLogLimit+512))
	receipt := object{}
	l.seal(nil, receipt)
	if receipt["stdout_incomplete"] != true || len(l.stdout.data) > commandLogLimit+128 {
		t.Fatal("silent output loss")
	}
}
