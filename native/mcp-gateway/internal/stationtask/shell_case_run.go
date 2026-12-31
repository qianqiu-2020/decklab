package stationtask

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"unicode/utf8"
)

const shellBoardTask = "board-test"
const rtcWakeCaseID = "rtc-wake"

type shellCaseAttempt struct {
	ID         string `json:"id"`
	Revision   int64  `json:"revision"`
	Rounds     int    `json:"rounds"`
	Seconds    int    `json:"seconds"`
	Builtin    bool   `json:"builtin,omitempty"`
	Maintainer bool   `json:"maintainer,omitempty"`
}

func (run shellCaseAttempt) valid() bool {
	return (run.Builtin && (run.ID == rtcWakeCaseID || run.ID == rebootCaseID) && run.Revision == 0 ||
		!run.Builtin && shellCaseID.MatchString(run.ID) && run.Revision > 0) &&
		(run.Rounds > 0 && run.Rounds <= 10000 && run.Seconds == 0 ||
			run.Rounds == 0 && run.Seconds > 0 && run.Seconds <= 7*86400)
}

type shellCaseRunBinding struct {
	shellCaseAttempt
	Steps   int            `json:"steps"`
	Script  bool           `json:"script"`
	Round   int            `json:"round,omitempty"`
	Step    int            `json:"step,omitempty"`
	Pending bool           `json:"pending,omitempty"`
	Stopped bool           `json:"stopped,omitempty"`
	Receipt string         `json:"receipt_sha256,omitempty"`
	RTCBoot string         `json:"rtc_boot,omitempty"`
	Reboot  *rebootBinding `json:"reboot,omitempty"`
}

func (run shellCaseRunBinding) valid() bool {
	return run.shellCaseAttempt.valid() && run.Steps > 0 && run.Steps <= 16 && (!run.Script || run.Steps == 1) &&
		(run.ID != rtcWakeCaseID && run.RTCBoot == "" || run.ID == rtcWakeCaseID && run.Script &&
			(run.Round == 0 && run.RTCBoot == "" || rtcBootID.MatchString(run.RTCBoot))) &&
		(run.ID != rebootCaseID && run.Reboot == nil || run.ID == rebootCaseID && run.Script &&
			(run.Round == 0 && run.Reboot == nil || run.Round > 0 && run.Reboot != nil && run.Reboot.valid())) &&
		(run.Round == 0 && run.Step == 0 && !run.Pending && run.Receipt == "" ||
			run.Round >= 1 && run.Round <= 10000 && run.Step >= 1 && run.Step <= run.Steps && desktopDigest.MatchString(run.Receipt))
}

func acceptShellCaseRun(ctx context.Context, tx *sql.Tx, req shellCaseAttempt) (*shellCaseRunBinding, error) {
	if req.Builtin {
		return &shellCaseRunBinding{shellCaseAttempt: req, Steps: 1, Script: true}, nil
	}
	var script string
	var commands string
	err := tx.QueryRowContext(ctx, "SELECT script,commands FROM board_test_cases WHERE id=? AND revision=?",
		req.ID, req.Revision).Scan(&script, &commands)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &QueueFailure{409, "用例已更新，重新选择后再运行"}
	}
	if err != nil {
		return nil, err
	}
	var steps []map[string]*string
	if json.Unmarshal([]byte(commands), &steps) != nil || steps == nil || !checkedShellCaseCommands(steps) ||
		len(steps) == 0 && !checkedShellCaseScript(script) || len(steps) != 0 && script != "" {
		return nil, &QueueFailure{409, "已保存的用例内容无效"}
	}
	return &shellCaseRunBinding{shellCaseAttempt: req, Steps: max(len(steps), 1), Script: len(steps) == 0}, nil
}

