package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationshell"
)

var errUnavailableLane = errors.New("通路不可用，命令未发出")

// Use a short board lease only for this portable case. In particular never
// pass its proof to a platform job, to a visual run or to the next board.
func (r *planRun) runShell(step CaseStep, check bool) (err error) {
	commands := []Object{{"command": stationshell.ReadOSID}}
	var pc *stationcases.PCProgram
	timeout := int64(15)
	if !check {
		item, e := r.session.planReference(r.ctx, r.board, step)
		if e != nil {
			return e
		}
		if step.Kind == "pc" {
			pc, e = stationcases.CompilePC(str(item, "script"))
			if e != nil {
				return e
			}
			if pc.Digest != r.review.Items[r.done]["script_sha256"] {
				return errors.New("上位机脚本与预检不符，请重新核对")
			}
		} else {
			commands = shellCommands(item)
			if r.temporary.source != nil {
				now := Object{}
				if r.temporary.review(item, now) != nil || now["temporary_command_sha256"] != r.row["temporary_command_sha256"] {
					return errors.New("临时文件脚本与预检版本不符")
				}
				commands = []Object{{"command": r.temporary.guard() + str(commands[0], "command"), "expected": r.temporary.marker()}}
			}
		}
		timeout, _ = number64(item, "timeout")
		if timeout < 1 || timeout > 180 {
			return errors.New("无效的用例超时")
		}
	}
	if e := r.checkpoint("running", "issued", ""); e != nil {
		return e
	}
	if r.stopRequested() {
		return context.Canceled
	}
	if _, e := r.session.Lease(r.ctx, r.board, "claim_board", Object{"ttl": json.Number("900")}); e != nil {
		var f *Failure
		if errors.As(e, &f) && (!f.Rejected || f.Detail["code"] == "lease-unconfirmed") {
			r.uncertain = true
		}
		return errors.New("无法取得板卡执行占用，请核对任务和预约")
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		// Ordinary proof-bound release only. A pending recovery must never be
		// overridden by the plan, including on cancellation and timeout.
		released, e := r.session.Lease(ctx, r.board, "release_board", nil)
		if r.temporary.source != nil {
			// An older collector can return an empty owner without attesting
			// to the reservation and generation used by this step.
			if e == nil && obj(released, "released_lease") == nil {
				e = leaseUnknown()
			}
			r.row["lease_released"] = e == nil
		}
		if e != nil {
			r.row["release_pending"] = true
			r.uncertain = true
			if err == nil {
				err = errors.New("未确认归还本次板卡占用")
			}
		}
	}()
	var probe *stationcases.PlanImage
	if step.ImageTaskID != "" || step.AfterFlash {
		image, e := r.confirmImage(step)
		if e != nil {
			return e
		}
		if command := imageProbe(image); check && command != "" {
			commands[0]["command"], probe = command, image
		}
	}
	deadline := time.Now().Add(time.Duration(timeout+int64(step.Wait)) * time.Second)
	if pc != nil {
		return r.runPC(pc, deadline)
	}
	lanes := step.Lanes()
	// Try all eligible routes before waiting. A board connected only by
	// UART must not spend the whole boot budget retrying a missing ADB.
	retries := step.Retries
	delay := time.Second
	if step.Wait > 0 {
		if retries == 0 {
			retries = 1
		}
		delay = time.Duration(step.Wait) * time.Second / time.Duration(retries)
	}
	for i, command := range commands {
		var last error
		for n := 0; n < len(lanes)*(retries+1); n++ {
			if n > 0 {
				r.degraded = true
				if n%len(lanes) == 0 {
					if e := r.retryDelay(min(delay, time.Until(deadline))); e != nil {
						return e
					}
				}
			}
			if time.Until(deadline) <= 0 {
				return errors.New("等待用例执行通路超时")
			}
			lane := lanes[n%len(lanes)]
			a, e := r.intent(lane, i+1)
			if e != nil {
				return e
			}
			if check {
				a["purpose"] = "os"
			}
			if n > 0 {
				prev := lanes[(n-1)%len(lanes)]
				if n >= len(lanes) {
					a["retry"] = true
				}
				if lane != prev {
					a["switched_from"] = prev
				}
			}
			// Rechecking a degraded directory can consume the remaining budget.
			left := int(time.Until(deadline).Seconds() + 0.999)
			if left < 1 {
				a["status"], a["outcome"], a["finished"] = "not-issued", "not-issued", time.Now().UnixMilli()
				return errors.New("等待用例执行通路超时")
			}
			var output string
			output, last = r.tryCommand(a, lane, command, min(int(timeout), left), len(commands) > 1)
			if errors.Is(last, errUnavailableLane) {
				continue
			}
			if last != nil {
				return last
			}
			if check {
				osID := strings.TrimSpace(output)
				if probe != nil {
					osID, err = r.checkImageVersion(probe, output)
					if err != nil {
						return err
					}
				}
				if !stationcases.ValidSystemID(osID) {
					return errors.New("未取得可核实的系统 ID")
				}
				r.row["os_id"] = osID
				if !slices.Contains(step.Systems, osID) {
					return errors.New("当前系统不在允许范围内")
				}
			}
			// Keep the working lane first. Never start the case over if a later
			// command loses connectivity.
			if lane != lanes[0] {
				lanes = append([]string{lane}, slices.DeleteFunc(slices.Clone(lanes), func(v string) bool { return v == lane })...)
			}
			break
		}
		if last != nil {
			return last
		}
	}
	return nil
}

