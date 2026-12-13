package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	bannerTime  = regexp.MustCompile(`^\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(?:[.,]\d+)?\s+`)
	bannerNoise = regexp.MustCompile(`(?i)fastboot_handle_command|unknown variable|usb_[rt]x_bytes|getvar`)
	bootBanners = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"bootrom", regexp.MustCompile(`^ROM: usb download handler`)},
		{"spl", regexp.MustCompile(`^(U-Boot SPL \d{4}\.|DDR training consume)`)},
		{"uboot-download", regexp.MustCompile(`^U-Boot \d{4}\.\d\d`)},
		{"linux", regexp.MustCompile(`^((\[\s*\d+\.\d+\]\s*)?Linux version \d|\S+ login:\s*$|Welcome to .*Linux)`)},
	}
)

func shortLine(s string) string {
	if len(s) <= 400 {
		return s
	}
	r := []rune(s)
	return string(r[:min(len(r), 400)])
}

// A USB enumeration can linger after the ROM transfers control. Serial
// output supersedes it only when we saw the same stage before the later one.
func stageEvidence(mode string, lines []any, ev Object) (string, string) {
	last := ""
	usb := map[string]string{"bootrom": "bootrom", "loader": "uboot-download"}[mode]
	ev["usb_stage"] = nil
	if usb != "" {
		ev["usb_stage"] = usb
	}
	same := func(stage string) bool { return stage != "" && (stage == usb || mode == "loader" && stage == "spl") }
	saw := false
	tail := []string{}
	for i, raw := range lines {
		r, ok := raw.(Object)
		if !ok {
			continue
		}
		text := str(r, "text")
		if i+3 >= len(lines) {
			tail = append(tail, shortLine(text))
		}
		line := strings.TrimLeft(bannerTime.ReplaceAllString(text, ""), "\x00 \t")
		if bannerNoise.MatchString(line) {
			continue
		}
		for _, b := range bootBanners {
			if b.re.MatchString(line) {
				last = b.name
				saw = saw || same(last)
				ev["serial_last_marker"] = Object{"stage": last, "text": shortLine(text)}
				break
			}
		}
	}
	if len(tail) > 0 {
		ev["serial_tail"] = tail
	}
	switch {
	case same(last):
		return last, "usb+serial-log"
	case usb != "" && !saw:
		return usb, "usb"
	case saw:
		ev["stale_usb_stage"], ev["usb_stage"] = usb, nil
		for _, raw := range list(ev, "usb_targets") {
			if x, ok := raw.(Object); ok {
				x["stale"] = true
			}
		}
	}
	if last != "" {
		return last, "serial-log"
	}
	return "unknown", "none"
}
func (s *Session) boardStage(ctx context.Context, a Attachment) (Object, error) {
	if a.Serial == "" {
		return nil, errors.New("Board stage requires an identified board")
	}
	evidence, problems := Object{}, Object{}
	mode := ""
	devices, e := s.Get(ctx, Attachment{}, "/api/flash-discover", nil)
	if e != nil {
		problems["usb_targets"] = e.Error()
	} else {
		matches := []any{}
		for _, raw := range list(devices, "targets") {
			t, _ := raw.(Object)
			if t["serial"] != a.Serial || t["present"] == false {
				continue
			}
			entry := pick(t, "target_id", "mode")
			entry["endpoint"] = obj(t, "usb")["port_path"]
			matches = append(matches, entry)
			switch strings.ToLower(str(t, "mode")) {
			case "bootrom":
				mode = "bootrom"
			case "loader", "fastboot":
				if mode == "" {
					mode = "loader"
				}
			}
		}
		evidence["usb_targets"] = matches
	}
	preview, e := s.LivePreview(ctx, a, nil)
	if e != nil {
		problems["serial_log"] = e.Error()
	} else {
		evidence["log_file"] = str(preview, "file")
	}
	if len(problems) > 0 {
		evidence["errors"] = problems
	}
	stage, basis := stageEvidence(mode, list(preview, "lines"), evidence)
	return Object{"stage": stage, "basis": basis, "evidence": evidence, "heuristic": true}, nil
}

