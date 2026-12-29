//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

// eepromAttempt lives only for one accepted journal entry. The registry
// owns the generation, digest of the prior read and all endpoint holds.
type eepromAttempt struct {
	slot        *slotAttempt
	observation json.RawMessage
	q           stationtask.FlashPrepare
	device      object
	expected    string
	workspace   string
}

func (r request) canReadEEPROM(serial string, evidence, link object) bool {
	if r.owner || serial == "" && r.allDeviceUSBReader() {
		return true
	}
	if !r.canFlash() || serial == "" {
		return false
	}
	if r.actor != "web" {
		return true
	}
	return evidence["verified"] == true && evidence["serial"] == serial &&
		link["state"] != "mismatch" && link["state"] != "ambiguous"
}

func (s *Station) startEEPROM(r request) (int, object, error) {
	m := r.data
	op := text(m, "action")
	save := op == "eeprom-save"
	member := !r.owner && r.actor == "web"
	if !r.canFlash() || !r.owner && save {
		return 403, nil, problem(403, "读取已核实板卡的身份需要板卡维护授权，修改需要主访问身份")
	}
	scope := "expected_serial"
	if !r.owner {
		scope = "serial"
	}
	for k := range m {
		switch k {
		case "actor", "client_id", "request_id", "action", "target_id", "target_generation":
			continue
		case "execution_lease":
			if !save && !member {
				continue
			}
		case "read_id", "field", "value":
			if save {
				continue
			}
		case scope:
			if !save && !member {
				continue
			}
		}
		return 400, nil, problem(400, "invalid EEPROM request")
	}
	if v, ok := m["client_id"]; ok {
		if c, ok := v.(string); !ok || !clientPattern.MatchString(c) {
			return 400, nil, problem(400, "invalid flash client")
		}
	}
	q := stationtask.FlashPrepare{Action: "match", Actor: r.actor, RequestID: text(m, "request_id"), InputDigest: r.flashDigest(), EEPROMOperation: op}
	if !taskID.MatchString(text(m, "target_id")) || !taskID.MatchString(text(m, "target_generation")) {
		return 409, nil, problem(409, "请重新选择物理 USB 端口")
	}
	// The browser submits only the USB target and generation. Bind its read
	// to the current verified board before looking up any shared web receipt.
	var row flashRow
	if member {
		var err error
		row, err = s.submittedFlash(r)
		if err != nil {
			return 0, nil, err
		}
		doc, err := usbDoc(row)
		if err != nil {
			return 0, nil, err
		}
		safe, err := s.registry.FlashSelection(r.ctx, row)
		if err != nil {
			return 0, nil, err
		}
		if !safe || !r.canReadEEPROM(serialOf(row), serialProof(row, doc, row.Present), child(doc, "uart_link")) {
			return 403, nil, problem(403, "读取板载身份前，请先核对当前 USB 连接")
		}
		q.InputDigest = fingerprint("member-eeprom\x00" + text(r.member, "id") + "\x00" + serialOf(row) + "\x00" + q.InputDigest)
	}
	prev, e := s.registry.EEPROM(r.ctx, q)
	if e != nil {
		return 0, nil, e
	}
	if prev.TaskID != nil {
		return s.acceptedFlash(r, *prev.TaskID)
	}
	if save {
		q.Field, q.Value, q.ReadID = text(m, "field"), text(m, "value"), text(m, "read_id")
		if q.Field == "mac" {
			q.Value = strings.ToLower(q.Value)
		}
		if !stationtask.ValidEEPROMChange(q.Field, q.Value) {
			return 400, nil, problem(400, "invalid EEPROM field or value")
		}
		if !taskID.MatchString(q.ReadID) {
			return 409, nil, problem(409, "请先读取此 USB 端口的当前 EEPROM 内容")
		}
	}
	if !member {
		row, e = s.submittedFlash(r)
		if e != nil {
			return 0, nil, e
		}
	}
	_, given := m[scope]
	if !given && r.owner && m["execution_lease"] != nil {
		if serialOf(row) == "" {
			return 409, nil, problem(409, "active board lease requires a confirmed target")
		}
		q.Serial = serialOf(row)
		if q.Proof, e = r.proof(); e != nil {
			return 0, nil, e
		}
	}
	q.UnboundRead = !save && serialOf(row) == "" && r.unboundUSBRead()
	if !given && r.allDeviceUSBReader() && !q.UnboundRead {
		return 403, nil, problem(403, "已识别的 USB 设备需要提供当前板号")
	}
	if given || !r.owner && !q.UnboundRead {
		q.Serial = text(m, scope)
		if member {
			q.Serial = serialOf(row)
		}
		if !stationtask.ValidFlashSerial(q.Serial) {
			return 400, nil, problem(400, "invalid expected board serial")
		}
		if r.maintainerScope == "all" && serialOf(row) != q.Serial {
			return 403, nil, problem(403, "请先核对当前 USB 连接的板号")
		}
		if sn := serialOf(row); sn != "" && sn != q.Serial {
			return 409, nil, problem(409, "USB 设备身份与当前开发板不一致，请核对接线。")
		}
		if e = s.registry.CheckDownloadBoard(r.ctx, q.Serial); e != nil {
			return 0, nil, e
		}
		if q.Proof, e = r.proof(); e != nil {
			return 0, nil, e
		}
	}
	q.Action, q.TaskID, q.ClientID, q.Maintainer = "accept", randomID(), r.client, !r.owner
	a, e := s.beginEEPROM(r.ctx, row, q)
	if e != nil {
		return 0, nil, e
	}
	j := &job{s: s, r: r, kind: "flash-inspect", run: a.run}
	j.accept = func(j *job, cap stationtask.WorkerCapacity) (stationtask.Accepted, error) {
		if q.Serial != "" {
			if e := s.checkBoardInput(r, q.Serial); e != nil {
				return stationtask.Accepted{}, e
			}
		}
		accept := a.q
		accept.WorkerCapacity = &cap
		return flashAccepted(a.admit(j.s, r.ctx, accept))
	}
	return j.launchFlash(q.TaskID, q.Serial)
}

