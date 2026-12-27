package stationflash

import (
	"decklab/mcp-gateway/internal/stationconfig"
	"maps"
	"slices"
	"strings"
	"time"
)

// BindingDigest uses the v1 binding shape, including controller policy and
// executable. It invalidates plans if the local executor or attachment changes.
func BindingDigest(binding Document, argv []string) string {
	b := maps.Clone(binding)
	delete(b, "version")
	b["serial"] = b["board_serial"]
	delete(b, "board_serial")
	b["binding_revision"] = 1
	b["profile_data"], b["profile"] = b["profile"], sub(b, "profile")["id"]
	b["control"] = Document{"provider": "manual", "node": "local", "endpoint": ""}
	b["console"] = Document{"provider": "none", "node": "local", "endpoint": ""}
	b["argv"], b["timeout"], b["allow_agent"] = argv, 3600, false
	return checksum([]byte(stationconfig.CompactASCII(b)))
}

func badPlan(msg string) error { return &Failure{Status: 502, Message: msg} }
func values(m Document, key string) ([]any, error) {
	if m[key] == nil {
		return []any{}, nil
	}
	v, ok := m[key].([]any)
	if !ok {
		return nil, badPlan("invalid flash " + key)
	}
	return v, nil
}

// ExpectedEC ties the executor receipt to the preview. An omitted EC
// must not result in an update, including on the firmware half of a bundle.
func ExpectedEC(plan Document) (string, bool) {
	if plan["ec"] == nil {
		return "", true
	}
	switch sub(plan, "ec")["state"] {
	case "selected":
		return "completed", true
	case "not-applicable":
		return "not-applicable", true
	}
	return "", false
}

// A plan without EC work has no EC receipt. A malformed value (including
// null) cannot stand in for the absence of a receipt.
func ConfirmsEC(plan, result Document) bool {
	expected, ok := ExpectedEC(plan)
	value, present := result["ec_result"]
	return ok && (expected == "" && !present || expected != "" && value == expected)
}

func excludesEC(plan Document) bool {
	if plan["ec"] != nil && sub(plan, "ec")["state"] != "not-applicable" {
		return false
	}
	for _, key := range []string{"writes", "erase_ranges"} {
		ranges, err := values(plan, key)
		if err != nil {
			return false
		}
		for _, raw := range ranges {
			r, ok := raw.(Document)
			if !ok {
				return false
			}
			for _, field := range []string{"storage", "target", "partition", "kind", "component"} {
				if strings.EqualFold(str(r, field), "EC") {
					return false
				}
			}
		}
	}
	return true
}

// Only the executor may choose offsets and image files. Restrict its reply
// to the exact partition set that the caller confirmed, independently of order.
func CheckScope(intent, plan Document) error {
	if plan == nil {
		return badPlan("invalid flash executor plan")
	}
	if CardMode(str(intent, "mode")) || CardMode(str(plan, "mode")) || plan["media"] != nil || plan["image_type"] == "card" || intent["media_id"] != nil {
		return checkCardScope(intent, plan)
	}
	skipEC := intent["skip_ec"] == true
	if v, ok := plan["skip_ec"]; ok && v != skipEC || skipEC && !excludesEC(plan) {
		return badPlan("EC update differs from the requested flash scope")
	}
	writes, err := values(plan, "writes")
	if err != nil {
		return err
	}
	parts := intent["mode"] == "partitions"
	expected := map[[2]string]bool{}
	selections, _ := intent["selections"].([]any)
	if parts {
		if plan["write_layout"] != false {
			return badPlan("partition plan attempted to change disk layout")
		}
		for _, entry := range selections {
			d, _ := entry.(Document)
			expected[[2]string{str(d, "storage"), str(d, "partition")}] = true
		}
	}
	for _, raw := range writes {
		write, ok := raw.(Document)
		if !ok {
			return badPlan("invalid flash write entry")
		}
		if !parts {
			continue
		}
		if write["kind"] == "layout" || write["kind"] == "disk" {
			return badPlan("partition plan attempted to change disk layout")
		}
		if len(selections) > 0 {
			k := [2]string{str(write, "storage"), str(write, "partition")}
			if !expected[k] {
				return badPlan("flash plan differs from selected partition scope")
			}
			delete(expected, k)
		}
	}
	if len(expected) > 0 {
		return badPlan("flash plan differs from selected partition scope")
	}
	return nil
}

// A legacy executor may omit target fields. Never present the collector's
// binding over a conflicting board or attachment in either write plan.
func matchesTarget(binding, plan Document) bool {
	for _, key := range []string{"board_serial", "target_id", "target_generation"} {
		if value, present := plan[key]; present && value != str(binding, key) {
			return false
		}
	}
	return true
}