// PC scripts only control this already reviewed plan. Each case-cli call
// uses the same re-selection, cancellation check and recorded child intent
// as a normal board command. Do not replay, reroute or mask any failure.
func (r *planRun) runPC(pc *stationcases.PCProgram, deadline time.Time) error {
	n := 0
	exit, err := pc.Run(r.ctx, r.id, func(c stationcases.PCCommand) (string, error) {
		n++
		a, e := r.intent(c.Channel, n)
		if e != nil {
			return "", e
		}
		left := int(time.Until(deadline).Seconds() + 0.999)
		if left <= 0 {
			a["status"], a["outcome"], a["finished"] = "not-issued", "not-issued", time.Now().UnixMilli()
			return "", errors.New("上位机脚本调试超时")
		}
		if c.Timeout > 0 {
			left = min(left, c.Timeout)
		}
		return r.tryCommand(a, c.Channel, Object{"command": c.Command}, left, pc.Calls() > 1)
	})
	if exit >= 0 {
		r.row["exit_code"] = exit
	}
	if err == nil && time.Now().After(deadline) {
		return errors.New("上位机脚本调试超时")
	}
	return err
}

func (r *planRun) tryCommand(a Object, lane string, command Object, timeout int, group bool) (string, error) {
	writer, unlock, err := r.session.Write(r.board, Object{"connection_id": r.board.Connection})
	if err == nil {
		defer unlock()
	}
	if err != nil || writer.proof == nil {
		a["status"], a["outcome"], a["finished"] = "not-issued", "not-issued", time.Now().UnixMilli()
		return "", errors.New("无法确认当前板卡占用，命令未下发")
	}
	reply, e := writer.submit(r.ctx, r.board, lane+"-command", str(a, "request_id"), Object{"command": command["command"], "timeout": timeout}, group)
	if task := obj(reply, "task"); task["command_session_id"] != nil {
		a["command_session_id"], a["command_index"] = task["command_session_id"], task["command_index"]
	}
	task, e := r.wait(a, reply, e, nil, nil)
	if e != nil {
		return "", e
	}
	result := obj(task, "result")
	receipt := obj(result, lane+"_receipt")
	if task["kind"] != lane+"-command" || receipt["reservation_id"] != writer.proof["id"] {
		return "", r.unknown(a)
	}
	if r.temporary.source != nil && task["outcome"] != "not-issued" {
		if lane != "adb" || receipt["boot_id"] != r.temporary.source.BootID || receipt["lease_generation"] != writer.proof["generation"] {
			return "", r.unknown(a)
		}
		a["boot_id"], a["reservation_id"], a["lease_generation"] = receipt["boot_id"], receipt["reservation_id"], receipt["lease_generation"]
	}
	if task["state"] == "failed" && task["outcome"] == "not-issued" && receipt["state"] == "transport-unavailable" {
		a["reason"] = "transport-unavailable"
		return "", errUnavailableLane
	}
	exit, known := number64(receipt, "exit_code")
	if task["outcome"] != "not-issued" && (!known || receipt["state"] != "exited" || result["cleanup_confirmed"] != true) {
		return "", r.unknown(a)
	}
	if task["state"] != "completed" || !observed(task) {
		return "", errors.New("命令未完成，请核对原回执")
	}
	a["exit_code"] = exit
	if exit != 0 {
		return "", errors.New("命令退出码非零")
	}
	if r.row["kind"] == "pc" && a["purpose"] != "os" {
		if n, _ := number64(receipt, "stdout_truncated_bytes"); n > 0 || receipt["output_redacted"] == true {
			return "", errors.New("输出截断或已隐藏，无法供上位机脚本判断")
		}
	}
	output := str(receipt, "stdout")
	if expected := str(command, "expected"); expected != "" {
		a["matched"] = strings.Contains(output, expected)
		if r.temporary.source != nil {
			truncated, _ := number64(receipt, "stdout_truncated_bytes")
			a["matched"] = truncated == 0 && receipt["output_redacted"] != true && strings.TrimSuffix(strings.ReplaceAll(output, "\r\n", "\n"), "\n") == expected
		}
		if a["matched"] != true {
			if n, _ := number64(receipt, "stdout_truncated_bytes"); n > 0 || receipt["output_redacted"] == true {
				return "", errors.New("输出截断或已隐藏，无法确认预期结果")
			}
			return "", errors.New("输出未包含预期结果")
		}
	}
	return output, nil
}

// Save the last rejection before a backoff. Heartbeat while waiting so a
// cancel is observed and the collector can distinguish a dead Web process.
func (r *planRun) retryDelay(delay time.Duration) error {
	end := time.Now().Add(delay)
	for {
		if e := r.checkpoint("running", "issued", ""); e != nil {
			return e
		}
		if r.cancelled {
			return context.Canceled
		}
		remaining := time.Until(end)
		if remaining <= 0 {
			return nil
		}
		if e := r.pause(min(remaining, 5*time.Second)); e != nil {
			return e
		}
	}
}
