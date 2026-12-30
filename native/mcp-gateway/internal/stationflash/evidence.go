package stationflash

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Pairing failures are stored as fixed text in inspection receipts. They
// never include either board serial or the temporary echo token.
const (
	ConsoleMismatch   = "USB board serial does not match the paired console's board serial"
	ConsoleAmbiguous  = "USB pairing echo was received on multiple serial ports"
	ConsoleUnverified = "USB probe could not confirm the selected board console link"
)

type evidenceKey struct{}

// WithEvidence enables per-process receipts for a task's journal. Discovery
// and metadata reads without an event sink never open an observation socket.
func WithEvidence(ctx context.Context, version string) context.Context {
	return context.WithValue(ctx, evidenceKey{}, version)
}

func evidencePort(parts []int) string {
	if len(parts) < 2 || len(parts) > 16 || parts[0] < 1 || parts[0] > 65535 {
		return ""
	}
	var suffix []string
	for _, n := range parts[1:] {
		if n < 1 || n > 255 {
			return ""
		}
		suffix = append(suffix, strconv.Itoa(n))
	}
	return strconv.Itoa(parts[0]) + "-" + strings.Join(suffix, ".")
}

func executorDigest(program string, expected os.FileInfo) string {
	file, err := os.Open(program)
	if err != nil {
		return ""
	}
	defer file.Close()
	if expected != nil {
		info, err := file.Stat()
		if err != nil || !sameExecutor(expected, info) {
			return ""
		}
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return ""
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func executorEvidence(program, version, operation string, req Document) Document {
	d := Document{"event": "executor-start", "decklab_version": version}
	if digest := executorDigest(program, nil); digest != "" {
		d["executor_sha256"] = digest
	}
	device := sub(req, "device")
	var parts []int
	raw, _ := json.Marshal(device["port_path"])
	if json.Unmarshal(raw, &parts) == nil {
		if port := evidencePort(parts); port != "" {
			d["usb_port"] = port
		}
	}
	for k, limit := range map[string]int64{"usb_address": 127, "vendor_id": 65535, "product_id": 65535} {
		if n := count64(device[k]); n > 0 && n <= limit {
			d[k] = n
		}
	}
	if req["skip_usb3"] == true {
		d["usb_speed_policy"] = "skip-superspeed-request"
	}
	image := sub(req, "artifact")
	if len(image) == 0 {
		image = sub(sub(req, "plan"), "artifact")
	}
	digest := str(image, "sha256")
	if digest == "" {
		digest = str(req, "archive_sha256")
	}
	materials := sub(req, "boot_materials")
	if len(materials) == 0 {
		materials = sub(req, "loader")
	}
	// A separate prepare call carries the validated RAM stages in the
	// profile. Keep their fingerprints without exposing workspace paths.
	if len(materials) == 0 && operation == "prepare" {
		if steps, _ := sub(req, "profile")["prepare"].([]any); len(steps) == 4 {
			fsbl, _ := steps[0].(Document)
			first, _ := steps[1].(Document)
			uboot, _ := steps[2].(Document)
			second, _ := steps[3].(Document)
			if fsbl["kind"] == "stage" && first["kind"] == "continue" && uboot["kind"] == "stage" && second["kind"] == "continue" {
				materials = Document{"fsbl": fsbl, "uboot": uboot}
			}
		}
	}
	for k, v := range map[string]string{"image_sha256": digest, "fsbl_sha256": str(sub(materials, "fsbl"), "sha256"), "uboot_sha256": str(sub(materials, "uboot"), "sha256")} {
		if fingerprint.MatchString(v) {
			d[k] = v
		}
	}
	return d
}

func IsAudit(event string) bool {
	switch event {
	case "command", "command-limit", "loader-material", "firmware-skipped", "usb-link", "executor-start", "executor-end", "executor-error", "host-usb", "sequence-step":
		return true
	}
	return false
}

var protocolCommand = regexp.MustCompile(`^(?:(?:getvar|flash):[A-Za-z0-9_.:-]+|download:[0-9a-fA-F]+|continue|upload|boot|reboot(?:-bootloader)?|(?:UCmd:|ACmd:|oem )[A-Za-z0-9_ .=,:;?&|+*\x24{}()!<>/-]+)$`)
var sensitiveArgument = regexp.MustCompile(`(?i)(?:password|token|authorization|cookie|secret|private[-_]?key|bearer)(?:$|[^a-z0-9])|://`)
var eventName = regexp.MustCompile(`^[A-Za-z0-9_.:/ -]{1,160}$`)

// Do not forward arbitrary diagnostics, request paths or caller-supplied
// timestamps. Sequence steps and DDR material have their own typed decoders.
func publicProtocol(d Document) (Document, error) {
	if d["event"] == "sequence-step" {
		return Document{"event": "sequence-step", "result": d["result"]}, nil
	}
	if d["event"] == "ddr-training" {
		return d, nil
	}
	out := Document{"event": d["event"]}
	for _, k := range []string{"phase", "storage", "partition", "status", "code"} {
		if d[k] != nil {
			if !eventName.MatchString(str(d, k)) || strings.HasPrefix(str(d, k), "/") || !SafeText(str(d, k)) {
				return nil, badStream()
			}
			out[k] = d[k]
		}
	}
	for _, k := range []string{"done", "total"} {
		if _, ok := d[k]; ok {
			if count64(d[k]) < 0 {
				return nil, badStream()
			}
			out[k] = d[k]
		}
	}
	if count64(d["total"]) > 0 && count64(d["done"]) > count64(d["total"]) {
		return nil, badStream()
	}
	if d["event"] == "usb-link" {
		if n := count64(d["usb_link_speed"]); n < 1 || n > 6 {
			return nil, badStream()
		}
		out["usb_link_speed"] = d["usb_link_speed"]
	}
	if d["event"] == "command" {
		switch str(d, "status") {
		case "issuing", "send-error", "read-error", "invalid-reply", "DATA", "OKAY", "FAIL":
			cmd := str(d, "command")
			if len(cmd) <= 256 && protocolCommand.MatchString(cmd) && !sensitiveArgument.MatchString(cmd) {
				out["command"] = cmd
			} else {
				out["redacted"] = true
			}
		}
	}
	return out, nil
}

// LoaderIdentityUnconfirmed covers both an executor-side USB handoff
// rejection and the station's own final EEPROM check.
const LoaderIdentityUnconfirmed = "临时加载器未能确认原板号。请核对板卡和刷机线，重新进入下载模式后再检测。"

func loaderIdentityError(code, message string) bool {
	switch code {
	case "target-changed":
		return message == "target identity check failed for eeprom-serial"
	case "layout-unavailable":
		return message == "target identity unavailable for eeprom-serial"
	case "flash-operation-failed":
		// Older executors report the cross-bus mismatch with a quoted USB
		// value. Only accept the complete diagnostic and never return it.
		raw, ok := strings.CutPrefix(message, "relocated RAM loader reports another board: ")
		if ok && strings.HasPrefix(raw, `"`) {
			_, err := strconv.Unquote(raw)
			return err == nil
		}
	}
	return false
}

var loaderOpenError = regexp.MustCompile(`^libusb_(?:open|get_config_descriptor|claim_interface\([0-9]{1,3}\)) failed: (-[0-9]{1,3})$`)

// Both loader handoffs use the same legacy error code. Only report what the
// host observed. A missing transition alone says nothing about DDR or the cable.
func (f *Failure) loaderUSBHint(text string) string {
	const open = "发现引导设备，但打开 USB 失败。请检查驱动和其他刷机工具的占用。"
	const timeout = "automatic loader discovery timed out at the original physical endpoint"
	switch f.Code {
	case "flash-operation-failed", "target-permission-denied":
		if text == "libusb_open returned success but handle is nil" || strings.HasPrefix(text, "libusb_open failed: -3 (") {
			return open
		}
		const first = "automatic loader USB open after step 1: "
		const last = "automatic loader USB open after step 3: "
		var boundary string
		if strings.HasPrefix(text, first) {
			boundary, text = "waiting-for-fsbl-usb", text[len(first):]
		} else if strings.HasPrefix(text, last) {
			boundary, text = "waiting-for-uboot-usb", text[len(last):]
		}
		rc := loaderOpenError.FindStringSubmatch(strings.TrimPrefix(text, timeout+": "))
		if rc == nil {
			return ""
		}
		f.boundary = boundary
		switch rc[1] {
		case "-4":
			return "打开引导设备时 USB 已断开。请检查刷机线和供电。"
		case "-6":
			return "刷机 USB 接口正被占用。请检查其他刷机程序。"
		case "-12":
			return "当前 USB 驱动不支持此操作。请检查下载设备的驱动。"
		}
		return open
	case "loader-fsbl-timeout":
		const spl = "RAM FSBL did not reach its download stage: "
		const uboot = "RAM U-Boot did not start after the FSBL loaded it: "
		const unchanged = "automatic loader did not change USB connection generation"
		switch text {
		case spl + timeout:
			return "等待首段引导（SPL）通过 USB 就绪超时。"
		case uboot + timeout:
			return "等待临时 U-Boot 通过 USB 就绪超时。"
		case spl + unchanged:
			return "未观察到首段引导（SPL）切换后的新 USB 连接。"
		case uboot + unchanged:
			return "未观察到临时 U-Boot 切换后的新 USB 连接。"
		}
		if strings.HasPrefix(text, spl+timeout+": libusb_open failed: -") {
			return open
		}
	}
	return ""
}

func (f *Failure) diagnostic(operation string, message any) {
	text, ok := message.(string)
	media := operation == "media-inventory" || operation == "media-plan" || operation == "media-execute"
	// A transport error can arrive without a usable protocol code or write
	// receipt. Never suggest retrying a write with an uncertain outcome.
	switch operation {
	case "prepare":
		if loaderIdentityError(f.Code, text) {
			f.Message = LoaderIdentityUnconfirmed
		} else if hint := f.loaderUSBHint(text); hint != "" {
			f.Message = hint
		}
	case "eeprom-identity":
		if f.Code == "flash-operation-failed" && text == "managed EEPROM loader required" {
			f.Message = "当前引导程序不支持读取板载身份。请让板卡重新进入 BootROM 下载模式。"
		}
	case "check-plan":
		// Older executors report a block layout returned during NOR inspection
		// as an invalid image. Never infer a medium from image-invalid alone.
		switch {
		case f.Code == "image-invalid" && text == "legacy NOR recovery requires the complete layout and payload scope":
			f.Code = "nor-storage-unavailable"
		case f.Code == "layout-unavailable":
			switch text {
			case "live target inspection failed: one physical NOR required",
				"live target inspection failed: native MTD namespace differs from selected scope",
				"live target inspection failed: unsupported physical NOR geometry",
				"live target inspection failed: NOR package requires NOR storage":
				f.Code = "nor-storage-unavailable"
			}
		case f.Code == "flash-operation-failed" && text == "cannot identify target for EC update: EC board model unavailable":
			f.Code = "ec-target-unavailable"
		}
	case "execute":
		// Report the reason separately from the outcome. A missing result
		// still leaves the bytes written and the verification scope unknown.
		if f.Code == "verify-failed" {
			f.Message = "回读校验未通过。请先核对原任务和目标介质，避免直接启动或重复刷写。"
		}
	case "media-inventory":
		f.Message = "查找介质未完成。请检查刷机线和板上的介质，重新进入下载模式后再查找。"
	case "media-plan":
		f.Message = "制卡预览未完成。请核对镜像、USB 连接和板上介质后重新预览。"
	case "media-execute":
		f.Message = "制卡写入可能不完整。请勿使用该介质，先在刷机记录中核对原任务。"
		if f.Outcome["write_result"] == "completed" && f.Outcome["verify_result"] == "not-requested" {
			f.Message = "制卡写入后未能确认介质身份。请勿使用该介质，先在刷机记录中核对原任务。"
		} else if f.Outcome["write_result"] == "completed" {
			f.Message = "制卡回读校验未完成。请勿使用该介质，先在刷机记录中核对原任务。"
		}
	}
	// A zipped disk may be inspected while preparing its sole member.
	if operation == "prepare-image" || operation == "prepare-directory" || media {
		switch f.Code {
		case "card-bootfs-installer":
			f.Message = "启动分区含量产标记，使用它启动可能覆盖板内系统。请改选普通启动镜像。"
		case "card-bootfs-unreadable":
			f.Message = "无法核对启动分区。请使用带有完整 FAT 或 ext 启动分区的镜像。"
		}
	}
	// Removable-media errors originate in a separate command. Do not offer
	// disk fallback or echo diagnostic text from an image, device or path.
	if media {
		switch f.Code {
		case "card-capacity":
			f.Message = "介质或分区空间不足。请核对镜像的分区大小，或使用容量更大的卡。"
		case "card-layout-unsupported":
			f.Message = "镜像与制卡方式或芯片不匹配。量产卡需要包含量产分区表的完整刷机包。"
		case "card-loader-unavailable":
			f.Message = "无法确认板端制卡能力。请先接好介质，重新进入下载模式并使用新版工位读取板号。"
		case "card-media-ambiguous":
			f.Message = "介质列表不完整或标识重复。请只接要写入的介质，重新进入下载模式后查找。"
		case "card-media-changed", "target-changed":
			f.Message = "板卡或介质已变化。请重新核对 USB 连接、查找介质并预览。"
		case "card-plan-changed", "checksum-mismatch":
			f.Message = "镜像或写入计划已变化。请重新选择镜像并预览。"
		case "verify-failed":
			f.Message = "制卡回读校验未通过。请勿使用此介质启动或量产。"
		}
	}
	// Capacity errors also describe board media. Only a known host preparation
	// error may trigger cache reclamation. Never copy arbitrary helper text.
	if (operation == "prepare-image" || operation == "prepare-directory") && f.Code == "capacity-mismatch" {
		switch text {
		case "image expansion/cache budget exceeded", "prepared image exceeds cache quota",
			"image cache budget is exhausted", "sparse cache exceeds budget",
			"Android sparse image exceeds total expansion/cache budget", "payload exceeds preparation budget":
			f.Code = "image-cache-quota"
			f.Message = "控制机镜像准备空间不足，请检查刷机缓存额度、磁盘剩余空间和镜像展开大小。"
		}
	}
	if operation == "stream-flash" && f.Code == "flash-operation-failed" &&
		(strings.HasPrefix(text, "reading Fastboot download buffer: ") || text == "cannot locate this loader's Fastboot download buffer") {
		f.Code = "stream-buffer-unverified"
	}
	if operation == "stream-flash" && f.Code == "image-invalid" {
		// Both stream readers wrap archive errors once reading has started.
		// Classify the layout only. The warning does not establish a write receipt.
		if cause, ok := strings.CutPrefix(text, "fast flashing stopped; the system disk may be partially written: "); ok {
			text = cause
		} else {
			text = strings.TrimPrefix(text, "fast flashing stopped; a selected medium may be partially written: ")
		}
		switch {
		case text == "package has no partition_universal.json":
			f.Code = "stream-layout-missing"
		case text == "package is missing the requested system or NOR partition table" || text == "ZIP is missing the requested system or NOR partition table":
			f.Code = "stream-layout-media-mismatch"
		case strings.HasPrefix(text, "package stores ") && strings.HasSuffix(text, " before partition_universal.json; fast mode needs the partition table first, use the normal flashing path"):
			f.Code = "stream-layout-order"
		}
	}
	if ok {
		if id, e := newID(); e == nil {
			f.DiagnosticID = id[:12]
			f.Message += "（诊断 " + f.DiagnosticID + "）"
		}
	}
	switch f.Code {
	case "protocol-failed":
		if operation == "stream-flash" && strings.Contains(text, "USB write: libusb_bulk_transfer write failed:") {
			f.boundary = "usb-bulk-write"
		}
	case "loader-superspeed-failed":
		f.boundary = "waiting-for-uboot-usb"
	case "loader-fsbl-timeout":
		if strings.Contains(text, "RAM FSBL did not reach its download stage") {
			f.boundary = "waiting-for-fsbl-usb"
		} else if strings.Contains(text, "RAM U-Boot did not start after the FSBL loaded it") {
			f.boundary = "waiting-for-uboot-usb"
		}
	}
}

func executionError(err error) Document {
	d := Document{"event": "executor-error"}
	var f *Failure
	switch {
	case errors.As(err, &f):
		if safeCode.MatchString(f.Code) {
			d["code"] = f.Code
		}
		if f.DiagnosticID != "" {
			d["diagnostic_id"] = f.DiagnosticID
		}
		if f.boundary != "" {
			d["boundary"] = f.boundary
		}
		if f.exitStatus != nil {
			d["exit_status"] = *f.exitStatus
		}
	case errors.Is(err, context.Canceled):
		d["code"] = "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		d["code"] = "timeout"
	}
	return d
}

type usbMonitor struct {
	close func()
	drain func(EventSink) error
}

// A loader may be silent while its USB endpoint changes. Publish the
// host observations during that wait and serialize access to the task
// sink. The poller cannot outlive the executor or its event source.
func (m usbMonitor) watch(record EventSink) (EventSink, func() error) {
	if m.drain == nil {
		return record, func() error { return nil }
	}
	stop, done := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var err error
	poll := func(d Document) error {
		mu.Lock()
		defer mu.Unlock()
		if err == nil {
			err = m.drain(record)
		}
		if err == nil && d != nil {
			err = record(d)
		}
		return err
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if poll(nil) != nil {
					return
				}
			}
		}
	}()
	return poll, func() error { close(stop); <-done; return poll(nil) }
}

