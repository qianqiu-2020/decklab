//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationtask"
)

var (
	norBoot  = regexp.MustCompile(`(?m)^nor m:0x[0-9a-f]+ d:0x[0-9a-f]+`)
	ufsRoot  = regexp.MustCompile(`(?:\.ufshc|/ufs@[^/]*)(?:/|$)`)
	emmcDisk = regexp.MustCompile(`/mmc_host/mmc[0-9]+/mmc[0-9]+:[0-9a-fA-F]+/block/mmcblk[0-9]+$`)
	scsiDisk = regexp.MustCompile(`/block/sd[a-z]+$`)
)

// Derive the disk from the mounted root, not a configured boot order or
// the presence of an unused drive. Ambiguous/virtual roots fail closed.
const readRootMedium = `
root_id=$(findmnt -nr -o MAJ:MIN --target /) || exit 125
part=$(readlink -f "/sys/dev/block/$root_id") || exit 125
test -f "$part/partition" || exit 125
disk=$(dirname "$part") || exit 125
test "$(cat "$disk/removable")" = 0 || exit 125
kind=$(cat "$disk/device/type") || exit 125
printf '%s %s\n' "$kind" "$disk"`

func rootMedium(line string) string {
	kind, disk, _ := strings.Cut(line, " ")
	if strings.HasPrefix(disk, "/sys/devices/") && !strings.ContainsAny(disk, " \t\r\n") {
		switch {
		case kind == "MMC" && emmcDisk.MatchString(disk):
			return "emmc"
		case kind == "0" && ufsRoot.MatchString(disk) && scsiDisk.MatchString(disk):
			return "ufs"
		}
	}
	return ""
}

func verifiedMedia(raw string) (stationtask.CaseMedia, error) {
	values := map[string]string{}
	invalid := problem(409, "未确认从预期的 UFS 启动项和根盘进入 Debian 多用户状态")
	for _, line := range strings.Split(raw, "\n") {
		key, value, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "=")
		if !ok {
			continue
		}
		if _, found := values[key]; found {
			return stationtask.CaseMedia{}, invalid
		}
		values[key] = value
	}
	root := strings.Fields(values["root"])
	if values["multi_user"] != "active" || strings.Trim(values["distribution"], "\"") != "debian" || len(root) != 3 ||
		root[1] != "ext4" || !slices.Contains(strings.Split(root[2], ","), "rw") || !ufsRoot.MatchString(values["root_path"]) {
		return stationtask.CaseMedia{}, invalid
	}
	m := stationtask.CaseMedia{Model: values["model"], Firmware: values["firmware"], RootUUID: root[0], ESP: values["esp_partuuid"], Entry: values["entry"], Disk: strings.TrimSpace(values["disk_model"])}
	if !m.Valid() {
		return m, invalid
	}
	return m, nil
}

// Run only for an admitted job. Re-read on both sides of remote plan
// creation, with the original USB generation, serial and boot verified.
func checkCaseEnvironment(parent context.Context, s *Station, d stationadb.Device, req stationcases.CaseEnvironment) (object, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	unavailable := problem(409, "未能核对用例要求的系统、桌面或工具，已停止下发")
	channel, err := s.config.ADB.Prepare(ctx, d)
	if err != nil {
		return nil, unavailable
	}
	defer channel.Close()
	var stdout, stderr commandOutput
	probe := caseIdentity(d) + stationcases.ReadCaseEnvironment
	if req.Medium != "" {
		probe += readRootMedium
	}
	exit, err := channel.Run(ctx, probe, nil, &stdout, &stderr)
	data, truncated, _ := stdout.receipt("")
	if err != nil || exit != 0 || truncated != 0 || !stationadb.ValidBoot(d.BootID) || !s.config.ADB.Verify(d) {
		return nil, unavailable
	}
	if req.Medium != "" {
		lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(data, "\r\n", "\n"), "\n"), "\n")
		if len(lines) != 5 || rootMedium(lines[4]) != req.Medium {
			return nil, problem(409, "实读系统根盘与重启用例要求的板载介质不符，已停止下发")
		}
		data = strings.Join(lines[:4], "\n")
	}
	evidence, err := req.Check(data)
	if err != nil {
		return nil, err
	}
	evidence["boot_id"] = d.BootID
	if req.Medium != "" {
		evidence["medium"] = req.Medium
	}
	return evidence, nil
}

