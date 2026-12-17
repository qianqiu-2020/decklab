//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBootROMStreamPreparationRequiresK1Inventory(t *testing.T) {
	const disk = `{"id":"mmc:2","media_type":"emmc","sector_size":512,"size":34359738368,"read_only":true,
		"state":"layout-unavailable","capacity_source":"mmc-info","capacity_verified":false,"verify":false,"partitions":[]}`
	const inventory = `{"inventory_scope":"physical","read_only":true,"full_backup":false,"default_storage":"",
		"metadata_bytes_read":0,"boot_priority_editable":false,"versions_supported":false,"storages":[` + disk + `]}`
	for _, test := range []struct {
		name, evidence, selected string
	}{
		{"active", inventory, "active"},
		{"absent", "", "active"},
		{"no disks", strings.Replace(inventory, disk, "", 1), "active"},
		{"writable", strings.ReplaceAll(inventory, `"read_only":true`, `"read_only":false`), "active"},
		{"physical default", strings.Replace(inventory, `"default_storage":""`, `"default_storage":"mmc:2"`, 1), "active"},
		{"unresolved", inventory, "auto"},
		{"physical override", inventory, "mmc:2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := flashPreviewBinding{Chip: "k1", FinalGeneration: strings.Repeat("b", 24),
				StreamOptions: &flashStreamOptions{Storage: "auto", Media: []string{"system"}}}
			req := flashPreviewRequest{Generation: d.FinalGeneration, Inventory: json.RawMessage(test.evidence)}
			req.Result, _ = json.Marshal(test.selected)
			result := make(map[string]json.RawMessage)
			err := completeBootROMStreamPreparation(req, &d, result)
			if test.name != "active" {
				if err != flashPreviewInvalid || result["stream_preparation"] != nil {
					t.Fatalf("unsafe preparation accepted: %v, %s", err, result["stream_preparation"])
				}
				return
			}
			if err != nil || string(d.Inventory) != inventory || d.PreparedStorage != "active" || d.StreamOptions.Storage != "auto" {
				t.Fatalf("lost inventory, logical disk, or original replay options: %v", err)
			}
		})
	}
}

func TestBootROMStreamPreparationK1NORNeedsCurrentLoaderAndNoDisk(t *testing.T) {
	for _, scenario := range []string{"firmware", "legacy", "unrequested disk", "mixed without inventory"} {
		t.Run(scenario, func(t *testing.T) {
			d := flashPreviewBinding{Chip: "k1", FinalGeneration: strings.Repeat("b", 24), K1DiskLoader: scenario != "legacy",
				StreamOptions: &flashStreamOptions{Storage: "auto", Media: []string{"nor"}}}
			req := flashPreviewRequest{Generation: d.FinalGeneration}
			if scenario == "unrequested disk" || scenario == "mixed without inventory" {
				req.Result, _ = json.Marshal("mmc:2")
			}
			if scenario == "mixed without inventory" {
				d.StreamOptions.Media = []string{"system", "nor"}
			}
			result := make(map[string]json.RawMessage)
			err := completeBootROMStreamPreparation(req, &d, result)
			if (err == nil) != (scenario == "firmware") || (result["stream_preparation"] != nil) != (err == nil) || d.PreparedStorage != "" || len(d.Inventory) != 0 {
				t.Fatalf("invalid K1 NOR preparation: %v, %s", err, result["stream_preparation"])
			}
		})
	}
}

