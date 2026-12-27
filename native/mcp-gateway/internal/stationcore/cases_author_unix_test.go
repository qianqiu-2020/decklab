//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The station uses a private, isolated profile. Invalid definitions never
// contact TitanX, create a task or reserve a board.
func TestTeamAuthorStation(t *testing.T) {
	t.Setenv("DECKLAB_TEST_PLATFORM_URL", "")
	t.Setenv("DECKLAB_TEST_PLATFORM_TOKEN_FILE", "")
	f := apiStation(t, false)
	const path = "team-test-cases"
	const read = path + "?view=authoring&action=options"
	id := strings.Repeat("e", 32)
	data := object{"action": "create", "request_id": id, "name": "incomplete"}
	for _, submission := range []object{nil, data} {
		r := request{ctx: t.Context(), path: path, actor: "shared-agent/0123456789abcdef", q: map[string][]string{"view": {"authoring"}}, data: submission}
		if status, _, err := f.s.cases(r); status != 403 || err == nil {
			t.Fatal("board scope passed authoring check")
		}
	}
	f.call(t, read, nil, 409)
	f.call(t, path, data, 409)
	profile := f.s.config.workbench.PersonalPath()
	if err := os.MkdirAll(filepath.Dir(profile), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"mode":"personal","node_id":"pc-demo","agent_key":"node-test","mcp_token":"mcp-test","api_url":"https://example.test","slots":{"1":"DEMO"}}`
	if err := os.WriteFile(profile, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	if reply := f.call(t, "board-test-cases", nil, 200); reply["prefer_team"] != true {
		t.Fatal("missing team preference")
	}
	f.call(t, path, data, 400)
	receipt := f.call(t, path+"?view=authoring&action=receipt&request_id="+id, nil, 200)
	if receipt["state"] != "rejected" || receipt["request_id"] != id || receipt["action"] != "create" {
		t.Fatal("missing rejection receipt")
	}
	f.call(t, path, data, 409)
	if tasks := f.call(t, "tasks?limit=1", nil, 200)["tasks"].([]any); len(tasks) != 0 {
		t.Fatal("unexpected board task")
	}
}
