//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

func usbNumber(m object, k string) int {
	switch n := m[k].(type) {
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		v, e := strconv.Atoi(n.String())
		if e == nil {
			return v
		}
	}
	return -1
}
func changedUSBInstance(before, after object) bool {
	a, b := text(before, "usb_instance"), text(after, "usb_instance")
	return a != "" && b != "" && a != b
}

func selectorView(device object) object {
	d := object{}
	for _, k := range []string{"vendor_id", "product_id", "usb_address", "port_path"} {
		if v, yes := device[k]; yes {
			d[k] = v
		}
	}
	return d
}

var embeddedPath = regexp.MustCompile(`(?:[A-Za-z]:\\|(?:^|\s)/)[^ ]+`)

func visibleSequence(s string) string {
	if !stationflash.SafeText(s) {
		return ""
	}
	return clipped(embeddedPath.ReplaceAllString(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s), " [路径已隐藏]"), 512)
}
func sequenceStep(data object, offset, count int) (object, error) {
	bad := problem(502, "Fastboot 执行器返回了无效的步骤记录")
	number, kind, state := usbNumber(data, "step"), text(data, "operation"), text(data, "state")
	if number < 1 || number > count || !slices.Contains([]string{"running", "completed", "failed"}, state) {
		return nil, bad
	}
	doc := object{"event": "sequence-step", "step": number + offset, "step_kind": kind, "status": state}
	switch kind {
	case "command":
		if cmd := text(data, "command"); len(cmd) > 0 && len(cmd) <= 256 && stationflash.SafeText(cmd) && strings.IndexFunc(cmd, func(r rune) bool { return r < 32 || r > 126 }) < 0 {
			doc["command"] = cmd
		}
	case "download":
		file := child(data, "artifact")
		if n := usbNumber(file, "size"); n > 0 && n <= 1<<30 && stationtask.ValidDigest(text(file, "sha256")) {
			doc["artifact"] = object{"size": n, "name": visibleSequence(text(file, "name")), "sha256": file["sha256"]}
		}
	default:
		return nil, bad
	}
	for _, k := range []string{"selector", "observed_selector"} {
		if value := data[k]; value != nil {
			if _, e := stationtask.ObserveUSB(object{"device": value}); e != nil {
				return nil, bad
			}
			doc[k] = selectorView(child(data, k))
		}
	}
	for _, k := range []string{"reply", "error"} {
		if v := visibleSequence(text(data, k)); v != "" {
			doc[k] = v
		}
	}
	if n := usbNumber(data, "elapsed_ms"); n >= 0 && n <= 1800000 {
		doc["step_elapsed_ms"] = n
	}
	return doc, nil
}
func (run *sequenceRun) event(j *job, d object) error {
	q := run.q
	q.Action = "sequence-event"
	raw, e := flashDocument(d, 8192)
	if e != nil {
		return e
	}
	q.Document = raw
	_, e = j.s.registry.Probe(context.WithoutCancel(j.ctx), q)
	return e
}

type usbKey struct{ id, gen string }

func (run *sequenceRun) segments(j *job) error {
	doc, e := usbDoc(run.row)
	if e != nil {
		return e
	}
	current := child(doc, "device")
	for start := 0; start < len(run.steps); {
		end := start
		var part []object
		for ; end < len(run.steps) && run.steps[end].Wait == nil; end++ {
			step := run.steps[end]
			if step.File != "" {
				part = append(part, object{"download": run.files[step.File]})
			} else {
				part = append(part, object{"command": step.Command})
			}
		}
		seen := map[usbKey]bool{}
		if end < len(run.steps) {
			rows, e := j.s.scanFlash(j.ctx, true)
			if e != nil {
				return e
			}
			for _, row := range rows {
				if row.Present {
					seen[usbKey{row.ID, row.Generation}] = true
				}
			}
		}
		if len(part) > 0 {
			payload := object{"version": 1, "steps": part, "device": current}
			result, e := j.flashCall("fastboot-sequence", payload, 30*time.Minute, j.flashCheck, func(d object) error {
				if d["event"] == "sequence-step" {
					value, e := sequenceStep(child(d, "result"), start, len(part))
					if e != nil {
						return e
					}
					for _, key := range []string{"operation", "invocation", "received_ms", "elapsed_ms", "phase"} {
						if d[key] != nil {
							value[key] = d[key]
						}
					}
					return run.event(j, value)
				}
				return run.event(j, stationflash.Public(d).(object))
			})
			if e != nil {
				return e
			}
			if usbNumber(result, "steps_completed") != len(part) {
				return problem(502, "刷机执行器未确认全部 Fastboot 步骤")
			}
		}
		if end == len(run.steps) {
			break
		}
		expected := run.steps[end].Wait
		receipt := object{"event": "sequence-step", "step": end + 1, "step_kind": "wait-usb", "selector": selectorView(current), "expected": expected, "status": "running"}
		if e = run.event(j, receipt); e != nil {
			return e
		}
		at := time.Now()
		next, stage, e := run.wait(j, current, seen, expected, at.Add(time.Duration(expected.Seconds)*time.Second))
		receipt["step_elapsed_ms"] = time.Since(at).Milliseconds()
		if next != nil {
			receipt["observed_stage"], receipt["observed_selector"] = stage, selectorView(next)
			path := strings.Split(stationflash.PhysicalPort(next), "-")
			if len(path) > 1 {
				receipt["usb_path"] = path[0] + "-" + strings.Join(path[1:], ".")
			}
		}
		if e != nil {
			receipt["status"], receipt["error"] = "failed", visibleSequence(flashFailure(e))
			if err := run.event(j, receipt); err != nil && !j.s.registry.Lost() && confirmedCleanup(e) {
				return err
			}
			return e
		}
		receipt["status"] = "completed"
		if e = run.event(j, receipt); e != nil {
			return e
		}
		current = next
		start = end + 1
	}
	return nil
}

