package stationapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const waitBudget = 45 * time.Second
const pollInterval = time.Second / 4

type Download struct {
	Serial   string `json:"serial"`
	Scan     string `json:"scan"`
	Slot     string `json:"slot"`
	Revision string `json:"revision"`
	Request  string `json:"request_id"`
	Wait     *int   `json:"wait_seconds"`
}

func (d Download) valid(verify bool) error {
	if verify {
		if strings.TrimSpace(d.Scan) == "" || strings.TrimSpace(d.Revision) == "" || !slotKey.MatchString(d.Slot) {
			return errors.New("Use the live scan, exact slot key and revision from scan_home_assistant_slots")
		}
	} else {
		if d.Serial == "" || len(d.Serial) > 100 || strings.TrimSpace(d.Serial) != d.Serial ||
			strings.HasPrefix(strings.ToLower(d.Serial), "port:") || strings.IndexFunc(d.Serial, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			return errors.New("Use the exact serial of a bound board")
		}
	}
	if !requestID.MatchString(d.Request) {
		return errors.New("request_id must contain 8–100 ASCII letters, digits, underscores or hyphens")
	}
	if d.Wait != nil && (*d.Wait < 0 || *d.Wait > 60) {
		return errors.New("wait_seconds must be an integer between 0 and 60")
	}
	return nil
}

func taskQuery(id, request, actor, serial string) url.Values {
	query := url.Values{}
	if id != "" {
		query.Set("id", id)
	} else {
		query.Set("request_id", request)
		query.Set("lookup_actor", actor)
	}
	if serial != "" {
		query.Set("serial", serial)
	}
	return query
}

func (s *Session) currentUSB(ctx context.Context, target Object) *Failure {
	query := url.Values{}
	for k, v := range target {
		query.Set(k, v.(string))
	}
	current, err := s.read(ctx, "/api/flash-capabilities", query)
	if err != nil {
		return err
	}
	if has(current, "capabilities") {
		current = obj(current, "capabilities")
	}
	serial, id, gen := target["serial"], target["target_id"], target["target_generation"]
	if current["present"] != true || current["board_serial"] != serial ||
		current["serial"] != nil && current["serial"] != "" && current["serial"] != serial ||
		!optional(current, "id", id) || !optional(current, "generation", gen) ||
		current["target_id"] != id || current["target_generation"] != gen {
		return &Failure{Message: "USB attachment changed or is no longer present"}
	}
	return nil
}

func waitTick(ctx context.Context) bool {
	if end, ok := ctx.Deadline(); ok && time.Until(end) <= pollInterval {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(pollInterval):
		return true
	}
}

