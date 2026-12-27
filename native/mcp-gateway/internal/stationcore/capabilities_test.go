//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"runtime"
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
		want := runtime.GOOS != "darwin" || (key != "desktop" && key != "flashing" && key != "nor_workspace")
		if features[key] != want {
			t.Error("unexpected feature status", key, features[key])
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
		child(m, "tasks", "cleanup_recovery")["center_allocations"] != "center-only" || child(m, "tasks", "request_lookup")["scope"] != "actor" ||
		child(m, "tasks", "outcome")["completed_is_verified"] != false || child(m, "tasks", "cancel")["request_is_stop_confirmation"] != false {
		t.Fatal("incomplete discovery metadata")
	}
	for _, channel := range child(m, "file_transfer")["channels"].([]string) {
		if child(m, "tasks", channel+"_command_stdin")["max_bytes"] != 1<<20 || child(m, "tasks", channel+"_command_titanx")["parameter"] != "titanx" {
			t.Error(channel)
		}
	}
}

func TestCapabilitiesTasks(t *testing.T) {
	var s Station
	for _, platform := range []string{"linux", "windows", "darwin"} {
		var m object
		if platform == "darwin" {
			m = s.describeExecution(platform, stationComponents{adb: true, desktop: true, flash: true, rescue: true})
		} else {
			m = s.executionContract(platform)
		}
		features, hardware, tasks := child(m, "features"), child(m, "hardware"), child(m, "tasks")
		if child(m, "flashing", "nor_backup")["submit_kind"] != "nor-backup" ||
			child(m, "flashing")["events_endpoint"] != "/api/flash-events" || m["desktop"] == nil ||
			child(m, "images")["prepare_endpoint"] != "/api/image-prepare" ||
			!slices.Equal(child(m, "file_transfer")["channels"].([]string), []string{"serial", "adb", "ssh"}) ||
			child(tasks, "adb_command_stdin")["max_bytes"] != 1<<20 || child(tasks, "adb_command_titanx")["parameter"] != "titanx" {
			t.Fatal("lost workstation metadata", platform)
		}
		rescue := platform != "windows"
		if tasks["identify_login_os_parameter"] != "login_os" {
			t.Fatal("missing serial login hint capability", platform)
		}
		if (features["serial_reconnect_task"] == true) != rescue || hardware["host_adapter"] != hardwareAdapter(platform) {
			t.Fatal(platform)
		}
		submitted := tasks["kinds"].([]string)
		produced := tasks["produced_kinds"].([]string)
		dedup := child(tasks, "request_dedup")["kinds"].([]string)
		submission := tasks["submission"].(map[string][]string)
		if !slices.Equal(submission["/api/task-start"], submitted) || slices.Contains(submitted, "desktop-input") || slices.Contains(submitted, "serial-rescue") ||
			slices.Contains(produced, "nor-backup") || !slices.Contains(produced, "flash-inspect") || slices.Contains(submitted, "ram-boot") != rescue ||
			slices.Contains(dedup, "serial-rescue") != rescue {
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

func TestMacPreviewCapabilities(t *testing.T) {
	var s Station
	m := s.executionContract("darwin")
	hardware, features := child(m, "hardware"), child(m, "features")
	if hardware["host_adapter"] != "darwin-process-group" || hardware["adb_discovery_scan"] != false ||
		!slices.Equal(child(m, "file_transfer")["channels"].([]string), []string{"serial", "ssh"}) {
		t.Fatal("incorrect host or transports")
	}
	for _, k := range []string{"desktop", "flashing", "nor_workspace", "usb_only_download"} {
		if features[k] != false {
			t.Fatalf("unavailable feature %s advertised", k)
		}
	}
	if features["serial"] != true || features["ssh"] != true || features["usb_topology"] != true {
		t.Fatal("missing serial or SSH")
	}
	tasks := child(m, "tasks")
	if m["desktop"] != nil || m["flashing"] != nil || child(m, "images")["prepare_endpoint"] != nil ||
		tasks["kind_aliases"] != nil || tasks["adb_command_stdin"] != nil || tasks["adb_command_titanx"] != nil {
		t.Fatal("unsupported host service in discovery")
	}
	dedup := child(tasks, "request_dedup")
	for _, list := range [][]string{tasks["kinds"].([]string), tasks["produced_kinds"].([]string),
		dedup["kinds"].([]string), dedup["required_kinds"].([]string), child(tasks, "command_session")["kinds"].([]string)} {
		for _, kind := range strings.Fields("flash nor-backup flash-preview flash-inspect desktop-input adb-connect adb-command ram-boot") {
			if slices.Contains(list, kind) {
				t.Errorf("unavailable kind %s in %v", kind, list)
			}
		}
		if !slices.Contains(list, "serial-command") || !slices.Contains(list, "ssh-command") {
			t.Error("lost supported command", list)
		}
	}
	submission := tasks["submission"].(map[string][]string)
	if len(submission) != 4 || !slices.Equal(submission["/api/rescue"], []string{"serial-rescue"}) || !slices.Equal(submission["/api/task-start"], tasks["kinds"].([]string)) ||
		!slices.Equal(submission["/api/image-download"], []string{"image-download"}) ||
		!slices.Equal(submission["/api/image-workspace"], []string{"image-prepare"}) {
		t.Error("unexpected submission routes", submission)
	}
}

func TestMacUSBPreviewCapabilities(t *testing.T) {
	var s Station
	s.config.Flash = func(context.Context, string, stationflash.Document, stationflash.EventSink) (stationflash.Document, error) {
		t.Fatal("capability discovery must not touch USB")
		return nil, nil
	}
	m := s.executionContract("darwin")
	features := child(m, "features")
	for _, feature := range []string{"flashing", "nor_workspace", "usb_only_download", "usb_topology"} {
		if features[feature] != true {
			t.Fatal(feature)
		}
	}
	tasks := child(m, "tasks")
	kinds := tasks["produced_kinds"].([]string)
	for _, kind := range []string{"flash", "flash-preview", "flash-inspect", "image-prepare", "ram-boot", "serial-rescue"} {
		if !slices.Contains(kinds, kind) {
			t.Fatal(kind, kinds)
		}
	}
	for _, kind := range []string{"desktop-input", "adb-command", "adb-connect"} {
		if slices.Contains(kinds, kind) {
			t.Fatal(kind, kinds)
		}
	}
	if m["desktop"] != nil || features["desktop"] != false || child(tasks, "kind_aliases")["nor-backup"] != "flash" ||
		child(m, "flashing")["discovery_endpoint"] != "/api/flash-discover" || child(m, "images")["prepare_endpoint"] != "/api/image-prepare" {
		t.Fatal("incorrect USB preview contract")
	}
	submission := tasks["submission"].(map[string][]string)
	if !slices.Equal(submission["/api/flash-plan"], []string{"flash-preview"}) ||
		!slices.Equal(submission["/api/image-prepare"], []string{"image-prepare"}) {
		t.Error("unexpected submission routes", submission)
	}
	s.config.simulated = true
	if m := s.executionContract("darwin"); child(m, "features")["flashing"] != false || child(m, "features")["usb_topology"] != false || m["flashing"] != nil {
		t.Error("demo advertised local USB")
	}
}

func TestMacUSBInstanceHandoff(t *testing.T) {
	before := object{"usb_instance": "00000000000000a1"}
	if !changedUSBInstance(before, object{"usb_instance": "00000000000000a2"}) ||
		changedUSBInstance(before, before) || changedUSBInstance(before, nil) || changedUSBInstance(nil, before) {
		t.Fatal("address reuse requires two different attachment IDs")
	}
}

func TestMacPartialBundleContract(t *testing.T) {
	var s Station
	for _, adb := range []bool{false, true} {
		for _, desktop := range []bool{false, true} {
			c := stationComponents{adb: adb, desktop: desktop, rescue: true}
			m := s.describeExecution("darwin", c)
			features, tasks := child(m, "features"), child(m, "tasks")
			channels := child(m, "execution_lease", "channel_lease")
			for _, values := range [][]string{
				child(m, "file_transfer")["channels"].([]string), channels["channels"].([]string), channels["parallel_channels"].([]string),
			} {
				if slices.Contains(values, "adb") != adb {
					t.Fatalf("incorrect channel discovery: %v", values)
				}
			}
			if features["desktop"] != desktop || (m["desktop"] != nil) != desktop ||
				features["adb"] != adb || child(m, "hardware")["adb_discovery_scan"] != adb ||
				(tasks["adb_command_stdin"] != nil) != adb || features["serial_reconnect_task"] != true {
				t.Fatal("components advertised inconsistently", c)
			}
			for _, field := range []string{"kinds", "required_kinds"} {
				list := child(tasks, "request_dedup")[field].([]string)
				if slices.Contains(list, "desktop-input") != desktop || slices.Contains(list, "adb-command") != adb {
					t.Fatalf("incorrect %s: %v", field, list)
				}
			}
		}
	}
}
