//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

func TestTransferPromptVisibility(t *testing.T) {
	const prompt = "root@demo-k1:~# "
	const begin = "\r\n__SD_B_fixture__\r\nSD_DATA=private-fixture\r\n"
	const end = "__SD_E_fixture__\r\n"
	for _, test := range []struct {
		name    string
		parts   []string
		restore bool
	}{
		{"same-read", []string{begin + end + prompt}, true},
		{"split-reads", []string{begin + "__SD_E_fi", "xture__\r", "\nroot@demo", "-k1:~# "}, true},
		{"missing-begin", []string{end + prompt}, false},
		{"missing-end", []string{begin + prompt}, false},
		{"wrong-end", []string{begin + "__SD_E_other__\r\n" + prompt}, false},
		{"decorated-end", []string{begin + "\x1b[1A" + end + prompt}, false},
		{"no-prompt", []string{begin + end}, false},
		{"partial-prompt", []string{begin + end + "root@demo-k1:"}, false},
		{"private-line", []string{begin + end + "private-fixture@demo:~# "}, false},
		{"private-prefix", []string{begin + end + "private-fixture\r" + prompt}, false},
		{"cursor-motion", []string{begin + end + "\x1b[1A" + prompt}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := demoTestStation(t)
			a := f.a
			p := a.captureFrame("fixture")
			a.dispatch.Lock()
			for _, part := range test.parts {
				a.consume([]byte(part))
			}
			restore := p.promptReturned(&a.display)
			a.dispatch.Unlock()
			a.finishFrame(p)
			if restore != test.restore {
				t.Fatal("unexpected prompt decision")
			}
			if os.Getenv("DECKLAB_TEST_TERMINAL_WORKER") == "" {
				return
			}
			page := a.screen.Present(object{}, 0, 0, true)
			raw, err := base64.StdEncoding.DecodeString(text(child(page, "terminal_snapshot"), "data"))
			if err != nil || !p.held || len(raw) == 0 || bytes.Contains(raw, []byte("private-fixture")) || bytes.Contains(raw, []byte("__SD_")) || bytes.Contains(raw, []byte("SD_DATA")) {
				t.Fatal("missing snapshot or private transfer data visible")
			}
			if bytes.Contains(raw, []byte(strings.TrimSpace(prompt))) != test.restore {
				t.Fatal("unexpected shell prompt on the managed terminal")
			}
		})
	}
}
