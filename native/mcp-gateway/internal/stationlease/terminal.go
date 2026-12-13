package stationlease

import (
	"encoding/json"
	"errors"
)

type terminalController struct {
	Actor  string `json:"actor"`
	Client string `json:"client_id"`
}

type terminalControlRequest struct {
	Action   string              `json:"action"`
	Target   terminalController  `json:"target"`
	Current  *terminalController `json:"controller"`
	ReturnTo *terminalController `json:"return_controller"`
	Revision int64               `json:"revision"`
	Expected *int64              `json:"expected_revision"`
	Takeover bool                `json:"takeover"`
	Closed   bool                `json:"closed"`
}

func terminalControl(req terminalControlRequest) (string, error) {
	sameController := req.Current != nil && *req.Current == req.Target
	if req.Expected != nil && *req.Expected != req.Revision {
		return "denied", nil
	}
	switch req.Action {
	case "release":
		if req.Closed || req.Expected == nil || !sameController {
			return "denied", nil
		}
		return "release", nil
	case "control":
		if sameController {
			return "keep", nil
		}
		if req.Current != nil && !req.Takeover {
			return "denied", nil
		}
		if req.Takeover {
			if req.ReturnTo != nil && *req.ReturnTo == req.Target {
				return "clear-return", nil
			}
			if req.ReturnTo == nil && req.Current != nil &&
				(req.Current.Actor != "web" || req.Current.Client != "") {
				return "remember-current", nil
			}
		}
		return "change", nil
	default:
		return "", errors.New("invalid terminal control action")
	}
}

// EvaluateTerminalControl plans a change while the collector holds its session lock.
func EvaluateTerminalControl(payload json.RawMessage) ([]byte, error) {
	var req terminalControlRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, errors.New("invalid terminal control request")
	}
	code, err := terminalControl(req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(decision{Code: code})
}

type Controller = terminalController
type ControlRequest = terminalControlRequest

func DecideControl(q ControlRequest) (string, error) { return terminalControl(q) }