func (s *Session) bootTool(ctx context.Context, name string, args Object) (Object, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, waitBudget)
	defer cancel()
	a, e := s.Select(ctx, str(args, "device"))
	if e != nil {
		return nil, e
	}
	if e = a.Current(args); e != nil {
		return nil, e
	}
	if name == "get_board_stage" {
		return s.boardStage(ctx, a)
	}
	request := str(args, "request_id")
	if !requestID.MatchString(request) {
		return nil, errors.New(invalidRequest)
	}
	if a.Serial == "" || a.Connection == "" {
		return nil, errors.New("Use a registered board with a current connection from list_devices")
	}
	wait, e := integer(args, "wait_seconds", 60, 0, 60)
	if e != nil {
		return nil, e
	}
	// A repeated request is a read, even when a new control action would no
	// longer be allowed. Do not send on any ambiguous lookup.
	read := Object{"request_id": request, "until": "terminal"}
	initial, e := s.GetTask(ctx, a, read)
	if e != nil {
		var failure *Failure
		if !errors.As(e, &failure) || failure.Status != 404 {
			return nil, e
		}
		info, e := s.Hardware(ctx, a, nil)
		if e != nil {
			return nil, e
		}
		initial, e = s.Action(ctx, a, "start_task", Object{"request_id": request, "kind": "hardware-enter-download", "connection_id": a.Connection,
			"wiring_revision": str(obj(info, "wiring"), "revision"), "resolve_flash_target": true})
		if e != nil {
			return nil, e
		}
	}
	first := obj(initial, "task")
	if !bootReceipt(first, a, request) {
		return nil, unconfirmed(request, str(first, "id"), errReceipt)
	}
	task := first
	if active(first) {
		read["wait_seconds"] = json.Number(strconv.Itoa(max(0, min(wait, int((waitBudget-5*time.Second-time.Since(start))/time.Second)))))
		result, e := s.GetTask(ctx, a, read)
		if e != nil {
			return nil, unconfirmed(request, str(first, "id"), e)
		}
		task = obj(result, "task")
		if str(first, "id") != str(task, "id") || !bootReceipt(task, a, request) {
			return nil, unconfirmed(request, str(first, "id"), errReceipt)
		}
	}
	data := obj(task, "result")
	reply := Object{"ok": false, "task_id": task["id"], "state": task["state"], "outcome": str(task, "outcome"), "flash_target": nil,
		"error": str(task, "error"), "download_error": str(data, "download_error"), "timed_out": active(task), "stage": "unknown"}
	if proof := obj(data, "serial_evidence"); proof != nil {
		reply["serial_evidence"] = proof
	}
	if target := obj(data, "flash_target"); target != nil {
		if target["serial"] != a.Serial || !receiptID.MatchString(str(target, "target_id")) || !receiptID.MatchString(str(target, "target_generation")) {
			return nil, unconfirmed(request, str(task, "id"), errReceipt)
		}
		reply["flash_target"] = pick(target, "target_id", "target_generation", "serial")
		reply["ok"] = task["state"] == "completed"
	}
	if active(task) {
		reply["error"] = "任务仍在进行；用同一 request_id 再次调用 reboot_to_bootrom 或 get_task 继续等待"
		reply["hint"] = "get_task(task_id='" + str(task, "id") + "', until='terminal', wait_seconds=45)"
	} else if task["state"] == "completed" && reply["ok"] != true && reply["error"] == "" {
		reply["error"] = "进入下载模式已完成，但没有核实到 USB 下载目标"
	}
	if status, e := s.boardStage(ctx, a); e == nil {
		reply["stage"] = status["stage"]
	}
	reply["elapsed_s"] = math.Round(time.Since(start).Seconds()*1000) / 1000
	return reply, nil
}
func bootReceipt(t Object, a Attachment, request string) bool {
	targets := list(t, "targets")
	if t["kind"] != "hardware-enter-download" || t["request_id"] != request || !receiptID.MatchString(str(t, "id")) || len(targets) != 1 {
		return false
	}
	x, _ := targets[0].(Object)
	return x["serial"] == a.Serial && x["connection_id"] == a.Connection && obj(t, "flash")["resolve_flash_target"] == true
}
