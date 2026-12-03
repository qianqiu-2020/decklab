package redfish

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

var errObject = errors.New("invalid Redfish JSON object")

func objectJSON(raw []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, err := jsonValue(decoder, 0)
	if err != nil {
		return nil, err
	}
	object, ok := value.(map[string]any)
	if _, trailing := decoder.Token(); !ok || trailing != io.EOF {
		return nil, errObject
	}
	return object, nil
}

func jsonValue(decoder *json.Decoder, depth int) (any, error) {
	if depth >= 1000 {
		return nil, errObject
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		object := make(map[string]any)
		for decoder.More() {
			token, err := decoder.Token()
			key, valid := token.(string)
			if _, duplicate := object[key]; err != nil || !valid || duplicate {
				return nil, errObject
			}
			value, err := jsonValue(decoder, depth+1)
			if err != nil {
				return nil, err
			}
			object[key] = value
		}
		_, err := decoder.Token()
		return object, err
	case json.Delim('['):
		list := make([]any, 0)
		for decoder.More() {
			value, err := jsonValue(decoder, depth+1)
			if err != nil {
				return nil, err
			}
			list = append(list, value)
		}
		_, err := decoder.Token()
		return list, err
	default:
		return token, nil
	}
}
