//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"errors"
	"maps"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationcases"
)

// Backend is scoped by the authenticated Web service to one actor, serial and
// attachment. Lease secrets stay in memory and never enter a run checkpoint.
type Backend struct {
	Actor      string
	Check      func(context.Context) error
	Request    func(context.Context, string, Object, bool) (Object, error)
	Revoke     func(context.Context) error
	proof      Object
	usb        *usbDesktop
	initialRun string
}

// The login and subsequent business turns share one authenticated session.
// A frame from another route or boot must never authorize input.
type usbDesktop struct {
	serial, connection, boot string
	unconfirmed              bool
}

func validProof(proof Object) bool {
	return len(proof) == 3 && str(proof, "id") != "" && str(proof, "token") != "" && integer(proof["generation"]) > 0
}

func publicProof(proof Object) Object {
	if proof == nil {
		return nil
	}
	return Object{"id": proof["id"], "generation": integer(proof["generation"])}
}

func (b *Backend) request(ctx context.Context, path string, params Object, post bool) (Object, error) {
	if e := b.Check(ctx); e != nil {
		return nil, e
	}
	payload := maps.Clone(params)
	if payload == nil {
		payload = Object{}
	}
	if post && b.proof != nil {
		payload["execution_lease"] = b.proof
	}
	return b.Request(ctx, path, payload, post)
}

func (b *Backend) desktop(ctx context.Context, path string, params Object, post bool) (Object, error) {
	switch path {
	case "/api/desktop/open", "/api/desktop/close", "/api/desktop/frame", "/api/desktop/input":
		path = "/api/desktop/reserved-" + strings.TrimPrefix(path, "/api/desktop/")
		post = true
	case "/api/task":
		post = false
	default:
		return nil, problem(403, "图形用例不能调用此操作")
	}
	usb := b.usb
	open := path == "/api/desktop/reserved-open"
	if usb == nil || !open && path != "/api/desktop/reserved-frame" {
		return b.request(ctx, path, params, post)
	}
	if open {
		if params["initial_setup"] != true && params["system_login"] != true {
			return nil, problem(409, "当前桌面阶段不支持指定 USB")
		}
		params["auto_usb"] = true
		if b.initialRun != "" {
			params["initial_run_id"] = b.initialRun
		}
	}
	result, err := b.request(ctx, path, params, post)
	if err != nil {
		// Preserve the collector's same-SID close receipt on a failed open.
		return result, err
	}
	session := obj(result, "session")
	boot := str(session, "boot_id")
	if session["id"] != params["sid"] || session["serial"] != usb.serial || session["connection_id"] != usb.connection ||
		session["provider"] != "rdp" || session["transport"] != "usb" || session["auto_usb"] != true ||
		!bootPattern.MatchString(boot) || usb.boot != "" && usb.boot != boot {
		usb.unconfirmed = true
		return nil, problem(502, "未能核实当前板卡的 USB 桌面或启动编号，已停止操作")
	}
	usb.boot = boot
	return result, nil
}

func (b *Backend) lease(ctx context.Context, action string) error {
	payload := Object{"scope": "board", "ttl": 300}
	reply, e := b.request(ctx, "/api/input-"+action, payload, true)
	if e != nil {
		return e
	}
	if reply["ok"] != true {
		return problem(503, "板卡占用结果未确认")
	}
	p := obj(reply, "execution_lease")
	if !validProof(p) {
		return problem(503, "板卡占用回执不完整")
	}
	if b.proof != nil && (p["id"] != b.proof["id"] || p["token"] != b.proof["token"] || integer(p["generation"]) != integer(b.proof["generation"])) {
		return problem(503, "板卡占用与调度方提交的占用不一致")
	}
	b.proof = p
	return nil
}

// release sends the original proof once. An unknown response leaves the
// lease unconfirmed. Older collectors can only confirm legacy suites.
func (b *Backend) release(ctx context.Context, serial string, strict bool) (Object, bool) {
	if !validProof(b.proof) {
		return nil, false
	}
	reply, err := b.request(ctx, "/api/input-release", Object{"scope": "board"}, true)
	if err != nil || reply["ok"] != true || reply["input_owner"] != nil {
		return nil, false
	}
	if !strict && !has(reply, "released_lease") {
		return nil, true
	}
	proof := obj(reply, "released_lease")
	if !has(reply, "input_owner") || !stationcases.MatchingVisualRelease(serial, b.proof, proof) {
		return nil, false
	}
	return Object{"id": proof["id"], "serial": serial, "generation": integer(proof["generation"])}, true
}

