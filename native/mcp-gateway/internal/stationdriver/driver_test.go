package stationdriver

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
)

const (
	describeCall      = `{"jsonrpc":"2.0","id":"describe","method":"driver.describe","params":{"protocol":1}}`
	executeCall       = `{"jsonrpc":"2.0","id":"execute","method":"control.execute","params":{"protocol":1,"serial":"BOARD","controller":"fixture","slot":1,"port":"","action":"reset"}}`
	described         = `{"jsonrpc":"2.0","id":"describe","result":{"protocol":1,"id":"fixture","actions":["reset"]}}`
	acknowledgedReply = `{"jsonrpc":"2.0","id":"execute","result":{"outcome":"acknowledged","receipt_id":"fixture-1"}}`
)

// Run the fixture with real pipes so accepting a frame proves child I/O.
func TestDriverFixtureChild(_ *testing.T) {
	if len(os.Args) < 4 || os.Args[len(os.Args)-2] != "fixture" {
		return
	}
	mode := os.Args[len(os.Args)-1]
	commands := bufio.NewReader(os.Stdin)
	if _, _, err := request(commands, "describe", "driver.describe"); err != nil {
		os.Exit(2)
	}
	if mode == "duplicate" {
		fmt.Println(strings.Replace(described, `"protocol":1`, `"protocol":2,"protocol":1`, 1))
		os.Exit(0)
	}
	fmt.Println(described)
	if _, _, err := request(commands, "execute", "control.execute"); err != nil {
		os.Exit(2)
	}
	switch mode {
	case "driver-error":
		fmt.Println(`{"jsonrpc":"2.0","id":"execute","error":{"code":-32000,"message":"driver-private"}}`)
	case "oversize":
		fmt.Println(strings.Repeat("x", maxFrame+1))
	case "progress-order":
		fmt.Println(`{"jsonrpc":"2.0","method":"control.progress","params":{"id":"execute","done":2,"total":3}}`)
		fmt.Println(`{"jsonrpc":"2.0","method":"control.progress","params":{"id":"execute","done":2,"total":3}}`)
	case "too-many-progress":
		for done := range maxProgress + 1 {
			fmt.Printf("{\"jsonrpc\":\"2.0\",\"method\":\"control.progress\",\"params\":{\"id\":\"execute\",\"done\":%d,\"total\":32}}\n", done)
		}
	default:
		for done := range maxProgress {
			fmt.Printf("{\"jsonrpc\":\"2.0\",\"method\":\"control.progress\",\"params\":{\"id\":\"execute\",\"done\":%d,\"total\":32}}\n", done)
		}
		fmt.Println(acknowledgedReply)
	}
	os.Exit(0)
}

func TestDriverNativePipe(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode, call string
		wantFrames int
		wantAck    bool
	}{
		{"ok", executeCall, maxProgress + 2, true},
		{"duplicate", executeCall, 0, false},
		{"driver-error", executeCall, 1, false},
		{"oversize", executeCall, 1, false},
		{"progress-order", executeCall, 2, false},
		{"too-many-progress", executeCall, maxProgress + 1, false},
		{"ok", strings.Replace(executeCall, `"reset"`, `"power-on"`, 1), 1, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			var output bytes.Buffer
			input := strings.NewReader(describeCall + "\n" + tc.call + "\n")
			err := Run(input, &output, []string{executable, "-test.run=^TestDriverFixtureChild$", "--", "fixture", tc.mode})
			if (err == nil) != tc.wantAck || bytes.Count(output.Bytes(), []byte{'\n'}) != tc.wantFrames ||
				strings.Contains(output.String(), "driver-private") || strings.Contains(output.String(), "fixture-1") != tc.wantAck {
				t.Fatalf("unexpected relay result, error=%v output=%q", err, output.String())
			}
		})
	}
}