func readCaseMedia(parent context.Context, s *Station, d stationadb.Device, record object) (stationtask.CaseMedia, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	channel, e := s.config.ADB.Prepare(ctx, d)
	if e != nil {
		return stationtask.CaseMedia{}, problem(409, "无法读取板卡启动信息")
	}
	defer channel.Close()
	var stdout, stderr commandOutput
	exit, e := channel.Run(ctx, caseIdentity(d)+bootMediaFacts, nil, &stdout, &stderr)
	out, truncated, _ := stdout.receipt("")
	msg, _, _ := stderr.receipt("")
	record["stdout"], record["stderr"], record["exit_code"], record["boot_id"], record["transport_id"] = out, msg, exit, d.BootID, d.Transport
	if e != nil || exit != 0 || truncated > 0 || !s.config.ADB.Verify(d) {
		return stationtask.CaseMedia{}, problem(409, "读取启动基线失败")
	}
	return verifiedMedia(out)
}

// One cursor per UART attachment. Only the reboot case may continue onto
// a new attachment, and only after ISSUED on the original one.
type caseCapture struct {
	original, active         view
	data                     []byte
	start, offset, nextStart int64
	split                    int
	gap                      bool
}

func newCaseCapture(v view) *caseCapture {
	c := &caseCapture{original: v, active: v}
	c.reset()
	return c
}
func (c *caseCapture) reset() { c.start = c.original.a.stream.cursor(); c.offset = c.start }
func (c *caseCapture) drain(ctx context.Context, wait time.Duration) {
	const limit = 8 << 20
	p := c.active.a.stream.read(ctx, c.offset, "", 0, wait)
	if p.Start != c.offset || len(c.data)+len(p.Data) > limit {
		c.gap = true
	}
	c.data = append(c.data, p.Data[:min(len(p.Data), limit-len(c.data))]...)
	c.offset = p.End
}
func (c *caseCapture) segments() []object {
	first := object{"connection_id": c.original.connection(), "offset": c.start, "size": len(c.data)}
	if c.active.a == c.original.a {
		return []object{first}
	}
	first["size"] = c.split
	return []object{first, {"connection_id": c.active.connection(), "offset": c.nextStart, "size": len(c.data) - c.split}}
}
func (c *caseCapture) reopen(s *Station, issued bool) bool {
	if s.current(c.active) {
		return true
	}
	v, e := s.selectView("", c.original.serial(), "")
	if e != nil || !v.live() {
		return false
	}
	if !issued || c.active.a != c.original.a || !c.original.a.stopping.Load() || v.b != c.original.b || v.a.port.Key == "" ||
		v.a.port.Key != c.original.a.port.Key || v.connection() == c.original.connection() {
		c.gap = true
		return false
	}
	v.a.dispatch.Lock()
	start := v.a.stream.cursor() - v.a.bytes.Load()
	v.a.dispatch.Unlock()
	if start < 0 {
		c.gap = true
		return false
	}
	c.split, c.nextStart, c.offset, c.active = len(c.data), start, start, v
	c.drain(s.ctx, 0)
	return !c.gap
}