func rejected(err error) bool {
	var issue *Error
	if !errors.As(err, &issue) {
		return false
	}
	switch issue.Status {
	case 400, 401, 403, 404, 409, 413, 422, 423:
		return true
	}
	return false
}

type fixtureBoard struct {
	backend    *Backend
	record     Object
	checkpoint func() error
	transport  string
	unknown    bool
}

func (f *fixtureBoard) uncertain(message string) error {
	f.unknown = true
	return problem(503, message)
}

func (f *fixtureBoard) task(ctx context.Context, label string, payload Object) (Object, error) {
	if err := f.backend.lease(ctx, "renew"); err != nil {
		return nil, err
	}
	requestID := uid()
	operation := Object{"step": label, "request_id": requestID}
	f.record["tasks"] = append(rows(f.record["tasks"]), operation)
	if err := f.checkpoint(); err != nil {
		return nil, err
	}
	payload["request_id"] = requestID
	reply, err := f.backend.request(ctx, "/api/task-start", payload, true)
	if err != nil {
		if rejected(err) {
			var issue *Error
			errors.As(err, &issue)
			operation["state"], operation["http_status"], operation["error"] = "rejected", issue.Status, issue.Message
			if e := f.checkpoint(); e != nil {
				return nil, e
			}
			return nil, &taskRejected{issue}
		}
		reply, err = f.backend.request(ctx, "/api/task", Object{"request_id": requestID}, false)
	}
	task := obj(reply, "task")
	taskID := str(task, "id")
	if err != nil || taskID == "" || task["request_id"] != requestID {
		return nil, f.uncertain("板上任务提交未确认，请核对原请求 " + requestID)
	}
	operation["task_id"] = taskID
	if err = f.checkpoint(); err != nil {
		return nil, f.uncertain("板上任务登记失败，请核对原任务 " + taskID)
	}
	waiting, cancel := context.WithTimeout(ctx, 110*time.Second)
	defer cancel()
	for {
		state := str(task, "state")
		if task["id"] != taskID || task["request_id"] != requestID || state == "" {
			break
		}
		switch state {
		case "queued", "waiting", "running", "cancelling":
			if pause(waiting, 350*time.Millisecond) != nil {
				return nil, f.uncertain("板上任务未确认，请核对原任务 " + taskID)
			}
			reply, err = f.backend.request(waiting, "/api/task", Object{"id": taskID}, false)
			if err != nil {
				if rejected(err) {
					return nil, f.uncertain("板上任务未确认，请核对原任务 " + taskID)
				}
				continue
			}
			task = obj(reply, "task")
		default:
			operation["state"], operation["outcome"] = state, task["outcome"]
			if e := f.checkpoint(); e != nil || task["outcome"] == "unknown" {
				return nil, f.uncertain("板上任务未确认，请核对原任务 " + taskID)
			}
			if state != "completed" {
				return nil, problem(409, "板上任务未完成，见原任务")
			}
			return obj(task, "result"), nil
		}
	}
	return nil, f.uncertain("板上任务回执不符，请核对原任务 " + taskID)
}

type taskRejected struct{ issue *Error }

func (e *taskRejected) Error() string { return e.issue.Message }
func (e *taskRejected) Unwrap() error { return e.issue }

func (f *fixtureBoard) command(ctx context.Context, script, label string) (string, error) {
	if len(script) == 0 || len(script) > 2048 {
		return "", problem(400, "板上样例命令长度无效")
	}
	if f.transport == "" {
		f.transport = "adb"
	}
	invoke := func() (Object, error) {
		return f.task(ctx, label, Object{"kind": f.transport + "-command", "command": script, "timeout": 40})
	}
	result, e := invoke()
	// Fallback is permitted only for a definitively rejected, read-only probe.
	var rejection *taskRejected
	if label == "verify-media-desktop" && f.transport == "adb" && errors.As(e, &rejection) && rejection.issue.Status == 409 {
		f.transport = "serial"
		result, e = invoke()
	}
	if e != nil {
		return "", e
	}
	f.record["command_transport"] = map[string]string{"adb": "ADB", "serial": "UART"}[f.transport]
	if result["cleanup_confirmed"] != true {
		return "", f.uncertain("板上命令清理待核对")
	}
	receipt := obj(result, f.transport+"_receipt")
	if receipt["exit_code"] == nil || integer(receipt["exit_code"]) != 0 || integer(receipt["stdout_truncated_bytes"]) != 0 {
		return "", problem(409, "板上命令未通过，见原任务")
	}
	return str(receipt, "stdout"), nil
}

func pause(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
