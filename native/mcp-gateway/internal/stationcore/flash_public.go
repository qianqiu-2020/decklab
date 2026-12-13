//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"encoding/json"
	"errors"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/strictjson"
)

func publicFlash(value any, requestID *string) (object, error) {
	details, ok := stationflash.Public(value).(object)
	if !ok || details == nil {
		return nil, errors.New("invalid flash task details")
	}
	if requestID != nil {
		details["request_id"] = *requestID
	}
	return details, nil
}

// Only project a detached HTTP response. The registry also serializes
// receipts for internal use, including recovery and uncertain-write replay.
// Lists and nested image preparation tasks can already be json.RawMessage.
func marshalHTTPResponse(value object) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil || !bytes.Contains(raw, []byte(`"flash":`)) {
		return raw, err
	}
	body, err := strictjson.Decode(raw)
	if err != nil {
		return nil, err
	}
	if err = projectFlashTasks(body); err != nil {
		return nil, err
	}
	return json.Marshal(body)
}

func projectFlashTasks(value any) error {
	switch v := value.(type) {
	case object:
		if flash, has := v["flash"]; has && v["id"] != nil && v["kind"] != nil && v["state"] != nil && v["actor"] != nil {
			var requestID *string
			if id, ok := v["request_id"].(string); ok {
				requestID = &id
			}
			details, err := publicFlash(flash, requestID)
			if err != nil {
				return err
			}
			v["flash"] = details
		}
		for _, item := range v {
			if err := projectFlashTasks(item); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range v {
			if err := projectFlashTasks(item); err != nil {
				return err
			}
		}
	}
	return nil
}
