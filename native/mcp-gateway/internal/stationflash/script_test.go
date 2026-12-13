package stationflash

import (
	"strings"
	"testing"
)

func TestSequenceBoundsAndFileReferences(t *testing.T) {
	id := strings.Repeat("a", 24)
	f := map[string]string{"sub/测试.bin": id}
	for _, s := range []string{"", " # hello", "--devices", "wait-usb 1001 spl 61", "wait-usb 0000 spl", "wait-usb 1001 rom 6", "upload", "download ../demo", "stage /tmp/in", "stage sub/missing", "stage ../例", "getvar secret", "getvar token=value", "oem https://example.test", "continue\n" + strings.Repeat("getvar x\n", 100), strings.Repeat("x", 257)} {
		if _, _, e := ParseSequence(s, f); e == nil {
			t.Errorf("accepted %q", s[:min(35, len(s))])
		}
	}
	for _, name := range []string{"../demo", "test/x/../y", "/path", "file:part", "file\\test", "a//x", "a/ x"} {
		if _, _, e := ParseSequence("continue", map[string]string{name: id}); e == nil {
			t.Error("accepted path", name)
		}
	}
	steps, script, e := ParseSequence(" # ignore\nstage \"sub/测试.bin\"\r\nfastboot getvar version\nwait-usb 1001 spl 3\n", f)
	if e != nil || len(steps) != 3 || steps[0].File != id || steps[1].Command != "getvar:version" || steps[2].Wait == nil || steps[2].Wait.Seconds != 3 || steps[2].Wait.ProductID != 0x1001 || strings.Contains(script, "ignore") {
		t.Fatalf("parsed %+v %v", steps, e)
	}
}
