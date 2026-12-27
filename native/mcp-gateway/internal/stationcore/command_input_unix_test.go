//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationshell"
)

type inputTarget struct {
	sent atomic.Int32
	body []byte
	code int
}

func (t *inputTarget) Engine() string { return "native-adb-shell-v2" }
func (t *inputTarget) Close() error   { return nil }
func (t *inputTarget) Run(ctx context.Context, script string, in io.Reader, out, stderr io.Writer) (int, error) {
	t.sent.Add(1)
	if in == nil || strings.Contains(script, " </dev/null\n") {
		return -1, io.ErrUnexpectedEOF
	}
	data, err := io.ReadAll(in)
	if err != nil || !bytes.Equal(data, t.body) {
		return -1, io.ErrUnexpectedEOF
	}
	marker := regexp.MustCompile("DECKLAB-(SSH|ADB)-[0-9a-f]{24}").FindString(script)
	fmt.Fprintf(out, "read %d bytes\x1e%s:%d\n", len(data), marker, t.code)
	return 0, nil
}
func TestCommandInput(t *testing.T) {
	for _, transport := range []string{"adb", "ssh"} {
		for _, scenario := range []string{"ok", "exit", "corrupt", "preview", "wireless", "session-preview", "session-exit", "session-corrupt"} {
			t.Run(transport+"/"+scenario, func(t *testing.T) {
				mode, session := strings.CutPrefix(scenario, "session-")
				f := apiStation(t, false)
				f.ip()
				adb := (&simulatedCommand{}).client()
				f.s.config.ADB = adb
				target := &inputTarget{body: []byte("printf 'fixture'\n")}
				if mode == "exit" {
					target.code = 7
				}
				if transport == "ssh" {
					adb.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) {
						return remoteSample{func(_ string, out io.Writer) error {
							_, e := io.WriteString(out, "serial=BOARD-1\nboot_id="+sampleBoot+"\nssh-ed25519 synthetic\n")
							return e
						}, "native-adb-shell-v2"}, nil
					}
					f.s.config.OpenSSH = func(context.Context, stationadb.SSHOptions, string) (stationadb.Channel, error) { return target, nil }
				} else {
					adb.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return target, nil }
				}
				name := "sample.txt"
				if mode == "preview" || mode == "wireless" {
					name = "titanx-case-command"
				}
				if mode == "wireless" {
					// The placeholder can be longer than the original short command.
					target.body = []byte("nmcli -s")
				}
				rec := f.stageNamed(t, name, target.body)
				id := text(rec, "id")
				if mode == "corrupt" {
					data := bytes.Repeat([]byte{'x'}, len(target.body))
					if e := os.WriteFile(filepath.Join(f.s.config.Base, "transfers", id+".bin"), data, 0600); e != nil {
						t.Fatal(e)
					}
				}
				args := f.serialArgs(t)
				args["kind"], args["stdin_artifact"] = transport+"-command", id
				if session {
					args["command_session"] = true
				}
				if transport == "ssh" {
					args["ssh_login"] = object{"user": "fixture", "password": randomID()}
				}
				origin := object{"job_id": "job", "command_id": "step", "case_code": "basic", "round": -1}
				args["titanx"] = origin
				f.call(t, "task-start", args, 400)
				origin["round"] = 2
				task := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
				row := f.waitJob(t, task)
				if session {
					f.checkOnlySessionCommand(t, task, row)
				}
				result, _ := row["result"].(object)
				receipt, _ := result[transport+"_receipt"].(object)
				if mode == "corrupt" {
					if row["state"] != "failed" || target.sent.Load() != 0 {
						t.Fatal("dispatched changed bytes")
					}
				} else {
					if row["state"] != "completed" || target.sent.Load() != 1 || receipt["stdin_sha256"] != rec["sha256"] || receipt["exit_code"] != float64(target.code) {
						t.Fatal("lost receipt", row["state"], row["error"], receipt["state"])
					}
					if (mode == "preview") != (text(receipt, "script_preview") == string(target.body)) {
						t.Fatal("wrong script preview scope")
					}
					if mode == "wireless" && (receipt["script_preview"] != stationshell.HiddenWirelessCommand ||
						receipt["output_redacted"] != true || receipt["stdout"] != "" || receipt["command"] != args["command"]) {
						t.Fatal("sensitive input must hide the preview and output while keeping the wrapper")
					}
					if text(receipt["titanx"].(object), "job_id") != "job" {
						t.Fatal("job attribution lost")
					}
				}
				end := f.call(t, "artifact?id="+id, nil, 200)["artifact"].(object)
				want := "consumed"
				if mode == "corrupt" || mode == "exit" {
					want = "ready"
				}
				if end["state"] != want {
					t.Fatal("wrong final input state", end["state"], want)
				}
				if f.call(t, "task-start", args, 202)["task"].(object)["id"] != task {
					t.Fatal("failed to recover by original request")
				}
				origin["round"] = 3
				f.call(t, "task-start", args, 409)
			})
		}
	}
}
