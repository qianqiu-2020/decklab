//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationram"
	"decklab/mcp-gateway/internal/stationtask"
)

func (s *Station) ramRoot() string {
	if s.config.BundleRoot != "" {
		return s.config.BundleRoot
	}
	return "/usr/lib/decklab"
}
func (s *Station) ramReason(profile object, flags map[string]bool) string {
	family := text(profile, "chip_family")
	bootrom := len(child(profile, "bootrom_identity")) != 0
	feature := "ram_boot"
	switch family {
	case "k1":
		if !bootrom || !s.loaderAvailable("k1", "ram-boot", false) {
			return "控制机缺少 K1 MUSE-Pi-Pro 内存启动组件"
		}
		feature = "ram_boot_k1"
	case "k3":
		if bootrom && !s.loaderAvailable("k3", "nor", false) {
			return "控制机需要安装配套的 K3 临时内存加载器"
		}
		if !bootrom && profile["ram_loader_protocol"] != stationflash.K3RAM {
			return "此平台不支持内存启动"
		}
	default:
		return "此平台不支持内存启动"
	}
	if !flags[feature] {
		return "控制机需要支持内存启动的刷机执行器"
	}
	return stationram.Available(s.ramRoot())
}
func (s *Station) startRAM(r request) (int, object, error) {
	m := r.data
	if !r.canFlash() {
		return 403, nil, problem(403, "内存启动需要目标板维护权限")
	}
	if !r.only("target_id", "target_generation", "binding_revision", "artifact_id") || m["connection_id"] != nil || m["key"] != nil {
		return 400, nil, problem(400, "invalid RAM boot request")
	}
	identity := object{"operation": "ram-boot"}
	for _, k := range []string{"target_id", "target_generation", "serial", "binding_revision", "artifact_id"} {
		identity[k] = m[k]
	}
	q := stationtask.FlashPrepare{Action: "ram-match", Actor: r.actor, ArtifactID: text(m, "artifact_id"), BindingRevision: 1, RequestID: text(m, "request_id"), InputDigest: fingerprint(stationconfig.CompactASCII(identity))}
	prev, e := s.registry.Prepare(r.ctx, q)
	if e != nil {
		return 0, nil, e
	}
	if prev.TaskID != nil {
		return s.acceptedFlash(r, *prev.TaskID)
	}
	a, e := s.newDiskAttempt(r, q)
	if e != nil {
		return 0, nil, e
	}
	if reason := s.ramReason(a.profile, s.flashFeatures(r.ctx)); reason != "" {
		return 409, nil, problem(409, reason)
	}
	a.prefix = "ram-"
	return a.launch(s, r, func(j *job) error {
		e := a.runRAM(j)
		end := a.record("finish")
		if e == nil {
			end.Result = json.RawMessage(`{"handoff":"acknowledged"}`)
		}
		return a.finish(j, end, e)
	})
}
func (a *diskAttempt) prepareRAM(j *job, k1 bool) error {
	if len(child(a.profile, "bootrom_identity")) == 0 {
		return nil
	}
	if e := a.events(j)(object{"event": "phase", "phase": "preparing-loader"}); e != nil {
		return e
	}
	mode := "nor"
	if k1 {
		mode = "ram-boot"
	}
	if e := a.makeLoader(j, mode); e != nil {
		return e
	}
	if e := a.check(j); e != nil {
		return e
	}
	if e := a.persist(j, a.record("loader-issue")); e != nil {
		return e
	}
	if e := a.prepareLoader(j); e != nil {
		return e
	}
	if e := a.check(j); e != nil {
		return e
	}
	if k1 {
		return nil
	}
	return a.publishLoader(j, stationflash.K3RAM)
}

// A reported executor error can contain arbitrary device text. Explain
// the stage using the job's own state while retaining the diagnostic
// reference and the executor's cleanup and recovery evidence.
func ramBootFailure(err error, hint string) error {
	var f *stationflash.Failure
	if !errors.As(err, &f) || f.DiagnosticID == "" {
		return err
	}
	result := *f
	result.Message = hint + "（诊断 " + f.DiagnosticID + "）"
	return &result
}

