//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationtask"
)

type localCase struct {
	attempt            stationtask.CaseAttempt
	link               caseLink
	name, expectedBoot string
	media              stationtask.CaseMedia
	commands           []caseCommand
	timeout            int
	steps              bool
}
type caseCommand struct{ Command, Expected string }

func (c *localCase) prepare(j *job) error {
	ctx := j.r.ctx
	if e := j.s.checkADBBoard(ctx, j.target); e != nil {
		return e
	}
	link, e := j.s.caseLink(ctx, j.target)
	if e != nil {
		return e
	}
	if c.attempt.Builtin && !slices.Contains(link.cases, c.attempt.ID) {
		return problem(409, "软件重启老化用例需要配置预期的启动环境")
	}
	c.link = link
	j.admission.USBPort = link.port
	c.commands = []caseCommand{{}}
	if !c.attempt.Builtin {
		reply, e := j.s.registry.CaseLibrary(ctx, stationtask.LibraryRequest{Action: "lookup", ID: &c.attempt.ID, Revision: &c.attempt.Revision})
		if e != nil {
			return e
		}
		item := reply.Case
		c.name, c.timeout = item.Name, item.Timeout
		if json.Unmarshal(item.Commands, &c.commands) != nil || c.timeout < 1 || c.timeout > 180 {
			return problem(409, "已保存的用例内容无效")
		}
		c.steps = len(c.commands) > 0
		if !c.steps {
			c.commands = []caseCommand{{Command: item.Script}}
		}
	}
	return nil
}

func (j *job) sealCaseArtifact(file *os.File, name string) (string, error) {
	size, e := file.Seek(0, io.SeekCurrent)
	if e != nil || size == 0 {
		return "", e
	}
	if _, e = file.Seek(0, io.SeekStart); e != nil {
		return "", e
	}
	return j.sealCaseContent(file, name, size)
}

func (j *job) sealCaseContent(file io.Reader, name string, size int64) (string, error) {
	ctx := j.s.ctx
	store := j.s.artifacts
	owner := stationartifact.Owner{Actor: j.r.actor, Serial: &j.admission.Serial}
	rec, e := store.CreatePrivate(ctx, owner, j.id+"-"+name, size, j.id)
	if e != nil {
		return "", e
	}
	sealed := false
	defer func() {
		if !sealed {
			_ = store.Fail(context.WithoutCancel(ctx), rec.ID, j.id)
		}
	}()
	buf := make([]byte, min(size, stationartifact.ChunkLimit))
	for off := int64(0); off < size; {
		n, e := io.ReadFull(file, buf[:min(int64(len(buf)), size-off)])
		if e != nil {
			return "", e
		}
		if _, e = store.Append(ctx, rec.ID, owner, j.id, off, buf[:n]); e != nil {
			return "", e
		}
		off += int64(n)
	}
	if _, e = store.Seal(ctx, rec.ID, owner, j.id, ""); e != nil {
		return "", e
	}
	sealed = true
	return rec.ID, nil
}
func writeCaseSerial(file *os.File, limit int64, row object, capture *caseCapture) {
	data := capture.data
	row["serial_incomplete"] = capture.gap
	if len(data) == 0 {
		return
	}
	off, e := file.Seek(0, io.SeekCurrent)
	if e != nil || int64(len(data)) > limit-off {
		row["serial_artifact_error"] = "本次串口归档已达到文件大小上限"
		return
	}
	if _, e = file.Write(data); e != nil {
		row["serial_artifact_error"] = "串口归档写入失败"
		return
	}
	lines := bytes.Count(data, []byte{'\n'})
	if data[len(data)-1] != '\n' {
		lines++
	}
	row["serial_offset"], row["serial_size"], row["serial_lines"] = off, len(data), lines
}
func removeCaseTemp(f *os.File) { f.Close(); os.Remove(f.Name()) }
func (c *localCase) run(j *job) (err error) {
	result := object{"case": c.attempt.ID, "completed_rounds": 0, "recent_rounds": []object{}}
	if !c.attempt.Builtin {
		result["case_name"], result["case_revision"] = c.name, c.attempt.Revision
	}
	failedStorage := problem(503, "无法保存板卡用例归档")
	report, e := os.CreateTemp(j.s.config.Base, ".case-report-*")
	if e != nil {
		return failedStorage
	}
	defer removeCaseTemp(report)
	serial, e := os.CreateTemp(j.s.config.Base, ".case-serial-*")
	if e != nil {
		return failedStorage
	}
	defer removeCaseTemp(serial)
	err = c.rounds(j, result, report, serial)
	for _, a := range []struct {
		file         *os.File
		prefix, name string
	}{{serial, "serial", "serial.log"}, {report, "report", "rounds.jsonl"}} {
		if id, e := j.sealCaseArtifact(a.file, a.name); e != nil {
			result[a.prefix+"_artifact_error"] = "用例归档暂不可用"
		} else if id != "" {
			result[a.prefix+"_artifact_id"] = id
		}
	}
	if e = j.change("update", result, ""); e != nil {
		return e
	}
	if e = j.change("cleanup", nil, ""); e != nil {
		return e
	}
	if err != nil {
		return err
	}
	if j.ctx.Err() != nil {
		return j.ctx.Err()
	}
	return j.change("complete", result, "")
}

