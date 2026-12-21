//go:build decklab_registry_slice

package stationagent

// This intentionally smaller surface is for the case editor in a browser.
// The station API still validates every request. No arbitrary board selector,
// runner arguments, login settings, flash, deletion or self-review.
const caseGuidance = `You help the user author and test cases on the selected board. Use one tool at a time. Work locally first. Explain target, channel, operations and expected evidence. Never execute a case, publish, or request review unless requested by the user. The browser asks the user to inspect each write. Do not put secrets in messages, scripts or definitions. Never report a save, test, publication or review without the corresponding receipt. Never repeat uncertain writes. Keep original IDs. Use script target board for the board shell, pc for host case-cli. Read the guide before writing scripts for publication. Do not repeat, guess or invent reviewer identities or projects. Do not quote scripts, secrets or raw tool data in reasons or in the answer. Read get_task for the outcome of a run. A queued task is not a pass. TitanX supports script OR ai_visual per definition. For a mixed case keep the ordered composition local, and if asked to publish, present its parts individually. A definition, script validation and an accepted review are distinct. Do not claim a pending review is approved. After a script submission verify by the original request_id, case_code and verify_id. Only a passed, merged submission with script_sync=ready has reached the runnable script library. Never resubmit because indexing is pending.`

func caseCatalog() []Object {
	var out []Object
	text := func(max int) Object { return Object{"type": "string", "minLength": 1, "maxLength": max} }
	n := func(min, max int) Object { return Object{"type": "integer", "minimum": min, "maximum": max} }
	choice := func(values ...string) Object { return Object{"enum": values} }
	array := func(item Object, min, max int) Object {
		return Object{"type": "array", "minItems": min, "maxItems": max, "items": item}
	}
	record := func(fields Object, required ...string) Object {
		m := Object{"type": "object", "properties": fields, "additionalProperties": false}
		if len(required) > 0 {
			m["required"] = required
		}
		return m
	}
	tool := func(name, description string, fields Object, required ...string) {
		fields["reason"] = text(200)
		out = append(out, Object{"name": name, "description": description, "parameters": record(fields, required...)})
	}
	pairs := array(record(Object{"command": text(2000), "expected": text(2000)}, "command", "expected"), 1, 16)
	rev := n(1, 2147483647)
	ref := record(Object{
		"kind":    choice("pc", "shell", "visual", "mixed", "check"),
		"case_id": text(120), "case_revision": rev, "catalogue_revision": text(64), "stage": choice("desktop", "login-desktop"),
		"channels": array(choice("adb", "serial", "ssh"), 1, 3), "systems": array(text(64), 1, 12), "retries": n(0, 3), "wait_seconds": n(0, 600),
	}, "kind")
	tool("list_local_test_cases", "Read local IDs, execution targets and pinned revisions. No command bodies.", Object{})
	tool("list_visual_cases", "Read graphical case IDs and catalogue revision. Use a local desktop case for visual checks.", Object{})
	tool("save_local_test_case", "Save a board Shell script or a restricted PC script (# @case.target pc, case-cli exec --channel uart|adb|ssh -- 'command') with required timeout (1 to 180 seconds). To publish, use #!/bin/sh as the first line, LF and emit ##CASE_RESULT## as specified in the guide. For mixed, only provide name, target and ordered steps referencing saved scripts and local AI desktop cases. No inline code in steps. Editing needs case_id and revision.", Object{
		"name": text(80), "target": choice("board", "pc", "mixed"), "case_id": text(120), "revision": rev,
		"script": text(8192), "timeout": n(1, 180), "prerequisite": text(500), "step_pairs": pairs, "steps": array(ref, 2, 32),
	}, "name", "target")
	tool("save_visual_case", "Save a local AI desktop definition. Prefer observe for checking the result of a shell action. Editing requires case_id and version. List visual cases again after a change.", Object{
		"title": text(120), "steps": text(2000), "assertion": text(2000), "desktop": choice("observe", "interact"), "case_id": text(120), "version": rev,
	}, "title", "steps", "assertion", "desktop")
	tool("run_test_plan", "First preview a local plan. For shell, pc or mixed provide case_id and case_revision. For visual use case_id, stage=desktop and catalogue_revision. Start with action=start and the returned review only. Wait for confirmation, then read get_task.", Object{
		"action": choice("preview", "start"), "plan": record(Object{"name": text(80), "steps": array(ref, 1, 32)}, "name", "steps"), "review": text(256),
	}, "action")
	tool("get_task", "Read the original case plan by task_id OR its request_id on this board. Wait briefly. Never restart to check progress.", Object{"task_id": text(24), "request_id": text(32)})
	tool("get_team_test_case_authoring", "Read TitanX options, case by case_code, guide, selected personal device, original receipt by request_id or verification by original request_id, case_code and verify_id. Check status, merge_status and script_sync separately.", Object{"view": choice("options", "case", "guide", "devices", "receipt", "verification"), "request_id": text(32), "case_code": text(100), "verify_id": text(36)}, "view")
	tool("create_team_test_case", "Propose one TitanX definition for confirmation. Use options for labels and explicit project codes. Describe steps and expectations. Submit scripts separately. No automatic review.", Object{
		"code_prefix": text(95), "name": text(200), "level": text(100), "domain": text(100), "module": text(100), "submodule": text(100),
		"case_type": text(100), "priority": text(100), "prerequisite": text(500), "steps": pairs, "projects": array(text(32), 1, 16), "execution_mode": choice("script", "ai_visual"),
	}, "code_prefix", "name", "execution_mode", "level", "domain", "module", "submodule", "steps", "projects")
	tool("submit_team_test_case_script", "Propose the exact saved script by local case_id and revision. Use the guide commit and selected personal device_code. This starts TitanX verification on this board.", Object{
		"case_code": text(100), "case_id": text(120), "revision": rev, "guide_commit": text(64), "device_code": text(200),
	}, "case_code", "case_id", "revision", "guide_commit", "device_code")
	tool("submit_team_test_case_review", "Propose review of the requested TitanX definition using the latest revision and reviewers expressly chosen by the user.", Object{
		"case_code": text(100), "revision": text(64), "review_name": text(200), "reviewers": array(text(120), 1, 20), "remark": text(500),
	}, "case_code", "revision", "review_name", "reviewers")
	return out
}
