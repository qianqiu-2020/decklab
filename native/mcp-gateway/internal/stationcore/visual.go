//go:build decklab_registry_slice

package stationcore

import (
	"regexp"
	"strings"

	"decklab/mcp-gateway/internal/stationdesktop"
	"decklab/mcp-gateway/internal/stationtask"
)

var reservedDesktop = regexp.MustCompile("^desktop-reserved-[0-9a-f]{32}$")

func (r request) reservedDesktop() bool { return strings.HasPrefix(r.path, "desktop/reserved-") }

func (s *Station) checkReserved(r request, v view) error {
	if !r.reservedDesktop() {
		return nil
	}
	if r.actor == "web" || r.actor != text(r.data, "actor") || r.connection == "" || v.connection() != r.connection || !v.live() || v.serial() != text(r.data, "serial") {
		return problem(403, "需要板卡身份和执行占用")
	}
	proof, e := r.proof()
	if e != nil {
		return e
	}
	if proof == nil {
		return problem(403, "需要原板卡执行占用")
	}
	_, e = s.registry.Lease(r.ctx, stationtask.LeaseRequest{Action: "check", Required: true, Serial: v.serial(), Actor: r.actor, Proof: proof})
	return e
}

// A reserved session is reachable only via the private agent channel. Clean-up
// is idempotent even if the attachment disappears before the last receipt.
func (s *Station) reservedRoute(r request, route string) (int, object, error) {
	sid, sn := text(r.data, "sid"), text(r.data, "serial")
	if r.actor == "web" || r.actor != text(r.data, "actor") || r.connection == "" || !reservedDesktop.MatchString(sid) || sn == "" || r.share != "" {
		return 403, nil, problem(403, "invalid reserved desktop session")
	}
	d := s.desktops.get(sn)
	if route == "reserved-close" {
		if d != nil && d.id == sid && d.actor == r.actor && d.connection == r.connection {
			d.close()
		}
		return 200, object{"ok": true}, nil
	}
	v, e := s.desktopTarget(r)
	if e != nil {
		return 409, nil, e
	}
	if e = s.checkReserved(r, v); e != nil {
		return 403, nil, e
	}
	c, _, e := s.desktopConfig(sn)
	if e != nil {
		return 503, nil, e
	}
	if !stationdesktop.AgentAllowed(c) {
		return 404, nil, problem(404, "此设备未向 AI 开放桌面")
	}
	if route == "reserved-open" {
		if _, hasID := r.data["initial_run_id"]; (hasID || r.initialRun != "") &&
			(r.initialRun != text(r.data, "initial_run_id") || !initialID.MatchString(r.initialRun) || !r.desktopMaintainer ||
				r.data["initial_setup"] != true || r.data["auto_usb"] != true) {
			return 403, nil, problem(403, "缺少首次设置的专用确认")
		}
		initial, ok := r.data["initial_setup"].(bool)
		if _, set := r.data["initial_setup"]; set && !ok || initial && r.data["system_login"] == true {
			return 400, nil, problem(400, "首次设置和系统登录模式无效")
		}
		data, e := s.openDesktop(r, v, c, initial || r.data["system_login"] == true)
		return 200, data, e
	}
	if d == nil || d.id != sid || !d.controls(r) || d.connection != v.connection() {
		return 404, nil, problem(404, "desktop session not found")
	}
	if route == "reserved-initial-user" {
		return d.initialStep(r, v)
	}
	if d.initialUser != nil {
		return 403, nil, problem(403, "首次建号会话不支持普通输入或取图")
	}
	switch route {
	case "reserved-frame":
		data, e := d.capture(r, v)
		return 200, data, e
	case "reserved-input":
		return d.input(r, v, false)
	}
	return 404, nil, problem(404, "unknown reserved desktop route")
}
