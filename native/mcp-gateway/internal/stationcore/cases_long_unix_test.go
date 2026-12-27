//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/teamrounds"
)

// Read back a real journal through the collector route with no platform
// configured. Browsing saved receipts must not depend on a live connection
// to the team service or on what is now published in its catalogue.
func TestLongPersonalPlanHTTP(t *testing.T) {
	t.Setenv("DECKLAB_TEST_PLATFORM_URL", "")
	t.Setenv("DECKLAB_TEST_PLATFORM_TOKEN_FILE", "")
	f := apiStation(t, false)
	yes, status := true, 2
	id := strings.Repeat("a", 24)
	send := func(q stationtask.TeamRun) {
		t.Helper()
		q.Actor, q.TaskID = "web", id
		if _, err := f.s.registry.Team(t.Context(), q); err != nil {
			t.Fatal(q.Action, err)
		}
	}
	send(stationtask.TeamRun{Action: "accept", Serial: f.a.serial(), ConnectionID: f.a.id, ClientID: "demo",
		InputDigest: strings.Repeat("b", 64), RequestID: "rounds-demo", PlatformOrigin: strings.Repeat("c", 64),
		PlatformDevice: "pc-example:4", CaseID: 19, Rounds: 1000, Delegated: &yes, Limit: 4})
	send(stationtask.TeamRun{Action: "claim"})
	meta, _ := json.Marshal(object{"source": "titanx", "personal": true, "target": "pc", "platform_device": "pc-example:4",
		"platform_plan": "DeckLab-" + id, "case_id": 19, "case_code": "DEMO_1", "script_sha256": strings.Repeat("d", 64)})
	send(stationtask.TeamRun{Action: "creating", Result: meta})
	for _, action := range []string{"created", "issue"} {
		send(stationtask.TeamRun{Action: action, PlatformID: 42})
	}
	send(stationtask.TeamRun{Action: "terminal", PlatformID: 42, PlatformStatus: &status})
	rows := make([]object, 1000)
	for i := range rows {
		rows[i] = object{"round": i + 1, "job_id": "42_1", "task_case_id": int64(52), "status": "uncertain"}
		if i < 500 {
			rows[i]["status"], rows[i]["status_source"] = "passed", "round_log"
			rows[i]["started_at"], rows[i]["ended_at"] = "2026-02-01 10:00:01", "2026-02-01 10:00:02"
		}
	}
	rows[500]["status"] = "failed"
	a, err := teamrounds.Pack(rows)
	if err != nil {
		t.Fatal(err)
	}
	send(stationtask.TeamRun{Action: "finish", Archive: a, Error: "fixture failure"})
	endpoint := "team-test-cases?view=round&key=demo&serial=" + f.a.serial() + "&task_id=" + id
	for n := 1; n <= 1000; n += 100 {
		reply := f.call(t, fmt.Sprintf("%s&round=%d&page_size=100", endpoint, n), nil, 200)
		part, ok := reply["rounds"].([]any)
		if !ok || len(part) != 100 || reply["serial"] != f.a.serial() || reply["task_id"] != id ||
			reply["total_rounds"] != float64(1000) || reply["logs"] != nil || reply["commands"] != nil {
			t.Fatal("wrong page", n)
		}
		for i, raw := range part {
			row := raw.(object)
			if row["round"] != float64(n+i) || row["status"] != rows[n+i-1]["status"] {
				t.Fatal("wrong round", n+i)
			}
		}
	}
	detail := f.call(t, endpoint+"&round=500", nil, 200)
	if detail["case_id"] != float64(19) || detail["target"] != "pc" || child(detail, "round")["status_source"] != "round_log" {
		t.Fatal(detail)
	}
	f.call(t, endpoint+"&round=1001", nil, 404)
	f.call(t, endpoint+"&round=200&page_size=101", nil, 400)
	f.call(t, strings.Replace(endpoint, f.a.serial(), "other-board", 1)+"&round=1&page_size=100", nil, 404)
	got := f.call(t, "task?request_id=rounds-demo&lookup_actor=web", nil, 200)
	task := child(got, "task")
	result := child(task, "result")
	if task["id"] != id || task["state"] != "failed" || result["completed_rounds"] != float64(500) ||
		child(result, "first_issue")["round"] != float64(501) || len(result["recent_rounds"].([]any)) != 20 {
		t.Fatal("lost original task summary")
	}
	if data, _ := json.Marshal(got); len(data) > 8192 || strings.Contains(string(data), "round_archive") {
		t.Fatal("leaked archive", len(data))
	}
}
