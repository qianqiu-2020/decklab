//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
)

// No configured hardware or registry is needed to negotiate protocol support.
func TestCapabilitiesDiscovery(t *testing.T) {
	var s Station
	code, m, e := s.handle(request{ctx: t.Context(), path: "capabilities"})
	if e != nil || code != 200 {
		t.Fatal(code, e)
	}
	if _, e = json.Marshal(m); e != nil {
		t.Fatal(e)
	}
	features := child(m, "features")
	for _, key := range strings.Fields(`serial ssh sse_offsets shared_terminal bounded_terminal_output bounded_terminal_wait
		boot_archives boot_compare custom_probe_commands unidentified_terminal_access operation_status
		operation_cancel durable_tasks desktop flashing nor_workspace image_catalog managed_artifacts
		durable_controller_image_import controller_archive_import_mode
		durable_controller_image_download image_workspace_edit_lookup`) {
		if features[key] != true {
			t.Error("missing feature", key)
		}
	}
	if features["usb_only_download"] != false {
		t.Fatal("no flash executor")
	}
	s.config.Flash = func(context.Context, string, stationflash.Document, stationflash.EventSink) (stationflash.Document, error) {
		t.Fatal("discovery executed flash")
		return nil, nil
	}
	if child(s.capabilities(), "features")["usb_only_download"] != true {
		t.Fatal("missing USB-only download")
	}
	if child(m, "contract", "compatibility")["missing_capabilities"] != "unsupported" || child(m, "scope")["authorization"] != "not-a-grant" ||
		child(m, "authorization", "revocation")["confirmation_field"] != "sessions_closed" || child(m, "execution_lease", "recovery")["requires_expected_generation"] != true ||
		child(m, "tasks", "cleanup_recovery")["center_allocations"] != "center-only" || child(m, "flashing", "nor_backup")["submit_kind"] != "nor-backup" ||
		child(m, "flashing")["events_endpoint"] != "/api/flash-events" || child(m, "tasks", "request_lookup")["scope"] != "actor" ||
		child(m, "tasks", "outcome")["completed_is_verified"] != false || child(m, "tasks", "cancel")["request_is_stop_confirmation"] != false {
		t.Fatal("incomplete discovery metadata")
	}
	for _, channel := range []string{"serial", "ssh", "adb"} {
		if child(m, "tasks", channel+"_command_stdin")["max_bytes"] != 1<<20 || child(m, "tasks", channel+"_command_titanx")["parameter"] != "titanx" {
			t.Error(channel)
		}
	}
}

func TestCapabilitiesTasks(t *testing.T) {
	var s Station
	for _, platform := range []string{"linux", "windows"} {
		m := s.executionContract(platform)
		features, hardware, tasks := child(m, "features"), child(m, "hardware"), child(m, "tasks")
		linux := platform == "linux"
		if tasks["identify_login_os_parameter"] != "login_os" {
			t.Fatal("missing serial login hint capability", platform)
		}
		if (features["serial_reconnect_task"] == true) != linux || (hardware["host_adapter"] == "linux-process-group") != linux {
			t.Fatal(platform)
		}
		submitted := tasks["kinds"].([]string)
		produced := tasks["produced_kinds"].([]string)
		dedup := child(tasks, "request_dedup")["kinds"].([]string)
		submission := tasks["submission"].(map[string][]string)
		if !slices.Equal(submission["/api/task-start"], submitted) || slices.Contains(submitted, "desktop-input") || slices.Contains(submitted, "serial-rescue") ||
			slices.Contains(produced, "nor-backup") || !slices.Contains(produced, "flash-inspect") || slices.Contains(submitted, "ram-boot") != linux ||
			slices.Contains(dedup, "serial-rescue") != linux {
			t.Fatal("task routes", platform)
		}
		for _, kind := range strings.Fields(`identify ssh-enable ssh-connect adb-connect file-copy file-upload file-download flash
		nor-backup board-test adb-command ssh-command serial-command hardware-power-on
		hardware-power-off hardware-reset hardware-enter-download hardware-wake hardware-flash`) {
			if !slices.Contains(submitted, kind) || !slices.Contains(dedup, kind) {
				t.Error(platform, kind)
			}
		}
		for route, kinds := range submission {
			for _, kind := range kinds {
				if !slices.Contains(dedup, kind) {
					t.Error(route, kind)
				}
			}
		}
	}
}
func TestCapabilitiesDemo(t *testing.T) {
	s := Station{config: Options{simulated: true}}
	m := s.capabilities()
	features := child(m, "features")
	if features["operation_cancel"] != true || features["managed_artifacts"] != true || features["ssh"] != true || child(m, "execution_lease")["supported"] != true {
		t.Fatal("lost demo capabilities")
	}
	for _, key := range strings.Fields(`desktop flashing nor_workspace usb_only_download image_catalog durable_controller_image_import
		durable_controller_image_download image_workspace_edit_lookup`) {
		if features[key] != false {
			t.Error(key)
		}
	}
	if m["desktop"] != nil || m["images"] != nil || m["flashing"] != nil || m["hardware"] != nil || slices.Contains(child(m, "file_transfer")["channels"].([]string), "adb") {
		t.Fatal("external dependency")
	}
	for _, kind := range child(m, "tasks", "request_dedup")["kinds"].([]string) {
		if !slices.Contains([]string{"identify", "ssh-connect", "ssh-command", "serial-command", "file-copy", "file-upload", "file-download"}, kind) {
			t.Error(kind)
		}
	}
}
