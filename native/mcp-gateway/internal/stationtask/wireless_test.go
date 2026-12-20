package stationtask

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationshell"
)

func TestLegacyWirelessReceiptIsMaskedOnlyOnRead(t *testing.T) {
	for _, kind := range []string{serialBoardTask, adbBoardTask, sshBoardTask} {
		for _, field := range []string{"command", "script_preview", "stderr"} {
			key := boardReceiptKey(kind)
			value := map[string]any{"command": "cat", "exit_code": 0, "stdout": "example-marker", "stdout_artifact_id": "file", "titanx": map[string]any{"job_id": "demo-job"}}
			value[field] = "nmcli device wifi connect sample password 'example-marker value'"
			encoded, _ := json.Marshal(map[string]any{"_task_outcome": "observed", key: value})
			saved := sql.NullString{String: string(encoded), Valid: true}
			row := TaskReceipt{Kind: kind, State: "completed"}
			if err := attachOutcome(&row, saved); err != nil {
				t.Fatal(err)
			}
			body := string(row.Result)
			if strings.Contains(body, "example-marker") || strings.Contains(body, "stdout_artifact_id") ||
				!strings.Contains(body, "demo-job") || !strings.Contains(body, "output_redacted") ||
				!strings.Contains(body, "exit_code") || string(row.Outcome) != "\"observed\"" ||
				!strings.Contains(saved.String, "example-marker") {
				t.Fatalf("%s %s legacy projection", kind, field)
			}
		}
	}
	if !validReceiptCommand(stationshell.HiddenWirelessCommand, strings.Repeat("c", 64)) ||
		validReceiptCommand("another command", strings.Repeat("c", 64)) || validReceiptCommand(stationshell.HiddenWirelessCommand, "invalid") {
		t.Fatal("invalid masked command binding")
	}
}