func (c *localCase) observe(j *job, d stationadb.Device, tag, expected string, seconds int, row, result object, capture *caseCapture) bool {
	timeout := seconds + 25
	reboot := c.attempt.ID == rebootCase
	if reboot {
		timeout = 180
	} else if c.attempt.ID == rtcCase {
		timeout = 235
	}
	ctx, stop := context.WithTimeout(j.ctx, time.Duration(timeout)*time.Second)
	defer stop()
	issued := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(tag) + ` ISSUED\r*$`)
	marker := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(tag) + ` RESULT (\{[^\n]*\})\r*\n`)
	nextCheck := time.Now()
	row["status"], row["reason"] = "uncertain", "观察超时，本轮证据不足"
	for ctx.Err() == nil {
		before := len(capture.data)
		capture.drain(ctx, 250*time.Millisecond)
		if !reboot && !j.s.current(capture.active) {
			capture.gap = true
		}
		if capture.gap {
			row["reason"] = "原串口证据有缺口"
			return false
		}
		if len(capture.data) != before {
			row["issued_on_board"] = issued.Match(capture.data)
			row["armed"] = bytes.Contains(capture.data, []byte(tag+" ARMED"))
			row["suspend_exit_seen"] = bytes.Contains(capture.data, []byte("PM: suspend exit"))
			if match := marker.FindSubmatchIndex(capture.data); match != nil {
				reply := decodeCase(capture.data[match[2]:match[3]])
				return c.observed(d, tag, expected, reply, row, result, capture.data[:match[0]])
			}
		}
		if reboot {
			if !capture.reopen(j.s, row["issued_on_board"] == true) {
				if capture.gap {
					row["reason"] = "重启期间的串口连接与原板不匹配"
					return false
				}
				select {
				case <-ctx.Done():
				case <-time.After(250 * time.Millisecond):
				}
				continue
			}
			if time.Now().Before(nextCheck) {
				continue
			}
			nextCheck = time.Now().Add(time.Second)
			after, e := j.s.config.ADB.Find(ctx, stationadb.Search{Serial: d.Serial, Registered: d.Port, Fixed: true})
			if e != nil || after.BootID == d.BootID || after.Port != d.Port || after.Serial != d.Serial {
				continue
			}
			readback := object{}
			row["last_readback"] = readback
			media, e := readCaseMedia(ctx, j.s, after, readback)
			if e != nil {
				continue
			}
			row["boot_after"], row["round_finished"] = after.BootID, true
			if media != c.media {
				row["status"], row["reason"] = "failed", "固件、EFI 启动项、ESP 或根盘与起始基线不一致"
				return false
			}
			capture.drain(ctx, 0)
			first := issued.FindIndex(capture.data)
			if first == nil || capture.gap || !j.s.current(capture.active) || !norBoot.Match(capture.data[max(first[1], capture.split):]) {
				continue
			}
			proof := object{"serial": d.Serial, "usb_port": d.Port, "boot_id": after.BootID, "media": media, "uart_before": capture.original.connection(), "uart_after": capture.active.connection(), "issued": true, "nor": true}
			row["reboot_observation"], result["reboot_observation"] = proof, proof
			row["status"], row["reason"] = "passed", "已核对新启动编号、NOR、UFS 和 Debian"
			j.target = capture.active
			return true
		}
	}
	row["timeout_seconds"] = timeout
	if j.ctx.Err() != nil {
		row["reason"] = "任务已停止，尚未确认板端服务退出"
	}
	return false
}
func (c *localCase) observed(d stationadb.Device, tag, expected string, reply, row, result object, preceding []byte) bool {
	status := text(reply, "status")
	if reply["serial"] != d.Serial || reply["boot_id"] != d.BootID || !slices.Contains([]string{"passed", "failed", "uncertain"}, status) {
		row["status"], row["reason"] = "uncertain", "串口结果的身份无法核对"
		return false
	}
	row["status"], row["reason"], row["boot_after"], row["round_finished"] = status, clipped(text(reply, "reason"), 256), d.BootID, true
	switch c.attempt.ID {
	case rebootCase:
		if status == "passed" {
			row["status"], row["reason"] = "uncertain", "缺少重启后的启动证据"
		}
		return false
	case rtcCase:
		row["rtc_preflight"] = reply["rtc_preflight"] == true
		proof := object{"serial": d.Serial, "boot_id": d.BootID, "armed": row["armed"], "preflight": row["rtc_preflight"], "status": status}
		if wake := child(reply, "rtc_wake"); wake != nil {
			proof["wake"], row["rtc_wake"] = wake, wake
		}
		if !stationtask.RTCConfirmed(d.Serial, d.BootID, proof) {
			if status == "passed" {
				row["status"], row["reason"] = "uncertain", "RTC 唤醒证据不完整，需确认板端服务和闹钟状态"
			}
			return false
		}
		result["rtc_observation"] = proof
		return true
	}
	if row["issued_on_board"] != true {
		row["status"], row["reason"] = "uncertain", "未能确认命令已在原板执行"
		return false
	}
	if status == "passed" && expected != "" {
		marker := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(tag) + ` OUTPUT\r*\n`)
		start := marker.FindIndex(preceding)
		end := bytes.LastIndex(preceding, []byte(tag+" OUTPUT-END"))
		if start == nil || end < start[1] {
			row["status"], row["reason"] = "uncertain", "本条命令的串口输出记录不完整"
			return true
		}
		matched := bytes.Contains(preceding[start[1]:end], []byte(expected))
		row["expected_matched"] = matched
		if !matched {
			row["status"], row["reason"] = "failed", "未看到预期串口输出"
		}
	}
	return true
}
