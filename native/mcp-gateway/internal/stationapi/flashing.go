package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
)

func FlashTool(name string) bool {
	switch name {
	case "list_images", "list_downloaded_images", "download_image", "download_controller_image", "list_controller_image_sources", "import_controller_image", "list_image_workspace", "read_image_workspace_text", "stage_image_workspace_file", "edit_image_workspace", "select_image_partition_table", "prepare_cached_image", "confirm_image_preparation_recovery", "stream_flash", "prepare_stream_flash", "confirm_prepared_stream_flash", "confirm_stream_flash_layout", "confirm_flash_recovery", "read_device_storage", "preview_flash_selection", "confirm_flash_selection", "start_flash", "skip_flash_verification", "preview_flash", "boot_ram", "set_boot_priority", "inspect_flash_disks", "create_flash_artifact", "get_board_stage", "reboot_to_bootrom", "list_flash_targets", "probe_flash_target", "flash_capabilities", "get_flash_events", "list_fastboot_sequences", "save_fastboot_sequence", "delete_fastboot_sequence", "run_fastboot_sequence", "read_board_eeprom", "save_board_eeprom":
		return true
	}
	return false
}

type flashScope struct {
	Attachment
	ID, Generation string
	// Only send the caller's serial constraint. Attachment.Serial may also
	// be learned during preflight solely to look up a cached board lease.
	expectedSerial     string
	removableSupported bool
}

func (v flashScope) fields() Object {
	if v.ID != "" {
		fields := Object{"target_id": v.ID, "target_generation": v.Generation}
		if v.expectedSerial != "" {
			fields["serial"] = v.expectedSerial
		}
		return fields
	}
	if v.Key != "" {
		return Object{"key": v.Key, "serial": v.Serial}
	}
	return Object{}
}

func (s *Session) flashCapabilities(ctx context.Context, v flashScope) (Object, error) {
	status, err := s.Get(ctx, Attachment{}, "/api/flash-capabilities", v.fields())
	if err != nil {
		return nil, err
	}
	if v.expectedSerial != "" && str(status, "board_serial") != v.expectedSerial {
		return nil, failure("usb-target-serial-mismatch", "USB target does not match the selected board serial")
	}
	return status, nil
}

func (s *Session) flashTask(ctx context.Context, v flashScope, id, request string) (Object, error) {
	// A loader handoff may change the live generation. Look up the original
	// task with the same board constraint and check its recorded target.
	query := v.fields()
	delete(query, "target_generation")
	if id != "" {
		query["id"] = id
	} else {
		query["request_id"] = request
	}
	return s.Get(ctx, Attachment{}, "/api/task", query)
}

func (s *Session) flashScope(ctx context.Context, t Object, check, board bool) (flashScope, error) {
	v := flashScope{ID: str(t, "target_id"), Generation: str(t, "target_generation"), expectedSerial: str(t, "serial")}
	if device := str(t, "device"); device != "" {
		if !board || v.ID != "" || v.Generation != "" {
			invalid := failure("invalid-arguments", "Use target.device only for a board selector, or target.target_id and target.target_generation together for USB")
			invalid.Detail["field"] = "target"
			return v, invalid
		}
		a, e := s.Select(ctx, device)
		if e != nil {
			return v, e
		}
		if a.Serial == "" || v.expectedSerial != "" && v.expectedSerial != a.Serial {
			return v, failure("usb-target-serial-mismatch", "USB target does not match the selected board serial")
		}
		v.Attachment = a
		return v, nil
	}
	for _, field := range []string{"target_id", "target_generation"} {
		if !receiptID.MatchString(str(t, field)) {
			invalid := failure("invalid-arguments", "target."+field+" must be the 24-character lowercase hex value from the USB receipt")
			invalid.Detail["field"] = "target." + field
			return v, invalid
		}
	}
	if check && (v.expectedSerial != "" || s.hasCachedLease()) {
		status, e := s.flashCapabilities(ctx, v)
		if e != nil {
			return v, e
		}
		v.Serial = str(status, "board_serial")
		v.removableSupported = status["removable_media_supported"] == true
	}
	return v, nil
}
func (s *Session) usbWrite(v flashScope, args Object) (*Session, func(), error) {
	key := v.ID
	if key == "" {
		key = v.Serial
	}
	release, e := s.server.writes.try(s.operationKey(key))
	if e != nil {
		return nil, nil, e
	}
	w, e := s.authorized(v.Attachment, args, true)
	if e != nil {
		release()
		return nil, nil, e
	}
	return w, release, nil
}

