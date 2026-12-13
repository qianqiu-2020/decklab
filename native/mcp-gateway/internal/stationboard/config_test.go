package stationboard

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func hardware(c object) object { return object{"boards": object{"SERIAL": object{"control": c}}} }
func TestManagedBoardMappingRules(t *testing.T) {
	credentials := filepath.Join(t.TempDir(), "private.json")
	bmc := object{"provider": "bmc", "url": "https://example.test/", "board": "node", "module_index": 0, "usb_port": "1-1", "observe_only": true, "credentials_file": credentials}
	red := object{"provider": "redfish", "url": "https://example.test", "system_id": "1", "processor_id": "processor", "processor_serial_number": "demo-cpu-1", "actions": []any{"power-on"}, "credentials_file": credentials}
	for _, cfg := range []object{bmc, red} {
		if e := Validate(hardware(cfg)); e != nil {
			t.Fatal(e)
		}
		doc := hardware(cfg)
		doc["boards"].(object)["SECOND"] = object{"control": cfg}
		if Validate(doc) == nil {
			t.Fatal("duplicate mapping accepted")
		}
	}
	for _, edit := range []object{{"allow_agent": true}, {"actions": []any{"reset"}}, {"timeout": true}, {"credentials_file": "relative"}, {"url": "https://example.test/path"}, {"url": "https://example.test:65536"}, {"module_index": -1}, {"unknown": true}} {
		cfg := maps.Clone(bmc)
		maps.Copy(cfg, edit)
		if Validate(hardware(cfg)) == nil {
			t.Fatal("invalid BMC mapping accepted")
		}
	}
	for _, edit := range []object{{"url": "http://example.test"}, {"system_uuid": ""}, {"processor_serial_number": "unknown"}, {"processor_serial_number": "processor"}, {"actions": []any{"power-on", "power-on"}}, {"actions": []any{"wake"}}, {"timeout": 61}} {
		cfg := maps.Clone(red)
		maps.Copy(cfg, edit)
		if Validate(hardware(cfg)) == nil {
			t.Fatal("invalid Redfish mapping accepted")
		}
	}
	doc := hardware(bmc)
	doc["home_assistant"] = object{"https://example.test": object{"slots": object{"test/0": object{"serial": "SERIAL", "entities": object{"reset": "example"}}}}}
	if Validate(doc) == nil {
		t.Fatal("observation-only board given a control route")
	}
}
func TestManagedBoardCredentials(t *testing.T) {
	c := Control{Credentials: filepath.Join(t.TempDir(), "credentials.json")}
	for _, data := range []string{`{"username":"x","password":"a","password":"b"}`, `{"username":"x","password":"a","extra":1}`, `{"username":"x","password":""}`} {
		if e := os.WriteFile(c.Credentials, []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
		if _, _, e := c.credentials(); e != ErrCredentials {
			t.Fatal("invalid private file accepted")
		}
	}
	if runtime.GOOS != "windows" {
		if e := os.WriteFile(c.Credentials, []byte(`{"username":"fixture","password":"fixture"}`), 0600); e != nil {
			t.Fatal(e)
		}
		if e := os.Chmod(c.Credentials, 0644); e != nil {
			t.Fatal(e)
		}
		if _, _, e := c.credentials(); e != ErrCredentials {
			t.Fatal("public credentials accepted")
		}
		if e := os.Chmod(c.Credentials, 0600); e != nil {
			t.Fatal(e)
		}
		if e := os.Symlink(c.Credentials, c.Credentials+".link"); e != nil {
			t.Fatal(e)
		}
		c.Credentials += ".link"
		if _, _, e := c.credentials(); e != ErrCredentials {
			t.Fatal("credential symlink followed")
		}
	}
}
func TestManagedBoardRelayCollisions(t *testing.T) {
	relay := object{"provider": "serial-relay", "slot": 1, "port": "COM21", "actions": object{"reset": true}}
	for _, edit := range []object{{"port": "com21"}, {"slot": 2, "serial": object{"parity": "E"}}, {"slot": 2, "serial": object{"baud": false}}, {"actions": object{"reset": 1}}} {
		doc := hardware(relay)
		other := maps.Clone(relay)
		maps.Copy(other, edit)
		doc["boards"].(object)["SECOND"] = object{"control": other}
		if Validate(doc) == nil {
			t.Fatal("invalid shared bus accepted")
		}
	}
}
