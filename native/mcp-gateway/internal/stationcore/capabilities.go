//go:build decklab_registry_slice

package stationcore

import (
	"slices"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationdesktop"
)

func hardwareAdapter(platform string) string {
	if platform == "windows" {
		return "windows-job-object"
	}
	return platform + "-process-group"
}

type stationComponents struct {
	adb, desktop, flash, rescue bool
}

// Discovery describes the protocol. Drivers and permissions are checked by
// the per-target endpoints, without opening a device during discovery.
func (s *Station) executionContract(platform string) object {
	var c stationComponents
	if !s.config.simulated {
		c = stationComponents{adb: true, desktop: true, flash: true, rescue: platform == "linux" || platform == "darwin"}
		if platform == "darwin" {
			c.adb = stationadb.Bundled(s.config.BundleRoot)
			c.desktop = stationdesktop.MacExecutable(s.config.BundleRoot) != ""
			c.flash = s.config.Flash != nil
		}
	}
	return s.describeExecution(platform, c)
}

func (s *Station) describeExecution(platform string, c stationComponents) object {
	demo := s.config.simulated
	flashing := c.flash
	features := object{
		"serial": true, "ssh": true, "sse_offsets": true, "shared_terminal": true,
		"bounded_terminal_output": true, "bounded_terminal_wait": true,
		"boot_archives": true, "boot_compare": true, "terminal_stream": true,
		"custom_probe_commands": !demo, "unidentified_terminal_access": true,
		"operation_status": !demo, "operation_cancel": true, "durable_tasks": true,
		"adb": c.adb, "desktop": c.desktop, "flashing": flashing, "nor_workspace": flashing,
		"usb_only_download": !demo && s.config.Flash != nil, "usb_topology": !demo,
		"image_catalog": !demo, "managed_artifacts": true, "durable_controller_image_import": !demo,
		"controller_archive_import_mode": !demo, "durable_controller_image_download": !demo, "image_workspace_edit_lookup": !demo,
	}
	if c.rescue {
		features["serial_reconnect_task"] = true
	}
	channels := []string{"serial", "adb", "ssh"}
	if !c.adb {
		channels = []string{"serial", "ssh"}
	}
	doc := object{
		"api_version": 1, "version": s.config.Version,
		"contract": object{
			"name": "decklab-execution", "revision": 1,
			"compatibility": object{"unknown_response_fields": "ignore", "missing_capabilities": "unsupported", "unknown_outcomes": "unknown", "breaking_changes": "api-version"},
		},
		"scope": object{
			"discovery": "protocol", "authorization": "not-a-grant", "availability": "per-target",
			"execution": "single-collector", "execution_location": "collector-host",
			"hardware_location":        "configured-local-or-remote-endpoints",
			"cross_platform_exclusive": false, "remote_executor_nodes": false, "fleet_scheduling": false, "high_availability": false,
		},
		"features": features, "tasks": taskContract(demo, c), "execution_lease": leaseContract(channels),
		"authorization": object{
			"grants": []string{"all", "device", "connection"},
			"revocation": object{
				"endpoint": "/api/agent-revoke", "durable": true, "generation_field": "revocation_generation",
				"confirmation_field": "sessions_closed", "pending_field": "revocation_pending", "network_partition_is_stop_confirmation": false,
			},
		},
		"input_ownership": "optional-client",
		"artifacts": object{
			"chunk_size": stationartifact.ChunkLimit, "append_body_limit": 2 << 20,
			"download": "stream", "integrity": "sha256", "actions": []string{"create", "append", "seal", "delete", "download"},
		},
		"file_transfer": object{
			"transport": "serial", "requires_linux_shell": true, "integrity": "sha256",
			"channels": channels, "default_channel": "serial", "channel_parameter": "channel",
			"copy_channel_parameters": []string{"source_channel", "destination_channel"}, "automatic_fallback": false,
		},
	}
	if demo {
		return doc
	}
	doc["ssh_provisioning"] = "profile-controlled"
	doc["hardware"] = object{"actions": slices.Clone(hardwareActions), "configuration": "explicit-serial", "host_adapter": hardwareAdapter(platform),
		"serial_driver_schema": 1, "driver_task": "hardware-driver", "default": "disabled", "availability_endpoint": "/api/hardware", "adb_discovery_scan": c.adb}
	images := object{
		"catalog_endpoint": "/api/image-catalog", "library_endpoint": "/api/image-library",
		"import_endpoint": "/api/image-download", "import_task_kind": "image-download",
		"workspace_endpoint": "/api/image-workspace", "workspace_owner_only": true,
		"directory_location": "control-host", "editable_revisions": true, "companion_firmware_field": "firmware_artifact_id",
	}
	if c.desktop {
		doc["desktop"] = desktopContract()
	}
	if flashing {
		doc["flashing"] = s.flashContract()
		images["prepare_endpoint"], images["prepare_task_kind"] = "/api/image-prepare", "image-prepare"
		images["preparation_requires_device"] = false
	}
	doc["images"] = images
	return doc
}

func recoveryContract(endpoint string) object {
	return object{"endpoint": endpoint, "human_owner_only": false, "authorized": []string{"station-owner", "board-maintainer"}, "center_allocations": "center-only"}
}