// DownloadBoard is also used by slot verification. One operation has one
// deadline and at most one POST. After an ambiguous transport failure only
// the request's original actor and identity may be used to recover a receipt.
func (s *Session) DownloadBoard(parent context.Context, d Download, verify bool) (Object, error) {
	start := time.Now()
	if s.actor != "web" || s.caller == "" {
		return nil, errOwner
	}
	if err := d.valid(verify); err != nil {
		return nil, err
	}
	wait := waitBudget
	if d.Wait != nil {
		wait = time.Duration(*d.Wait) * time.Second
	}
	budget := waitBudget
	if wait > 0 && wait < budget {
		budget = wait
	}
	ctx, cancel := context.WithDeadline(parent, start.Add(budget))
	defer cancel()
	check := downloadCheck{request: d.Request, serial: d.Serial, caller: s.caller, actor: s.actor}
	reply := Object{"ok": false, "request_id": d.Request, "board_state_after": "unknown", "timed_out": false,
		"unknown": false, "entered": false, "error": "", "flash_target": nil}
	defer func() { reply["elapsed_s"] = math.Round(time.Since(start).Seconds()*1000) / 1000 }()
	expired := func() bool { end, _ := ctx.Deadline(); return ctx.Err() != nil || time.Until(end) <= 0 }
	notSent := func() (Object, error) {
		reply["started"] = false
		reply["timed_out"] = true
		reply["error"] = "Download call timed out before submission"
		return reply, nil
	}
	path, mode := "/api/usb-download-resolve", "usb-only"
	payload := Object{"serial": d.Serial, "request_id": d.Request}
	if verify {
		path, mode = "/api/control-slots", "verify"
		payload = Object{"action": "verify-slot", "scan": d.Scan, "slot": d.Slot, "revision": d.Revision, "request_id": d.Request}
		check.binding = s.server.scans.lookup(scanKey{s.caller, d.Scan, d.Revision}, d.Slot)
		if expired() {
			return notSent()
		}
		if check.binding == nil {
			return nil, errors.New("Use a fresh live scan of a saved board with the same owner credential")
		}
		check.serial = check.binding.serial
	} else {
		reply["serial"] = d.Serial
	}
	hint := fmt.Sprintf("Check get_task(request_id='%s') before any further action. Do not resubmit.", d.Request)
	failure := func(err *Failure, rejected bool) (Object, error) {
		reply["error"] = textOr(err.Detail, "error", err.Message)
		reply["unknown"] = !rejected
		reply["timed_out"] = expired()
		if err.Status != 0 {
			reply["status"] = err.Status
		}
		for _, key := range []string{"code", "reason", "blocking_task_id"} {
			if v := str(err.Detail, key); v != "" {
				reply[key] = v
			}
		}
		if rejected {
			reply["available"] = false
			reply["mode"] = "unavailable"
			reply["started"] = false
		} else {
			reply["hint"] = hint
		}
		return reply, nil
	}
	mismatch := func(msg string) (Object, error) { return failure(&Failure{Message: msg}, false) }
	if expired() {
		return notSent()
	}
	response, status, err := s.command(ctx, path, payload)
	if err != nil {
		if err.Rejected {
			return failure(err, true)
		}
		if expired() {
			if !err.Attempted {
				return notSent()
			}
			return failure(err, false)
		}
		var lookup *Failure
		response, lookup = s.read(ctx, "/api/task", taskQuery("", d.Request, s.actor, d.Serial))
		if lookup != nil {
			reply["lookup_error"] = lookup.Error()
			return failure(err, false)
		}
	} else if verify {
		if status != 200 {
			return mismatch("Unexpected slot verification response")
		}
	} else {
		if response["ok"] != true || response["available"] != true || !optional(response, "serial", d.Serial) {
			return mismatch("Unexpected download response")
		}
		if status == 200 && response["mode"] == "console" && response["serial"] == d.Serial && !has(response, "task") {
			reply["ok"] = true
			reply["available"] = true
			reply["mode"] = "console"
			reply["started"] = false
			reply["board_state_after"] = "unchanged"
			reply["hint"] = "No reset. For an approved download use reboot_to_bootrom with the current connection_id, this serial and a fresh request_id."
			return reply, nil
		}
		if status != 202 || response["mode"] != mode {
			return mismatch("Unexpected download mode")
		}
	}

	var r receipt
	for {
		matched, problem := check.match(response, str(reply, "task_id"))
		if problem != nil {
			return mismatch(problem.Error())
		}
		r = matched
		reply["task_id"] = r.id
		reply["state"] = r.state
		reply["outcome"] = r.outcome
		reply["available"] = true
		reply["started"] = true
		reply["mode"] = mode
		if !r.active() {
			break
		}
		if (has(obj(r.task, "result"), "flash_target") || has(r.task, "flash_targets")) && check.publication(r.task) == nil {
			return mismatch("Inconsistent USB publication")
		}
		if wait == 0 || !waitTick(ctx) {
			reply["timed_out"] = wait != 0
			reply["unknown"] = r.outcome == "unknown"
			reply["hint"] = hint
			return reply, nil
		}
		response, err = s.read(ctx, "/api/task", taskQuery(r.id, "", "", d.Serial))
		if err != nil {
			return failure(err, false)
		}
	}
	data := obj(r.task, "result")
	reply["error"] = textOr(r.task, "error", str(data, "error"))
	reply["download_error"] = str(data, "download_error")
	reply["unknown"] = r.outcome == "unknown"
	for _, key := range []string{"diagnosis", "serial_evidence", "code", "blocking_task_id", "reason"} {
		if !absent(data[key]) {
			reply[key] = data[key]
		}
	}
	if r.outcome == "unknown" {
		reply["hint"] = hint
	}
	if r.state != "completed" || r.outcome == "unknown" {
		return reply, nil
	}
	target := check.publication(r.task)
	if target == nil || r.outcome != "observed" || reply["error"] != "" || reply["download_error"] != "" ||
		data["ok"] == false || !verify && data["action"] != "enter-download" {
		return mismatch(textOr(reply, "error", "Incomplete or inconsistent download evidence"))
	}
	if verify {
		reply["serial"] = check.serial
		reply["verified_by"] = data["verified_by"]
		reply["flash_usb"] = data["flash_usb"]
	} else if failureUSB := s.currentUSB(ctx, target); failureUSB != nil {
		return failure(failureUSB, false)
	}
	if expired() {
		return mismatch("Download call timed out")
	}
	reply["ok"] = true
	reply["entered"] = true
	reply["flash_target"] = target
	reply["board_state_after"] = "usb-download"
	return reply, nil
}
