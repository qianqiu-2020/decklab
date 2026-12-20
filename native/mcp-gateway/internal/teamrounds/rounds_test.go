package teamrounds

import (
	"reflect"
	"testing"
)

func TestLongArchiveRoundTrip(t *testing.T) {
	rows := make([]map[string]any, ScriptLimit)
	for i := range rows {
		row := map[string]any{"round": i + 1, "job_id": "job_02", "task_case_id": int64(100), "status": "uncertain"}
		switch i % 4 {
		case 0:
			row["status"], row["status_source"] = "passed", "round_log"
			row["started_at"], row["ended_at"] = "2026-01-01 10:10:59", "2026-01-01 10:11:00"
		case 1:
			row["status"] = "failed"
		case 2:
			row["status"] = "passed"
		}
		rows[i] = row
	}
	a, err := Pack(rows)
	if err != nil || !a.Valid(len(rows)) || a.Valid(len(rows)-1) || a.Row(0) != nil || a.Row(ScriptLimit+1) != nil {
		t.Fatal("bad archive boundaries", err)
	}
	for i, row := range rows {
		if !reflect.DeepEqual(a.Row(i+1), row) {
			t.Fatal("changed row", i+1)
		}
	}
	for _, bad := range []map[string]any{
		{"round": 500}, {"round": 502}, {"job_id": "other"}, {"task_case_id": int64(150)},
		{"status": "unknown"}, {"status_source": ""}, {"started_at": nil}, {"ended_at": "2026-01-01 10:10:58"},
	} {
		for key, value := range bad {
			before := rows[500][key]
			rows[500][key] = value
			if _, err := Pack(rows); err == nil {
				t.Error("accepted conflicting receipt", bad)
			}
			rows[500][key] = before
		}
	}
	a.Times = a.Times[:len(rows)-1]
	if a.Valid(len(rows)) {
		t.Fatal("accepted partial timestamps")
	}
}
