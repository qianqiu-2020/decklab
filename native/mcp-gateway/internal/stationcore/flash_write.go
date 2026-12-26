//go:build decklab_registry_slice

package stationcore

import (
	"context"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

type flashPart struct {
	label   string
	request object
}

// Keep the two original acknowledgements when an OS write fails after the
// firmware was already written. Never copy arbitrary executor output.
func componentReceipt(result object) object {
	out := object{"write_result": "unknown", "verify_result": "unknown"}
	for _, k := range []string{"write_result", "verify_result", "boot_result"} {
		switch v := text(result, k); v {
		case "completed", "not-started", "partial", "unknown-or-partial", "partial-or-unknown", "failed", "verified", "skipped", "not-requested", "unsupported", "not-supported", "unavailable", "not-completed", "observed", "reset-command-acknowledged":
			out[k] = v
		}
	}
	return out
}

// Build every component before reserving the one dispatch. The operator's
// plan ID selects the stored document and may not override any of its fields.
func (w *writeAttempt) components(ctx context.Context, s *Station) ([]flashPart, error) {
	r := w.recorded
	p, in := child(r, "executor_plan"), child(r, "intent")
	if e := stationflash.CheckScope(in, p); e != nil {
		return nil, e
	}
	reset := in["reset_after"] == true
	config := w.tuning(s)
	var out []flashPart
	add := func(label string, component object, last bool) error {
		plan, dir := child(component, "plan"), text(component, "workspace")
		if label == "" {
			plan = p
		} else if err := stationflash.CheckScope(in, plan); err != nil {
			// A bundle's aggregate list does not contain the component
			// execution instructions. Recheck both before issuing either.
			return err
		}
		if _, ok := stationflash.ExpectedEC(plan); !ok {
			return problem(409, "EC selection has not been confirmed")
		}
		writes, _ := plan["writes"].([]any)
		if len(writes) == 0 || plan["ready"] == false || !stationflash.OwnedWorkspace(s.flashRoot(), dir) {
			return problem(409, "flash plan is not ready to write")
		}
		req := w.binding()
		if config != nil {
			req["tuning"] = config["tuning"]
		}
		if profile := child(component, "execution_profile"); profile != nil {
			if e := stationflash.CheckExecutionProfile(ctx, s.flashRoot(), dir, w.profile, profile, nil); e != nil {
				return e
			}
			req["profile"] = profile
		}
		req["task_id"], req["attempt_id"], req["workspace"], req["plan"] = w.q.TaskID, w.q.TaskID, dir, plan
		if stationflash.CardMode(text(in, "mode")) {
			if !stationflash.CardBinding(req, plan) || label != "" || reset || dir != s.imageDir(text(child(plan, "artifact"), "sha256")) {
				return problem(409, "制卡计划与当前设备或镜像不一致。")
			}
			delete(req, "plan")
			delete(req, "tuning")
			req["card_plan"], req["artifact"] = plan, plan["artifact"]
			for _, key := range []string{"mode", "target_storage", "media_id", "verify"} {
				req[key] = in[key]
			}
		}
		if last && reset {
			req["reset_after"] = true
		}
		out = append(out, flashPart{label, req})
		return nil
	}
	if p["image_type"] != "bundle" {
		if e := add("", r, true); e != nil {
			return nil, e
		}
	} else {
		steps, _ := p["steps"].([]any)
		if len(steps) != 2 {
			return nil, problem(409, "invalid combined flash plan")
		}
		for i, label := range []string{"Firmware", "OS"} {
			step, _ := steps[i].(object)
			if step["label"] != label {
				return nil, problem(409, "invalid combined flash plan")
			}
			if e := add(label, child(step, "result"), i == 1); e != nil {
				return nil, e
			}
		}
	}
	return out, nil
}
func (w *writeAttempt) claim(j *job, in object) error {
	for _, id := range stationflash.SourceIDs(in) {
		if e := w.check(j); e != nil {
			return e
		}
		row, e := j.s.artifacts.Claim(j.ctx, id, w.owner(), w.q.TaskID)
		if e != nil {
			return e
		}
		w.claimed = append(w.claimed, id)
		if row.Size <= 0 || row.Direction != "upload" || !stationtask.ValidDigest(row.SHA256) {
			return problem(409, "image seal changed")
		}
	}
	return nil
}
func (w *writeAttempt) perform(j *job) (object, error) {
	intent, e := stationflash.Intent(child(w.recorded, "intent"))
	if e != nil {
		return nil, e
	}
	if e = w.claim(j, intent); e != nil {
		return nil, e
	}
	return w.write(j, nil)
}

func (w *writeAttempt) write(j *job, baseline object) (object, error) {
	if e := w.check(j); e != nil {
		return nil, e
	}
	record := w.recorded
	parts, e := w.components(j.ctx, j.s)
	if e != nil {
		return nil, e
	}
	original := w.profile
	w.profile = child(parts[0].request, "profile")
	defer func() { w.profile = original }()
	inspection := stationflash.SnapshotInspection(record)
	partial := child(record, "intent")["mode"] == "partitions"
	if baseline == nil && inspection != nil && (partial || j.r.data["retain_backup"] == true) {
		baseline, e = w.backupBefore(j, inspection, nil)
		if e != nil {
			return nil, e
		}
	}
	if baseline != nil && partial {
		parts[0].request["nor_baseline"] = baseline
	}
	details := object{"write_inspection": stationflash.Public(record["inspection"]), "payload_candidates": stationflash.Public(record["payload_candidates"]), "can_skip_verification": !stationflash.CardMode(text(child(record, "intent"), "mode")) && w.profile["ram_loader_protocol"] != stationflash.K1NOR}
	if family, replaced := stationflash.WrittenSystem(record); replaced {
		// If a write is interrupted, the next login must not use the previous
		// OS. Non-issued attempts are excluded by lookupLatestFlashOS.
		details["system_os"] = ""
		w.systemOS = family
		w.systemWritten = true
	}
	if e = w.details(j, details); e != nil {
		return nil, e
	}
	if e = w.event(j, "")(object{"event": "phase", "phase": "checking-image"}); e != nil {
		return nil, e
	}
	if e = w.issue(j); e != nil {
		return nil, e
	}
	result, e := w.call(j, parts[0].request, parts[0].label)
	if len(parts) == 2 {
		receipts := object{"nor": componentReceipt(result)}
		w.componentResults = receipts
		if e != nil {
			receipts["system"] = object{"write_result": "not-started"}
		}
		// Save the first result before the second write. An interruption
		// between the writes must not certify an unobserved system result.
		saveErr := w.details(j, object{"component_results": receipts})
		if e == nil {
			var osResult object
			e = saveErr
			if e == nil {
				e = w.check(j)
			}
			if e == nil {
				osResult, e = w.call(j, parts[1].request, parts[1].label)
				receipts["system"] = componentReceipt(osResult)
			} else {
				receipts["system"] = object{"write_result": "not-started"}
			}
			result = stationflash.CombinedResult(result, osResult, e != nil)
		}
	}
	if raw := child(result, "nor_after"); raw != nil && confirmedCleanup(e) && !j.s.registry.Lost() {
		// Use the actual firmware request. The bundle's public write list
		// relabels NOR storage and also contains unrelated system writes.
		backup, saveErr := w.publishNOR(j, "after", raw, inspection, child(parts[0].request, "plan"))
		if saveErr != nil {
			if err := w.details(j, object{"nor_after_unavailable": true}); err != nil && e == nil {
				e = err
			}
			if e == nil {
				e = saveErr
			}
		} else if err := w.details(j, object{"nor_after": backup}); e == nil {
			e = err
		}
	}
	return result, e
}
