package stationapi

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDirectory(t *testing.T) {
	const raw = `{"server_time":9.5,"usb_serial_warnings":[],"registry_degraded":true,"devices":[
 {"key":"a","serial":"A","connection_id":"first","alive":true,"by_path":"wire","port_alias":"Straße","port_addressable":false,
  "links":{"uart":{"state":"ok","detail":"extra"},"absent":{},"invalid":1},"counter":9007199254740993},
 {"key":"b","alive":false,"by_path":"old","port_alias":"STRASSE"},
 {"key":"c","alive":true,"by_path":"other","port_alias":"strasse"},
 {"key":"d","alive":true,"port_alias":"STRASSE"}]}`
	data, err := Decode([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		selector string
		keys     string
	}{
		{"", "abcd"}, {"a", "a"}, {"A", "a"}, {"first", "a"}, {"b", "b"}, {"none", ""},
		{"PoRt: STRASSE ", "ac"}, {"port:Straße", "ac"}, {"port:", ""}, {"port:   ", ""},
	} {
		for _, compact := range []bool{false, true} {
			result, err := Directory(data, DirectoryOptions{Device: tc.selector, Compact: compact})
			if err != nil {
				t.Fatal(err)
			}
			if result["registry_degraded"] != true || result["server_time"] != json.Number("9.5") {
				t.Fatal(result)
			}
			if _, ok := result["usb_serial_warnings"]; ok == compact {
				t.Fatal(result)
			}
			keys := ""
			for _, item := range result["devices"].([]any) {
				row := item.(Object)
				keys += row["key"].(string)
				if row["key"] != "a" {
					continue
				}
				if row["port_addressable"] != false {
					t.Fatal(row)
				}
				if compact {
					if row["counter"] != nil || row["by_path"] != nil || !reflect.DeepEqual(row["links"], Object{"uart": "ok", "absent": ""}) {
						t.Fatal(row)
					}
				} else if row["counter"] != json.Number("9007199254740993") {
					t.Fatal(row)
				}
			}
			if keys != tc.keys {
				t.Fatalf("%q compact=%t: %q", tc.selector, compact, keys)
			}
		}
	}
	if len(data["devices"].([]any)) != 4 {
		t.Error("mutated source")
	}
}

func TestEmptyDirectory(t *testing.T) {
	for _, flag := range []any{false, true, nil, 1} {
		result, err := Directory(Object{"registry_degraded": flag}, DirectoryOptions{Compact: true})
		if err != nil || !reflect.DeepEqual(result["devices"], []any{}) {
			t.Fatal(err, result)
		}
		_, want := flag.(bool)
		if v, ok := result["registry_degraded"]; ok != want || ok && v != flag {
			t.Error(result)
		}
	}
	for _, s := range []string{"null", "[]", "{} {}", "broken"} {
		if _, err := Decode([]byte(s)); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
}
