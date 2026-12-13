//go:build decklab_registry_slice

package stationcore

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func (f *apiFixture) serialFrame(t *testing.T, task, dir string, transfer bool) string {
	t.Helper()
	end := "}\r"
	if transfer {
		end = "unset __decklab_transfer __decklab_transfer_nl\r"
	}
	raw := strings.ReplaceAll(f.readWire(t, task, end), "\r", "\n")
	if transfer {
		if !strings.HasPrefix(raw, "__decklab_transfer=''") {
			t.Fatal("unexpected transfer helper")
		}
		raw, _, _ = strings.Cut(raw, `eval "$__decklab_transfer"`)
		b, e := exec.CommandContext(t.Context(), "/bin/sh", "-c", raw+`printf %s "$__decklab_transfer"`).Output()
		if e != nil {
			t.Fatal(e)
		}
		raw = string(b)
	}
	if !strings.Contains(raw, "/tmp/") {
		t.Fatal("missing input path")
	}
	// Map the board's /tmp to this test's private directory.
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", strings.ReplaceAll(raw, "/tmp/", dir+"/"))
	b, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}

func TestSerialCommandWithFile(t *testing.T) {
	for _, mode := range []string{"ok", "cancel", "lost-cleanup", "lost-exit"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			data := []byte("line one\nline two\n")
			source := f.stageFile(t, data)
			args := f.serialArgs(t)
			args["command"], args["stdin_artifact"] = "cat; exit 7", source["id"]
			args["titanx"] = object{"job_id": "job", "command_id": "step", "round": 1}
			dir := t.TempDir()
			task := f.submitFile(t, args)
			if f.readWire(t, task, "\r") != "\r" {
				t.Fatal("not testing initial prompt")
			}
			f.v.feed(t, "\r\nroot@fixture:~# ")
			for step := range 3 {
				reply := f.serialFrame(t, task, dir, true)
				if step == 2 && (mode == "cancel" || mode == "lost-cleanup") {
					f.call(t, "task-cancel", object{"id": task}, 200)
				} else {
					f.v.feed(t, reply)
				}
			}
			if mode == "cancel" || mode == "lost-cleanup" {
				// First verify that the uncertain publish left no stage, then
				// reconcile the distinct command input file before releasing the UART.
				f.v.feed(t, f.serialFrame(t, task, dir, true))
				cleanup := f.serialFrame(t, task, dir, true)
				if mode == "lost-cleanup" {
					cleanup = strings.ReplaceAll(cleanup, "SD_OK=1", "SD_ERROR=missing")
				}
				f.v.feed(t, cleanup)
			} else {
				reply := f.serialFrame(t, task, dir, false)
				if !strings.Contains(reply, string(data)) {
					t.Fatal("unexpected stdin")
				}
				if mode != "lost-exit" {
					f.v.feed(t, reply)
				}
			}
			row := f.waitJob(t, task)
			result := row["result"].(object)
			receipt := result["serial_receipt"].(object)
			want := map[string]string{"ok": "exited", "cancel": "input-discarded", "lost-exit": "unconfirmed", "lost-cleanup": "input-unconfirmed"}[mode]
			if receipt["state"] != want || result["cleanup_confirmed"] != (!strings.HasPrefix(mode, "lost")) {
				t.Fatal(row["state"], row["error"], receipt["state"], result["cleanup_confirmed"])
			}
			if mode == "ok" {
				transfer := receipt["stdin_transfer"].(object)
				if receipt["stdout"] != string(data) || receipt["exit_code"] != float64(7) || transfer["sha256"] != source["sha256"] || receipt["titanx"].(object)["round"] != float64(1) {
					t.Fatal("receipt missing evidence")
				}
			}
			if items, e := os.ReadDir(filepath.Clean(dir)); e != nil || len(items) != 0 {
				t.Fatal("fixture files remain", e)
			}
			if task != f.submitFile(t, args) {
				t.Fatal("duplicate command")
			}
			f.expect(t, "")
		})
	}
}
