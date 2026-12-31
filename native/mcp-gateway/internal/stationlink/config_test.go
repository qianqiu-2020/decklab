package stationlink

import (
	"encoding/json"
	"errors"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

var fixtureExecutable string

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	// A developer's umask can make the go test executable group-writable.
	// Never loosen the loader or change the mode of an external executable.
	if trustedProgram(exe) == nil {
		dir, err := os.MkdirTemp("", "channel-test-")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		buf, err := os.ReadFile(exe)
		if err != nil {
			panic(err)
		}
		exe = filepath.Join(dir, filepath.Base(exe))
		if err := os.WriteFile(exe, buf, 0700); err != nil {
			panic(err)
		}
	}
	fixtureExecutable = exe
	return m.Run()
}

func fixture(t *testing.T, mode string) object {
	t.Helper()
	return object{
		"id": "debug", "label": "调试器", "type": "debug", "protocol": "rsp", "resource": "probe-1",
		"mode": "exclusive", "binding": "auto", "board_policy": "respect", "display": "device",
		"conflicts": []string{"control", "flash"},
		"argv":      []string{fixtureExecutable, "-test.run=^TestAdapterProcess$", "--", "channel-fixture", mode},
		"actions": []object{
			{"id": "status", "label": "状态"},
			{"id": "sample", "label": "采样", "params": object{
				"index": object{"type": "integer", "min": 0, "max": 7, "required": true},
				"wait":  object{"type": "boolean"},
				"unit":  object{"type": "string", "enum": []string{"V", "mV"}},
			}},
		},
	}
}

func writeDoc(t *testing.T, doc any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "channels.json")
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadRows(t *testing.T, rows ...object) ([]Spec, error) {
	t.Helper()
	return Load(writeDoc(t, object{"version": 1, "channels": rows}))
}

func mustLoad(t *testing.T, row object) Spec {
	t.Helper()
	specs, err := loadRows(t, row)
	if err != nil || len(specs) != 1 {
		t.Fatalf("load channel: %v", err)
	}
	return specs[0]
}

func TestLocalConfig(t *testing.T) {
	if rows, err := Load(""); err != nil || len(rows) != 0 {
		t.Fatal("empty path must disable drivers")
	}
	if _, err := Load("channels.json"); !errors.Is(err, ErrConfig) {
		t.Fatal("relative config accepted")
	}
	path := writeDoc(t, object{"version": 1, "channels": []any{}})
	if rows, err := Load(path); err != nil || len(rows) != 0 {
		t.Fatal("empty config rejected")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); !errors.Is(err, ErrConfig) {
			t.Fatal("nonprivate config accepted")
		}
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, path+".link"); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path + ".link"); !errors.Is(err, ErrConfig) {
			t.Fatal("config symlink accepted")
		}
	}
	for _, raw := range []string{
		`{"version":1,"channels":[],"channels":[]}`, `{"version":1,"channels":[],"other":1}`,
		`{"version":2,"channels":[]}`, `{"version":1,"channels":null}`, `{"version":1,"channels":[]}{}`,
	} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); !errors.Is(err, ErrConfig) {
			t.Errorf("accepted %s", raw)
		}
	}
	row := fixture(t, "ok")
	s := mustLoad(t, row)
	if s.AllowAgent || !regexp.MustCompile("^[0-9a-f]{64}$").MatchString(s.Revision) || mustLoad(t, row).Revision != s.Revision {
		t.Fatal("default authorization or revision changed")
	}
	raw, _ := json.Marshal(s)
	if strings.Contains(string(raw), "channel-fixture") || strings.Contains(string(raw), "argv") {
		t.Fatal("private launch arguments exposed")
	}
	if mustLoad(t, fixture(t, "alternate")).Revision == s.Revision {
		t.Fatal("changed driver not included in the revision")
	}
}

