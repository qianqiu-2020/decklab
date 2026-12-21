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
	desktopIdentity
	inputs, drags int
	shown         Object
}

func (d *DesktopTurn) BindVolumeComparison(parent *DesktopTurn, boot string) error {
	scope, ok := d.comparisonIdentity(parent, boot)
	if !ok {
		return fail(409, "无法核对当前登录会话和音量步骤")
	}
	d.volume = &volumeComparison{desktopIdentity: scope}
	return nil
}

func slider(screen Object, point Object, prefix string) image.Rectangle {
	frame := obj(screen["frame"])
	data, e := base64.StdEncoding.Strict().DecodeString(str(screen["png_base64"]))
	if e != nil {
		return image.Rectangle{}
	}
	return visualframe.SliderFill(data, number(frame["width"]), number(frame["height"]), number(point[prefix+"x"]), number(point[prefix+"y"]))
}

func (d *DesktopTurn) volumeDrags(frame, image64 string) []Object {
	p := d.volume
	if p == nil || p.drags == 0 || d.InputUnconfirmed || p.session != d.SessionID || p.serial != d.Serial ||
		d.Connection["boot_id"] != p.boot || d.Connection["provider"] != "rdp" ||
		frame == "" || frame != d.frame["id"] || frame != obj(d.Screenshot["frame"])["id"] || image64 == "" || image64 != d.Screenshot["png_base64"] {
		return nil
	}
	var drags []Object
	for _, ev := range d.Events {
		if ev["tool"] != "drag_desktop" {
			continue
		}
		if ev["ok"] != true || ev["state"] != "completed" || ev["outcome"] != "acknowledged" || str(ev["id"]) == "" ||
			str(ev["request_id"]) == "" || ev["session_id"] != p.session || obj(ev["input"])["action"] != "drag" {
			return nil
		}
		drags = append(drags, ev)
	}
	if len(drags) != p.drags || len(drags) > 2 {
		return nil
	}
	return drags
}

func (d *DesktopTurn) beforeDrag(drag Object) (Object, int) {
	var match Object
	index := 0
	for j, screen := range d.IntermediateScreenshots {
		f := obj(screen["frame"])
		if f["id"] != drag["frame_id"] {
			continue
		}
		if match != nil || str(f["id"]) == "" || f["id"] == d.frame["id"] || f["width"] != d.frame["width"] || f["height"] != d.frame["height"] ||
			screen["input_index"] != drag["input_index"] {
			return nil, 0
		}
		match, index = screen, j+1
	}
	return match, index
}

// Only refine a requested return gesture. Do not add a drag or act on
// the position of an earlier screenshot without its acknowledged input.
func (d *DesktopTurn) restoreVolume(op Object) Object {
	drags := d.volumeDrags(str(d.frame["id"]), str(d.Screenshot["png_base64"]))
	if _, fits := d.inputFrameSpace(true); len(drags) != 1 || !fits {
		return nil
	}
	screen, _ := d.beforeDrag(drags[0])
	if screen == nil {
		return nil
	}
	a, err := base64.StdEncoding.Strict().DecodeString(str(screen["png_base64"]))
	if err != nil {
		return nil
	}
	b, err := base64.StdEncoding.Strict().DecodeString(str(d.Screenshot["png_base64"]))
	if err != nil {
		return nil
	}
	points := func(v Object) [2]image.Point {
		return [2]image.Point{image.Pt(number(v["x"]), number(v["y"])), image.Pt(number(v["end_x"]), number(v["end_y"]))}
	}
	adjusted, ok := visualframe.SliderReturn(a, b, number(d.frame["width"]), number(d.frame["height"]), points(obj(drags[0]["input"])), points(op))
	if !ok {
		return nil
	}
	requested := picked(op, "x", "y", "end_x", "end_y")
	op["x"], op["y"], op["end_x"], op["end_y"] = adjusted[0].X, adjusted[0].Y, adjusted[1].X, adjusted[1].Y
	return requested
}

func (d *DesktopTurn) volumeImages(frame, image64 string) (string, string, Object) {
	drags := d.volumeDrags(frame, image64)
	if drags == nil {
		return "", "", nil
	}
	var images [2]string
	var tracks [2]image.Rectangle
	var indices [2]int
	for i, drag := range drags {
		screen, index := d.beforeDrag(drag)
		indices[i] = index
		images[i] = str(screen["png_base64"])
		tracks[i] = slider(screen, obj(drag["input"]), "")
		if tracks[i].Empty() {
			return "", "", nil
		}
	}
	if len(drags) == 1 {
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
	// A refined drop lands near the outer edge of the handle. Locate
	// the final fill at the original handle, even when it fell short.
	requested := obj(drags[1]["requested_input"])
	target, prefix := up, "end_"
	if requested != nil {
		target, prefix = down, ""
	}
	last := slider(d.Screenshot, target, prefix)
	if last.Empty() || first.Min != last.Min || first.Max.Y != last.Max.Y {
		return "", "", nil
	}
	evidence := Object{"initial_before_input": indices[0], "before_input": indices[1], "initial_frame_id": drags[0]["frame_id"],
		"frame_id": drags[1]["frame_id"], "current_frame_id": frame, "initial_x": first.Max.X - 1, "lower_x": lower.Max.X - 1,
		"current_x": last.Max.X - 1, "restored": last == first}
	if requested != nil {
		evidence["restore_drag"] = Object{"requested": requested, "actual": picked(up, "x", "y", "end_x", "end_y"), "request_id": drags[1]["request_id"]}
	}
	return images[0], images[1], evidence
}

func (d *DesktopTurn) VolumeEvidence() Object {
	p := d.volume
	if p == nil || p.shown == nil || d.InputUnconfirmed || p.session != d.SessionID || p.serial != d.Serial ||
		d.Connection["boot_id"] != p.boot || d.Connection["provider"] != "rdp" ||
		p.shown["current_frame_id"] != d.frame["id"] || p.shown["current_frame_id"] != obj(d.Screenshot["frame"])["id"] {
		return nil
	}
	return p.shown
}
