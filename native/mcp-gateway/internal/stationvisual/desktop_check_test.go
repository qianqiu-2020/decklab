//go:build decklab_registry_slice

package stationvisual

import (
	"image"
	"image/color"
	"image/draw"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDesktopProbeBounds(t *testing.T) {
	login := loginRun{user: TestUser, desktopIdentity: desktopIdentity{boot: sequenceBoot, session: strings.Repeat("s", 40)}}
	for _, cmd := range []string{
		targetCommand(textFile, "/tmp/decklab-check-abcdefgh/check.txt", "2050:12345678", "你好", "2050:12345678:1234567890123456789"),
		targetCommand(newTextFile), targetCommand(soundRead, soundClients["music"]...),
		targetCommand(soundRestore, "123", "1234", "false", "[0.123456789,0.456789123]", "[0.23,0.34]"),
		targetCommand(osRead), targetCommand(pictureList, desktopFixtures["release-image.png"]),
		targetCommand(pictureCheck, desktopFixtures["release-image.png"], "file:///home/sample/.local/share/backgrounds/release-image.png", "2050:12345678:1234567890123456789"),
		targetCommand(settingsRead, settingsKeys("wallpaper")...), targetCommand(settingsRestore, keyboard, "[null,['true',true]]"),
	} {
		if size := len(login.userCommand(cmd)); size > 2048 {
			t.Errorf("probe exceeds command limit %d %.54s", size, cmd)
		}
	}
}

func TestDesktopMediaAndSite(t *testing.T) {
	s := Service{base: t.TempDir(), root: t.TempDir()}
	const good = "https://media.example.test/samples/video.mp4"
	name := filepath.Join(s.root, "visual-video-url.txt")
	write := func(b string) {
		t.Helper()
		if e := os.WriteFile(name, []byte(b), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if s.videoURL() != "" {
		t.Fatal("missing address")
	}
	// The host's temp directory can grant write access to additional users.
	write("")
	allowVideoReaders(t, name)
	for _, bad := range []string{
		"http://media.example.test/videos/a.mp4", "https://user@media.example.test/video",
		good + strings.Repeat(" ", 259), good + "?key=value", good + "#test", good + "\n" + good, "https://127.0.0.1/a", "https://host.local/a",
		"https://media.example.test/sub/../video", "https://media.example.test:9000/video",
	} {
		write(bad)
		if s.videoURL() != "" {
			t.Fatal("unexpected video input", bad)
		}
	}
	write(good + "\n")
	if s.videoURL() != good {
		t.Fatal("missing reviewed URL")
	}
	checkUntrustedVideoFile(t, name, &s)
	const movie = "release-av.mp4"
	root := filepath.Join(s.base, "visual-fixtures")
	if e := os.Mkdir(root, 0700); e != nil {
		t.Fatal(e)
	}
	if s.desktopFile(movie) != filepath.Join(s.root, "visual-fixtures", movie) {
		t.Fatal("missing bundled fallback")
	}
	bundled := filepath.Join(s.root, "desktop-runtime", "visual-fixtures", movie)
	if e := os.MkdirAll(filepath.Dir(bundled), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(bundled, []byte("fixture"), 0600); e != nil {
		t.Fatal(e)
	}
	if s.desktopFile(movie) != bundled || s.desktopSample(movie) {
		t.Fatal("desktop runtime sample must be found and verified")
	}
	if e := os.WriteFile(filepath.Join(root, movie), []byte("different"), 0600); e != nil {
		t.Fatal(e)
	}
	if s.desktopFile(movie) != filepath.Join(root, movie) || s.desktopSample(movie) || s.desktopSample("unknown") {
		t.Fatal("unverified media")
	}
}

func TestDesktopMotionRequiresContentChange(t *testing.T) {
	a, b := image.NewRGBA(image.Rect(0, 0, 320, 180)), image.NewRGBA(image.Rect(0, 0, 320, 180))
	mark := image.NewUniform(color.White)
	draw.Draw(b, image.Rect(0, 158, 320, 180), mark, image.Point{}, draw.Src)
	if movingPicture(a, b) || movingPicture(a, a) || movingPicture(nil, b) || movingPicture(a, image.NewRGBA(image.Rect(0, 0, 200, 100))) {
		t.Fatal("accepted controls only or mismatched images")
	}
	draw.Draw(b, image.Rect(100, 62, 200, 108), mark, image.Point{}, draw.Src)
	if !movingPicture(a, b) {
		t.Fatal("no change detected")
	}
}

func TestDesktopFileReadbackAndReplacement(t *testing.T) {
	const name = "/tmp/decklab-check-abcdefgh/check.txt"
	for _, scenario := range []string{"ok", "different", "replaced", "invalid", "wrong-dir"} {
		t.Run(scenario, func(t *testing.T) {
			o := desktopObservation{probe: "codium", proof: Object{}}
			var called []string
			o.execute = func(label, src string, args ...string) (Object, error) {
				called = append(called, label)
				switch label {
				case "text-new":
					if scenario == "wrong-dir" {
						return Object{"path": "/tmp/check.txt", "identity": "123:24"}, nil
					}
					return Object{"path": name, "identity": "123:24"}, nil
				case "text-check":
					if !slices.Equal(args, []string{name, "123:24", "你好"}) {
						t.Fatal("wrong test file", args)
					}
					if scenario == "invalid" {
						return Object{"signature": "?", "matches": true}, nil
					}
					return Object{"signature": "123:25:26", "matches": scenario != "different"}, nil
				case "text-remove":
					if !slices.Equal(args, []string{name, "123:24", "你好", "123:25:26"}) {
						t.Fatal("missing file identity")
					}
					if scenario == "replaced" {
						return nil, problem(409, "changed")
					}
				default:
					t.Fatal("unexpected action", label)
				}
				return Object{}, nil
			}
			steps, e := o.start("save to {file}")
			if scenario == "wrong-dir" {
				if e == nil || len(called) != 1 {
					t.Fatal("accepted different directory")
				}
				return
			}
			if e != nil || steps != "save to "+name {
				t.Fatal(steps, e)
			}
			e = o.observe()
			if scenario == "invalid" {
				if e == nil || o.finish() == nil || len(called) != 2 {
					t.Fatal("removed unconfirmed file")
				}
				return
			}
			if e != nil || o.proof["confirmed"] != (scenario != "different") {
				t.Fatal(e, o.proof)
			}
			if e = o.finish(); (e == nil) != (scenario != "replaced") || (o.proof["cleanup_confirmed"] == true) != (e == nil) {
				t.Fatal(e, o.proof)
			}
		})
	}
}

func TestDesktopSettingsLeaveExternalChangesAlone(t *testing.T) {
	o := desktopObservation{probe: "wallpaper", proof: Object{}}
	mock := func(wall string) Object {
		data := Object{"dark": false}
		for _, key := range settingsKeys("wallpaper") {
			data[key] = []any{nil, "default"}
		}
		data[background+"picture-uri"] = []any{nil, "file:///usr/share/backgrounds/" + wall}
		return data
	}
	o.execute = func(label, src string, args ...string) (Object, error) {
		switch label {
		case "settings-original":
			return mock("first"), nil
		case "settings-changed":
			return mock("second"), nil
		case "settings-current":
			return mock("third"), nil
		default:
			t.Fatal("overwrote concurrent user's choice")
		}
		return nil, nil
	}
	if _, e := o.start("test"); e != nil {
		t.Fatal(e)
	}
	if e := o.observe(); e != nil || o.proof["confirmed"] != true {
		t.Fatal("expected observed wallpaper")
	}
	if o.finish() == nil || o.proof["cleanup_confirmed"] == true {
		t.Fatal("concurrent change ignored")
	}
}

// The first input can have its own archived frame even when the tool trace
// only lists the surrounding frames. Auxiliary turns must not shadow it.
func TestDesktopArchivedLoginAndPlayback(t *testing.T) {
	var archive Service
	archive.Init(t.TempDir(), t.TempDir(), true)
	run := uid()
	dir := filepath.Join(archive.runs, run)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	login := Object{"id": "GUI-25", "turn_id": uid(), "screenshot": Object{"id": "frame-5"},
		"input_observations": []Object{{"image": "GUI-25-before-1.png", "frame": Object{"id": "frame-2"}}}}
	main := Object{"id": "TX-1234-1", "turn_id": uid(), "screenshot": Object{"id": "frame-6"}}
	next := Object{"id": "TX-1234-1-NEXT", "turn_id": uid(), "screenshot": Object{"id": "frame-7"}}
	stop := Object{"id": "TX-1234-1-STOP", "turn_id": uid(), "screenshot": Object{"id": "frame-9"}}
	m := Object{"run_id": run, "state": "completed", "board": Object{"serial": "example-board"},
		"cases": []Object{{"id": login["id"]}, {"id": main["id"]}}, "results": []Object{login, main},
		"desktop_steps": []Object{playbackStep(main, "second"), playbackStep(main, "stop")},
		"desktop_check": Object{"second": next, "stop": stop}}
	if err := saveJSON(filepath.Join(dir, "run.json"), m); err != nil {
		t.Fatal(err)
	}
	state, frames, err := archive.Archive(run)
	if err != nil || state != "completed" || len(frames) != 4 || obj(obj(frames, str(login, "turn_id")), "frame-2")["before"] != "1" {
		t.Fatal("missing archived turns", err)
	}
	for _, v := range []struct {
		id, before, frame string
		data              byte
	}{
		{"GUI-25", "1", "frame-2", 88},
		{"GUI-25", "", "frame-5", 55},
		{"TX-1234-1-NEXT", "", "frame-7", 77},
		{"TX-1234-1-STOP", "", "frame-9", 99},
	} {
		name := v.id
		q := Object{"run_id": run, "case_id": v.id, "recorded": "1", "format": "png"}
		if v.before != "" {
			name += "-before-" + v.before
			q["before"] = v.before
		}
		expected := syntheticPNG(v.data)
		if err := os.WriteFile(filepath.Join(dir, name+".png"), expected, 0600); err != nil {
			t.Fatal(err)
		}
		_, raw, e := archive.Replay(t.Context(), nil, "example-board", q)
		if e != nil || !slices.Equal(raw, expected) {
			t.Fatal(v.id, v.before, e)
		}
		delete(q, "before")
		q["frame_id"] = v.frame
		_, raw, e = archive.Replay(t.Context(), nil, "example-board", q)
		if e != nil || !slices.Equal(raw, expected) {
			t.Fatal("frame", v.frame, e)
		}
		if _, _, err := archive.Replay(t.Context(), nil, "other-board", q); err == nil {
			t.Fatal("cross-board access")
		}
	}
	for _, q := range []Object{
		{"run_id": run, "case_id": "GUI-25", "before": "1"},
		{"run_id": run, "case_id": "GUI-25", "recorded": "1", "before": "2"},
		{"run_id": run, "case_id": "TX-1234-1-STOP", "recorded": "1", "frame_id": "frame-7"},
	} {
		if _, _, err := archive.Replay(t.Context(), nil, "example-board", q); err == nil {
			t.Fatal("wrong archive selection", q)
		}
	}
}