func TestRejectInvalidChannels(t *testing.T) {
	for _, edit := range []object{
		{"id": "adb"}, {"id": "0driver"}, {"id": "unsupported/path"}, {"revision": "fake"},
		{"allow_agent": "true"}, {"label": "control\nline"}, {"type": nil}, {"protocol": 2},
		{"serial": "BOARD"}, {"binding": "manual", "serial": "unknown"}, {"binding": "standalone"},
		{"binding": "standalone", "display": "station"}, {"board_policy": "allow"}, {"mode": "public"},
		{"display": "other"}, {"resource": "probe/unstable"}, {"resource": "Probe-1"}, {"resource": "serial"},
		{"conflicts": []string{"missing"}}, {"conflicts": []string{"debug"}}, {"conflicts": []string{"flash", "flash"}},
		{"argv": []string{"relative"}}, {"argv": []string{t.TempDir()}}, {"argv": []string{}},
		{"actions": []object{}}, {"timeout_ms": 1}, {"timeout_ms": 60001},
	} {
		m := fixture(t, "ok")
		maps.Copy(m, edit)
		if _, err := loadRows(t, m); !errors.Is(err, ErrConfig) {
			t.Errorf("accepted invalid config: %v", edit)
		}
	}
	for _, param := range []object{
		{"type": "string"}, {"type": "integer", "max": 4}, {"type": "integer", "min": 6, "max": 2},
		{"type": "integer", "min": 0, "max": maxInteger + 1}, {"type": "boolean", "max": 2},
		{"type": "string", "enum": []string{"a", "a"}}, {"type": "string", "enum": []string{"a b"}},
		{"type": "boolean", "required": 1}, {"type": "object"},
	} {
		row := fixture(t, "ok")
		row["actions"] = []object{{"id": "a", "label": "A", "params": object{"i": param}}}
		if _, err := loadRows(t, row); !errors.Is(err, ErrConfig) {
			t.Errorf("unsafe parameter declaration: %v", param)
		}
	}
}

func TestProgramReplacementRequiresReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "adapter.exe")
	if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	row := fixture(t, "ok")
	row["argv"].([]string)[0] = path
	s := mustLoad(t, row)
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	adapter, err := os.ReadFile(fixtureExecutable)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, adapter, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Discover(t.Context()); !errors.Is(err, ErrDriver) {
		t.Fatal("stale driver executable was accepted")
	}
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(path, []byte("non-executable fixture"), 0700); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []os.FileMode{0600, 0775, 0777, os.ModeSetuid | 0755} {
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			if _, err := loadRows(t, row); !errors.Is(err, ErrConfig) {
				t.Errorf("unsafe mode %v accepted", mode)
			}
		}
		row["argv"] = []string{path + ".link"}
		if err := os.Symlink(path+".old", path+".link"); err != nil {
			t.Fatal(err)
		}
		if _, err := loadRows(t, row); !errors.Is(err, ErrConfig) {
			t.Fatal("program symlink accepted")
		}
	}
}

func TestResourceAliases(t *testing.T) {
	a, b := fixture(t, "ok"), fixture(t, "other")
	if _, err := loadRows(t, a, b); !errors.Is(err, ErrConfig) {
		t.Fatal("duplicate channel id accepted")
	}
	b["id"], b["protocol"] = "alt", "other"
	b["conflicts"] = []string{"flash", "control"}
	if specs, err := loadRows(t, a, b); err != nil || specs[0].Resource != specs[1].Resource {
		t.Fatalf("protocol aliases rejected: %v", err)
	}
	for _, edit := range []object{{"mode": "shared"}, {"binding": "manual"}, {"board_policy": "independent"}} {
		row := maps.Clone(b)
		maps.Copy(row, edit)
		if _, err := loadRows(t, a, row); !errors.Is(err, ErrConfig) {
			t.Errorf("alias with different resource policy accepted: %v", edit)
		}
	}
	c, d := fixture(t, "ok"), fixture(t, "other")
	c["id"], d["id"], c["resource"], d["resource"] = "second", "second_alt", "probe-2", "probe-2"
	delete(c, "conflicts")
	delete(d, "conflicts")
	a["conflicts"] = []string{"second"}
	specs, err := loadRows(t, a, b, c, d)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range specs {
		want := []string{"control", "flash", "second", "second_alt"}
		if i > 1 {
			want = []string{"alt", "debug"}
		}
		if !slices.Equal(s.Conflicts, want) {
			t.Fatalf("missing conflict through alias %s: got %v, want %v", s.ID, s.Conflicts, want)
		}
	}
}

func TestValidateParameters(t *testing.T) {
	s := mustLoad(t, fixture(t, "ok"))
	if s.Validate("status", nil) != nil || s.Validate("other", nil) == nil || s.Validate("status", object{"unlisted": true}) == nil {
		t.Fatal("action validation failed")
	}
	for _, data := range []object{
		{"index": 0}, {"index": json.Number("1"), "unit": "mV"}, {"index": int64(7), "wait": false}, {"index": float64(3)},
	} {
		if err := s.Validate("sample", data); err != nil {
			t.Errorf("valid params rejected: %v", data)
		}
	}
	for _, data := range []object{
		nil, {"index": -1}, {"index": 8}, {"index": "2"}, {"index": 1.2}, {"index": nil}, {"index": json.Number("1e0")},
		{"index": math.NaN()}, {"index": 1, "wait": 0}, {"index": 1, "unit": "unexpected"}, {"index": 1, "argv": []string{"a"}},
	} {
		if !errors.Is(s.Validate("sample", data), ErrParams) {
			t.Errorf("invalid params accepted: %v", data)
		}
	}
}
