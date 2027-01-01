package stationcases

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
)

// A visual success alone cannot establish that a setting changed, that
// audio was playing or that the station restored the original state.
// Apply the same tests to direct execution and to the archived plan.
func desktopObject(m object, key string) object { o, _ := m[key].(object); return o }

type AudioSnapshot struct {
	Sink     int64     `json:"sink"`
	Serial   int64     `json:"serial"`
	Mute     bool      `json:"mute"`
	Volume   []float64 `json:"volume"`
	Channels []string  `json:"channels"`
	Streams  int       `json:"streams"`
	Matched  int       `json:"matched"`
}

func ReadAudioSnapshot(raw object) (AudioSnapshot, bool) {
	var s AudioSnapshot
	for _, key := range []string{"sink", "serial", "mute", "volume", "channels", "streams", "matched"} {
		if raw[key] == nil {
			return s, false
		}
	}
	data, e := json.Marshal(raw)
	if e != nil || json.Unmarshal(data, &s) != nil || len(raw) != 7 || s.Sink < 0 || s.Serial <= 0 || s.Streams < 0 || s.Streams > 256 || s.Matched < 0 || s.Matched > s.Streams || !slices.Equal(s.Channels, []string{"FL", "FR"}) || len(s.Volume) != 2 {
		return s, false
	}
	if a, ok := raw["volume"].([]any); ok && (a[0] == nil || a[1] == nil) {
		return s, false
	}
	for _, v := range s.Volume {
		if v < 0 || v > 1.001 {
			return s, false
		}
	}
	return s, true
}
func (s AudioSnapshot) Ready() bool {
	return s.Streams == 0 && !s.Mute && len(s.Volume) == 2 && min(s.Volume[0], s.Volume[1]) > 0
}
func (s AudioSnapshot) Restored(b AudioSnapshot) bool {
	return s.Sink == b.Sink && s.Serial == b.Serial && s.Mute == b.Mute && b.Streams == 0 && len(s.Volume) == 2 && len(b.Volume) == 2 &&
		math.Abs(s.Volume[0]-b.Volume[0]) < .0001 && math.Abs(s.Volume[1]-b.Volume[1]) < .0001
}
func (s AudioSnapshot) Observed(probe string, b AudioSnapshot) bool {
	if !s.Ready() || s.Sink != b.Sink || s.Serial != b.Serial || len(b.Volume) != 2 {
		return false
	}
	l, r := b.Volume[0], b.Volume[1]
	oldL, oldR := s.Volume[0], s.Volume[1]
	if probe == "mute" {
		return b.Mute && b.Streams == 0
	}
	if b.Mute || min(l, r) <= 0 {
		return false
	}
	switch probe {
	case "volume":
		return b.Streams == 0 && l < oldL && r < oldR
	case "balance":
		return b.Streams == 0 && l*oldR > r*oldL && math.Abs(max(l, r)-max(oldL, oldR)) <= .001
	case "music", "mpv", "firefox":
		return b.Streams == 1 && b.Matched == 1
	}
	return false
}

// Require the expected observation and cleanup steps, not just a nonempty
// list of commands. A task ID or a successful submission is not a readback.
func desktopSequence(probe string, steps []string) bool {
	take := func(label string) bool {
		if len(steps) == 0 || steps[0] != "desktop-"+label {
			return false
		}
		steps = steps[1:]
		return true
	}
	switch probe {
	case "codium", "writer":
		return take("text-new") && take("text-check") && take("text-remove") && len(steps) == 0
	case "about":
		return take("version") && len(steps) == 0
	case "music", "mpv", "firefox":
		return take("audio-before") && take("audio-observed") && take("audio-before_stop") && take("audio-after") && len(steps) == 0
	case "mute", "volume", "balance":
		return take("audio-before") && take("audio-observed") && take("audio-after") &&
			(len(steps) == 0 || take("audio-restore") && take("audio-after") && len(steps) == 0)
	case "keyboard", "wallpaper", "image", "solid":
		if !take("settings-original") || probe == "keyboard" && !(take("text-new") && take("text-check")) ||
			probe == "image" && !take("picture-list") || !take("settings-changed") ||
			probe == "image" && !take("picture-check") || !take("settings-current") {
			return false
		}
		for n := 0; take("settings-restore"); n++ {
			if n >= 7 || (probe == "keyboard" && n > 0) {
				return false
			}
		}
		if !take("settings-restored") || probe == "keyboard" && !take("text-remove") {
			return false
		}
		if probe == "image" {
			take("picture-remove")
			if !take("picture-list") {
				return false
			}
		}
		return len(steps) == 0
	}
	return false
}

func desktopTasks(p object) bool {
	records, e := visualObjects(p["task_receipts"])
	tasks, err := definitionStrings(p["tasks"])
	if e != nil || err != nil || len(tasks) == 0 || len(records) != len(tasks) {
		return false
	}
	seen := map[string]bool{}
	labels := make([]string, len(records))
	for i, r := range records {
		id, req := str(r["task_id"]), str(r["request_id"])
		if tasks[i] != id || id == "" || req == "" || id == req || seen[id] || seen[req] || r["state"] != "completed" || r["outcome"] != "observed" {
			return false
		}
		seen[id], seen[req] = true, true
		labels[i] = str(r["step"])
	}
	return desktopSequence(str(p["probe"]), labels)
}

