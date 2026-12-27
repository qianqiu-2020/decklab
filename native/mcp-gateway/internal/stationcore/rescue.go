//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"runtime"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

type rescueHelper struct {
	snapshot func(string, stationuart.Port) *stationtask.RescueAttachment
	run      func(context.Context, *stationtask.RescueAttachment) object
	reopen   bool
}

func rebindResult(state, note string, setup bool) object {
	hint := ""
	if setup {
		hint = "请检查当前版本的 decklab-rescue、/etc/sudoers.d/decklab-rescue 和采集器日志。"
	}
	return object{"ok": state == "rebound", "recovered": false, "status": state, "note": note, "hint": hint, "requires_setup": setup, "mode": "rebind"}
}

func (s *Station) reconnect(r request) (int, object, error) {
	if !r.owner || r.actor != "web" {
		return 403, nil, problem(403, "只有主访问身份可以重连串口")
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		d := rebindResult("not-issued", "当前控制机不支持串口重连", false)
		delete(d, "status")
		return 200, d, nil
	}
	key, conn := text(r.data, "key"), text(r.data, "connection_id")
	serial, ok := r.data["serial"].(string)
	if !r.only("mode") || r.data["kind"] != nil || !taskID.MatchString(conn) || key == "" || utf8.RuneCountInString(key) > 512 || !ok && r.data["serial"] != nil || len(serial) > 100 {
		return 400, nil, problem(400, "invalid serial recovery request")
	}
	if mode, ok := r.data["mode"]; ok && mode != "rebind" {
		return 400, nil, problem(400, "invalid serial recovery mode")
	}
	r.data["kind"] = "serial-rescue"
	if _, async := r.data["request_id"]; !async {
		r.data["request_id"] = "serial-rescue-" + conn
		return s.submitAndWait(r, 32*time.Second)
	}
	d, e := s.submit(r)
	if e == nil {
		d["ok"] = true
	}
	return 202, d, e
}

func (j *job) prepareRescue() error {
	v, s := j.target, j.s
	if !v.live() || text(j.r.data, "serial") != v.serial() || !s.current(v) {
		return staleWiring()
	}
	if sn := v.serial(); sn != "" {
		row, e := s.registry.Directory(j.r.ctx, stationtask.DirectoryRequest{Action: "lookup", Serial: &sn})
		if e != nil {
			return e
		}
		if row.Record == nil || row.Record.DetectedAt != nil || row.Record.Board == nil {
			return problem(409, "板卡身份存在冲突，请先确认原串口")
		}
	}
	helper := s.rescue
	if helper.snapshot == nil {
		helper = s.platformRescue()
	}
	if helper.snapshot == nil || !helper.reopen && helper.run == nil {
		return problem(409, "当前控制机不支持串口重连")
	}
	target := helper.snapshot(s.config.Directory, v.a.port)
	if target == nil || helper.reopen && target.USBIdentity != v.a.callout {
		return problem(409, "原串口没有可重连的 USB 设备或连接已变化")
	}
	j.admission.SerialRescue = target
	j.run = func(j *job) error { return j.runRescue(helper, target) }
	return nil
}

func (j *job) runRescue(h rescueHelper, target *stationtask.RescueAttachment) error {
	s, v := j.s, j.target
	a := v.a
	if !a.write.TryLock() {
		return problem(423, "串口正在写入")
	}
	defer a.write.Unlock()
	if a.operation.Load() != nil || a.transfer.Load() != nil {
		return problem(423, "串口正在执行其他操作")
	}
	a.dispatch.Lock()
	busy := a.private != nil
	a.dispatch.Unlock()
	if busy {
		return problem(423, "串口已被占用")
	}
	same := func() bool {
		if !s.current(v) || !stationuart.Attached(s.config.Directory, a.port) {
			return false
		}
		observed := h.snapshot(s.config.Directory, a.port)
		return observed != nil && *observed == *target
	}
	valid := func() bool {
		return j.ctx.Err() == nil && !s.degrading() && same()
	}
	refuse := func() error {
		return j.change("complete", rebindResult("not-issued", "原串口或 USB 设备已变化，未执行重连", false), "")
	}
	if !valid() {
		return refuse()
	}
	defer a.begin(j.ctx, j.stop, j.kind, j.r.actor, 35*time.Second)()
	if h.reopen {
		// On macOS closing and reopening the reader is itself the requested
		// operation. Persist intent before releasing the descriptor. If the
		// client goes away after that, still restore this reader if safe.
		if err := j.change("issue", nil, ""); err != nil {
			return err
		}
		if !valid() || a.conflict.Load() != nil {
			return refuse()
		}
		reopen := func() bool {
			return same() && stationuart.ExternalReaders([]stationuart.Port{a.port})[a.port] == nil
		}
		finish, err := a.pauseChecked(j.ctx, s.config.Directory, reopen)
		result := rebindResult("unknown", "未能确认原串口已重新打开，请检查设备连接和串口占用。", false)
		if err == nil && finish(true) == nil {
			result = rebindResult("rebound", "已在原设备上重新打开串口，正在等待板卡输出。", false)
		}
		note := text(result, "note")
		a.rescueNote.Store(&note)
		return j.change("complete", result, "")
	}
	finish, e := a.pauseForHelper(j.ctx, s.config.Directory)
	if e != nil {
		return e
	}
	clean := true
	defer func() { _ = finish(clean) }()
	if !valid() {
		return refuse()
	}
	if e := j.change("issue", nil, ""); e != nil {
		return e
	}
	// Recording intent may block. Re-check the kernel identity once more before
	// launching the independently guarded helper. Do not retry an uncertain write.
	if !valid() {
		return refuse()
	}
	clean = false
	result := h.run(j.ctx, target)
	note := text(result, "note")
	a.rescueNote.Store(&note)
	if e = j.change("complete", result, ""); e != nil {
		return e
	}
	clean = result["status"] != "unknown"
	return nil
}