func bootStage(m object) string {
	id := child(m, "identity")
	if m["mode"] == "bootrom" || text(id, "version-brom") != "" {
		return "bootrom"
	}
	if v := text(id, "version-bootloader"); strings.HasPrefix(v, "U-Boot ") {
		if !strings.Contains(v, "SPL") && (stationtask.SequenceSerial(text(id, "serialno")) != "" || stationtask.SequenceSerial(text(id, "eeprom-serial")) != "") {
			return "uboot"
		}
		return "spl"
	}
	if text(id, "version-IC") != "" {
		return "spl"
	}
	return "unknown"
}

func (run *sequenceRun) wait(j *job, prior object, seen map[usbKey]bool, expect *stationflash.Wait, deadline time.Time) (object, string, error) {
	type match struct {
		row    flashRow
		device object
		stage  string
		facts  probeFacts
	}
	var last object
	var reason error = problem(409, "no matching USB re-enumeration for the selected board")
	for {
		if e := j.flashCheck(); e != nil {
			return nil, "", e
		}
		list, e := j.s.scanFlash(j.ctx, true)
		if e != nil {
			return nil, "", e
		}
		var found *match
		for _, r := range list {
			key := usbKey{r.ID, r.Generation}
			if !r.Present || seen[key] {
				continue
			}
			doc, e := usbDoc(r)
			if e != nil {
				return nil, "", e
			}
			device := child(doc, "device")
			if device["vendor_id"] != prior["vendor_id"] || usbNumber(device, "product_id") != expect.ProductID {
				continue
			}
			seen[key] = true
			same := stationflash.PhysicalPort(device) == stationflash.PhysicalPort(prior)
			// A host can reuse a USB address before the next scan. Only a
			// pair of distinct attachment IDs can prove this case.
			if same && device["usb_address"] == prior["usb_address"] && !changedUSBInstance(prior, device) {
				continue
			}
			descriptor := stationtask.SequenceSerial(text(device, "usb_serial"))
			sn := run.q.Serial
			if !same && (sn == "" || descriptor != "" && !strings.EqualFold(sn, descriptor)) {
				reason = problem(409, "USB re-enumeration reports another board serial")
				continue
			}
			want := probeExpectation{unbound: true}
			if !same {
				want = probeExpectation{board: sn, descriptor: descriptor}
			}
			facts, e := j.s.inspectUSB(j.ctx, r, want)
			if e != nil {
				var missing unverified
				if !confirmedCleanup(e) || j.s.registry.Lost() || errors.Is(e, context.Canceled) {
					return nil, "", e
				}
				if same {
					if !errors.As(e, &missing) {
						return nil, "", e
					}
					delete(seen, key)
				}
				reason = e
				continue
			}
			if sn != "" {
				id := child(facts.doc, "identity")
				for _, k := range []string{"serialno", "eeprom-serial"} {
					if v := stationtask.SequenceSerial(text(id, k)); v != "" && v != sn {
						return nil, "", problem(409, "USB re-enumeration reported another board serial")
					}
				}
			}
			stage := bootStage(facts.doc)
			if stage == "unknown" {
				last = device
				delete(seen, key)
				reason = problem(409, "USB re-enumeration did not report its boot stage before the timeout")
				continue
			}
			if found != nil {
				return nil, "", problem(409, "multiple USB re-enumerations match the selected board")
			}
			found = &match{r, device, stage, facts}
		}
		if found != nil {
			if !slices.Contains(expect.Stages, found.stage) {
				return found.device, found.stage, problem(409, fmt.Sprintf("USB re-enumerated in the %s stage, not %s", found.stage, strings.Join(expect.Stages, "/")))
			}
			if e = j.flashCheck(); e != nil {
				return nil, "", e
			}
			q := run.q
			q.Action, q.NextTarget, q.NextGen = "sequence-retarget", found.row.ID, found.row.Generation
			if q.Document, e = found.facts.encode(); e != nil {
				return nil, "", e
			}
			if _, e = j.s.registry.Probe(j.ctx, q); e != nil {
				return nil, "", e
			}
			return maps.Clone(found.device), found.stage, nil
		}
		if !time.Now().Before(deadline) {
			return last, "unknown", reason
		}
		if e = waitUSB(j.ctx); e != nil {
			return nil, "", e
		}
	}
}