// PlanRecord is stored privately. Only Preview receives a filtered copy.
// The registry inserts the record and completes its preview task atomically.
func PlanRecord(actor string, binding Document, digest string, intent, result Document, selection any) (Document, error) {
	p := sub(result, "plan")
	if err := CheckScope(intent, p); err != nil {
		return nil, err
	}
	if !matchesTarget(binding, p) {
		return nil, badPlan("flash preview target changed")
	}
	if p["image_type"] == "bundle" {
		steps, _ := p["steps"].([]any)
		if len(steps) != 2 {
			return nil, badPlan("invalid flash bundle")
		}
		for _, entry := range steps {
			step, _ := entry.(Document)
			component := sub(sub(step, "result"), "plan")
			if component == nil || !matchesTarget(binding, component) {
				return nil, badPlan("flash bundle target changed")
			}
		}
	}
	if CardMode(str(intent, "mode")) && (!CardBinding(binding, p) || selection != nil || result["execution_profile"] != nil || result["execution_device"] != nil || result["requires_prepare"] != false || result["inspection"] != nil) {
		return nil, badPlan("card preview board or loader changed")
	}
	prepare, ok := result["requires_prepare"].(bool)
	if _, supplied := result["requires_prepare"]; supplied && !ok {
		return nil, badPlan("invalid flash preparation requirement")
	}
	candidates, e := values(result, "payload_candidates")
	if e != nil {
		return nil, e
	}
	metadata, e := values(result, "payload_metadata")
	if e != nil {
		return nil, e
	}
	pending := result["pending_checks"]
	if pending == nil {
		pending = p["pending_checks"]
	}
	if pending == nil {
		pending = []any{}
	}
	public := make([]any, 0, len(candidates))
	for _, value := range candidates {
		c, ok := value.(Document)
		if !ok {
			return nil, badPlan("invalid flash payload candidate")
		}
		name, storage, part := str(c, "name"), str(c, "storage"), str(c, "partition")
		if name == "" {
			name = option(sub(p, "artifact"), "name", str(intent, "artifact_id"))
			if storage != "" && part != "" {
				name = storage + "/" + part
			}
		}
		size := c["size"]
		if size == nil {
			size = 0
		}
		public = append(public, Document{"artifact_id": intent["artifact_id"], "name": name, "size": size, "sha256": str(c, "sha256"), "storage": storage, "partition": part})
	}
	sources := []string{}
	switch x := result["source_workspaces"].(type) {
	case []string:
		sources = append(sources, x...)
	case []any:
		for _, v := range x {
			if p, ok := v.(string); ok {
				sources = append(sources, p)
			} else {
				return nil, badPlan("invalid source workspace")
			}
		}
	case nil:
	default:
		return nil, badPlan("invalid source workspace")
	}
	slices.Sort(sources)
	return Document{"actor": actor, "serial": binding["board_serial"], "target_id": binding["target_id"], "target_generation": binding["target_generation"],
		"binding_revision": 1, "binding_digest": digest, "intent": intent, "executor_plan": p, "requires_prepare": prepare,
		"executor_candidates": candidates, "execution_profile": result["execution_profile"], "execution_device": result["execution_device"],
		"source_workspaces": slices.Compact(sources), "inspection": result["inspection"], "payload_metadata": metadata, "pending_checks": pending,
		"payload_candidates": public, "created": float64(time.Now().UnixMicro()) / 1e6, "selection_task_id": selection, "workspace": result["workspace"]}, nil
}
func SnapshotInspection(record Document) Document {
	plan, inspection := sub(record, "executor_plan"), sub(record, "inspection")
	if plan["image_type"] == "bundle" {
		steps, _ := plan["steps"].([]any)
		inspection = nil
		for _, entry := range steps {
			step, _ := entry.(Document)
			if step["label"] == "Firmware" {
				inspection = sub(sub(step, "result"), "inspection")
				break
			}
		}
	}
	ss, _ := inspection["storages"].([]any)
	if len(ss) != 1 {
		return nil
	}
	first, _ := ss[0].(Document)
	if !empty(first["physical_device"]) || first["capacity_source"] != "spacemit-ram-v1" || first["verify"] != true {
		return nil
	}
	return inspection
}

const retainedNORWarning = "本次只更新系统盘，保留板上已有的 NOR 固件。固件与新系统不匹配可能导致无法启动。请核对板型和固件版本，如需更新请加入配套固件并重新预览。"

// A combined archive can intentionally select only the OS. Describe the
// reviewed writes, not an inferred distro, archive name or boot outcome.
func systemOnlyPlan(plan Document) bool {
	system := false
	for _, key := range []string{"writes", "erase_ranges"} {
		entries, _ := plan[key].([]any)
		for _, entry := range entries {
			d, _ := entry.(Document)
			storage, target := strings.ToLower(str(d, "storage")), strings.ToLower(str(d, "target"))
			if d["component"] == "Firmware" || storage == "nor" || storage == "mtd" || target == "mtd" || target == "nor" {
				return false
			}
			if key == "writes" && (d["component"] == "OS" || target == "gpt" || diskName.MatchString(storage) || storage == "active" && diskName.MatchString(str(plan, "physical_storage"))) {
				system = true
			}
		}
	}
	return system
}

func Preview(record Document, id, digest string) Document {
	out := Public(sub(record, "executor_plan")).(Document)
	delete(out, "storage_selection")
	if selected := sub(record, "storage_selection"); selected != nil {
		out["storage_selection"] = Public(selected)
	}
	in := sub(record, "intent")
	for _, k := range []string{"artifact_id", "media_id", "skip_ec", "firmware_table", "firmware_artifact_id", "loader_source"} {
		if v, ok := in[k]; ok {
			out[k] = v
		}
	}
	if str(record, "workspace") != "" && out["ready"] == true && SnapshotInspection(record) != nil {
		out["can_backup_nor"] = true
	}
	if _, present := out["storage_layouts"]; !present {
		layouts, _ := values(sub(record, "inspection"), "storages")
		out["storage_layouts"] = Public(layouts)
	}
	out["id"], out["plan_id"], out["digest"] = id, id, digest
	if serial := str(record, "serial"); serial != "" {
		out["board_serial"] = serial
	}
	for _, k := range []string{"target_id", "target_generation", "binding_revision", "requires_prepare", "pending_checks", "payload_metadata"} {
		out[k] = Public(record[k])
	}
	if in["mode"] == "full" && systemOnlyPlan(out) {
		warnings, _ := out["warnings"].([]any)
		out["warnings"] = append(warnings, retainedNORWarning)
	}
	out["reset_after"] = in["reset_after"] == true
	return out
}