func (s *Session) Flash(ctx context.Context, name string, args Object) (Object, error) {
	started := time.Now()
	switch name {
	case "list_images", "list_downloaded_images", "download_image", "download_controller_image":
		return s.imageTool(ctx, name, args)
	case "confirm_flash_recovery":
		return s.confirmWorker(ctx, args, false)
	case "confirm_image_preparation_recovery":
		return s.confirmWorker(ctx, args, true)
	case "list_controller_image_sources", "import_controller_image", "list_image_workspace", "read_image_workspace_text", "stage_image_workspace_file", "edit_image_workspace", "select_image_partition_table":
		return s.imageWorkspace(ctx, name, args)
	case "prepare_cached_image":
		return s.submitImage(ctx, "image-prepare", str(args, "artifact_id"), str(args, "request_id"), Object{})
	case "get_board_stage", "reboot_to_bootrom":
		return s.bootTool(ctx, name, args)
	case "list_flash_targets":
		return s.Get(ctx, Attachment{}, "/api/flash-discover", nil)
	case "list_fastboot_sequences", "save_fastboot_sequence", "delete_fastboot_sequence":
		return s.sequenceLibrary(ctx, name, args)
	case "save_board_eeprom":
		if s.actor != "web" {
			return nil, errOwner
		}
	}
	if !FlashTool(name) {
		return nil, errors.New("unknown USB action")
	}
	var v flashScope
	var e error
	if name != "get_flash_events" || args["target"] != nil {
		v, e = s.flashScope(ctx, obj(args, "target"), name != "get_flash_events" && name != "flash_capabilities" && name != "skip_flash_verification", name == "flash_capabilities" || name == "get_flash_events" || name == "create_flash_artifact")
		if e != nil {
			return nil, e
		}
	}
	if name == "inspect_flash_disks" && args["removable"] == true || name == "preview_flash" && stationflash.CardMode(str(args, "mode")) {
		if v.expectedSerial == "" || !v.removableSupported {
			return nil, failure("removable-media-unavailable", "Use the verified target.serial and a current loader with removable_media_supported=true")
		}
	}
	if name == "flash_capabilities" {
		return s.flashCapabilities(ctx, v)
	}
	fields := v.fields()
	switch name {
	case "create_flash_artifact":
		maps.Copy(fields, pick(args, "name", "size"))
		if id := str(args, "task_id"); id != "" {
			if !receiptID.MatchString(id) || v.ID == "" {
				return nil, errors.New("Use the original USB target and task_id")
			}
			fields["task_id"] = id
		}
		w, release, err := s.usbWrite(v, args)
		if err != nil {
			return nil, err
		}
		defer release()
		result, err := w.Post(ctx, Attachment{}, "/api/artifact-create", fields)
		if err != nil {
			return nil, err
		}
		result["direct_upload"] = uploadInstructions()
		return result, nil
	case "get_flash_events":
		return s.getFlashEvents(ctx, v, args)
	case "preview_flash_selection", "confirm_flash_selection":
		return s.selectFlash(ctx, v, args, name == "preview_flash_selection")
	case "skip_flash_verification":
		id := str(args, "task_id")
		if args["confirm_skip"] != true || !receiptID.MatchString(id) {
			return nil, errors.New("Explicit confirmation and the original task ID are required to stop readback")
		}
		fields["id"], fields["action"] = id, "skip-verification"
		return s.updateUSB(ctx, v, fields, id, "flash-skip-unconfirmed", func(t Object) bool { return obj(t, "flash")["verify_skip_requested"] == true })
	case "probe_flash_target":
		w, release, e := s.usbWrite(v, args)
		if e != nil {
			return nil, e
		}
		defer release()
		return w.usbPost(ctx, fields)
	}
	id := str(args, "request_id")
	if !requestID.MatchString(id) {
		return nil, errors.New(invalidRequest)
	}
	fields["request_id"] = id
	wait := 0
	operation := "eeprom-read"
	switch name {
	case "stream_flash", "prepare_stream_flash", "confirm_prepared_stream_flash", "confirm_stream_flash_layout":
		operation, e = s.streamFields(ctx, v, args, fields, name)
		if e != nil {
			return nil, e
		}
	case "start_flash":
		operation = "flash"
		if !receiptID.MatchString(str(args, "plan_id")) {
			return nil, errors.New("Choose the original ready flash preview")
		}
		fields["kind"], fields["plan_id"], fields["binding_revision"] = "flash", args["plan_id"], args["binding_revision"]
		for _, k := range []string{"temporary_snapshot", "retain_backup"} {
			if args[k] == true {
				fields[k] = true
			}
		}
	case "preview_flash":
		operation = "flash-preview"
		fields["verify"], fields["target_storage"], fields["selections"] = stationflash.DefaultVerification(str(args, "mode"), "required"), "", []any{}
		maps.Copy(fields, pick(args, "artifact_id", "binding_revision", "mode", "verify", "target_storage", "media_id"))
		if args["selections"] != nil {
			fields["selections"] = args["selections"]
		}
		for _, k := range []string{"firmware_artifact_id", "firmware_table", "loader_source"} {
			if v := str(args, k); v != "" {
				fields[k] = v
			}
		}
		for _, k := range []string{"skip_ec", "reset_after"} {
			if args[k] == true {
				fields[k] = true
			}
		}
		if _, e := stationflash.Intent(fields); e != nil {
			return nil, e
		}
	case "boot_ram":
		operation = "ram-boot"
		fields["kind"], fields["artifact_id"], fields["binding_revision"] = operation, args["artifact_id"], args["binding_revision"]
	case "set_boot_priority":
		operation = "boot-priority"
		if !receiptID.MatchString(str(args, "task_id")) {
			return nil, errors.New("Use the storage inventory task and its exact USB target and generation")
		}
		fields["action"], fields["id"], fields["expected"], fields["value"] = operation, args["task_id"], args["expected"], args["value"]
	case "read_device_storage":
		operation = "nor-workspace"
		fields["kind"], fields["read_system"], fields["binding_revision"], fields["temporary_snapshot"] = "nor-backup", args["read_system"] != false, args["binding_revision"], args["temporary_snapshot"] == true
	case "inspect_flash_disks":
		operation = "storage-inventory"
		fields["kind"], fields["read_system"], fields["inventory_only"] = "nor-backup", true, true
		fields["binding_revision"], fields["include_versions"] = args["binding_revision"], args["include_versions"] == true
		if args["removable"] == true {
			if fields["include_versions"] == true {
				return nil, errors.New("removable media cannot be combined with system version inspection")
			}
			fields["removable"] = true
		}
	case "run_fastboot_sequence":
		operation = "fastboot-sequence"
		fields["action"], fields["id"], fields["revision"] = "sequence-run", args["preset_id"], args["revision"]
		if wait, e = integer(args, "wait_seconds", 0, 0, 60); e != nil {
			return nil, e
		}
	case "read_board_eeprom":
		fields["action"] = operation
	case "save_board_eeprom":
		operation = "eeprom-save"
		fields["action"] = operation
		maps.Copy(fields, pick(args, "read_id", "field", "value"))
	default:
		return nil, errors.New("unknown USB operation")
	}
	w, release, e := s.usbWrite(v, args)
	if e != nil {
		return nil, e
	}
	if name == "save_board_eeprom" {
		w = s
	}
	result, e := w.submitUSB(ctx, v, operation, fields)
	release()
	if e == nil && operation == "boot-priority" {
		result["change"] = obj(obj(result, "task"), "flash")["boot_priority_change"]
	}
	if e != nil || wait == 0 {
		return result, e
	}
	return s.waitSequence(ctx, v, result, wait, started)
}
func (s *Session) usbPost(ctx context.Context, data Object) (Object, error) {
	out, _, f := s.command(ctx, "/api/flash-target", data)
	if f != nil {
		return nil, f
	}
	return out, nil
}
func (s *Session) sequenceLibrary(ctx context.Context, name string, args Object) (Object, error) {
	data := Object{"action": "sequence-list"}
	id, rev := str(args, "preset_id"), str(args, "revision")
	switch name {
	case "save_fastboot_sequence":
		data["action"] = "sequence-save"
		if ex := str(args, "example_id"); ex != "" {
			if id != "" || rev != "" || str(args, "script") != "" || str(args, "name") != "" || args["files"] != nil {
				return nil, errors.New("Copy an example before editing the saved sequence")
			}
			data["example_id"] = ex
			if sn := str(args, "serial"); sn != "" {
				data["serial"] = sn
			}
		} else {
			if (id == "") != (rev == "") {
				return nil, errors.New("Provide both preset_id and revision to update a saved sequence")
			}
			data["name"], data["script"] = str(args, "name"), str(args, "script")
			if id != "" {
				data["id"], data["revision"] = id, rev
			}
			if args["files"] != nil {
				data["files"] = args["files"]
			}
		}
	case "delete_fastboot_sequence":
		data["action"], data["id"], data["revision"] = "sequence-delete", id, rev
	}
	return s.usbPost(ctx, data)
}
func (s *Session) submitUSB(ctx context.Context, scope flashScope, op string, input Object) (Object, error) {
	id := str(input, "request_id")
	matches := func(reply Object) bool {
		r, e := readReceipt(reply, id)
		if e != nil || !receiptID.MatchString(r.id) {
			return false
		}
		f, targets := obj(r.task, "flash"), list(r.task, "flash_targets")
		if op != "flash-preview" && op != "flash" && f["operation"] != op || len(targets) != 1 {
			return false
		}
		target, _ := targets[0].(Object)
		if target["target_id"] != scope.ID || target["generation"] != scope.Generation {
			return false
		}
		switch op {
		case "flash":
			if r.task["kind"] != "flash" || f["plan_id"] != input["plan_id"] || f["binding_revision"] != input["binding_revision"] {
				return false
			}
			plan := obj(f, "plan")
			if stationflash.CardMode(str(plan, "mode")) || plan["media_id"] != nil || plan["media"] != nil || plan["image_type"] == "card" {
				return f["request_serial"] == scope.expectedSerial && f["target_id"] == scope.ID && f["target_generation"] == scope.Generation &&
					stationflash.CardRequestMatches(plan, str(input, "plan_id"), scope.expectedSerial, scope.ID, scope.Generation) &&
					(r.state != "completed" || stationflash.CardCompletionMatches(plan, obj(r.task, "result")))
			}
			return true
		case "storage-inventory":
			return (input["removable"] == true) == (f["removable"] == true) &&
				(input["removable"] != true || r.task["kind"] == "flash" && f["request_serial"] == scope.expectedSerial && f["storage_inventory_only"] == true)
		case "flash-preview":
			if r.task["kind"] != "flash-preview" || f["operation"] != nil && f["operation"] != "" {
				return false
			}
			intent := obj(f, "preview_intent")
			if stationflash.CardMode(str(input, "mode")) || stationflash.CardMode(str(intent, "mode")) {
				return scope.expectedSerial != "" && f["request_serial"] == scope.expectedSerial &&
					intent["mode"] == input["mode"] && intent["artifact_id"] == input["artifact_id"] &&
					intent["target_storage"] == input["target_storage"] && intent["media_id"] == input["media_id"] && stationflash.ValidVerification(str(intent, "verify")) && intent["verify"] == input["verify"]
			}
			return true
		case "stream", "stream-prepare":
			return streamMatches(r.task, op, input)
		case "ram-boot":
			return r.task["kind"] == "ram-boot" && f["artifact_id"] == input["artifact_id"] && f["binding_revision"] == input["binding_revision"]
		case "boot-priority":
			c := obj(f, "boot_priority_change")
			return r.task["kind"] == "flash" && f["native_priority"] == "native-boot-priority-v1" && f["source_inventory_task_id"] == input["id"] && c["request_id"] == id && c["expected"] == input["expected"] && c["value"] == input["value"]
		case "fastboot-sequence":
			return str(input, "revision") != "" && obj(f, "fastboot_sequence")["revision"] == input["revision"]
		case "eeprom-save":
			want, got := str(input, "value"), str(f, "after")
			return f["field"] == input["field"] && f["read_id"] == input["read_id"] && want != "" && (got == want || input["field"] == "mac" && strings.EqualFold(got, want))
		}
		return true
	}
	path := "/api/flash-target"
	if op == "stream" || op == "stream-prepare" {
		path = "/api/flash-stream"
	}
	if op == "flash-preview" {
		path = "/api/flash-plan"
	}
	if op == "boot-priority" {
		path = "/api/flash-selection"
	}
	if input["kind"] != nil {
		path = "/api/task-start"
	}
	response, _, f := s.command(ctx, path, input)
	if f == nil && matches(response) {
		return response, nil
	}
	if f != nil && (f.Rejected || !f.Attempted) {
		return nil, f
	}
	// An accepted command can outlive the HTTP reply. This is the only
	// recovery path and it is read-only, pinned to the same request and USB.
	result, read := s.flashTask(ctx, scope, "", id)
	if read != nil || !matches(result) {
		return nil, fmt.Errorf("USB submission unconfirmed; query the original request_id %s before doing anything else", id)
	}
	return result, nil
}
func (s *Session) getFlashEvents(ctx context.Context, v flashScope, args Object) (Object, error) {
	id := str(args, "task_id")
	if !receiptID.MatchString(id) {
		return nil, errReceipt
	}
	after, e := integer(args, "after", 0, 0, int(^uint(0)>>1))
	if e != nil {
		return nil, e
	}
	wait, e := integer(args, "wait_seconds", 0, 0, 60)
	if e != nil {
		return nil, e
	}
	compact := args["compact"] == true
	size := 100
	if compact {
		size = 20
	}
	limit, e := integer(args, "limit", size, 1, 100)
	if e != nil {
		return nil, e
	}
	until := time.Now().Add(time.Duration(min(wait, 45)) * time.Second)
	q := v.fields()
	q["id"], q["after"] = id, after
	if compact {
		q["include_task"] = 1
	}
	for {
		out, e := s.Get(ctx, Attachment{}, "/api/flash-events", q)
		if e != nil {
			return nil, e
		}
		if compact && !has(out, "task_id") {
			out, e = s.legacyFlashEventStatus(ctx, v, q, out)
			if e != nil {
				return nil, e
			}
		}
		if compact && str(out, "state") == "" {
			return nil, errReceipt
		}
		f := obj(out, "details")
		if script := str(obj(f, "fastboot_sequence"), "script"); script != "" && !has(f, "storage_writes") {
			f["storage_writes"] = stationflash.SequenceStorageWrites(script)
		}
		if compact || has(args, "limit") {
			out, e = flashEventPage(out, id, int64(after), limit, compact)
			if e != nil {
				return nil, e
			}
		}
		if len(list(out, "events")) != 0 || wait == 0 || compact && out["truncated_before"] == true {
			return out, nil
		}
		expired := !time.Now().Before(until)
		task := out
		if !compact && !expired {
			reply, err := s.flashTask(ctx, v, id, "")
			if err != nil {
				return nil, err
			}
			task = obj(reply, "task")
		}
		if expired || !active(task) || !waitTick(ctx) {
			if compact && active(task) {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				out["timed_out"] = true
			}
			return out, nil
		}
	}
}
func (s *Session) waitSequence(ctx context.Context, v flashScope, submitted Object, seconds int, start time.Time) (Object, error) {
	end := start.Add(45 * time.Second)
	until := start.Add(time.Duration(min(seconds, 40)) * time.Second)
	item := obj(submitted, "task")
	id, req := str(item, "id"), str(item, "request_id")
	after := 0
	gap, pending := false, true
	events := map[int]Object{}
	collect := func() error {
		out, e := s.getFlashEvents(ctx, v, Object{"task_id": id, "after": json.Number(strconv.Itoa(after))})
		if e != nil {
			return e
		}
		next, e := integer(out, "next_after", after, after, int(^uint(0)>>1))
		if e != nil {
			return e
		}
		gap = gap || out["truncated_before"] == true
		for _, raw := range list(out, "events") {
			event, _ := raw.(Object)
			if event["event"] != "sequence-step" {
				continue
			}
			if n, e := integer(event, "step", 0, 1, 100); e == nil && n > 0 {
				events[n] = event
			}
		}
		pending = next > after && len(list(out, "events")) > 0
		after = next
		return nil
	}
	for {
		if e := collect(); e != nil {
			return nil, e
		}
		out, e := s.flashTask(ctx, v, id, "")
		if e != nil {
			return nil, e
		}
		r, e := readReceipt(out, req)
		if e != nil || r.id != id {
			return nil, errReceipt
		}
		item = r.task
		if !active(item) || !time.Now().Before(until) || !waitTick(ctx) {
			break
		}
	}
	pending = true
	for i := 0; i < 20 && pending && time.Now().Before(end); i++ {
		if e := collect(); e != nil {
			return nil, e
		}
	}
	f := obj(item, "flash")
	summary := pick(item, "state", "outcome", "error")
	summary["task_id"], summary["ok"], summary["events_truncated"] = id, item["state"] == "completed", gap
	maps.Copy(summary, pick(f, "storage_writes", "serial_evidence", "failure", "write_result", "steps_completed", "last_step", "steps_truncated", "script_truncated"))
	maps.Copy(summary, pick(obj(item, "result"), "flash_target", "steps_completed"))
	if str(summary, "storage_writes") == "" {
		summary["storage_writes"] = "unknown"
		if sc := str(obj(f, "fastboot_sequence"), "script"); sc != "" {
			summary["storage_writes"] = stationflash.SequenceStorageWrites(sc)
		}
	}
	if pending {
		summary["events_pending"] = true
	}
	steps := []Object{}
	var last Object
	for _, n := range slices.Sorted(maps.Keys(events)) {
		last = events[n]
		step := pick(last, "step", "command", "expected", "reply", "error")
		step["operation"], step["state"] = last["step_kind"], last["status"]
		if has(last, "step_elapsed_ms") {
			step["elapsed_ms"] = last["step_elapsed_ms"]
		}
		steps = append(steps, step)
	}
	summary["steps"] = steps
	if active(item) && last["step_kind"] == "wait-usb" && last["status"] == "running" {
		expected := obj(last, "expected")
		summary["waiting"] = Object{"step": last["step"], "stages": expected["stages"], "timeout_s": expected["seconds"], "note": "DeckLab holds the board until USB re-enumeration or timeout. Inspect the serial log or use cancel_task to stop."}
	}
	return summary, nil
}