func (c *localCase) rounds(j *job, result object, report, serial *os.File) error {
	start := time.Now()
	maxRounds := c.attempt.Rounds
	if maxRounds == 0 {
		maxRounds = 10000
	}
	recent := []object{}
	done := 0
	for n := 1; n <= maxRounds; n++ {
		if e := j.ctx.Err(); e != nil {
			return e
		}
		if n > 1 && c.attempt.Seconds > 0 && time.Since(start) >= time.Duration(c.attempt.Seconds)*time.Second {
			break
		}
		if e := j.progress(object{"done": done, "total": c.attempt.Rounds, "phase": "board-test-round"}); e != nil {
			return e
		}
		row := object{"round": n, "trigger": "not-issued", "preflight": object{}}
		capture := newCaseCapture(j.target)
		err := c.round(j, n, row, result, capture)
		if err != nil {
			row["status"], row["reason"] = "uncertain", "无法确认本轮执行结果"
			var failure *stationtask.QueueFailure
			if errors.As(err, &failure) {
				row["reason"] = clipped(failure.Detail, 256)
			}
			if errors.Is(err, context.Canceled) {
				row["status"], row["reason"] = "cancelled", "已停止，剩余命令未执行"
			}
		}
		writeCaseSerial(serial, j.s.artifacts.Limits().MaxFile, row, capture)
		if e := json.NewEncoder(report).Encode(row); e != nil {
			return problem(503, "写入轮次归档失败")
		}
		summary := roundSummary(row)
		recent = append(recent, summary)
		if len(recent) > 20 {
			recent = recent[1:]
		}
		if row["status"] == "passed" {
			done++
			c.expectedBoot = text(row, "boot_after")
		} else {
			result["first_issue"] = summary
		}
		result["completed_rounds"], result["in_flight"], result["recent_rounds"] = done, nil, recent
		delete(result, "current_command")
		if e := j.change("update", result, ""); e != nil {
			return e
		}
		if err != nil {
			return err
		}
		if row["status"] != "passed" {
			return problem(502, text(row, "reason"))
		}
	}
	return j.progress(object{"done": done, "total": c.attempt.Rounds, "phase": "board-test-completed"})
}

func (c *localCase) current(j *job, d stationadb.Device) error {
	if e := j.ctx.Err(); e != nil {
		return e
	}
	if !j.s.current(j.target) || d.Port != c.link.port || !j.s.config.ADB.Verify(d) || c.link.revision != stationconfig.Digest(j.s.caseWiring(j.target.serial())) {
		return problem(409, "板卡用例接线已变化")
	}
	return j.s.grants.CheckActor(j.ctx, j.r.actor, j.r.generation)
}

func (c *localCase) preflight(j *job, row object) (stationadb.Device, error) {
	ctx, cancel := context.WithTimeout(j.ctx, 20*time.Second)
	defer cancel()
	for {
		d, e := j.s.config.ADB.Find(ctx, stationadb.Search{Serial: j.target.serial(), Registered: c.link.port, Fixed: true})
		if e == nil {
			if e = c.current(j, d); e != nil {
				return d, e
			}
			if d.UID != "0" {
				return d, problem(409, "当前板卡的 USB 调试连接缺少 root 权限")
			}
			if c.expectedBoot != "" && d.BootID != c.expectedBoot {
				return d, problem(409, "轮次之间出现未经本任务确认的启动")
			}
			row["boot_before"] = d.BootID
			record := child(row, "preflight")
			record["transport_id"], record["usb_port"], record["serial"], record["boot_id"] = d.Transport, d.Port, d.Serial, d.BootID
			if c.attempt.ID == rebootCase {
				media, e := readCaseMedia(ctx, j.s, d, record)
				if e != nil {
					return d, e
				}
				if c.media.Model != "" && media != c.media {
					return d, problem(409, "固件、EFI 启动项、ESP 或根盘与起始基线不一致")
				}
				c.media = media
			}
			return d, nil
		}
		if !errors.Is(e, stationadb.ErrOffline) && !errors.Is(e, stationadb.ErrListing) {
			return d, problem(409, "无法确认目标板 USB 调试连接")
		}
		select {
		case <-ctx.Done():
			return d, problem(409, "板卡 USB 调试连接未恢复，未触发本轮")
		case <-time.After(time.Second):
		}
	}
}

