//go:build decklab_registry_slice

package stationagent

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Each business step borrows a single already-open desktop. No typed
// characters are written to the trace. The receipts link the operations
// approved here to their archived frames and the collector task IDs.
type pinyinStep struct {
	step                                       int
	session, serial, boot, provider, transport string
	progress                                   pinyinProgress
	inputs                                     []pinyinReceipt
	editorControls                             map[string]Object
}

type pinyinReceipt struct {
	frame, digest, request, task, action string
}

type pinyinProgress struct {
	overview, launched, closing, moved, complete bool
	search                                       string // Only prefixes of the public application name.
}

func (d *DesktopTurn) BindPinyinStep(parent *DesktopTurn, step int) error {
	if step < 1 || step > 10 || parent == nil || !parent.reserved || parent.initialSetup || parent.openUnconfirmed || parent.InputUnconfirmed ||
		d.SessionID == "" || d.SessionID != parent.SessionID || d.Serial == "" || d.Serial != parent.Serial ||
		d.Mode != "interact" || !d.IncludeScreenshot || d.pinyin != nil || d.setup != nil || d.volume != nil || d.playback != nil ||
		d.frame != nil || d.Screenshot != nil || len(d.Events) != 0 || len(d.IntermediateScreenshots) != 0 || d.InputUnconfirmed || d.InputLimits != nil {
		return fail(409, "无法核对拼音专项的原始会话和步骤")
	}
	c := parent.Connection
	d.pinyin = &pinyinStep{step: step, session: d.SessionID, serial: d.Serial, boot: str(c["boot_id"]), provider: str(c["provider"]), transport: str(c["transport"])}
	d.InputLimits = Object{"press_desktop_key": 1}
	switch step {
	case 1:
		// The first image can show the opposite Activities state. Keep it
		// in the replay, but target only the current screen while launching.
		d.CompareFirstInput = false
		d.InputLimits = Object{"press_desktop_key": 14, "click_desktop": 1}
	case 8:
		d.InputLimits["click_desktop"] = 1
	case 10:
		d.InputLimits = Object{"press_desktop_key": 6, "click_desktop": 1}
	}
	return nil
}

func (p *pinyinStep) matches(session Object) bool {
	return session["id"] == p.session && session["serial"] == p.serial &&
		str(session["boot_id"]) == p.boot && str(session["provider"]) == p.provider && str(session["transport"]) == p.transport
}

// Match normalized operations before sending any input, not tool names,
// model explanations or the visible text of a search field.
func (p *pinyinStep) next(op Object) (pinyinProgress, bool) {
	s := p.progress
	click := op["action"] == "click" && op["button"] == "left"
	key := ""
	if op["action"] == "key" {
		key = strings.Join(names(op["keys"]), "+")
	}
	if s.complete || key == "" && !click {
		return s, false
	}
	switch p.step {
	case 1:
		switch {
		case s.launched:
			s.complete = key == "Control_L+n"
		case click, s.overview && key == "Return" && (s.search == "text" || s.search == "editor" || s.search == "text editor"):
			s.launched = true
			return s, true
		case !s.overview && key == "Super_L":
			s.overview = true
			return s, true
		case s.overview && (len(key) == 1 || key == "space"):
			if key == "space" {
				key = " "
			}
			s.search += key
			return s, strings.HasPrefix("text editor", s.search) || strings.HasPrefix("editor", s.search)
		}
	case 2, 9:
		s.complete = key == "Control_L+space"
	case 3, 4, 5, 6, 7:
		s.complete = key == string("nihao"[p.step-3])
	case 8:
		s.complete = click || key == "space" || len(key) == 1 && key[0] >= '1' && key[0] <= '9'
	case 10:
		switch {
		case !s.closing:
			s.closing = key == "Control_L+w"
			return s, s.closing
		case key == "Tab" || key == "Shift_L+Tab" || key == "Left" || key == "Right":
			s.moved = true
			return s, true
		default:
			s.complete = click || s.moved && key == "Return"
		}
	}
	return s, s.complete
}

// The in-memory screenshot array is intentionally capped at four. Use
// the original replay for every before/after frame, including longer
// application searches. No successful action may be skipped or replayed.
func (d *DesktopTurn) pinyinEvidence() bool {
	p := d.pinyin
	if p == nil || d.InputUnconfirmed || d.SessionID != p.session || d.Serial != p.serial || d.frame == nil ||
		str(d.Connection["boot_id"]) != p.boot || str(d.Connection["provider"]) != p.provider || str(d.Connection["transport"]) != p.transport {
		return false
	}
	var frame, digest string
	seen := map[string]bool{}
	i := 0
	for _, ev := range d.Events {
		if ev["ok"] != true || ev["error"] != nil {
			return false
		}
		if ev["tool"] == "capture_desktop" {
			f := obj(ev["frame"])
			frame, digest = str(f["id"]), str(f["image_digest"])
			if frame == "" || seen[frame] || ev["replay_frame"] != frame || len(digest) != 64 {
				return false
			}
			seen[frame] = true
			continue
		}
		if i >= len(p.inputs) || frame == "" {
			return false
		}
		rec := p.inputs[i]
		if rec.frame != frame || rec.digest != digest || ev["frame_id"] != frame || ev["session_id"] != p.session ||
			ev["state"] != "completed" || ev["outcome"] != "acknowledged" || ev["id"] != rec.task || ev["request_id"] != rec.request ||
			desktopInputs[str(ev["tool"])] != rec.action || obj(ev["input"])["action"] != rec.action {
			return false
		}
		frame = ""
		i++
	}
	img := str(d.Screenshot["png_base64"])
	sum := sha256.Sum256([]byte(img))
	return i == len(p.inputs) && frame != "" && frame == d.frame["id"] && frame == obj(d.Screenshot["frame"])["id"] &&
		img != "" && hex.EncodeToString(sum[:]) == digest
}

func (d *DesktopTurn) acknowledgePinyin(next pinyinProgress, receipt Object) {
	p := d.pinyin
	if receipt["state"] != "completed" || receipt["outcome"] != "acknowledged" {
		return
	}
	// pinyinEvidence verified the last archived source frame before submit.
	source := obj(d.Events[len(d.Events)-1]["frame"])
	r := pinyinReceipt{
		frame: str(receipt["frame_id"]), digest: str(source["image_digest"]),
		request: str(receipt["request_id"]), task: str(receipt["id"]), action: str(obj(receipt["input"])["action"]),
	}
	if r.task == "" || r.request == "" || receipt["session_id"] != p.session {
		return
	}
	for _, old := range p.inputs {
		if old.task == r.task || old.request == r.request {
			return
		}
	}
	p.inputs = append(p.inputs, r)
	p.progress = next
}

func (d *DesktopTurn) PinyinInputConfirmed(step int) bool {
	if d.pinyin == nil || d.pinyin.step != step || !d.pinyinEvidence() {
		return false
	}
	s := d.pinyin.progress
	// A close with no save dialog needs no extra input. The visual
	// verdict must independently confirm closure without saving.
	return s.complete || s.closing && !s.moved
}
