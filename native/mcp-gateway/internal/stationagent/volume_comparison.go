//go:build decklab_registry_slice

package stationagent

import (
	"encoding/base64"
	"image"

	"decklab/mcp-gateway/internal/visualframe"
)

// Use only the two drag receipts from this verified desktop step. Opening
// Settings may take other inputs, so image ordinals alone are not proof.
type volumeComparison struct {
	session, serial, boot string
	drags                 int
	shown                 Object
}

func (d *DesktopTurn) BindVolumeComparison(parent *DesktopTurn, boot string) error {
	if parent == nil || !parent.reserved || parent.initialSetup || parent.openUnconfirmed || parent.InputUnconfirmed ||
		d.SessionID == "" || parent.SessionID != d.SessionID || d.Serial == "" || parent.Serial != d.Serial ||
		boot == "" || parent.Connection["boot_id"] != boot || parent.Connection["provider"] != "rdp" ||
		d.Mode != "interact" || !d.IncludeScreenshot || d.CompareFirstInput || d.setup != nil || d.volume != nil ||
		d.frame != nil || d.Screenshot != nil || len(d.IntermediateScreenshots) != 0 || len(d.Events) != 0 {
		return fail(409, "无法核对当前登录会话和音量步骤")
	}
	d.volume = &volumeComparison{session: d.SessionID, serial: d.Serial, boot: boot}
	return nil
}

func (p *volumeComparison) matches(session Object) bool {
	return session["id"] == p.session && session["serial"] == p.serial && session["boot_id"] == p.boot && session["provider"] == "rdp"
}

func slider(screen Object, point Object, prefix string) image.Rectangle {
	frame := obj(screen["frame"])
	data, e := base64.StdEncoding.Strict().DecodeString(str(screen["png_base64"]))
	if e != nil {
		return image.Rectangle{}
	}
	return visualframe.SliderFill(data, number(frame["width"]), number(frame["height"]), number(point[prefix+"x"]), number(point[prefix+"y"]))
}

func (d *DesktopTurn) volumeImages(frame, image64 string) (string, string, Object) {
	p := d.volume
	if p == nil || p.drags == 0 || d.InputUnconfirmed || p.session != d.SessionID || p.serial != d.Serial ||
		frame == "" || frame != d.frame["id"] || frame != obj(d.Screenshot["frame"])["id"] || image64 == "" || image64 != d.Screenshot["png_base64"] {
		return "", "", nil
	}
	var drags []Object
	for _, ev := range d.Events {
		if ev["tool"] != "drag_desktop" {
			continue
		}
		if ev["ok"] != true || ev["state"] != "completed" || ev["outcome"] != "acknowledged" || str(ev["id"]) == "" ||
			str(ev["request_id"]) == "" || ev["session_id"] != p.session || obj(ev["input"])["action"] != "drag" {
			return "", "", nil
		}
		drags = append(drags, ev)
	}
	if len(drags) != p.drags || len(drags) > 2 {
		return "", "", nil
	}
	var images [2]string
	var tracks [2]image.Rectangle
	var indices [2]int
	for i, drag := range drags {
		for j, screen := range d.IntermediateScreenshots {
			f := obj(screen["frame"])
			if f["id"] != drag["frame_id"] {
				continue
			}
			if indices[i] != 0 || str(f["id"]) == "" || f["id"] == frame || f["width"] != d.frame["width"] || f["height"] != d.frame["height"] {
				return "", "", nil
			}
			indices[i] = j + 1
			images[i] = str(screen["png_base64"])
			tracks[i] = slider(screen, obj(drag["input"]), "")
		}
		if tracks[i].Empty() {
			return "", "", nil
		}
	}
	if p.drags == 1 {
		return images[0], "", nil
	}
	first, lower := tracks[0], tracks[1]
	down, up := obj(drags[0]["input"]), obj(drags[1]["input"])
	// Both drag endpoints must target the same track. A different slider
	// or an unrelated screen change cannot establish this transition.
	if number(down["end_x"]) >= number(down["x"]) || number(up["end_x"]) <= number(up["x"]) ||
		slider(d.IntermediateScreenshots[indices[1]-1], down, "end_") != lower {
		return "", "", nil
	}
	if indices[0] >= indices[1] || drags[0]["id"] == drags[1]["id"] || drags[0]["request_id"] == drags[1]["request_id"] ||
		first.Min != lower.Min || first.Max.Y != lower.Max.Y || lower.Max.X >= first.Max.X {
		return "", "", nil
	}
	last := slider(d.Screenshot, up, "end_")
	if last.Empty() || first.Min != last.Min || first.Max.Y != last.Max.Y {
		return "", "", nil
	}
	evidence := Object{"initial_before_input": indices[0], "before_input": indices[1], "initial_frame_id": drags[0]["frame_id"],
		"frame_id": drags[1]["frame_id"], "current_frame_id": frame, "initial_x": first.Max.X - 1, "lower_x": lower.Max.X - 1,
		"current_x": last.Max.X - 1, "restored": last == first}
	return images[0], images[1], evidence
}

func (d *DesktopTurn) VolumeEvidence() Object {
	p := d.volume
	if p == nil || p.shown == nil || d.InputUnconfirmed || p.session != d.SessionID || p.serial != d.Serial ||
		p.shown["current_frame_id"] != d.frame["id"] || p.shown["current_frame_id"] != obj(d.Screenshot["frame"])["id"] {
		return nil
	}
	return p.shown
}