type shellCaseReceipt struct {
	Case     string             `json:"case"`
	Revision int64              `json:"case_revision"`
	Round    *int               `json:"in_flight"`
	Step     int                `json:"current_command"`
	Service  string             `json:"service"`
	RTC      *rtcObservation    `json:"rtc_observation"`
	Reboot   *rebootObservation `json:"reboot_observation"`
	ADB      *struct {
		Command     string       `json:"command"`
		Port        string       `json:"usb_port"`
		Round       int          `json:"round"`
		State       string       `json:"state"`
		Transport   string       `json:"transport_id"`
		RTCBoot     string       `json:"rtc_boot,omitempty"`
		RebootBoot  string       `json:"reboot_boot,omitempty"`
		RebootMedia *rebootMedia `json:"reboot_media,omitempty"`
		Window      struct {
			Connection string `json:"connection_id"`
			Offset     int64  `json:"start_off"`
		} `json:"serial_window"`
	} `json:"adb_receipt"`
}

func readShellCaseSnapshot(ctx context.Context, tx *sql.Tx, taskID, serial string, run *shellCaseRunBinding,
	raw json.RawMessage) (map[string]json.RawMessage, shellCaseReceipt, error) {
	var receipt shellCaseReceipt
	invalid := &QueueFailure{400, "invalid shell case result"}
	if len(raw) > maxSerialResultBytes {
		return nil, receipt, &QueueFailure{413, "board task result too large"}
	}
	if json.Unmarshal(raw, &receipt) != nil || receipt.Case != run.ID || receipt.Revision != run.Revision {
		return nil, receipt, invalid
	}
	var result map[string]json.RawMessage
	if json.Unmarshal(raw, &result) != nil {
		return nil, receipt, invalid
	}
	for _, key := range []string{"serial_artifact_id", "report_artifact_id"} {
		if result[key] == nil {
			continue
		}
		var id string
		if json.Unmarshal(result[key], &id) != nil || !artifactID.MatchString(id) {
			return nil, receipt, invalid
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM transfer_artifacts
			WHERE id=? AND task_id=? AND serial=? AND direction='download' AND state='available')`,
			id, taskID, serial).Scan(&exists); err != nil {
			return nil, receipt, err
		}
		if !exists {
			return nil, receipt, invalid
		}
	}
	return result, receipt, nil
}

func (run shellCaseRunBinding) follows(round, step int) bool {
	if run.Stopped || run.Pending || round < 1 || round > 10000 || run.Rounds > 0 && round > run.Rounds ||
		step < 1 || step > run.Steps {
		return false
	}
	return run.Round == round && step == run.Step+1 ||
		round == run.Round+1 && step == 1 && (run.Round == 0 || run.Step == run.Steps)
}

func (run shellCaseRunBinding) dispatchMatches(receipt shellCaseReceipt, taskID, port, connection string) bool {
	if receipt.Round == nil || receipt.ADB == nil || receipt.ADB.Round != *receipt.Round ||
		receipt.ADB.Port != port || receipt.ADB.Window.Connection != connection || receipt.ADB.Window.Offset < 0 ||
		receipt.ADB.Transport == "" || receipt.ADB.Command == "" {
		return false
	}
	unit := fmt.Sprintf("decklab-case-%s-%d", taskID, *receipt.Round)
	if !run.Script {
		unit += fmt.Sprintf("-%d", receipt.Step)
	}
	return unit == receipt.Service
}

func (receipt shellCaseReceipt) dispatchDigest() string {
	if receipt.ADB == nil {
		return ""
	}
	adb := receipt.ADB
	fields := []any{adb.Command, adb.Port, adb.Round, adb.Transport, adb.Window.Connection, adb.Window.Offset}
	if adb.RTCBoot != "" {
		fields = append(fields, adb.RTCBoot)
	}
	if adb.RebootBoot != "" || adb.RebootMedia != nil {
		fields = append(fields, adb.RebootBoot, adb.RebootMedia)
	}
	data, _ := json.Marshal(fields)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func changeShellCaseRun(ctx context.Context, db *sql.Conn, req boardTransition) (bool, error) {
	invalid := &QueueFailure{400, "invalid shell case transition"}
	changed := &QueueFailure{409, "task changed before dispatch"}
	if !taskReceiptID.MatchString(req.TaskID) || req.Outcome != "" || req.ArtifactID != "" ||
		(req.Event != "issue" && req.Proof != nil) ||
		(req.Event != "fail" && (req.Error != "" || req.Cancelled || req.Entered)) ||
		utf8.RuneCountInString(req.Error) > 2048 {
		return false, invalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
		var state, serial, connection, actor, client, metadata string
		var cancelled bool
		var saved sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT t.state,x.serial,x.connection_id,t.actor,t.client_id,t.cancel_requested,
			t.result,d.document FROM tasks t JOIN `+boardSingleTarget+` JOIN flash_details d ON d.task_id=t.id
			WHERE t.id=? AND t.kind=?`, req.TaskID, shellBoardTask).
			Scan(&state, &serial, &connection, &actor, &client, &cancelled, &saved, &metadata)
		if errors.Is(err, sql.ErrNoRows) {
			return false, &QueueFailure{404, "task not found"}
		}
		if err != nil {
			return false, err
		}
		var binding boardTaskBinding
		if json.Unmarshal([]byte(metadata), &binding) != nil || !binding.valid(serial, shellBoardTask) {
			return false, changed
		}
		if state != "running" && !(state == "queued" && req.Event == "fail") {
			return false, changed
		}
		run := binding.CaseRun
		isRTC, isReboot := run.ID == rtcWakeCaseID, run.ID == rebootCaseID
		if isReboot && run.Reboot != nil {
			connection = run.Reboot.Connection
		}
		result, err := readJournalResult(saved)
		if err != nil {
			return false, err
		}
		var receipt shellCaseReceipt
		outcome := journalOutcome(result)
		if req.Result != nil {
			result, receipt, err = readShellCaseSnapshot(ctx, tx, req.TaskID, serial, run, req.Result)
			if err != nil {
				return false, err
			}
			if run.Pending && receipt.dispatchDigest() != run.Receipt {
				return false, changed
			}
		}
		now := desktopJournalTime()
		switch req.Event {
		case "issue":
			if cancelled {
				return false, &QueueFailure{409, "task cancelled"}
			}
			step := max(receipt.Step, 1)
			if req.Progress != nil || !run.dispatchMatches(receipt, req.TaskID, binding.USBPort, connection) ||
				receipt.ADB.State != "running" || !run.follows(*receipt.Round, step) {
				return false, changed
			}
			if isRTC && (!rtcBootID.MatchString(receipt.ADB.RTCBoot) ||
				run.RTCBoot != "" && run.RTCBoot != receipt.ADB.RTCBoot || receipt.RTC != nil) {
				return false, changed
			}
			if !isRTC && receipt.ADB.RTCBoot != "" {
				return false, invalid
			}
			if isReboot {
				if receipt.Reboot != nil || !rtcBootID.MatchString(receipt.ADB.RebootBoot) ||
					receipt.ADB.RebootMedia == nil || !receipt.ADB.RebootMedia.valid() ||
					run.Reboot != nil && (run.Reboot.BootID != receipt.ADB.RebootBoot || run.Reboot.Media != *receipt.ADB.RebootMedia) {
					return false, changed
				}
				run.Reboot = &rebootBinding{BootID: receipt.ADB.RebootBoot, Media: *receipt.ADB.RebootMedia,
					Connection: connection, IssuedAt: now}
			} else if receipt.ADB.RebootBoot != "" || receipt.ADB.RebootMedia != nil {
				return false, invalid
			}
			if req.Proof == nil && binding.LeaseID != "" || req.Proof != nil &&
				(req.Proof.ID != binding.LeaseID || req.Proof.Generation != binding.LeaseRevision) {
				return false, &QueueFailure{423, "board execution lease no longer matches the accepted task"}
			}
			if err := boardValidateTarget(ctx, tx, serial, connection); err != nil {
				return false, err
			}
			if err := checkLinkPaths(ctx, tx, serial, linkTaskPaths(shellBoardTask)...); err != nil {
				return false, err
			}
			if err := checkControlLease(ctx, tx, serial, actor, client, req.Proof, now); err != nil {
				return false, err
			}
			for _, resource := range boardResources(serial, binding.USBPort) {
				var held int
				err := tx.QueryRowContext(ctx, `SELECT 1 FROM flash_resource_holds
					WHERE task_id=? AND resource=? AND state='active'`, req.TaskID, resource).Scan(&held)
				if errors.Is(err, sql.ErrNoRows) {
					return false, &QueueFailure{423, "board task no longer owns both resources"}
				}
				if err != nil {
					return false, err
				}
			}
			binding.Issued = true
			run.Round, run.Step, run.Pending, outcome = *receipt.Round, step, true, "issued"
			run.Receipt = receipt.dispatchDigest()
			run.RTCBoot = receipt.ADB.RTCBoot
		case "observed":
			if req.Progress != nil || !run.Pending || !run.dispatchMatches(receipt, req.TaskID, binding.USBPort, connection) ||
				*receipt.Round != run.Round || max(receipt.Step, 1) != run.Step || receipt.ADB.State == "running" {
				return false, changed
			}
			if isRTC && receipt.ADB.State != "rejected" && !receipt.RTC.confirmed(serial, run.RTCBoot) {
				return false, changed
			}
			if isReboot && receipt.ADB.State != "rejected" {
				confirmed, err := confirmReboot(ctx, tx, run.Reboot, receipt.Reboot, serial, binding.USBPort, now)
				if err != nil {
					return false, err
				}
				if !confirmed {
					return false, changed
				}
			}
			run.Pending, outcome = false, "observed"
			if (receipt.ADB.State == "rejected" || isRTC && receipt.RTC.Preflight) && run.Round == 1 && run.Step == 1 {
				outcome = "not-issued"
			}
		case "update":
			if (req.Result == nil) == (req.Progress == nil) {
				return false, invalid
			}
			if req.Progress != nil {
				p := bytes.TrimSpace(req.Progress)
				if len(p) == 0 || len(p) > 4096 || p[0] != '{' || !json.Valid(p) {
					return false, invalid
				}
				_, err := tx.ExecContext(ctx, "UPDATE tasks SET progress=?,updated=? WHERE id=?", string(p), now, req.TaskID)
				return err == nil, err
			}
		case "cleanup":
			if req.Result != nil || req.Progress != nil || run.Stopped {
				return false, changed
			}
			run.Stopped = true
			binding.RecoveryRequired = run.Pending
		case "complete":
			if req.Result == nil || req.Progress != nil || !run.Stopped || run.Pending || outcome != "observed" {
				return false, changed
			}
			state = "completed"
		case "fail":
			if req.Result != nil || req.Progress != nil {
				return false, invalid
			}
			state = "failed"
			if req.Cancelled {
				state = "cancelled"
			}
			if run.Pending {
				outcome = "unknown"
				binding.RecoveryRequired = true
			}
		default:
			return false, invalid
		}
		result["_task_outcome"] = json.RawMessage(strconv.Quote(outcome))
		if run.Pending || run.Stopped || state == "failed" || state == "cancelled" {
			result["cleanup_confirmed"] = json.RawMessage(strconv.FormatBool(!run.Pending))
		} else {
			delete(result, "cleanup_confirmed")
		}
		payload, err := json.Marshal(result)
		if err != nil {
			return false, err
		}
		data, err := json.Marshal(binding)
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", string(data), req.TaskID); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state=?,result=?,error=?,updated=? WHERE id=?",
			state, string(payload), boardRecordedError(req.Error, req.Cancelled), now, req.TaskID); err != nil {
			return false, err
		}
		if state != "running" {
			if err := finishBoardHolds(ctx, tx, req.TaskID, now, !run.Pending); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}
