//go:build decklab_registry_slice

package stationcore

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/teamrounds"
)

func TestTeamRoundSelection(t *testing.T) {
	for _, total := range []int{2, 100, 101, 500, 1000} {
		t.Run(fmt.Sprint(total), func(t *testing.T) {
			task := &stationtask.TaskReceipt{ID: "sample", BoardTargets: []string{"board-1"}}
			rows := make([]object, total)
			for i := range rows {
				rows[i] = object{"round": i + 1, "job_id": "91_1", "task_case_id": int64(9007199254740993), "status": "passed"}
			}
			last := rows[total-1]
			last["status"], last["started_at"], last["ended_at"] = "failed", "2026-01-01 10:00:00", "2026-01-01 10:01:00"
			result := object{"platform_plan": "DeckLab-sample", "platform_task_id": 91}
			if total <= 100 {
				result["recent_rounds"] = rows
			} else {
				a, e := teamrounds.Pack(rows)
				if e != nil {
					t.Fatal(e)
				}
				result["total_rounds"] = total
				result["recent_rounds"] = rows[total-teamrounds.Recent:]
				task.Flash, _ = json.Marshal(object{"round_archive": a, "native_team": object{"rounds": total, "platform_id": 91, "phase": "terminal"}})
			}
			raw, _ := json.Marshal(result)
			result = decodeCase(raw)
			for n := 1; n <= total; {
				_, page, err := teamRoundSelection(task, result, n, url.Values{"page_size": {"37"}})
				if err != nil || page["total_rounds"] != total || page["task_id"] != task.ID || page["serial"] != task.BoardTargets[0] {
					t.Fatal(n, page, err)
				}
				entries := page["rounds"].([]object)
				if len(entries) != min(37, total-n+1) {
					t.Fatal("page skipped entries")
				}
				for _, row := range entries {
					if fmt.Sprint(row["round"]) != fmt.Sprint(n) || fmt.Sprint(row["task_case_id"]) != "9007199254740993" {
						t.Fatal("wrong identity", n, row)
					}
					n++
				}
				if (n <= total && page["next_round"] != n) || (n > total && page["next_round"] != nil) {
					t.Fatal("bad next round", n)
				}
			}
			row, _, err := teamRoundSelection(task, result, total, nil)
			if err != nil || row["status"] != "failed" || row["ended_at"] != last["ended_at"] {
				t.Fatal("lost last receipt", row, err)
			}
			for _, bad := range []url.Values{{"page_size": {"101"}}, {"page_size": {"0"}}, {"log_cursor": {"1"}, "page_size": {"1"}}} {
				if _, _, err := teamRoundSelection(task, result, 1, bad); err == nil {
					t.Fatal("accepted invalid pagination")
				}
			}
			if total > 100 {
				result["platform_plan"] = "DeckLab-other"
				if _, _, err := teamRoundSelection(task, result, 1, nil); err == nil {
					t.Fatal("wrong plan")
				}
				result["platform_plan"] = "DeckLab-sample"
				task.Flash = json.RawMessage(strings.Replace(string(task.Flash), `"passed"`, `"unknown"`, 1))
				if _, _, err := teamRoundSelection(task, result, 1, nil); err == nil {
					t.Fatal("corrupt archive")
				}
			}
		})
	}
}