func TestBootROMStreamPreparationFencesExactFinalConfirmation(t *testing.T) {
	db, prep, _ := flashBootROMPreviewFixture(t)
	ctx := t.Context()
	prep.StreamOptions = &flashStreamOptions{Source: streamFixtureSource, Checksum: strings.Repeat("a", 64), Storage: "nvme:0",
		Media: []string{"system", "nor"}, Memory: 256 << 20, Verify: true}
	prep.PlanID, prep.PlanDocument, prep.Result = "", "", nil
	call := func(action string) flashPreviewReply {
		t.Helper()
		prep.Action = action
		reply, err := flashPreviewJournal(ctx, db, prep)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return reply
	}
	accepted := call("accept")
	if accepted.TaskID == nil || *accepted.TaskID != prep.TaskID {
		t.Fatalf("missing original preparation: %+v", accepted)
	}
	if replay := call("accept"); replay.Replayed == nil || !*replay.Replayed {
		t.Fatalf("preparation request did not replay: %+v", replay)
	}
	initial := ReadReceipt(ctx, db, ReceiptQuery{Actor: prep.Actor, TaskID: &prep.TaskID})
	if initial.Task == nil || !strings.Contains(string(initial.Task.Progress), `"phase":"preparing-loader"`) ||
		!strings.Contains(string(initial.Task.Flash), `"operation":"stream-prepare"`) ||
		!strings.Contains(string(initial.Task.Flash), `"write_result":"not-started"`) {
		t.Fatalf("missing initial no-write preparation receipt: %+v", initial)
	}
	call("issue")
	originalGeneration := prep.Generation
	final := `{"port_path":[2,2,3],"usb_address":8}`
	if _, err := commitFlashSnapshot(ctx, db, []flashObservation{{Selector: final, Mode: "loader"}}); err != nil {
		t.Fatal(err)
	}
	prep.Selector = final
	handoff := call("handoff")
	if handoff.Generation == "" || handoff.Generation == originalGeneration {
		t.Fatalf("new loader did not have a fresh generation: %+v", handoff)
	}
	prep.Generation, prep.Action = handoff.Generation, "loader-observation"
	prep.Observation = preparedFlashFixtureObservation(prep, final, prep.Serial)
	_, err := flashPreviewJournal(ctx, db, prep)
	checkManualRecoveryFailure(t, err, 409, flashStreamPrepareDevice.Detail)
	prep.Observation = json.RawMessage(strings.Replace(string(prep.Observation), `"chip_family":"k3"`,
		`"chip_family":"k3","ram_loader_protocol":"spacemit-ram-v1"`, 1))
	call("loader-observation")

	details := func(options flashStreamOptions, prepared string) json.RawMessage {
		raw, err := json.Marshal(struct {
			flashStreamOptions
			Preparation string `json:"prepared_stream_from"`
		}{options, prepared})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	stream := flashPrepareRequest{Action: "stream-accept", TaskID: strings.Repeat("d", 24), Actor: prep.Actor,
		ClientID: prep.ClientID, Serial: prep.Serial, TargetID: prep.TargetID, Generation: handoff.Generation,
		BindingRevision: prep.BindingRevision, Selector: final, Proof: prep.Proof, RequestID: "separately-confirmed-stream",
		InputDigest: strings.Repeat("f", 64), Details: details(*prep.StreamOptions, prep.TaskID)}
	_, err = flashPrepareJournal(ctx, db, stream)
	checkDesktopFailure(t, err, 423)

	prep.Cleanup, prep.Action, prep.Result = true, "finish", json.RawMessage(`{"ok":true,"write_result":"completed"}`)
	_, err = flashPreviewJournal(ctx, db, prep)
	checkManualRecoveryFailure(t, err, 400, flashPreviewInvalid.Detail)
	for _, disk := range []string{"", "usb:0", "auto", "active"} {
		prep.Result, _ = json.Marshal(disk)
		_, err = flashPreviewJournal(ctx, db, prep)
		checkManualRecoveryFailure(t, err, 400, flashPreviewInvalid.Detail)
	}
	prep.Result, _ = json.Marshal(prep.StreamOptions.Storage)
	call("finish")
	receipt := ReadReceipt(ctx, db, ReceiptQuery{Actor: prep.Actor, RequestID: &prep.RequestID})
	var result struct {
		Prepared flashStreamPreparedTarget `json:"stream_preparation"`
		Write    string                    `json:"write_result"`
	}
	if receipt.Task == nil || receipt.Task.State != "completed" || json.Unmarshal(receipt.Task.Result, &result) != nil ||
		result.Prepared.Generation != handoff.Generation || result.Prepared.Source != prep.StreamOptions.Source ||
		result.Prepared.Serial != prep.Serial || result.Write != "not-started" || len(receipt.Task.FlashTargets) != 1 ||
		receipt.Task.FlashTargets[0].Generation != originalGeneration {
		t.Fatalf("incorrect durable preparation receipt: %+v decoded: %+v", receipt, result)
	}
	var plans int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM flash_plans").Scan(&plans); err != nil || plans != 1 {
		t.Fatalf("URL loader preparation created a write plan: count=%d, %v", plans, err)
	}
	for _, mutate := range []func(*flashStreamOptions){
		func(value *flashStreamOptions) { value.Source += "?build=changed" },
		func(value *flashStreamOptions) { value.Checksum = strings.Repeat("b", 64) },
		func(value *flashStreamOptions) { value.Storage = "usb:0" },
		func(value *flashStreamOptions) { value.Media = []string{"system"} },
		func(value *flashStreamOptions) { value.Reset = true },
		func(value *flashStreamOptions) { value.Memory *= 2 },
		func(value *flashStreamOptions) { value.Verify = false },
	} {
		options := *prep.StreamOptions
		mutate(&options)
		altered := stream
		altered.Details = details(options, prep.TaskID)
		_, err := flashPrepareJournal(ctx, db, altered)
		checkManualRecoveryFailure(t, err, 409, flashStreamStale.Detail)
	}
	stale := stream
	stale.Generation = originalGeneration
	_, err = flashPrepareJournal(ctx, db, stale)
	checkDesktopFailure(t, err, 409)
	independent := stream
	independent.TaskID, independent.RequestID = strings.Repeat("b", 24), "independent-ready-stream"
	independent.Details = details(*prep.StreamOptions, "")
	_, err = flashPrepareJournal(ctx, db, independent)
	checkManualRecoveryFailure(t, err, 409, flashStreamConfirmation.Detail)
	confirmation, err := flashPrepareJournal(ctx, db, stream)
	if err != nil || confirmation.TaskID == nil || *confirmation.TaskID != stream.TaskID {
		t.Fatalf("separately confirmed unchanged stream rejected: %+v %v", confirmation, err)
	}
	read := ReadReceipt(ctx, db, ReceiptQuery{Actor: stream.Actor, TaskID: &stream.TaskID})
	if read.Task == nil || string(read.Task.Outcome) != `"not-issued"` || !strings.Contains(string(read.Task.Flash), prep.TaskID) {
		t.Fatalf("confirmation issued before worker dispatch or lost preparation: %+v", read)
	}
	if replay, err := flashPrepareJournal(ctx, db, stream); err != nil || replay.TaskID == nil || *replay.TaskID != stream.TaskID ||
		replay.Replayed == nil || !*replay.Replayed {
		t.Fatalf("confirmation request replay opened a new task: %+v %v", replay, err)
	}
	duplicate := stream
	duplicate.TaskID, duplicate.RequestID = strings.Repeat("e", 24), "different-confirmation-request"
	_, err = flashPrepareJournal(ctx, db, duplicate)
	checkDesktopFailure(t, err, 423)
	stream.Action = "stream-issue"
	if _, err := flashPrepareJournal(ctx, db, stream); err != nil {
		t.Fatal(err)
	}
	stream.Action, stream.Cleanup, stream.FailureCode = "stream-finish", true, flashStreamLayoutError
	stream.Error = "layout available: " + flashStreamLayoutError
	stream.Result, _ = json.Marshal(map[string]json.RawMessage{"builtin_layout": makeBootROMStreamOffer(prep.StreamOptions.Checksum)})
	if _, err := flashPrepareJournal(ctx, db, stream); err != nil {
		t.Fatal(err)
	}
	_, err = flashPrepareJournal(ctx, db, duplicate)
	checkManualRecoveryFailure(t, err, 409, flashStreamConfirmation.Detail)
	_, err = flashPrepareJournal(ctx, db, independent)
	checkManualRecoveryFailure(t, err, 409, flashStreamConfirmation.Detail)

	retry := independent
	retry.TaskID, retry.RequestID = strings.Repeat("9", 24), "confirmed-builtin-retry"
	options := *prep.StreamOptions
	options.OriginalID = stream.TaskID
	retry.Details = details(options, "")
	if _, err := flashPrepareJournal(ctx, db, retry); err != nil {
		t.Fatalf("linked no-write attempt could not use its verified built-in offer: %v", err)
	}
	retry.Action = "stream-issue"
	if _, err := flashPrepareJournal(ctx, db, retry); err != nil {
		t.Fatal(err)
	}
	retry.Action, retry.Cleanup = "stream-finish", true
	retry.Result = json.RawMessage(`{"ok":true,"write_result":"completed","system_disk":"nvme:0"}`)
	if _, err := flashPrepareJournal(ctx, db, retry); err != nil {
		t.Fatal(err)
	}
	if _, err := flashPrepareJournal(ctx, db, independent); err != nil {
		t.Fatalf("successful linked stream did not clear the independent ready gate: %v", err)
	}
}

