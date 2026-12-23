package stationtask

import "strings"

type recoveryHold struct {
	Resource string `json:"resource"`
	State    string `json:"state"`
}

type operationRecovery struct {
	Updated         float64  `json:"updated"`
	ExpectedUpdated *float64 `json:"expected_updated"`
	PreviousUpdated *float64 `json:"previous_updated"`
	SameReason      bool     `json:"same_reason"`
	NeedsCleanup    bool     `json:"needs_cleanup"`
	Download        bool     `json:"controlled_download,omitempty"`
	SlotControl     bool     `json:"slot_control"`
	PendingIdentify bool     `json:"pending_identify,omitempty"`
	ManagedPort     bool     `json:"managed_port,omitempty"`
	SerialRescue    bool     `json:"serial_rescue,omitempty"`
}

type flashRecovery struct {
	Attempt         string   `json:"attempt"`
	ExpectedAttempt string   `json:"expected_attempt"`
	PreviousAttempt string   `json:"previous_attempt"`
	Claims          []string `json:"claims"`
	ArtifactService bool     `json:"artifact_service"`
	AuditTargets    []string `json:"audit_targets"`
}

type recoverySnapshot struct {
	Kind         string             `json:"kind"`
	State        string             `json:"state"`
	WorkerActive bool               `json:"worker_active"`
	Holds        []recoveryHold     `json:"holds"`
	Operation    *operationRecovery `json:"operation"`
	Flash        *flashRecovery     `json:"flash"`
}

type recoveryPlan struct {
	Action    string   `json:"action"`
	Resources []string `json:"resources,omitempty"`
	Claims    []string `json:"claims,omitempty"`
	Audit     []string `json:"audit,omitempty"`
}

func terminalForRecovery(state string) bool {
	switch state {
	case "failed", "cancelled", "interrupted", "completed":
		return true
	default:
		return false
	}
}

func sameRevision(a, b *float64) bool {
	return a != nil && b != nil && *a == *b
}

func planRecovery(row recoverySnapshot) recoveryPlan {
	plan := recoveryPlan{Action: "release"}
	switch {
	case row.Operation != nil && row.Flash == nil:
		operation := row.Operation
		if operation.SameReason && sameRevision(operation.PreviousUpdated, operation.ExpectedUpdated) {
			return recoveryPlan{Action: "replay"}
		}
		if row.WorkerActive || !terminalForRecovery(row.State) || !sameRevision(&operation.Updated, operation.ExpectedUpdated) {
			return recoveryPlan{Action: "changed"}
		}
		remote := row.Kind == adbBoardTask || row.Kind == sshBoardTask || row.Kind == shellBoardTask
		if !operation.NeedsCleanup || !(remote || row.Kind == "serial-command" || row.Kind == sshEnableKind || strings.HasPrefix(row.Kind, "hardware-") ||
			terminalOpenTaskKind(row.Kind) || row.Kind == uartIdentifyKind && operation.PendingIdentify ||
			row.Kind == serialRescueKind && operation.SerialRescue) {
			return recoveryPlan{Action: "missing"}
		}
		if len(row.Holds) == 0 {
			return recoveryPlan{Action: "unready"}
		}
		for _, hold := range row.Holds {
			board := strings.HasPrefix(hold.Resource, "board:")
			channel := "channel:" + strings.TrimSuffix(row.Kind, "-command") + ":"
			lease, serial, split := strings.Cut(strings.TrimPrefix(hold.Resource, channel), ":")
			scoped := (remoteBoardCommand(row.Kind) || row.Kind == serialBoardTask) && strings.HasPrefix(hold.Resource, channel) &&
				split && boardLeaseID.MatchString(lease) && serial != ""
			download := row.Kind == controlDownloadKind && operation.Download &&
				(strings.HasPrefix(hold.Resource, "flash-target:") || strings.HasPrefix(hold.Resource, "flash-usb:local:"))
			// A direct reset of an unassigned slot holds only the physical
			// slot and controller connection. It has no USB probe to recover.
			control := strings.HasPrefix(hold.Resource, "control-slot:") || strings.HasPrefix(hold.Resource, "control-uart:")
			slot := operation.SlotControl && (row.Kind == "hardware-reset" && control ||
				row.Kind == controlDownloadKind && (control || strings.HasPrefix(hold.Resource, "flash-target:") ||
					strings.HasPrefix(hold.Resource, "flash-usb:local:")))
			probe := (pendingUARTTaskKind(row.Kind) && operation.PendingIdentify || operation.ManagedPort && (row.Kind == serialBoardTask || controlTaskKind(row.Kind))) &&
				(strings.HasPrefix(hold.Resource, "control-uart:") || strings.HasPrefix(hold.Resource, "probe-uart:"))
			slotReset := row.Kind == uartIdentifyKind && operation.PendingIdentify &&
				strings.HasPrefix(hold.Resource, "control-slot:")
			serialRescue := row.Kind == serialRescueKind && operation.SerialRescue &&
				(strings.HasPrefix(hold.Resource, "control-uart:") || strings.HasPrefix(hold.Resource, "probe-uart:") ||
					strings.HasPrefix(hold.Resource, "flash-usb:local:"))
			if hold.State != "recovery" || !(board || scoped || (remote || row.Kind == sshEnableKind) && strings.HasPrefix(hold.Resource, "board-test-usb:") || download || slot || probe || slotReset || serialRescue) {
				return recoveryPlan{Action: "unready"}
			}
			if board {
				plan.Audit = append(plan.Audit, strings.TrimPrefix(hold.Resource, "board:"))
			} else if scoped {
				plan.Audit = append(plan.Audit, serial)
			}
		}
	case row.Flash != nil && row.Operation == nil:
		flash := row.Flash
		switch row.Kind {
		case "flash", "flash-inspect", "image-prepare", "ram-boot", "board-test", "team-plan":
		default:
			return recoveryPlan{Action: "changed"}
		}
		if flash.ExpectedAttempt == "" || flash.Attempt != flash.ExpectedAttempt {
			return recoveryPlan{Action: "changed"}
		}
		if row.WorkerActive || !terminalForRecovery(row.State) {
			return recoveryPlan{Action: "active"}
		}
		if len(row.Holds) == 0 {
			if flash.PreviousAttempt == flash.ExpectedAttempt {
				return recoveryPlan{Action: "replay"}
			}
			return recoveryPlan{Action: "missing"}
		}
		for _, hold := range row.Holds {
			if hold.State != "recovery" {
				return recoveryPlan{Action: "unready"}
			}
		}
		if len(flash.Claims) != 0 && !flash.ArtifactService {
			return recoveryPlan{Action: "artifact-service"}
		}
		plan.Claims, plan.Audit = flash.Claims, flash.AuditTargets
	default:
		return recoveryPlan{Action: "invalid"}
	}
	for _, hold := range row.Holds {
		plan.Resources = append(plan.Resources, hold.Resource)
	}
	return plan
}
