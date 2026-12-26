package stationapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"
)

// ErrMCPTaskInput distinguishes an invalid response to an outstanding form
// from a rejected or unconfirmed operation in the collector.
var ErrMCPTaskInput = errors.New("invalid response to the flash selection form")

type mcpSelection struct {
	id, layout, key string
	target          flashScope
}

// A nor-backup request becomes a flash receipt. Only the collector can open
// its selection window. A read, a preview or a progress message alone never
// authorizes a write.
func pendingMCPSelection(task Object) *mcpSelection {
	if task["kind"] != "flash" || task["state"] != "running" || task["cancel_requested"] != false {
		return nil
	}
	id, f := str(task, "id"), obj(task, "flash")
	if !receiptID.MatchString(id) || f["attempt_id"] != id || f["operation"] != "nor-workspace" ||
		f["selection_workspace"] != true || f["dispatch_issued"] != false || f["recovery_required"] != false ||
		f["plan_id"] != "" || f["selection_request"] != nil {
		return nil
	}
	// beginFlashSelection seals the layout and deadline together. A later
	// preview overwrites progress.phase but leaves that window open.
	if revisionValue(f["selection_deadline"]) <= float64(time.Now().UnixMilli())/1000 {
		return nil
	}
	targets := list(task, "flash_targets")
	serial, layout := str(f, "request_serial"), str(f, "selection_layout")
	if serial == "" || !oneBoard(task, serial) || len(targets) != 1 ||
		!revisionHash.MatchString(layout) || obj(f, "inspection")["layout_digest"] != layout ||
		obj(f, "nor_before")["layout_digest"] != layout {
		return nil
	}
	row, _ := targets[0].(Object)
	v := flashScope{ID: str(row, "target_id"), Generation: str(row, "generation"), expectedSerial: serial}
	if !receiptID.MatchString(v.ID) || !receiptID.MatchString(v.Generation) ||
		f["target_id"] != v.ID || f["target_generation"] != v.Generation {
		return nil
	}
	// After a BootROM handoff the original generation stays in flash_targets.
	if has(f, "prepared_target_generation") || f["bootrom_workspace"] == true {
		next := str(f, "prepared_target_generation")
		if !receiptID.MatchString(next) || next == v.Generation ||
			f["bootrom_workspace"] != true || f["prepared_loader_observed"] != true {
			return nil
		}
		v.Generation = next
	}
	// Stable across polls, reconnects and Web restarts. Never bind an old
	// answer to a different target, generation, layout or task.
	sum := sha256.Sum256([]byte(id + v.ID + v.Generation + layout + serial))
	return &mcpSelection{id: id, layout: layout, target: v, key: fmt.Sprintf("selection-%x", sum[:16])}
}

// MCPTaskInput returns the outstanding SEP-2663 inputRequests for a full,
// authorized task receipt. The caller checks support for form elicitation and
// permission to use confirm_flash_selection on this request.
func MCPTaskInput(task Object) Object {
	p := pendingMCPSelection(task)
	if p == nil {
		return nil
	}
	message := fmt.Sprintf("Storage task %s, USB target %s, generation %s, layout_digest %s. "+
		"Use preview_flash_selection for this task first. Check the board, disk, firmware, partitions, verification and reset options. "+
		"Only submit a plan you explicitly authorize to write now. For read-only work, decline or cancel to close the workspace.",
		p.id, p.target.ID, p.target.Generation, p.layout)
	schema := Object{
		"type": "object",
		"properties": Object{
			"plan_id":       Object{"type": "string", "title": "Reviewed plan_id", "minLength": 24, "maxLength": 24},
			"approved":      Object{"type": "boolean", "title": "I authorize the exact writes and resets in this plan"},
			"retain_backup": Object{"type": "boolean", "title": "Keep the NOR backup after writing"},
		},
		"required": []string{"plan_id", "approved"},
	}
	return Object{p.key: Object{"method": "elicitation/create", "params": Object{
		"mode": "form", "message": message, "requestedSchema": schema,
	}}}
}

// UpdateMCPTaskInput processes only a currently outstanding key. On decline
// the caller must request cooperative cancellation and observe its receipt.
func (s *Session) UpdateMCPTaskInput(ctx context.Context, task, responses Object) (cancel bool, err error) {
	p := pendingMCPSelection(task)
	if p == nil || !has(responses, p.key) {
		return false, nil
	}
	response := obj(responses, p.key)
	switch str(response, "action") {
	case "decline", "cancel":
		return true, nil
	case "accept":
	default:
		return false, ErrMCPTaskInput
	}
	content := obj(response, "content")
	plan := str(content, "plan_id")
	approved, ok := content["approved"].(bool)
	retain, valid := content["retain_backup"].(bool)
	if !receiptID.MatchString(plan) || !ok || has(content, "retain_backup") && !valid {
		return false, ErrMCPTaskInput
	}
	if !approved {
		return true, nil
	}
	// Never forward arbitrary form fields, lease proofs or write options.
	// The collector loads the reviewed plan and the original job's proof.
	// selectFlash reconciles a lost response by reading the sealed receipt.
	_, err = s.Flash(ctx, "confirm_flash_selection", Object{
		"target": p.target.fields(), "task_id": p.id, "layout_digest": p.layout,
		"plan_id": plan, "request_id": p.key, "retain_backup": retain,
	})
	return false, err
}
