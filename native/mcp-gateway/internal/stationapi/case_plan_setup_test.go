package stationapi

import (
	"encoding/json"
	"maps"
	"testing"
)

func TestSharedSetupReceipt(t *testing.T) {
	const boot = "00000000-0000-0000-0000-000000000001"
	route := Object{"boot_id": boot, "provider": "rdp", "transport": "usb"}
	step := CaseStep{Kind: "visual", CaseID: "TX-1", DesktopTransport: "usb", Stage: "team-setup"}
	for _, id := range []string{"GUI-01", "GUI-02", "GUI-03", "GUI-17"} {
		t.Run(id, func(t *testing.T) {
			profile := Object{"id": "TX-1-1", "session": "setup", "desktop": "observe"}
			result := Object{"id": profile["id"], "desktop_connection": maps.Clone(route), "screenshot": Object{"id": "last"}, "verdict": "PASS", "turn_id": "demo"}
			env := Object{"debian": true, "gnome": true, "chip": "K1"}
			data := Object{"release_check": id, "cases": []any{profile}, "results": []any{result}, "environment": Object{"observed": env}, "desktop_connection": maps.Clone(route)}
			frame := Object{"id": "middle"}
			comparison := Object{"current_frame_id": "last", "frame_id": "middle"}
			if id == "GUI-01" {
				profile["pixel_check"] = true
				result["nonblack_ratio"] = json.Number("0.5")
			}
			if id == "GUI-03" || id == "GUI-17" {
				profile["desktop"] = "interact"
				profile["setup_comparison"] = "menu"
				result["setup_comparison"] = comparison
				comparison["before_input"] = json.Number("2")
				before := []any{Object{"frame": Object{"id": "first"}}}
				if id == "GUI-17" {
					profile["setup_comparison"] = "language"
					comparison["before_input"] = json.Number("3")
					before = append(before, Object{"frame": Object{"id": "second"}})
				}
				result["input_observations"] = append(before, Object{"frame": frame})
			}
			if !verifiedSetupResult(data, step, boot) || verifiedSetupResult(data, step, "changed") {
				t.Fatal("wrong boot binding")
			}
			reject := func(m Object, k string, bad any) {
				t.Helper()
				original, ok := m[k]
				m[k] = bad
				if verifiedSetupResult(data, step, boot) {
					t.Errorf("accepted %s=%v", k, bad)
				}
				if ok {
					m[k] = original
				} else {
					delete(m, k)
				}
			}
			reject(env, "gnome", false)
			reject(env, "debian", nil)
			reject(env, "chip", "K3")
			reject(profile, "session", "login")
			reject(profile, "id", "TX-2-1")
			reject(result, "id", "TX-2-1")
			reject(result, "turn_id", nil)
			reject(result, "verdict", "FAIL")
			reject(result, "desktop_connection", nil)
			reject(result, "screenshot", nil)
			reject(obj(result, "desktop_connection"), "transport", "network")
			reject(obj(data, "desktop_connection"), "boot_id", "invalid")
			reject(data, "results", []any{result, result})
			if id == "GUI-01" {
				for _, v := range []any{nil, "1", json.Number("0.02"), json.Number("1.1")} {
					reject(result, "nonblack_ratio", v)
				}
				reject(profile, "pixel_check", false)
			}
			if profile["desktop"] == "interact" {
				reject(comparison, "frame_id", "last")
				reject(comparison, "current_frame_id", "middle")
				reject(comparison, "before_input", json.Number("1"))
				reject(result, "input_observations", nil)
				reject(frame, "id", "mismatch")
				reject(profile, "desktop", "observe")
			} else {
				reject(result, "input_observations", []any{Object{}})
				reject(profile, "desktop", "interact")
			}
		})
	}
}
