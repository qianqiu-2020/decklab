//go:build decklab_registry_slice

package stationagent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"image/png"
	"maps"
)

const (
	VideoComparison = "video_comparison"
	MusicComparison = "music_comparison"
	musicPlaying    = "target-and-pause-in-both"
)

// One reviewed playback step, not the entire login or desktop run. Images
// stay in the normal replay store, under the original size and count limits.
type playbackComparison struct {
	desktopIdentity
	kind, run, turn string
	shown           Object
}

func (d *DesktopTurn) BindPlaybackComparison(kind string, parent *DesktopTurn, boot, run, turn string) error {
	scope, ok := d.comparisonIdentity(parent, boot)
	if !ok || d.pinyin != nil || kind != MusicComparison && kind != VideoComparison || CheckID(run, turn) != nil {
		return fail(409, "无法核对播放步骤、桌面会话和启动")
	}
	d.playback = &playbackComparison{desktopIdentity: scope, kind: kind, run: run, turn: turn}
	return nil
}

func (d *DesktopTurn) playbackCurrent() bool {
	v := d.playback
	return v != nil && !d.InputUnconfirmed && d.SessionID == v.session && d.Serial == v.serial &&
		d.Connection["boot_id"] == v.boot && d.Connection["provider"] == "rdp" &&
		str(d.frame["id"]) != "" && obj(d.Screenshot["frame"])["id"] == d.frame["id"]
}

// Read exactly the two most recent tool results. Model calls between
// captures are expected. No input, failed observation or missing archive
// can be skipped, even if an older pair looked suitable.
func (t *Turn) playbackImages(ctx context.Context) (string, Object) {
	d := t.Desktop
	v := d.playback
	if v == nil || t.Chats == nil || t.TurnID != v.turn || !d.playbackCurrent() || t.frame != d.frame["id"] ||
		t.image == "" || t.image != d.Screenshot["png_base64"] || len(t.events) < 3 ||
		visualVerdict("PASS", t.events, d.Mode) != "PASS" {
		return "", nil
	}
	n := len(t.events)
	if t.events[n-2]["tool"] != "capture_desktop" || t.events[n-1]["tool"] != "capture_desktop" {
		return "", nil
	}
	archived, err := t.Chats.Turn(ctx, v.run, v.turn)
	if err != nil || archived["state"] != "running" {
		return "", nil
	}
	steps := ReplaySteps(objects(archived["events"]))
	j := len(steps) - 1
	pair := Object{}
	var previous string
	for i, key := range []string{"current", "previous"} {
		for j >= 0 && steps[j]["tool"] == "call_model" {
			j--
		}
		if j < 0 {
			return "", nil
		}
		e, live := steps[j], t.events[n-1-i]
		id := str(e["replay_frame"])
		frame := obj(e["frame"])
		idx, ok := integer(e["step"])
		at, dated := integer(e["at"])
		if e["tool"] != "capture_desktop" || !ok || idx != n-1-i || !dated || at <= 0 || e["phase"] != "tool-end" ||
			e["ok"] != true || live["ok"] != true || id == "" || id != frame["id"] || id != live["replay_frame"] ||
			i == 0 && id != t.frame || i == 1 && at >= number(obj(pair["current"])["at"]) {
			return "", nil
		}
		for _, old := range t.events[:idx] {
			if obj(old["frame"])["id"] == id {
				return "", nil
			}
		}
		data, err := t.Chats.Frame(ctx, v.run, v.turn, id, "")
		if err != nil {
			return "", nil
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width != number(frame["width"]) || cfg.Height != number(frame["height"]) ||
			cfg.Width != number(d.frame["width"]) || cfg.Height != number(d.frame["height"]) {
			return "", nil
		}
		image := base64.StdEncoding.EncodeToString(data)
		digest := sha256.Sum256([]byte(image))
		if hex.EncodeToString(digest[:]) != frame["image_digest"] || frame["image_digest"] != obj(live["frame"])["image_digest"] || i == 0 && image != t.image {
			return "", nil
		}
		if i == 1 {
			previous = image
		}
		pair[key] = Object{"index": j + 1, "step": idx, "at": at, "replay_frame": id}
		j--
	}
	pair["same_image"] = previous == t.image
	return previous, pair
}

// The model supplies only visible timer readings and player state, never IDs,
// timestamps, session information or the choice of replay frames.
func (d *DesktopTurn) playbackReport(report Object) {
	if !d.playbackCurrent() || d.playback.shown == nil {
		return
	}
	evidence := maps.Clone(d.playback.shown)
	evidence["reported"] = true
	if d.playback.kind == MusicComparison && report["player"] != nil {
		evidence["player"] = report["player"]
	}
	for _, k := range []string{"previous_ms", "current_ms"} {
		if n, ok := integer(report[k]); ok {
			evidence[k] = n
		}
	}
	d.playback.shown = evidence
}

func (d *DesktopTurn) PlaybackEvidence(kind string) (Object, bool) {
	if !d.playbackCurrent() || d.playback.kind != kind {
		return nil, false
	}
	ev := d.playback.shown
	if obj(ev["current"])["replay_frame"] != d.frame["id"] {
		return nil, false
	}
	a, ok := integer(ev["previous_ms"])
	b, read := integer(ev["current_ms"])
	// GNOME Music displays elapsed m:ss in the bottom player. Changes in
	// the progress bar, total duration or a search result alone do not count.
	if kind == MusicComparison && (ev["player"] != musicPlaying || a%1000 != 0 || b%1000 != 0) {
		return ev, false
	}
	return ev, ev["reported"] == true && ev["same_image"] == false && ok && read && a >= 0 && b > a
}
