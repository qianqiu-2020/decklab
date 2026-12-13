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
	for _, name := range []string{"list_devices", "get_capabilities", "get_task", "list_tasks", "read_terminal"} {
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
	for _, field := range []string{"BACKEND_CA", "HARDWARE", "PROFILES", "DESKTOP", "FLASH", "AGENT_TOKENS_FILE"} {
		request("api/settings", strings.Replace(draft, "LOG_RETENTION_DAYS", field, 1), "", "", 409)
	}
	if request("api/settings", "", "", "", 200)["revision"] != revision {
		t.Fatal("demo settings changed")
	}
	request("api/desktop/quick-open", "{}", "", "", 409)
	if devices := request("api/devices", "", "", "", 200)["devices"].([]any); len(devices) != 3 {
		t.Fatal("missing demo boards")
	}
	grant := request("api/agent-share", `{"scope":"device","serial":"DEMO-001"}`, "", "", 200)
	token := grant["token"].(string)
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_devices","arguments":{}}}`
	response := request("mcp", call, token, "", 200)
	list := response["result"].(object)["structuredContent"].(object)["devices"].([]any)
	if len(list) != 1 || list[0].(object)["key"] != "demo-k1" {
		t.Fatal("MCP grant scope mismatch")
	}
	id := grant["grant"].(object)["id"].(string)
	request("api/agent-revoke", `{"id":"`+id+`"}`, "", "", 200)
	request("mcp", call, token, "", 401)
}
