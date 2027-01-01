package stationcases

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestDesktopWorkflowRequiresCompleteIndex(t *testing.T) {
	var old *ReleaseIndex
	if old.SupportsDesktopChecks() || old.DesktopSelection("sound") != nil {
		t.Fatal("old index advertises desktop checks")
	}
	idx := &ReleaseIndex{desktop: map[string]visualPin{}}
	for _, suite := range []string{"desktop-basics", "applications", "appearance", "sound", "video-site"} {
		for _, id := range desktopSelections[suite] {
			idx.desktop[id] = visualPin{}
		}
	}
	if len(idx.desktop) != 16 || !idx.SupportsDesktopChecks() || idx.DesktopSelection("upgrade-desktop") != nil {
		t.Fatal("missing existing group was ignored")
	}
	idx.debianGroups = map[string]bool{"desktop": true}
	for suite, want := range map[string][]string{
		"desktop-basics":  {"GUI-04", "GUI-07", "GUI-14"},
		"applications":    {"GUI-29", "GUI-30", "GUI-40", "GUI-41"},
		"appearance":      {"GUI-31", "GUI-32", "GUI-33"},
		"sound":           {"GUI-34", "GUI-35", "GUI-36", "GUI-37", "GUI-38"},
		"video-site":      {"GUI-39"},
		"upgrade-desktop": {"GUI-40", "GUI-41", "GUI-06", "GUI-15"},
	} {
		got := idx.DesktopSelection(suite)
		if !slices.Equal(got, want) {
			t.Fatal(suite, got)
		}
		got[0] = "changed"
		if !slices.Equal(idx.DesktopSelection(suite), want) {
			t.Fatal("the caller could change a later plan")
		}
	}
	delete(idx.desktop, "GUI-34")
	if idx.SupportsDesktopChecks() || idx.DesktopSelection("applications") != nil {
		t.Fatal("accepted partial bundle")
	}
}

func desktopDefinition(id string) (object, PlanStep) {
	pre := "DeckLab " + id + " · test"
	steps := []object{{"command": "test", "expected": "example"}}
	hash := VisualDigest("DEMO", "Readback", pre, steps)
	item := object{"id": 12, "code": "DEMO", "name": "Readback", "prerequisite": pre, "steps": steps,
		"project": "Debian", "projects_explicit": true, "projects": []object{{"code": "Debian", "board_models": []string{"K1-MUSE-Pi-Pro", "K3-Pico-ITX"}}},
		"device_state": "idle", "device_code": "sample", "personal": true, "runnable": true, "reviewed": true, "review_status": 2,
		"target": "desktop", "execution_mode": "ai_visual", "desktop_access": "allowed", "desktop_usb_available": true, "visual_sha256": hash}
	return item, PlanStep{Kind: "visual", Stage: "team-login-desktop", DesktopTransport: "usb", CaseID: "TX-12", CaseCode: "DEMO", Catalog: strings.Repeat("1", 64), VisualSHA: hash}
}

func TestDesktopPinsAndBoardBinding(t *testing.T) {
	def, step := desktopDefinition("GUI-29")
	idx := &ReleaseIndex{desktop: map[string]visualPin{}}
	for _, name := range []string{"desktop-basics", "applications", "appearance", "sound", "video-site"} {
		for _, id := range desktopSelections[name] {
			idx.desktop[id] = visualPin{}
		}
	}
	idx.desktop["GUI-29"] = visualPin{ref: ReleaseReference{ID: "12", Code: step.CaseCode, Target: "desktop", SHA: step.VisualSHA}, profile: "GUI-29", command: "test", expected: "example"}
	for _, model := range []string{"spacemit k1-x MUSE-Pi-Pro board", "Spacemit K3 Pico-ITX"} {
		if e := idx.CheckDesktopStep(step, def, model); e != nil {
			t.Fatal(model, e)
		}
		if e := (*ReleaseIndex)(nil).CheckDesktopStep(step, def, model); e == nil {
			t.Fatal("missing installed definition")
		}
		for k, v := range (object{"id": 13, "name": "changed", "device_state": "busy", "personal": false, "device_code": "",
			"desktop_access": "denied", "desktop_usb_available": false, "reviewed": false, "review_status": 0, "project": "K3",
			"projects_explicit": false, "visual_sha256": strings.Repeat("2", 64), "runnable": false, "prerequisite": "other",
			"steps": []object{{"command": "edited", "expected": "example"}}}) {
			changed := maps.Clone(def)
			changed[k] = v
			if idx.CheckDesktopStep(step, changed, model) == nil {
				t.Error("accepted change", model, k)
			}
		}
		other := step
		other.DesktopTransport = ""
		if idx.CheckDesktopStep(other, def, model) == nil {
			t.Fatal("missing USB transport")
		}
	}
	if idx.CheckDesktopStep(step, def, "unknown") == nil {
		t.Fatal("unbound board")
	}
}

