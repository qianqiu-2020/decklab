//go:build decklab_registry_slice

package stationcore

import (
	"decklab/mcp-gateway/internal/stationtask"
	"fmt"
)

func (s *Station) noUSBRoute(serial string) string {
	msg := "这块板卡还没有已核实的刷机 USB 口。请先接上日志串口。"
	h, e := s.route(serial, "web", "enter-download")
	if e == nil {
		switch h.provider {
		case espProvider:
			return msg + fmt.Sprintf("ESPHome 槽位 %d：在设备列表选择这块板的待识别串口，点击“绑定控制槽位”，在“USB 串口接线”中选择控制器和槽位，再点击“进入下载模式并识别”。", h.slot)
		case haProvider:
			return msg + fmt.Sprintf("Home Assistant 槽位 %d：请在“管理接线”中用“批量识别”核对这个槽位。", h.slot)
		}
	}
	return msg
}
func (s *Station) usbOnly(r request) (int, object, error) {
	if !r.owner || r.actor != "web" {
		return 403, nil, problem(403, "只有主访问身份可以一键进入下载模式")
	}
	for key := range r.data {
		switch key {
		case "serial", "request_id", "client_id", "actor":
		default:
			return 400, nil, problem(400, "USB 下载请求无效")
		}
	}
	serial, id := text(r.data, "serial"), text(r.data, "request_id")
	if len(serial) == 0 || len(serial) > 100 {
		return 400, nil, problem(400, "请选择一块已绑定的板卡")
	}
	if r.client == "" {
		return 400, nil, problem(400, "USB 下载请求需要客户端编号")
	}
	if !requestPattern.MatchString(id) {
		return 400, nil, problem(400, "USB 下载请求需要请求编号")
	}
	const kind = "hardware-enter-download"
	digest, e := s.registry.Digest(r.ctx, object{"kind": kind, "serial": serial, "resolve_flash_target": true, "download_usb_only": true})
	if e != nil {
		return 0, nil, e
	}
	read := func(id string) (int, object, error) {
		reply, e := s.readJob(r, id)
		if e != nil {
			return 0, nil, e
		}
		reply["mode"], reply["available"] = "usb-only", true
		return 202, reply, nil
	}
	original, e := s.registry.Match(r.ctx, stationtask.Prior{Actor: r.actor, RequestID: id, InputDigest: digest, Kind: kind})
	if e != nil {
		return 0, nil, e
	}
	if original != nil {
		return read(*original)
	}
	v, e := s.selectView("", serial, "")
	if e != nil {
		return 0, nil, e
	}
	if e = s.registry.CheckDownloadBoard(r.ctx, serial); e != nil {
		return 0, nil, e
	}
	if v.live() {
		return 200, object{"mode": "console", "available": true, "serial": serial}, nil
	}
	if s.config.Flash == nil {
		return 409, nil, problem(409, "当前无法读取已核实的刷机 USB 口，请稍后重试")
	}
	if _, e = s.scanFlash(r.ctx, true); e != nil {
		return 0, nil, e
	}
	routes, e := s.registry.Flash(r.ctx, stationtask.FlashQuery{Action: "download-ports", BoardSerial: serial, LiveScan: true})
	if e != nil {
		return 0, nil, e
	}
	paths := *routes.DownloadPorts
	if len(paths) == 0 {
		return 409, object{"code": "usb-download-no-known-port"}, problem(409, s.noUSBRoute(serial))
	}
	if len(paths) > 1 {
		return 409, object{"code": "usb-download-multiple-ports"}, problem(409, "这块板卡记录了多个已核实的刷机 USB 口，请先核对并清理接线")
	}
	h, e := s.taskControlRoute(r, serial, "enter-download")
	if e != nil {
		return 409, nil, problem(409, "这块板卡没有配置进入下载模式的控制器")
	}
	// A configured command alone does not establish a physical slot. Do
	// not count a suspended network binding waiting for a board handoff.
	if h.managed != nil {
		if _, _, slot := activeSlot(child(*h.wiring, "home_assistant"), serial); slot == nil {
			return 409, nil, problem(409, "这块板卡还没有绑定槽位控制器，无法一键进入下载模式")
		}
		if h.provider == "command" {
			c := h.managed.config
			if _, err := c.Expand(serial, "", ""); err != nil || c.Exclusive {
				return 409, nil, problem(409, "这块板卡的进入下载命令需要在线串口，无法只靠 USB 使用")
			}
		}
	}
	if h.provider == espProvider {
		controller, err := s.matchingController(h.identity, h.key)
		if err != nil {
			return 409, nil, err
		}
		if controller == nil && h.network.Origin == "" {
			return 409, nil, problem(409, "串口控制器未连接，请检查控制器 USB 接线")
		}
	}
	if !s.current(v) {
		return 409, nil, staleWiring()
	}
	j := &job{s: s, r: r, kind: kind, target: v, boardControl: h, download: &controlledDownload{ports: paths}, run: (*job).runHardware}
	a := &j.admission
	a.Serial, a.Actor, a.ClientID, a.RequestID, a.Kind, a.InputDigest = serial, r.actor, r.client, id, kind, digest
	a.DownloadUSBOnly, a.ResolveDownload = true, true
	id, e = j.launch()
	if e != nil {
		return 0, nil, e
	}
	return read(id)
}
