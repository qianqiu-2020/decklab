//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestEnableSSH(t *testing.T) {
	for _, state := range []string{"active", "activating", "inactive", "requires-root", "unsupported-systemd", "unsupported-package-manager", "install-failed", "bad", "cancel", "legacy"} {
		t.Run(state, func(t *testing.T) {
			f := apiStation(t, false)
			args := object{"serial": "BOARD-1", "connection_id": f.a.id, "client_id": "first", "kind": "ssh-enable", "request_id": randomID()}
			var id string
			var finish chan *http.Response
			if state == "legacy" {
				delete(args, "kind")
				body, _ := json.Marshal(args)
				req, _ := http.NewRequest("POST", f.server.URL+"/api/ssh-enable", bytes.NewReader(body))
				req.Header.Set("X-DeckLab-Owner", "1")
				finish = make(chan *http.Response, 1)
				go func() { resp, _ := f.client.Do(req); finish <- resp }()
			} else {
				f.call(t, "task-start", args, 423)
				args["execution_lease"] = f.serialArgs(t)["execution_lease"]
				args["unsafe"] = true
				f.call(t, "task-start", args, 400)
				delete(args, "unsafe")
				id = text(f.call(t, "task-start", args, 202)["task"].(object), "id")
			}
			if f.readWire(t, id, "\r") != "\r" {
				t.Fatal("unexpected console probe")
			}
			f.v.feed(t, "\r\nroot@fixture:~# ")
			wire := f.readWire(t, id, "unset __decklab_command\r")
			frame := regexp.MustCompile("([0-9a-f]{24})__").FindStringSubmatch(wire)
			if len(frame) != 2 || strings.Count(wire, "openssh-server") != 1 {
				t.Fatal("expected fixed SSH script")
			}
			if state == "cancel" {
				f.call(t, "task-cancel", object{"id": id}, 200)
			} else {
				answer := state
				if state == "legacy" {
					answer = "active"
				}
				f.v.feed(t, "__SD_B_"+frame[1]+"__\r\nSSHD=install-failed\r\nSSHD="+answer+"\r\n__SD_E_"+frame[1]+"__\r\n# ")
			}
			if finish != nil {
				resp := <-finish
				if resp == nil {
					t.Fatal("direct request timed out")
				}
				defer resp.Body.Close()
				var result object
				if json.NewDecoder(resp.Body).Decode(&result) != nil || resp.StatusCode != 200 || result["sshd"] != "active" {
					t.Fatal(resp.StatusCode, result["error"])
				}
				id = text(result, "task_id")
				if f.call(t, "ssh-enable", args, 200)["task_id"] != id {
					t.Fatal("legacy replay")
				}
				f.serialArgs(t)
			} else if f.call(t, "task-start", args, 202)["task"].(object)["id"] != id {
				t.Fatal("task replay")
			}
			row := f.waitJob(t, id)
			result, _ := row["result"].(object)
			info, _ := result["ssh_enable_receipt"].(object)
			if state == "bad" || state == "cancel" {
				if row["outcome"] != "unknown" || info["state"] != "unconfirmed" || result["cleanup_confirmed"] != false {
					t.Fatal("lost unknown result", row["error"], row["outcome"], info["state"])
				}
			} else {
				success := state == "active" || state == "activating" || state == "legacy"
				if (row["state"] == "completed") != success || row["outcome"] != "observed" || info["state"] != "exited" || result["ok"] != success || info["end_off"] == nil {
					t.Fatal("wrong outcome", row["state"], row["outcome"], info["state"], row["error"])
				}
			}
			time.Sleep(5 * time.Millisecond)
			f.expect(t, "")
		})
	}
}
