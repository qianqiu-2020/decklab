// Package stationtask decides a collector task's lifecycle and physical outcome.
// The collector applies decisions to its original SQLite journal under lock.
package stationtask

import (
	"encoding/json"
	"errors"
)

type request struct {
	Event            string             `json:"event"`
	Kind             string             `json:"kind"`
	State            string             `json:"state"`
	Outcome          string             `json:"outcome"`
	TracksOutcome    bool               `json:"tracks_outcome"`
	Cancelled        bool               `json:"cancelled"`
	CleanupConfirmed *bool              `json:"cleanup_confirmed"`
	Entered          bool               `json:"entered"`
	Admission        *admissionSnapshot `json:"admission"`
}

type decision struct {
	State   string `json:"state"`
	Outcome string `json:"outcome"`
	Hold    string `json:"hold"`
}

func decide(req request) (decision, error) {
	result := decision{Outcome: req.Outcome, Hold: "keep"}
	usbOrSSH := req.Kind == "adb-command" || req.Kind == "ssh-command"
	cleanupConfirmed := req.CleanupConfirmed != nil && *req.CleanupConfirmed
	switch req.Outcome {
	case "":
		result.Outcome = "unknown"
	case "not-issued", "issued", "acknowledged", "observed", "verified", "unknown":
	default:
		return decision{}, errors.New("invalid task outcome")
	}
	switch req.Event {
	case "begin", "complete", "fail":
		if req.State != "queued" && req.State != "running" {
			return decision{}, errors.New("task is not active")
		}
	case "restart":
		if req.State != "queued" && req.State != "running" && req.State != "interrupted" {
			return decision{}, errors.New("task cannot be recovered")
		}
	case "cleanup":
	default:
		return decision{}, errors.New("unknown task policy event")
	}
	switch req.Event {
	case "begin":
		result.State = "running"
		if !req.TracksOutcome {
			result.Outcome = "issued"
		}
	case "complete":
		result.State = "completed"
		if req.Outcome == "issued" {
			result.Outcome = "acknowledged"
		}
	case "fail":
		result.State = "failed"
		if req.Cancelled {
			result.State = "cancelled"
		}
		if !req.Entered || req.Outcome == "not-issued" {
			result.Outcome = "not-issued"
		} else {
			result.Outcome = "unknown"
		}
	case "restart":
		result.State = "interrupted"
		if req.Outcome != "not-issued" && !((usbOrSSH || req.Kind == "serial-command") && cleanupConfirmed) {
			result.Outcome = "unknown"
		}
		if usbOrSSH && (cleanupConfirmed || result.Outcome == "not-issued") {
			result.Hold = "release"
		} else if req.Kind == "serial-command" && req.CleanupConfirmed != nil && !*req.CleanupConfirmed {
			result.Hold = "restore"
		}
	case "cleanup":
		if !req.Entered || (usbOrSSH && req.Outcome == "not-issued") {
			result.Hold = "release"
		}
	}
	return result, nil
}

// Evaluate consumes a bounded task snapshot from the collector. It does not
// run adapters, inspect their output, or keep a second task journal.
func Evaluate(payload json.RawMessage) ([]byte, error) {
	var req request
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, errors.New("invalid task policy snapshot")
	}
	if req.Event == "admit" {
		if req.Admission == nil {
			return nil, errors.New("missing task admission snapshot")
		}
		result, err := admit(*req.Admission)
		if err != nil {
			return nil, err
		}
		return json.Marshal(result)
	}
	result, err := decide(req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}
