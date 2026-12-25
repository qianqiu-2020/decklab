//go:build decklab_registry_slice

package stationagent

import "slices"

// Only stationvisual can opt in, after verifying the reviewed definition and
// the local built-in. A fresh step borrows the open session, never its frames.
const (
	SetupMenu     = "menu"
	SetupLanguage = "language"
)

type setupComparison struct {
	kind, session, serial, boot string
	clicks                      int
	typed, finished             bool
	before                      int // one-based index into this turn's bounded input archive
	shown                       string
}

func (d *DesktopTurn) BindSetupComparison(parent *DesktopTurn, kind string) error {
	if (kind != SetupMenu && kind != SetupLanguage) || parent == nil || !parent.reserved || !parent.initialSetup ||
		parent.openUnconfirmed || d.Serial == "" || parent.Serial != d.Serial || d.SessionID == "" || d.SessionID != parent.SessionID ||
		d.Mode != "interact" || !d.IncludeScreenshot || d.CompareFirstInput || d.setup != nil || d.volume != nil || d.playback != nil || d.frame != nil ||
		d.Screenshot != nil || len(d.IntermediateScreenshots) != 0 || len(d.Events) != 0 {
		return fail(409, "无法核对首次设置的原始会话和步骤")
	}
	d.setup = &setupComparison{kind: kind, session: d.SessionID, serial: d.Serial, boot: str(parent.Connection["boot_id"])}
	return nil
}

func (p *setupComparison) matches(session Object) bool {
	return session["id"] == p.session && session["serial"] == p.serial && session["login_stage"] == "initial" &&
		str(session["boot_id"]) == p.boot
}

// Validate the normalized operation, not the model's description. Only the
// explicitly public search term may appear on an earlier comparison frame.
func (p *setupComparison) allows(op Object) bool {
	if p.finished {
		return false
	}
	if p.kind == SetupMenu {
		return p.clicks == 0 && op["action"] == "click" ||
			p.clicks == 1 && op["action"] == "key" && slices.Equal(names(op["keys"]), []string{"Escape"})
	}
	// A pre-existing search may first require clicking the clear button.
	return op["action"] == "click" && (p.typed || p.clicks < 2) ||
		op["action"] == "text" && !p.typed && p.clicks > 0 && op["text"] == "English"
}

func (p *setupComparison) observe(op, receipt Object, n int, screens []Object) {
	if receipt["state"] != "completed" || receipt["outcome"] != "acknowledged" || str(receipt["id"]) == "" ||
		receipt["session_id"] != p.session {
		return
	}
	if op["action"] == "key" || p.typed {
		p.finished = true
		// No fallback to the last retained image if this one hit a size cap.
		if len(screens) == n+1 && obj(screens[n]["frame"])["id"] == receipt["frame_id"] {
			p.before = n + 1
		}
	} else if op["action"] == "text" {
		p.typed = true
	} else {
		p.clicks++
	}
}

func (d *DesktopTurn) setupImage(frame, image string) string {
	p := d.setup
	if p == nil || p.before == 0 || p.before > len(d.IntermediateScreenshots) || d.InputUnconfirmed || p.session != d.SessionID ||
		p.serial != d.Serial || frame == "" || frame != d.frame["id"] || frame != obj(d.Screenshot["frame"])["id"] ||
		image == "" || image != d.Screenshot["png_base64"] {
		return ""
	}
	before := d.IntermediateScreenshots[p.before-1]
	if id := str(obj(before["frame"])["id"]); id == "" || id == frame {
		return ""
	}
	return str(before["png_base64"])
}

// The run receipt references existing replay images, never another PNG copy.
func (d *DesktopTurn) SetupEvidence() Object {
	p := d.setup
	if p == nil || p.shown == "" || d.setupImage(p.shown, str(d.Screenshot["png_base64"])) == "" {
		return nil
	}
	return Object{"before_input": p.before, "frame_id": obj(d.IntermediateScreenshots[p.before-1]["frame"])["id"], "current_frame_id": p.shown}
}
