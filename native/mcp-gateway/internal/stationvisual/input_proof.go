//go:build decklab_registry_slice

package stationvisual

import (
	"slices"
	"strings"
)

// Check only this turn's acknowledged actions and retained frame references.
// The search box and the document accept the same tool. A search by itself
// cannot prove document input. No character data is needed or retained.
func verifiedInteraction(proof string, events []Object, final Object) bool {
	var session, frame string
	var actions []string
	seen := make(map[string]bool)
	for _, event := range events {
		tool := str(event, "tool")
		if tool == "capture_desktop" {
			frame = str(event, "replay_frame")
			if event["ok"] != true || frame == "" || obj(event, "frame")["id"] != frame || seen[frame] {
				return false
			}
			seen[frame] = true
			continue
		}
		if !slices.Contains(inputTools, tool) {
			continue
		}
		sid, id, request := str(event, "session_id"), str(event, "id"), str(event, "request_id")
		if event["ok"] != true || event["state"] != "completed" || event["outcome"] != "acknowledged" ||
			sid == "" || session != "" && sid != session || frame == "" || frame != event["frame_id"] ||
			id == "" || request == "" || id == request || seen[id] || seen[request] {
			return false
		}
		session, frame = sid, ""
		seen[id], seen[request] = true, true
		action := str(obj(event, "input"), "action")
		if tool != map[string]string{"key": "press_desktop_key", "click": "click_desktop", "drag": "drag_desktop", "scroll": "scroll_desktop", "text": "type_desktop_text"}[action] {
			return false
		}
		if action == "key" {
			keys, _ := event["shortcut"].([]string)
			action = strings.Join(keys, "+")
		}
		actions = append(actions, action)
	}
	if proof == "observe" {
		return frame != "" && final["id"] == frame && len(actions) == 0
	}
	if frame == "" || final["id"] != frame || len(actions) == 0 {
		return false
	}
	switch proof {
	case "desktop-action":
		return true
	case "open-window":
		return slices.Contains(actions, "click") || slices.Contains(actions, "Return")
	case "edit-document":
		if actions[len(actions)-1] != "text" {
			return false
		}
		remaining := actions[:len(actions)-1]
		for _, required := range []string{"Super_L", "text", "Return", "Control_L+n"} {
			i := slices.Index(remaining, required)
			if i < 0 {
				return false
			}
			remaining = remaining[i+1:]
		}
		return true
	}
	return false
}