func (a *diskAttempt) runRAM(j *job) error {
	row, in, e := j.s.artifacts.ReadImage(j.ctx, a.q.ArtifactID, a.owner(), a.q.TaskID)
	if e != nil {
		return e
	}
	defer in.Close()
	if row.State != "claimed" || !stationtask.ValidDigest(row.SHA256) {
		return problem(409, "sealed image changed")
	}
	check := func() error { return a.check(j) }
	if e = check(); e != nil {
		return e
	}
	if e = a.issue(j); e != nil {
		return e
	}
	k1 := a.profile["chip_family"] == "k1"
	if e = a.prepareRAM(j, k1); e != nil {
		return e
	}
	sink := a.events(j)
	if e = sink(object{"event": "phase", "phase": "ramboot-identify"}); e != nil {
		return e
	}
	req := a.binding()
	req["ram_boot"] = object{"serial": a.q.Serial}
	board, e := j.flashCall("ram-boot", req, time.Minute, check, nil)
	if e != nil {
		return ramBootFailure(e, "内存启动前未能核实板型和内存。请检查 USB 连接和临时加载器。")
	}
	model := stationram.K3Model
	if k1 {
		model = stationram.K1Model
	}
	if board["serial"] != a.q.Serial || board["model"] != model {
		return problem(409, "内存启动加载器报告的板型或序列号与已核实设备不符")
	}
	bytes, e := intField(board, "ram_bytes", 0, 4<<30, 128<<30)
	if e != nil || bytes == 0 || k1 && bytes != 16653082624 {
		return problem(409, "无法确认板卡可用内存容量")
	}
	if k1 {
		q := a.record("loader-observation")
		q.Observation, e = flashDocument(object{"device": a.device, "protocol": stationflash.K1Boot, "board": object{"serial": a.q.Serial, "model": model, "ram_bytes": bytes}}, 8192)
		if e != nil {
			return e
		}
		if e = a.persist(j, q); e != nil {
			return e
		}
		if e = check(); e != nil {
			return e
		}
	}
	if e = sink(object{"event": "phase", "phase": "ramboot-prepare"}); e != nil {
		return e
	}
	if a.workspace == "" {
		path, _, release, err := j.s.reserveWorkspace(j.ctx, flashCacheLimit, 32<<20)
		if err != nil {
			return err
		}
		defer release()
		a.workspace = path
		q := a.record("workspace")
		q.Workspace = path
		if e = a.persist(j, q); e != nil {
			return e
		}
	}
	output := filepath.Join(a.workspace, "ram-payload")
	payload, e := j.flashWork(time.Hour, check, false, func(ctx context.Context) (object, error) {
		return stationram.Prepare(ctx, j.s.ramRoot(), in.File, row.Name, row.SHA256, model, bytes, output)
	})
	if errors.Is(e, context.Canceled) || errors.Is(e, context.DeadlineExceeded) {
		return e
	}
	// The file descriptor remains pinned during preparation. Also verify
	// the controller path before handing the payload to the loader.
	if changed := in.CheckSource(); changed != nil {
		return changed
	}
	if e != nil {
		return problem(409, "未能生成内存启动文件，请检查镜像、板型和可用空间")
	}
	transfer := a.record("transfer")
	if transfer.Result, e = flashDocument(payload, 65536); e != nil {
		return e
	}
	if e = check(); e != nil {
		return e
	}
	if e = a.persist(j, transfer); e != nil {
		return e
	}
	files := object{}
	for _, name := range []string{"Image", "initrd.img", "board.dtb"} {
		info := maps.Clone(child(payload, "files", name))
		info["path"] = filepath.Join(output, name)
		files[name] = info
	}
	req["workspace"] = output
	ram := child(req, "ram_boot")
	ram["files"] = files
	if k1 {
		ram["image_sha256"] = row.SHA256
	}
	// Handoff makes disappearance from USB normal. Stop checking the
	// previous generation only after the matching journal event is durable.
	var handed atomic.Bool
	progress := func(v object) error {
		if e := sink(v); e != nil {
			return e
		}
		if v["phase"] == "ramboot-handoff" {
			handed.Store(true)
		}
		return nil
	}
	guard := func() error {
		if handed.Load() {
			return j.flashCheck()
		}
		return check()
	}
	// A first-block verification failure precedes the first progress count.
	if e = sink(object{"event": "phase", "phase": "ramboot-transfer"}); e != nil {
		return e
	}
	verified, e := j.flashCall("ram-boot", req, 30*time.Minute, guard, progress)
	if e != nil {
		if handed.Load() {
			return ramBootFailure(e, "启动命令未获确认。请先通过串口或板上屏幕核对启动状态。")
		}
		return ramBootFailure(e, "内存启动文件传输或校验未完成。请检查 USB 连接和原任务的协议日志。")
	}
	return verifyRAMHandoff(verified, a.q.Serial, model, bytes)
}

func verifyRAMHandoff(verified object, serial, model string, ramBytes int64) error {
	if verified["handoff"] != "acknowledged" {
		return problem(502, "内存启动交接未确认")
	}
	// K1 repeats the read-only board identification in its final receipt.
	if model == stationram.K1Model {
		n, err := intField(verified, "ram_bytes", 0, ramBytes, ramBytes)
		if err != nil || n != ramBytes || verified["serial"] != serial || verified["model"] != model {
			return problem(409, "K1 内存启动交接的板卡身份或内存容量不符")
		}
	}
	return nil
}