func makeBootROMStreamOffer(digest string) json.RawMessage {
	encoded, _ := json.Marshal(flashStreamLayoutOffer{Storage: "nvme:0", Recommended: digest,
		Choices: []flashStreamLayoutChoice{{Name: "fixture.tar.gz", Family: "buildroot", SHA256: digest}}})
	return encoded
}

func TestBootROMStreamPreparationPreservesOriginalNoWriteRecovery(t *testing.T) {
	for _, scenario := range []string{"k1-unsupported-bus", "k1-mixed-active", "cancel", "interrupted", "reprobe after failed handoff"} {
		t.Run(scenario, func(t *testing.T) {
			db, prep, _ := flashBootROMPreviewFixture(t)
			ctx := t.Context()
			prep.StreamOptions = &flashStreamOptions{Source: streamFixtureSource, Storage: "auto",
				Media: []string{"system"}, Memory: 256 << 20}
			prep.PlanID, prep.PlanDocument, prep.Result = "", "", nil
			if strings.HasPrefix(scenario, "k1-") {
				if _, err := db.ExecContext(ctx, `UPDATE flash_targets SET document=json_set(document,'$.profile.chip_family','k1') WHERE id=?`, prep.TargetID); err != nil {
					t.Fatal(err)
				}
				if scenario == "k1-mixed-active" {
					prep.StreamOptions.Media = []string{"system", "nor"}
					prep.StreamOptions.Storage = "active"
				} else {
					prep.StreamOptions.Storage = "scsi:0"
				}
				_, err := flashPreviewJournal(ctx, db, prep)
				checkManualRecoveryFailure(t, err, 400, flashStreamInvalid.Detail)
				return
			}
			if _, err := flashPreviewJournal(ctx, db, prep); err != nil {
				t.Fatal(err)
			}
			prep.Action = "issue"
			if _, err := flashPreviewJournal(ctx, db, prep); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "cancel":
				if _, err := Schedule(ctx, db, QueueRequest{TaskID: prep.TaskID, Requester: prep.Actor, Operation: "cancel"}); err != nil {
					t.Fatal(err)
				}
				prep.Action, prep.Cleanup, prep.Cancelled = "finish", true, true
				if _, err := flashPreviewJournal(ctx, db, prep); err != nil {
					t.Fatal(err)
				}
			case "interrupted":
				if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
					t.Fatalf("restart: %d %v", count, err)
				}
			case "reprobe after failed handoff":
				prep.Action, prep.Selector = "handoff", `{"port_path":[2,2,3],"usb_address":8}`
				handoff, err := flashPreviewJournal(ctx, db, prep)
				if err != nil || handoff.Generation == "" {
					t.Fatalf("handoff: %+v %v", handoff, err)
				}
				prep.Generation, prep.Action = handoff.Generation, "loader-observation"
				prep.Observation = preparedFlashFixtureObservation(prep, prep.Selector, prep.Serial)
				_, err = flashPreviewJournal(ctx, db, prep)
				checkManualRecoveryFailure(t, err, 409, flashStreamPrepareDevice.Detail)
				prep.Action, prep.Error = "finish", "fixture loader observation failed; await cleanup"
				if _, err := flashPreviewJournal(ctx, db, prep); err != nil {
					t.Fatal(err)
				}
				prep.Action, prep.Attempt, prep.Stopped, prep.Reason = "recover", prep.TaskID, true, "confirmed loader worker stopped"
				if _, err := flashPreviewJournal(ctx, db, prep); err != nil {
					t.Fatal(err)
				}
				probe := flashProbeRequest{TaskID: strings.Repeat("7", 24), Actor: prep.Actor, ClientID: prep.ClientID,
					Serial: prep.Serial, TargetID: prep.TargetID, Generation: handoff.Generation, Proof: prep.Proof,
					Cleanup: true, Document: prep.Observation}
				for _, action := range []string{"accept", "issue", "finish"} {
					probe.Action = action
					if _, err := flashProbeJournal(ctx, db, probe); err != nil {
						t.Fatalf("generic probe %s: %v", action, err)
					}
				}
				options, _ := json.Marshal(prep.StreamOptions)
				bare := flashPrepareRequest{Action: "stream-accept", TaskID: strings.Repeat("d", 24), Actor: prep.Actor,
					ClientID: prep.ClientID, Serial: prep.Serial, TargetID: prep.TargetID, Generation: handoff.Generation,
					BindingRevision: prep.BindingRevision, Selector: prep.Selector, Proof: prep.Proof,
					RequestID: "bare-reprobe-confirmation", InputDigest: strings.Repeat("f", 64), Details: options}
				_, err = flashPrepareJournal(ctx, db, bare)
				checkManualRecoveryFailure(t, err, 409, flashStreamConfirmation.Detail)
			}
			var state, write, operation string
			var held int
			if err := db.QueryRowContext(ctx, `SELECT t.state,json_extract(t.result,'$.write_result'),json_extract(d.document,'$.operation'),
				(SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id AND state='recovery') FROM tasks t
				JOIN flash_details d ON t.id=d.task_id WHERE t.id=?`, prep.TaskID).Scan(&state, &write, &operation, &held); err != nil ||
				write != "not-started" || operation != flashStreamPrepareOperation || scenario == "interrupted" && (state != "interrupted" || held != 3) ||
				scenario == "cancel" && (state != "cancelled" || held != 0) ||
				scenario == "reprobe after failed handoff" && (state != "failed" || held != 0) {
				t.Fatalf("incorrect original receipt %s/%s/%s/%d: %v", state, write, operation, held, err)
			}
		})
	}
}