func leaseContract(channels []string) object {
	recovery := recoveryContract("/api/input-release")
	recovery["requires_expected_generation"], recovery["requires_stop_confirmation"] = true, true
	return object{
		"supported": true, "scope": "collector", "resource": "board", "optional": true,
		"channel_lease": object{"version": 1, "scope": "channel", "channels": slices.Clone(channels), "bound_to": "connection_id",
			"restart": "recovery", "commands_only": true, "parallel_channels": slices.Clone(channels[1:]), "session_parameter": "session_name"},
		"claim_endpoint": "/api/input-claim", "claim_scope": "board", "renew_endpoint": "/api/input-renew",
		"release_endpoint": "/api/input-release", "query_endpoint": "/api/input-owner",
		"ttl_seconds": object{"min": 30, "max": 3600}, "proof_fields": []string{"id", "generation", "token"}, "generation_type": "integer",
		"cross_platform_exclusive": false, "expiry": "recovery", "restart": "preserve-on-verified-handoff",
		"claim_replay_supported": false, "proof_storage": "hash-only", "recovery": recovery,
	}
}

// A task can be created by a dedicated endpoint, or produced internally.
// Neither makes its kind an accepted /api/task-start value.
func taskContract(demo bool, c stationComponents) object {
	dedup := taskKinds()
	required := []string{"flash", "nor-backup", "desktop-input", "image-download", "board-test", "adb-command", "ssh-command", "serial-command"}
	submission := map[string][]string{
		"/api/desktop/input":   {"desktop-input"},
		"/api/image-download":  {"image-download"},
		"/api/image-prepare":   {"image-prepare"},
		"/api/image-workspace": {"image-prepare"},
		"/api/flash-plan":      {"flash-preview"},
	}
	// Workspace edits also produce image-prepare without the USB executor.
	// External hardware actions are configured independently.
	dedup = slices.DeleteFunc(dedup, func(k string) bool {
		switch k {
		case "ram-boot":
			return !c.rescue || !c.flash
		case "serial-rescue":
			return !c.rescue
		case "flash", "nor-backup", "flash-preview":
			return !c.flash
		case "desktop-input":
			return !c.desktop
		case "adb-command", "adb-connect":
			return !c.adb
		}
		return false
	})
	required = slices.DeleteFunc(required, func(k string) bool { return !slices.Contains(dedup, k) })
	if c.rescue {
		submission["/api/rescue"] = []string{"serial-rescue"}
	}
	if !c.desktop {
		delete(submission, "/api/desktop/input")
	}
	if !c.flash {
		delete(submission, "/api/flash-plan")
		delete(submission, "/api/image-prepare")
	}
	if demo {
		dedup = []string{"identify", "ssh-connect", "ssh-command", "serial-command", "file-copy", "file-upload", "file-download"}
		required = []string{"ssh-command", "serial-command"}
		submission = map[string][]string{}
	}
	submitted := slices.Clone(dedup)
	for _, kinds := range submission {
		submitted = slices.DeleteFunc(submitted, func(k string) bool { return slices.Contains(kinds, k) })
	}
	submission["/api/task-start"] = submitted
	produced := slices.DeleteFunc(slices.Clone(dedup), func(k string) bool { return k == "nor-backup" })
	produced = append(produced, "command-session")
	if slices.Contains(dedup, "flash") {
		produced = append(produced, "flash-inspect")
	}
	tasks := object{
		"kinds": submitted, "produced_kinds": produced, "submission": submission,
		"ssh_new_session_parameter":   "new_session",
		"identify_login_os_parameter": "login_os",
		"command_session": object{"version": 1, "parameter": "command_session", "scope": "execution_lease",
			"kinds":     slices.DeleteFunc(slices.Clone(submitted), func(k string) bool { return k != "adb-command" && k != "ssh-command" && k != "serial-command" }),
			"task_kind": "command-session", "page_parameter": "commands_after", "max_page_size": 100},
		"restart": "interrupt", "automatic_replay": false, "file_transfer": []string{"copy", "upload", "download"},
		"reserved_command_max_seconds": 7 * 24 * 60 * 60,
		"request_dedup": object{
			"supported": true, "parameter": "request_id", "scope": []string{"actor", "request_id"}, "persistent": true,
			"kinds": dedup, "required_kinds": required, "format": "[A-Za-z0-9_-]{8,100}",
			"same_input": "return-existing-task", "changed_input_http_status": 409,
		},
		"request_lookup": object{"supported": true, "endpoint": "/api/task", "parameter": "request_id", "scope": "actor"},
		"outcome": object{
			"field": "outcome", "independent_of_state": true, "completed_is_verified": false, "unknown_requires_observation": true,
			"values": []string{"not-issued", "issued", "acknowledged", "observed", "verified", "unknown"},
		},
		"cancel": object{"endpoint": "/api/task-cancel", "cooperative": true, "request_is_stop_confirmation": false, "rollback": false},
	}
	for _, channel := range []string{"adb", "ssh", "serial"} {
		if !slices.Contains(submitted, channel+"-command") {
			continue
		}
		tasks[channel+"_command_stdin"] = object{"parameter": "stdin_artifact", "max_bytes": stationartifact.ChunkLimit}
		if !demo {
			tasks[channel+"_command_titanx"] = object{"parameter": "titanx"}
		}
	}
	if !demo {
		tasks["titanx_command_output"] = true
		cleanup := recoveryContract("/api/task-recovery")
		cleanup["requires_expected_updated"], cleanup["preserves_original_outcome"] = true, true
		tasks["cleanup_recovery"] = cleanup
	}
	if slices.Contains(dedup, "nor-backup") {
		tasks["kind_aliases"] = object{"nor-backup": "flash"}
	}
	return tasks
}
