package stationtask

import (
	"encoding/json"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/teamrounds"
)

// The private admission stores the immutable group; issue pins all task-case
// IDs atomically, before the only start. No script text reaches either copy.
func updateBatchResult(row *teamRunRow, next map[string]json.RawMessage, creating bool) error {
	p := &row.Details.NativeTeam
	issue := p.Phase == "created"
	final := p.Phase == "terminal"
	if !creating && !issue && !final {
		return staleTeamRun
	}
	var name, origin, device, project string
	if string(next["source"]) != `"titanx"` || string(next["personal"]) != "true" ||
		json.Unmarshal(next["platform_origin"], &origin) != nil || origin != p.PlatformOrigin ||
		json.Unmarshal(next["platform_device"], &device) != nil || device != p.PlatformDevice ||
		json.Unmarshal(next["project"], &project) != nil || project != p.Batch[0].Project ||
		json.Unmarshal(next["platform_plan"], &name) != nil || !strings.HasPrefix(name, "DeckLab-") ||
		creating && next["platform_task_id"] != nil || !creating && string(next["platform_task_id"]) != strconv.FormatInt(p.PlatformID, 10) {
		return invalidTeamRun
	}
	b, err := teamrounds.DecodeBatch(next["cases"])
	if err != nil || !b.Matches(p.Batch, final) || !b.Valid(p.Rounds, !creating, final) ||
		final && string(next["completed_rounds"]) != strconv.Itoa(b.Passed()) || !final && next["completed_rounds"] != nil {
		return invalidTeamRun
	}
	if !creating && (row.Result["environment"] != nil) != (next["environment"] != nil) {
		return staleTeamRun
	}
	for key, value := range next {
		switch key {
		case "environment":
			if !validTeamEnvironment(value) {
				return invalidTeamRun
			}
			fallthrough
		case "source", "project", "platform_device", "platform_origin", "platform_plan", "platform_task_id", "personal":
			if !creating && !sameTeamJSON(row.Result[key], value) {
				return staleTeamRun
			}
		case "cases":
			value, _ = json.Marshal(b)
		case "completed_rounds":
		default:
			return invalidTeamRun
		}
		row.Result[key] = value
	}
	if issue {
		p.Batch = b
	}
	return nil
}