func (s *Station) beginEEPROM(ctx context.Context, row flashRow, q stationtask.FlashPrepare) (*eepromAttempt, error) {
	features := s.flashFeatures(ctx)
	// Read-only executors can identify an explicitly selected download port.
	// A read capability must never enable writes or change slot pairing.
	directRead := q.EEPROMOperation == "eeprom-read" && q.ParentTaskID == "" && features["eeprom_identity_read"]
	if s.config.Flash == nil || !features["eeprom_identity"] && !directRead {
		return nil, problem(409, "请安装支持板载身份维护的刷机执行器")
	}
	doc, e := usbDoc(row)
	if e != nil {
		return nil, e
	}
	obs, e := stationtask.ObserveUSB(doc)
	if e != nil {
		return nil, e
	}
	usb := child(doc, "device")
	if usb["vendor_id"] != json.Number("13852") || usb["usb_address"] == nil {
		return nil, problem(409, "请选择带 USB 位置的进迭时空下载设备")
	}
	q.TargetID, q.Generation, q.Selector = row.ID, row.Generation, obs.Selector
	return &eepromAttempt{q: q, device: usb, expected: q.Serial}, nil
}

func (a *eepromAttempt) admit(s *Station, ctx context.Context, q stationtask.FlashPrepare) (stationtask.PrepareReply, error) {
	if a.q.Field == "serial" {
		s.scan.Lock()
		defer s.scan.Unlock()
		list, _ := s.views()
		for _, v := range list {
			if v.live() && v.serial() == a.q.Value {
				return stationtask.PrepareReply{}, problem(409, "此序列号已用于其他在线板卡，请核对新编号")
			}
		}
		yes := true
		q.LiveSerialAvailable = &yes
	}
	return s.registry.EEPROM(ctx, q)
}

func (a *eepromAttempt) record(action string) stationtask.FlashPrepare {
	return stationtask.FlashPrepare{Action: action, TaskID: a.q.TaskID, Generation: a.q.Generation, Actor: a.q.Actor}
}
func (a *eepromAttempt) check(j *job, transition bool) error {
	if e := j.flashCheck(); e != nil {
		return e
	}
	action := "check"
	if transition {
		action = "checkpoint"
	}
	_, e := j.s.registry.EEPROM(j.ctx, a.record(action))
	return e
}
func (a *eepromAttempt) event(j *job, doc object) error {
	q := a.record("event")
	raw, e := flashDocument(stationflash.Public(doc), 8192)
	if e != nil {
		return e
	}
	q.Event = raw
	_, e = j.s.registry.EEPROM(j.ctx, q)
	return e
}

func (a *eepromAttempt) run(j *job) error {
	result, err := a.execute(j)
	if j.s.registry.Lost() {
		return stationtask.ErrRegistryLost
	}
	finish := a.record("finish")
	finish.Observation = a.observation
	finish.Cleanup = confirmedCleanup(err)
	if err == nil {
		finish.Result, err = flashDocument(result, 8192)
	}
	if err != nil {
		finish.Error = flashFailure(err)
		finish.Cancelled = errors.Is(err, context.Canceled) || finish.Error == "task cancelled"
		if !finish.Cleanup {
			finish.Workspace = a.workspace
		}
	}
	db := j.s.registry
	ctx := context.WithoutCancel(j.ctx)
	_, e := db.EEPROM(ctx, finish)
	// A conclusively rejected receipt rolled back. An unknown commit must
	// retain both its workspace and its original request ID for recovery.
	var failure *stationtask.QueueFailure
	if err == nil && errors.As(e, &failure) && (failure.Status == 400 || failure.Status == 409 || failure.Status == 413) {
		err = e
		finish.Result, finish.Error = nil, "EEPROM verification receipt was rejected"
		_, e = db.EEPROM(ctx, finish)
	}
	if e != nil {
		db.Fence()
		return stationtask.ErrRegistryLost
	}
	if finish.Cleanup && a.workspace != "" {
		j.s.cleanupFlash(a.workspace)
	}
	return err
}

