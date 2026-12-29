//go:build decklab_registry_slice

package stationagent

import (
	"fmt"
	"maps"
	"slices"
	"unicode/utf8"
)

// The same schema is sent to the model and enforced before any callback.
func catalog(o TurnOptions, visual bool) []Object {
	d := o.Desktop
	out := []Object{}
	text := func(lo, hi int) Object { return Object{"type": "string", "minLength": lo, "maxLength": hi} }
	choice := func(values ...string) Object { return Object{"enum": values} }
	add := func(name, description string, fields Object, required ...string) {
		if fields == nil {
			fields = Object{}
		}
		if name != "report_test_result" {
			fields["reason"] = Object{"type": "string", "maxLength": 200, "description": "Brief user-facing purpose of this step."}
		}
		schema := Object{"type": "object", "properties": fields, "additionalProperties": false}
		if len(required) > 0 {
			schema["required"] = required
		}
		out = append(out, Object{"name": name, "description": description, "parameters": schema})
	}
	if !visual {
		add("list_devices", "List device availability in this DeckLab instance.", nil)
		add("get_device_status", "Read cached identity, OS and capture status. online does not prove serial I/O. Check serial_conflict before serial input. serial_health.no_rx_since indicates silence since a timed-out command. Optional serial_health.wiring_hint is a passive observation. It cannot prove TX/RX reversal. Do not resend a command on this basis.", nil)
		add("read_serial", "Read the latest 4096 bytes of serial output explicitly shared for this turn. Snapshots may omit intervening output.", nil)
	}
	if d != nil && d.Mode != "none" {
		add("capture_desktop", "Read the selected board screenshot and its original pixel dimensions.", nil)
	}
	if d != nil && d.Mode == "interact" {
		coordinate := Object{"type": "integer", "minimum": 0, "maximum": 8191}
		inputs := func(name, description string, p Object) {
			if d.InputLimits != nil {
				if d.InputLimits[name] == nil {
					return
				}
				description += fmt.Sprintf(" This test may call this input at most %d times.", number(d.InputLimits[name]))
			}
			p["frame_id"] = text(1, 200)
			add(name, description, p, slices.Sorted(maps.Keys(p))...)
		}
		inputs("click_desktop", "Click one pixel position in the latest screenshot.", Object{"x": coordinate, "y": coordinate})
		inputs("press_desktop_key", "Send a key combination based on the latest screenshot using separate key names, e.g. Control_L and a.", Object{"keys": Object{"type": "array", "minItems": 1, "maxItems": 4, "items": text(0, 40)}})
		inputs("drag_desktop", "Drag the primary mouse button between two points in the latest screenshot.", Object{"x": coordinate, "y": coordinate, "end_x": coordinate, "end_y": coordinate})
		inputs("scroll_desktop", "Scroll at the given point, positive down and negative up.", Object{"x": coordinate, "y": coordinate, "steps": Object{"type": "integer", "minimum": -20, "maximum": 20}})
		inputs("type_desktop_text", "Type short non-secret test text into the focused GUI field. Never use credentials.", Object{"text": text(1, 256)})
	}
	if visual {
		report := Object{"verdict": choice("PASS", "FAIL", "INCONCLUSIVE"), "reason": text(1, 600)}
		description := "Report a verdict after verifying a final screenshot."
		if d != nil && d.playback != nil {
			if d.playback.kind == MusicComparison {
				description += " For PASS the bottom player must show DeckLab Tone 42 and the Pause button in BOTH images. Set player to target-and-pause-in-both only then. Read the elapsed m:ss to the left of the progress bar in each. Give both readings in the reason and in milliseconds as previous_ms and current_ms. Use only the attached pair. Report INCONCLUSIVE if unreadable."
				report["player"] = choice(musicPlaying, "other", "unclear")
			} else {
				description += " For PASS give both embedded video timer readings in the reason and as previous_ms and current_ms in milliseconds. Use only the attached pair. Report INCONCLUSIVE if unreadable."
			}
			for _, key := range []string{"previous_ms", "current_ms"} {
				report[key] = Object{"type": "integer", "minimum": 0, "maximum": 2147483647}
			}
		}
		add("report_test_result", description, report, "verdict", "reason")
		return out
	}
	if o.PortCommands {
		add("run_board_command", "Send one line followed by Enter to the current serial port (U-Boot, firmware or a signed-in shell). Use only commands for the current prompt and user request. Never send credentials. Acknowledgement confirms bytes written only. Verify output with read_serial if shared. Never repeat unconfirmed input.", Object{"command": text(1, 2048), "channel": choice("serial")}, "command")
	} else if o.Commands {
		channel := choice("auto", "ssh", "adb", "serial")
		channel["description"] = "Default auto tries SSH, ADB, then serial. Use a specific channel when requested."
		add("run_board_command", "Run a POSIX shell command on the selected board through DeckLab only for the current user request. Never use credentials. Report the channel, exit code, output and terminal session or task ID. If unconfirmed, report the original receipt and do not resend.", Object{"command": text(1, 2048), "channel": channel}, "command")
		add("manage_terminal_input", "Claim terminal input only when essential to complete the current request, or release your claim to return control. Explain why the claim is necessary.", Object{"session_id": text(0, 40), "action": choice("claim", "release")}, "session_id", "action")
	}
	if o.Terminal {
		add("read_shared_terminal", "Read the last 4096 bytes and controller of a live terminal on the selected board. If several match, choose one before reading.", Object{"session_id": text(0, 40), "channel": choice("serial", "adb", "ssh")})
	}
	if o.Library {
		add("list_visual_cases", "Read the registered graphical cases and exact catalogue revision.", nil)
		add("start_visual_case_run", "Start an explicitly requested registered graphical case or stage with the exact catalogue revision. An empty case_id runs the stage. Use post-setup with an empty case_id for login and desktop together.", Object{"revision": text(0, 64), "stage": choice("setup", "desktop", "login", "post-setup"), "case_id": text(0, 40)}, "revision", "stage", "case_id")
		add("get_visual_case_run", "Read the original graphical run using its returned ID.", Object{"run_id": text(0, 32)}, "run_id")
	}
	return out
}

func valid(schema Object, value any) bool {
	if values, ok := schema["enum"].([]string); ok {
		return slices.Contains(values, str(value))
	}
	switch schema["type"] {
	case "object":
		data := obj(value)
		if data == nil {
			return false
		}
		for _, key := range names(schema["required"]) {
			if _, ok := data[key]; !ok {
				return false
			}
		}
		fields := obj(schema["properties"])
		for k, v := range data {
			if !valid(obj(fields[k]), v) {
				return false
			}
		}
		return true
	case "array":
		a, ok := value.([]any)
		if !ok || len(a) < number(schema["minItems"]) || len(a) > number(schema["maxItems"]) {
			return false
		}
		for _, v := range a {
			if !valid(obj(schema["items"]), v) {
				return false
			}
		}
		return true
	case "integer":
		n, ok := integer(value)
		return ok && n >= number(schema["minimum"]) && n <= number(schema["maximum"])
	case "string":
		s, ok := value.(string)
		n := utf8.RuneCountInString(s)
		return ok && n >= number(schema["minLength"]) && n <= number(schema["maxLength"])
	}
	return false
}