func (c *localCase) round(j *job, n int, row, result object, capture *caseCapture) error {
	d, e := c.preflight(j, row)
	if e != nil {
		return e
	}
	capture.reset()
	deadline := time.Now().Add(time.Duration(c.timeout) * time.Second)
	steps := []any{}
	for index, cmd := range c.commands {
		current := row
		tag := fmt.Sprintf("DECKLAB-CASE %s %d", j.id, n)
		unit := fmt.Sprintf("decklab-case-%s-%d", j.id, n)
		timeout := c.timeout
		if c.steps {
			timeout = int(math.Ceil(time.Until(deadline).Seconds()))
			if timeout <= 0 {
				row["status"], row["reason"] = "failed", fmt.Sprintf("第 %d 条命令开始前已达到本轮超时", index+1)
				return nil
			}
			tag += fmt.Sprintf(" STEP %d", index+1)
			unit += fmt.Sprintf("-%d", index+1)
			current = object{"index": index + 1, "expected": cmd.Expected}
			steps = append(steps, current)
			row["commands"] = steps
			result["current_command"], result["total_commands"] = index+1, len(c.commands)
		}
		if e = c.dispatch(j, d, n, tag, unit, cmd, timeout, current, result, capture); e != nil {
			return e
		}
		if c.steps {
			for _, k := range []string{"status", "reason", "service", "trigger", "boot_after"} {
				row[k] = current[k]
			}
			if current["status"] != "passed" {
				row["reason"] = fmt.Sprintf("第 %d 条命令 · %s", index+1, current["reason"])
				if current["expected_matched"] == false {
					row["failed_expected"] = cmd.Expected
				}
			} else if index+1 == len(c.commands) {
				row["reason"] = "全部命令及预期串口输出通过"
			}
		}
		if current["status"] != "passed" {
			break
		}
	}
	if c.attempt.ID == rebootCase {
		row["serial_segments"] = capture.segments()
	}
	return nil
}

var rejectedUnit = regexp.MustCompile(`(?im)^Failed to start transient service unit: (?:Cannot set property\b.*|Unknown property\b.*|Access denied\.?|Permission denied\.?|Invalid argument\.?)\r?$`)

func (c *localCase) dispatch(j *job, d stationadb.Device, n int, tag, unit string, cmd caseCommand, timeout int, row, result object, capture *caseCapture) error {
	if e := c.current(j, d); e != nil {
		return e
	}
	channel, e := j.s.config.ADB.Prepare(j.ctx, d)
	if e != nil {
		return problem(409, "无法准备 ADB 原生命令通道，命令未执行")
	}
	defer channel.Close()
	payload := casePayload(d, c.attempt.ID, c.link.uart, unit, tag, cmd.Command, timeout)
	// Store the operation and its digest, not an encoded copy of every saved
	// command in the maintainer-visible receipt.
	receipt := object{"command": fmt.Sprintf("systemd-run --unit=%s [sha256:%x]", unit, sha256.Sum256([]byte(payload))),
		"state": "running", "round": n, "transport_id": d.Transport, "transport_engine": channel.Engine(), "usb_port": d.Port,
		"serial_window": object{"connection_id": j.target.connection(), "start_off": j.target.a.stream.cursor()}, "started_at": epoch(), "exit_code": nil}
	switch c.attempt.ID {
	case rtcCase:
		delete(result, "rtc_observation")
		receipt["rtc_boot"] = d.BootID
	case rebootCase:
		delete(result, "reboot_observation")
		receipt["reboot_boot"], receipt["reboot_media"] = d.BootID, c.media
	}
	row["trigger"], row["service"] = "unknown", unit
	result["adb_receipt"], result["in_flight"], result["service"] = receipt, n, unit
	if e = c.current(j, d); e != nil {
		return e
	}
	if e = j.change("issue", result, ""); e != nil {
		return e
	}
	var stdout, stderr commandOutput
	ctx, stop := context.WithTimeout(j.ctx, 10*time.Second)
	exit, runErr := channel.Run(ctx, payload, nil, &stdout, &stderr)
	stop()
	out, x, _ := stdout.receipt("")
	msg, y, _ := stderr.receipt("")
	receipt["finished_at"], receipt["adb_exit_code"] = epoch(), exit
	receipt["stdout"], receipt["stderr"], receipt["stdout_truncated_bytes"], receipt["stderr_truncated_bytes"] = out, msg, x, y
	row["submit"] = object{"exit_code": exit, "stdout": out, "stderr": msg}
	switch {
	case exit == 0 && runErr == nil:
		row["trigger"] = "acknowledged"
		receipt["state"], receipt["exit_code"] = "exited", 0
	case exit > 0 && rejectedUnit.MatchString(msg):
		row["trigger"], row["status"], row["reason"] = "not-issued", "failed", "临时服务启动失败"
		receipt["state"], receipt["exit_code"] = "rejected", exit
		return j.change("observed", result, "")
	default:
		receipt["state"] = "unconfirmed"
	}
	if e = j.change("update", result, ""); e != nil {
		return e
	}
	observed := c.observe(j, d, tag, cmd.Expected, timeout, row, result, capture)
	receipt["end_off"] = capture.offset
	if observed {
		return j.change("observed", result, "")
	}
	return nil
}