func audioState(streams int) object {
	return object{"sink": 2, "serial": 33, "channels": []string{"FL", "FR"}, "volume": []any{0.5, 0.5}, "streams": streams, "matched": streams, "mute": false}
}
func TestDesktopAudioChecks(t *testing.T) {
	before, ok := ReadAudioSnapshot(audioState(0))
	if !ok || !before.Ready() {
		t.Fatal("idle stereo sink")
	}
	for _, r := range []struct {
		probe       string
		left, right float64
		mute, pass  bool
	}{
		{"mute", .5, .5, true, true}, {"mute", .5, .5, false, false}, {"volume", .4, .4, false, true},
		{"volume", .4, .7, false, false}, {"balance", .5, .2, false, true}, {"balance", .2, .5, false, false},
	} {
		b := before
		b.Mute = r.mute
		b.Volume = []float64{r.left, r.right}
		if before.Observed(r.probe, b) != r.pass {
			t.Fatal("wrong audio judgement", r)
		}
	}
	for k, v := range (object{"volume": []any{nil, 0.5}, "channels": []string{"L", "R"}, "sink": -1, "serial": 0, "streams": 2.5, "matched": 2, "mute": nil}) {
		raw := audioState(0)
		raw[k] = v
		if _, ok = ReadAudioSnapshot(raw); ok {
			t.Fatal("bad audio sample", k)
		}
	}
	b, ok := ReadAudioSnapshot(audioState(1))
	if !ok || !before.Observed("mpv", b) || before.Restored(b) {
		t.Fatal("playing audio")
	}
	b.Serial++
	if before.Observed("mpv", b) {
		t.Fatal("new sink with reused identifier")
	}
}

func TestDesktopReplayNeedsSystemAndCleanup(t *testing.T) {
	def, step := desktopDefinition("GUI-38")
	connection := object{"boot_id": "boot", "transport": "usb", "provider": "rdp"}
	result := func(id string) object {
		return object{"id": id, "turn_id": "turn-" + id, "screenshot": object{"id": "frame-" + id}, "verdict": "PASS", "visual_verdict": "PASS", "input_confirmed": true, "desktop_connection": connection}
	}
	p := object{"boot_id": "boot", "session": "desktop", "probe": "mpv", "confirmed": true, "cleanup_confirmed": true,
		"before": audioState(0), "observed": audioState(1), "before_stop": audioState(1), "after": audioState(0),
		"second": result("TX-12-1-NEXT"), "stop": result("TX-12-1-STOP"), "motion": true}
	var tasks []any
	var receipts []object
	for i, label := range []string{"before", "observed", "before_stop", "after"} {
		tasks = append(tasks, fmt.Sprintf("t-%d", i))
		receipts = append(receipts, object{"step": "desktop-audio-" + label, "state": "completed", "outcome": "observed", "task_id": tasks[i], "request_id": fmt.Sprintf("r-%d", i)})
	}
	p["tasks"], p["task_receipts"] = tasks, receipts
	results := []object{result(signIn), result("TX-12-1")}
	run := object{"board": object{"serial": "demo"}, "lease": object{"id": "lease", "generation": 2}, "released_lease": object{"id": "lease", "generation": 2, "serial": "demo"},
		"team_case": def, "case_id": step.CaseID, "stage": step.Stage, "project": "Debian", "visual_sha256": step.VisualSHA, "desktop_transport": "usb", "desktop_connection": connection,
		"login":   object{"desktop_cleanup_confirmed": true, "boot_id": "boot", "desktop_handoff": object{"boot_id": "boot", "session": "desktop"}},
		"cases":   []object{{"id": signIn, "login_action": "sign-in"}, {"id": "TX-12-1", "session": "desktop", "team_only": true, "desktop_probe": "mpv"}},
		"results": results, "desktop_check": p}
	verify := func() bool { return VerifiedDesktopResults(run, step.CaseID, "mpv") }
	if !verify() {
		t.Fatal("complete archived result")
	}
	for _, test := range []struct{ target, changes object }{
		{p, object{"unconfirmed": true, "error": "interrupted", "cleanup_confirmed": false, "session": "new", "confirmed": false, "motion": false, "tasks": nil, "before_stop": nil, "after": audioState(1), "stop": nil}},
		{receipts[0], object{"task_id": tasks[1], "request_id": "r-1", "state": "failed", "outcome": "acknowledged", "step": "desktop-audio-after"}},
		{results[1], object{"verdict": "INCONCLUSIVE", "input_confirmed": false, "visual_verdict": "FAIL"}},
		{desktopObject(p, "stop"), object{"input_confirmed": false, "turn_id": results[1]["turn_id"], "screenshot": results[0]["screenshot"]}},
		{desktopObject(p, "second"), object{"id": "TX-12-1", "input_unconfirmed": true}},
		{connection, object{"boot_id": "other", "transport": "network"}},
		{desktopObject(run, "released_lease"), object{"generation": 3}},
	} {
		for k, v := range test.changes {
			orig, had := test.target[k]
			test.target[k] = v
			if verify() {
				t.Error("accepted incomplete playback", k)
			}
			if had {
				test.target[k] = orig
			} else {
				delete(test.target, k)
			}
		}
	}
	if !verify() {
		t.Fatal("mutated result")
	}
}