func (a *eepromAttempt) execute(j *job) (object, error) {
	if e := j.flashCheck(); e != nil {
		return nil, e
	}
	if a.q.Serial != "" {
		if e := j.s.checkBoardInput(j.r, a.q.Serial); e != nil {
			return nil, e
		}
	}
	issue := a.record("issue")
	issue.EEPROMOperation = a.q.EEPROMOperation
	v, e := a.admit(j.s, j.ctx, issue)
	if e != nil {
		return nil, e
	}
	m := object{"version": 1}
	save := a.q.EEPROMOperation == "eeprom-save"
	if save {
		if !taskID.MatchString(v.Generation) || v.Generation == a.q.Generation || v.Field != a.q.Field || v.Value != a.q.Value || !stationtask.ValidDigest(v.ExpectedDigest) {
			j.s.registry.Fence()
			return nil, stationtask.ErrRegistryLost
		}
		a.q.Generation = v.Generation
		m["field"], m["value"], m["expected"] = v.Field, v.Value, v.ExpectedDigest
		if e = a.event(j, object{"event": "phase", "phase": "saving-eeprom"}); e != nil {
			return nil, e
		}
		if v.Field == "serial" {
			if e = j.s.discardTraining(a.device); e != nil {
				return nil, e
			}
		}
	} else {
		if e = a.check(j, false); e != nil {
			return nil, e
		}
		var devices []object
		if a.slot == nil {
			devices, e = j.s.usbDevices(j.ctx, a.device, "")
		} else {
			candidate, err := a.slot.linkedDevice(j, a.device, a.q.Selector, true)
			if err != nil {
				return nil, err
			}
			devices = []object{candidate}
		}
		if e != nil {
			return nil, e
		}
		stale := problem(409, "USB 连接已变化，请重新读取")
		if len(devices) != 1 {
			return nil, stale
		}
		obs, e := stationtask.ObserveUSB(devices[0])
		if e != nil || obs.Selector != a.q.Selector {
			return nil, stale
		}
		if a.q.Actor == "web" && a.q.Maintainer {
			// A replacement can reuse the same USB address and port.
			id := child(devices[0], "identity")["eeprom-serial"]
			if obs.Mode != "loader" || stationtask.StrongFlashSerial(devices[0]) != a.expected ||
				id != nil && id != "" && id != a.expected {
				return nil, stale
			}
		}
		switch obs.Mode {
		case "bootrom":
			if e = a.prepareReader(j, devices[0]); e != nil {
				return nil, e
			}
			if a.slot != nil {
				devices[0], e = a.slot.linkedDevice(j, a.device, a.q.Selector, false)
				if e != nil {
					return nil, e
				}
			}
		case "loader":
		default:
			return nil, problem(409, "当前 USB 设备没有可读取 EEPROM 的下载加载器")
		}
		if a.slot != nil {
			if id := child(devices[0], "identity")["eeprom-serial"]; id != nil {
				if _, ok := id.(string); !ok {
					return nil, problem(409, "下载设备身份字段无效")
				}
			}
			a.slot.probed = text(child(devices[0], "identity"), "eeprom-serial")
			if a.slot.stage != nil {
				if e = a.slot.stage("reading-board-serial"); e != nil {
					return nil, e
				}
			}
			if e = a.check(j, false); e != nil {
				return nil, e
			}
		}
	}
	m["device"] = a.device
	data, e := j.flashCall("eeprom-identity", m, 45*time.Second, func() error { return a.check(j, false) }, func(d object) error { return a.event(j, d) })
	if e != nil {
		return nil, e
	}
	sn, ok := data["serial"].(string)
	mac, hasMAC := data["mac"].(string)
	digest := text(data, "digest")
	if _, explicit := data["ok"]; explicit && data["ok"] != true || !ok || !hasMAC || !stationtask.ValidDigest(digest) {
		return nil, problem(502, "EEPROM 回读未确认，请重新读取")
	}
	if a.expected != "" && sn != a.expected {
		return nil, problem(409, "USB 读到的板载序列号与当前开发板不一致，请核对接线。")
	}
	if a.slot != nil {
		a.observation, e = a.slot.observation(j, a, sn)
		if e != nil {
			return nil, e
		}
	}
	result := object{"ok": true, "serial": sn, "mac": mac, "digest": digest}
	if source, ok := data["priority_source"].(string); !save && ok {
		result["priority_source"] = source
	}
	if save {
		if data["verify_result"] != "verified" {
			return nil, problem(502, "EEPROM 写入结果未确认")
		}
		result["verify_result"] = "verified"
	}
	return result, nil
}