func desktopReadback(probe string, p object) bool {
	if p["probe"] != probe || p["confirmed"] != true || p["cleanup_confirmed"] != true ||
		p["unconfirmed"] == true || p["error"] != nil || !desktopTasks(p) {
		return false
	}
	switch probe {
	case "codium", "writer", "keyboard":
		if p["file_matches"] != true {
			return false
		}
		if probe != "keyboard" {
			return true
		}
		fallthrough
	case "wallpaper", "image", "solid":
		a, b := str(p["original_settings"]), str(p["changed_settings"])
		return releaseHash.MatchString(a) && releaseHash.MatchString(b) && a != b && p["restored_settings"] == a && (probe != "image" || p["image_matches"] == true)
	case "about":
		return p["os"] == "debian" && p["version"] == "13"
	case "mute", "balance", "volume", "music", "mpv", "firefox":
		a, ok := ReadAudioSnapshot(desktopObject(p, "before"))
		b, observed := ReadAudioSnapshot(desktopObject(p, "observed"))
		c, after := ReadAudioSnapshot(desktopObject(p, "after"))
		if !ok || !observed || !after || !a.Observed(probe, b) || !a.Restored(c) {
			return false
		}
		if probe == "music" || probe == "mpv" || probe == "firefox" {
			live, valid := ReadAudioSnapshot(desktopObject(p, "before_stop"))
			return valid && a.Observed(probe, live)
		}
		return true
	}
	return false
}

// Check the identity of each screenshot and turn as well as the auxiliary
// playback actions. These do not become additional team cases.
func VerifiedDesktopResults(run object, caseID, probe string) bool {
	login := desktopObject(run, "login")
	handoff := desktopObject(login, "desktop_handoff")
	boot := str(handoff["boot_id"])
	usb := func(r object) bool {
		c := desktopObject(r, "desktop_connection")
		return c["provider"] == "rdp" && c["transport"] == "usb" && c["boot_id"] == boot
	}
	p := desktopObject(run, "desktop_check")
	def := desktopObject(run, "team_case")
	profile := VisualProfile(str(def["prerequisite"]))
	steps, err := visualObjects(def["steps"])
	sha := str(run["visual_sha256"])
	if err != nil || len(steps) != 1 || sha == "" || def["visual_sha256"] != sha || sha != VisualDigest(str(def["code"]), str(def["name"]), str(def["prerequisite"]), steps) ||
		"TX-"+fmt.Sprint(def["id"]) != caseID || run["case_id"] != caseID || run["stage"] != "team-login-desktop" || run["project"] != "Debian" ||
		run["desktop_transport"] != "usb" || !usb(run) || !desktopExtension(profile) || DesktopProbe(profile) != probe ||
		boot == "" || login["boot_id"] != boot || str(handoff["session"]) == "" || login["desktop_cleanup_confirmed"] != true ||
		!MatchingVisualRelease(str(desktopObject(run, "board")["serial"]), desktopObject(run, "lease"), desktopObject(run, "released_lease")) {
		return false
	}
	cases, ce := visualObjects(run["cases"])
	results, re := visualObjects(run["results"])
	if ce != nil || re != nil || len(cases) != 2 || len(results) != 2 || cases[0]["id"] != signIn || cases[0]["login_action"] != "sign-in" ||
		cases[1]["team_only"] != true || cases[1]["id"] != caseID+"-1" || cases[1]["session"] != "desktop" || str(cases[1]["desktop_probe"]) != probe {
		return false
	}
	turns, frames := map[string]bool{}, map[string]bool{}
	valid := func(r object, id string) bool {
		turn, frame := str(r["turn_id"]), str(desktopObject(r, "screenshot")["id"])
		if r["id"] != id || r["verdict"] != "PASS" || r["input_unconfirmed"] == true || !usb(r) || turn == "" || frame == "" || turns[turn] || frames[frame] {
			return false
		}
		turns[turn], frames[frame] = true, true
		return true
	}
	if !valid(results[0], signIn) || !valid(results[1], caseID+"-1") || results[1]["visual_verdict"] != "PASS" || results[1]["input_confirmed"] != true {
		return false
	}
	if probe == "" {
		return profile != "GUI-04" || ratioAboveBlack(results[1]["nonblack_ratio"])
	}
	if p["boot_id"] != boot || p["session"] != handoff["session"] || !desktopReadback(probe, p) {
		return false
	}
	if probe == "mpv" || probe == "firefox" {
		next := desktopObject(p, "second")
		if p["motion"] != true || next["visual_verdict"] != "PASS" || next["input_confirmed"] != true || !valid(next, caseID+"-1-NEXT") {
			return false
		}
	}
	if probe == "music" || probe == "mpv" || probe == "firefox" {
		stop := desktopObject(p, "stop")
		if stop["visual_verdict"] != "PASS" || stop["input_confirmed"] != true || !valid(stop, caseID+"-1-STOP") {
			return false
		}
	}
	return true
}

func ratioAboveBlack(raw any) bool {
	n, ok := raw.(float64)
	if x, isNumber := raw.(json.Number); isNumber {
		var e error
		n, e = x.Float64()
		ok = e == nil
	}
	return ok && n > .02 && n <= 1
}