func executorConfirmed(ctx context.Context, operation string, q, result Document) bool {
	if result["ok"] == false || result["status"] == "failed" || result["status"] == "FAIL" || result["status"] == "error" {
		return false
	}
	if operation == "stream-flash" {
		return result["ok"] == true && result["write_result"] == "completed"
	}
	if operation != "execute" {
		return true
	}
	if result["ok"] != true || result["write_result"] != "completed" {
		return false
	}
	if result["verify_result"] == "skipped" {
		v, _ := ctx.Value(verificationKey{}).(*Verification)
		return v != nil && v.Requested()
	}
	return sub(q, "plan")["verify"] != "required" || result["verify_result"] == "verified"
}

func recorded(ctx context.Context, program, operation string, q Document, report EventSink, run func(EventSink) (Document, error)) (Document, error) {
	version, ok := ctx.Value(evidenceKey{}).(string)
	if !ok || report == nil || operation == "storage-metadata" {
		return run(report)
	}
	id, e := newID()
	if e != nil {
		return nil, e
	}
	started := time.Now()
	phase := ""
	downloadPending := false
	record := func(d Document) error {
		// Archive reads continue concurrently with Fastboot. Their progress
		// cannot confirm that the board received the pending data block.
		if operation == "stream-flash" {
			switch d["event"] {
			case "command", "command-limit":
				downloadPending = d["event"] == "command" && d["status"] == "DATA" && strings.HasPrefix(str(d, "command"), "download:")
			case "executor-error":
				if downloadPending && d["code"] == "protocol-failed" && d["boundary"] == nil {
					d["boundary"] = "fastboot-download-unconfirmed"
				}
			}
		}
		if IsAudit(str(d, "event")) {
			now := time.Now()
			d["operation"], d["invocation"], d["received_ms"], d["elapsed_ms"] = operation, id[:12], now.UnixMilli(), now.Sub(started).Milliseconds()
			if phase != "" && str(d, "phase") == "" {
				d["phase"] = phase
			}
		} else if current := str(d, "phase"); current != "" {
			phase = current
		}
		return report(d)
	}
	start := executorEvidence(program, version, operation, q)
	var monitor usbMonitor
	switch operation {
	case "prepare", "stream-flash", "execute", "ram-boot", "fastboot-sequence":
		if port := str(start, "usb_port"); port != "" {
			monitor = observeUSB(ctx, port, str(sub(q, "device"), "usb_instance"), start)
			if monitor.close != nil {
				defer monitor.close()
			}
		}
	}
	if e = record(start); e != nil {
		return nil, e
	}
	emit, finish := monitor.watch(record)
	result, err := run(func(d Document) error {
		safe, e := publicProtocol(d)
		if e != nil {
			return e
		}
		return emit(safe)
	})
	observed := finish()
	if err != nil {
		// Preserve cleanup state and any partial write receipt on journal failure.
		_ = record(executionError(err))
		return result, err
	}
	end := Document{"event": "executor-end", "status": "completed"}
	if !executorConfirmed(ctx, operation, q, result) {
		end = Document{"event": "executor-error", "code": "executor-result-unconfirmed"}
	}
	if e = record(end); e != nil || observed != nil {
		return nil, &Failure{Status: 503, Message: "executor receipt could not be saved", Outcome: result}
	}
	return result, nil
}
