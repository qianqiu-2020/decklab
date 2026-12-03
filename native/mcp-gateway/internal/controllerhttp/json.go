package controllerhttp

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf16"
	"unicode/utf8"
)

var errObject = errors.New("invalid controller JSON object")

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

// Older controller clients used Python's JSON bytes decoder, which detects
// UTF-16 and UTF-32 as well as UTF-8 before parsing the same JSON grammar.
func legacyJSONUTF8(raw []byte) ([]byte, error) {
	if len(raw) >= 4 {
		switch {
		case bytes.Equal(raw[:4], []byte{0, 0, 0xfe, 0xff}):
			return utf32JSON(raw[4:], binary.BigEndian)
		case bytes.Equal(raw[:4], []byte{0xff, 0xfe, 0, 0}):
			return utf32JSON(raw[4:], binary.LittleEndian)
		case raw[0] == 0 && raw[1] == 0 && raw[2] == 0:
			return utf32JSON(raw, binary.BigEndian)
		case raw[1] == 0 && raw[2] == 0 && raw[3] == 0:
			return utf32JSON(raw, binary.LittleEndian)
		}
	}
	if len(raw) >= 2 {
		switch {
		case raw[0] == 0xfe && raw[1] == 0xff:
			return utf16JSON(raw[2:], binary.BigEndian)
		case raw[0] == 0xff && raw[1] == 0xfe:
			return utf16JSON(raw[2:], binary.LittleEndian)
		case raw[0] == 0:
			return utf16JSON(raw, binary.BigEndian)
		case raw[1] == 0:
			return utf16JSON(raw, binary.LittleEndian)
		}
	}
	return jsonUTF8Only(raw)
}

func jsonUTF8Only(raw []byte) ([]byte, error) {
	if !utf8.Valid(raw) {
		return nil, errObject
	}
	return bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}), nil
}

func utf16JSON(raw []byte, order binary.ByteOrder) ([]byte, error) {
	if len(raw)%2 != 0 {
		return nil, errObject
	}
	units := make([]uint16, len(raw)/2)
	for index := range units {
		units[index] = order.Uint16(raw[index*2:])
	}
	return []byte(string(utf16.Decode(units))), nil
}

func utf32JSON(raw []byte, order binary.ByteOrder) ([]byte, error) {
	if len(raw)%4 != 0 {
		return nil, errObject
	}
	out := make([]byte, 0, len(raw)/4)
	for index := 0; index < len(raw); index += 4 {
		value := order.Uint32(raw[index:])
		if value > utf8.MaxRune {
			return nil, errObject
		}
		out = utf8.AppendRune(out, rune(value))
	}
	return out, nil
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
