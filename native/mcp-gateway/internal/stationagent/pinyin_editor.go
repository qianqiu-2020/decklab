//go:build decklab_registry_slice

package stationagent

import (
	"encoding/base64"
	"fmt"
	"image"
	"maps"
	"strings"

	"decklab/mcp-gateway/internal/visualframe"
)

// Offer only the next operation on the latest archived frame. This can
// narrow the original catalog, never send input or establish a verdict.
func (d *DesktopTurn) editorTools(definitions []Object, frame, png string) ([]Object, string) {
	p := d.pinyin
	s := p.progress
	p.editorControls = map[string]Object{}
	ready := frame != "" && frame == d.frame["id"] && png == d.Screenshot["png_base64"] && d.pinyinEvidence()
	var icon image.Rectangle
	if ready && !s.complete {
		if data, err := base64.StdEncoding.Strict().DecodeString(png); err == nil {
			icon = visualframe.EditorLauncher(data, number(d.frame["width"]), number(d.frame["height"]))
		}
	}
	click := ready && !s.launched
	var keys []string
	var hint string
	switch {
	case !ready:
		hint = "The original frame or receipt is unavailable. Report INCONCLUSIVE."
	case s.complete:
		hint = "New document shortcut acknowledged. Verify the blank document and caret on screen. Report the verdict without further input."
	case s.launched && !icon.Empty():
		hint = "Launch already requested but the dock is still visible. Capture again without input. If the editor fails to appear, report INCONCLUSIVE."
	case s.launched:
		keys = []string{"Control_L", "n"}
		hint = "Launch requested. Only after verifying GNOME Text Editor in front, press [\"Control_L\",\"n\"] once. If still loading, capture again. Stop if a different app opened."
	case !icon.Empty():
		center := icon.Min.Add(icon.Max).Div(2)
		hint = fmt.Sprintf("The overview may already be open. Verify the Text Editor icon (orange pencil on paper) in the dock near (%d, %d) on THIS frame. If confirmed click it once. Do not toggle Super or search. If unsure report INCONCLUSIVE.", center.X, center.Y)
	case !s.overview:
		keys = []string{"Super_L"}
		hint = "Click a visible Text Editor icon first. Search bar and dock mean Activities is already open. Never toggle it closed. Only on the ordinary desktop press Super_L once."
	default:
		// Derive the next possible keys from the same sequence check
		// used at dispatch. A list of letters would send a chord.
		for _, k := range []string{"t", "e", "x", "space", "d", "i", "o", "r", "Return"} {
			if _, ok := p.next(Object{"action": "key", "keys": []string{k}}); ok {
				keys = append(keys, k)
			}
		}
		hint = "Super_L already sent. Verify Activities is open. Prefer clicking the editor icon. Otherwise search one key per call (" + strings.Join(keys, " or ") + "). Only use Return on a confirmed editor result."
	}
	var offered []Object
	for _, def := range definitions {
		f := obj(def["function"])
		name := str(f["name"])
		if desktopInputs[name] == "" {
			offered = append(offered, def)
			continue
		}
		schema := maps.Clone(obj(f["parameters"]))
		fields := maps.Clone(obj(schema["properties"]))
		fields["frame_id"] = Object{"type": "string", "enum": []string{frame}}
		switch {
		case name == "click_desktop" && click:
			if !icon.Empty() {
				fields["x"] = Object{"type": "integer", "minimum": icon.Min.X, "maximum": icon.Max.X - 1}
				fields["y"] = Object{"type": "integer", "minimum": icon.Min.Y, "maximum": icon.Max.Y - 1}
			}
		case name == "press_desktop_key" && len(keys) > 0:
			n := 1
			if s.launched {
				n = 2
			}
			fields["keys"] = Object{"type": "array", "minItems": n, "maxItems": n, "items": Object{"type": "string", "enum": keys}}
		default:
			continue
		}
		schema["properties"] = fields
		p.editorControls[name] = schema
		fn := maps.Clone(f)
		fn["parameters"] = schema
		fn["description"] = hint
		offered = append(offered, Object{"type": "function", "function": fn})
	}
	return offered, hint
}

// Validate the current frame's narrower controls after the same key
// normalization as the collector. Ctrl+n and [Control_L, n] are one chord.
func (p *pinyinStep) editorAllows(name string, args, op Object) bool {
	if p.editorControls == nil {
		return true
	}
	if op["action"] == "key" {
		normalized := []any{}
		for _, key := range names(op["keys"]) {
			normalized = append(normalized, key)
		}
		args = maps.Clone(args)
		args["keys"] = normalized
	}
	return valid(p.editorControls[name], args)
}
