//go:build decklab_registry_slice

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDemoNativeWeb(t *testing.T) {
	root, temporary := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", temporary)
	t.Setenv("TMP", temporary)
	t.Setenv("TEMP", temporary)
	t.Setenv("DECKLAB_BASE", filepath.Join(root, "untouched"))
	c := catalog{OwnerTools: []string{"example"}, ToolExclusions: map[string][]string{}}
	for _, scope := range []string{"all", "device", "connection"} {
		for _, role := range []string{"operator", "maintainer", "observer"} {
			c.ToolExclusions[scope+":"+role] = []string{}
		}
	}
	for _, name := range []string{"list_devices", "get_capabilities", "get_task", "list_tasks", "read_terminal", "list_logs", "read_boot"} {
		c.Tools = append(c.Tools, &mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}})
	}
	raw, e := json.Marshal(c)
	if e != nil {
		t.Fatal(e)
	}
	for path, data := range map[string][]byte{"mcp-catalog.json": raw, "index.html": []byte("DeckLab")} {
		if e = os.WriteFile(filepath.Join(root, path), data, 0600); e != nil {
			t.Fatal(e)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	read, write := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- serveDemo(ctx, root, 0, true, write); write.Close() }()
	defer func() {
		cancel()
		read.Close()
		if e := <-done; e != nil {
			t.Error(e)
		}
		if entries, e := os.ReadDir(temporary); e != nil || len(entries) > 0 {
			t.Error("demo directory retained")
		}
		if _, err := os.Stat(os.Getenv("DECKLAB_BASE")); !os.IsNotExist(err) {
			t.Error("used production data directory")
		}
	}()
	line, _ := bufio.NewReader(read).ReadString('\n')
	if !strings.HasPrefix(line, "DeckLab DEMO: http://127.0.0.1:") {
		t.Fatal("missing demo address")
	}
	url := strings.Fields(line)[2]
	type object = map[string]any
	client := &http.Client{Timeout: 4 * time.Second}
	request := func(endpoint, data, bearer, origin string, status int) object {
		t.Helper()
		method := "GET"
		if data != "" {
			method = "POST"
		}
		r, e := http.NewRequestWithContext(ctx, method, url+endpoint, strings.NewReader(data))
		if e != nil {
			t.Fatal(e)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		response, e := client.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		var result object
		if e = json.NewDecoder(response.Body).Decode(&result); e != nil || response.StatusCode != status {
			t.Fatalf("%s returned %d, expected %d", endpoint, response.StatusCode, status)
		}
		return result
	}
	request("api/access", "", "", "https://example.test", 403)
	access := request("api/access", "", "", "", 200)
	if len(access["lan_hosts"].([]any)) != 0 || access["board_recovery_authorized"] != false || access["desktop_preview_enabled"] != false || access["desktop_quick_connect_enabled"] != false {
		t.Fatal("demo advertised hardware or LAN services")
	}
	request("api/settings", "{}", "", "", 409)
	revision := request("api/settings", "", "", "", 200)["revision"].(string)
	draft := `{"action":"preview","revision":"` + revision + `","configuration":{"version":1,"environment":{"LOG_RETENTION_DAYS":"14"}}}`
	if request("api/settings", draft, "", "", 200)["preview"] != true {
		t.Fatal("missing demo settings preview")
	}
	for _, action := range []string{"save", "activate", "export", "titanx-status"} {
		request("api/settings", strings.Replace(draft, "preview", action, 1), "", "", 409)
	}
	for _, field := range []string{"HARDWARE", "PROFILES", "DESKTOP", "FLASH", "AGENT_TOKENS_FILE"} {
		request("api/settings", strings.Replace(draft, "LOG_RETENTION_DAYS", field, 1), "", "", 409)
	}
	if request("api/settings", "", "", "", 200)["revision"] != revision {
		t.Fatal("demo settings changed")
	}
	request("api/desktop/quick-open", "{}", "", "", 409)
	devices := request("api/devices", "", "", "", 200)["devices"].([]any)
	if len(devices) != 3 {
		t.Fatal("missing demo boards")
	}
	var board object
	for _, device := range devices {
		if device.(object)["key"] == "demo-k1" {
			board = device.(object)
		}
	}
	step := object{"kind": "check", "channels": []string{"serial"}, "systems": []string{"demo"}}
	args := object{"key": board["key"], "serial": board["serial"], "connection_id": board["connection_id"],
		"action": "preview", "plan": object{"name": "demo check", "steps": []object{step}}}
	data, _ := json.Marshal(args)
	review := request("api/case-plans", string(data), "", "", 200)
	args["action"], args["review"], args["request_id"] = "start", review["review"], "demo-os-check"
	data, _ = json.Marshal(args)
	run := request("api/case-plans", string(data), "", "", 202)
	for {
		task := request("api/task?id="+run["task_id"].(string), "", "", "", 200)["task"].(object)
		if task["state"] != "running" {
			if task["state"] != "completed" || task["outcome"] != "verified" {
				t.Fatal("demo test plan", task["state"], task["error"])
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	grant := request("api/agent-share", `{"scope":"device","serial":"DEMO-001"}`, "", "", 200)
	token := grant["token"].(string)
	call := func(name string, args object, status int) object {
		t.Helper()
		data, err := json.Marshal(object{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": object{"name": name, "arguments": args}})
		if err != nil {
			t.Fatal(err)
		}
		response := request("mcp", string(data), token, "", status)
		if status != 200 {
			return nil
		}
		return response["result"].(object)["structuredContent"].(object)
	}
	for _, tc := range []struct {
		args object
		want int
	}{
		{object{}, 1},
		{object{"compact": false}, 1},
		{object{"device": "DEMO-002"}, 0},
		{object{"device": "DEMO-002", "compact": false}, 0},
	} {
		rows := call("list_devices", tc.args, 200)["devices"].([]any)
		if len(rows) != tc.want || len(rows) > 0 && rows[0].(object)["key"] != "demo-k1" {
			t.Fatalf("listing %v changed the device grant", tc.args)
		}
	}
	boots := call("list_logs", object{"device": "demo-k1"}, 200)["boots"].([]any)
	first := call("list_logs", object{"device": "demo-k1", "limit": 1}, 200)
	prior := call("list_logs", object{"device": "demo-k1", "limit": 1, "offset": first["next_offset"], "compact": false}, 200)
	if first["more"] != true || len(first["boots"].([]any)) != 1 || first["current_boot"] != prior["current_boot"] ||
		prior["boots"].([]any)[0].(object)["id"] != boots[1].(object)["id"] || prior["boots"].([]any)[0].(object)["start_file"] == nil {
		t.Fatal("archive page changed boot identity or lost detailed metadata")
	}
	boot := boots[len(boots)-1].(object)["id"].(string)
	full := request("api/boot-log?key=demo-k1&id="+boot, "", token, "", 200)
	tail := call("read_boot", object{"device": "demo-k1", "boot_id": boot, "tail": true, "limit": 16}, 200)
	if tail["off"] != full["size"] || tail["current"] != false || tail["more"] != false ||
		tail["data"] == "" || len(tail["data"].(string)) > 16 || !strings.HasSuffix(full["data"].(string), tail["data"].(string)) {
		t.Fatal("MCP archive tail differs from the original HTTP boot")
	}
	id := grant["grant"].(object)["id"].(string)
	request("api/agent-revoke", `{"id":"`+id+`"}`, "", "", 200)
	call("list_devices", object{}, 401)
	call("list_logs", object{"device": "demo-k1", "limit": 1, "compact": false}, 401)
	call("list_tasks", object{"device": "demo-k1"}, 401)
	call("read_boot", object{"device": "demo-k1", "boot_id": boot, "tail": true}, 401)
}
