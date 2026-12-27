//go:build !windows

package stationflash

import (
	"bufio"
	"errors"
	"io"
	"os/exec"
	"testing"
)

// The worker may finish while the error receipt is still being decoded.
// The group must disappear before we preserve that error and release USB.
func TestExecutorErrorDuringExit(t *testing.T) {
	reported := &Failure{Status: 502, Code: "fixture-failure"}
	for range 20 {
		cmd := exec.Command("/bin/sh", "-c", "echo failed; exit 1")
		_, err := runProgram(t.Context(), cmd, func(r io.Reader) (Document, error) {
			if line, e := bufio.NewReader(r).ReadString('\n'); e != nil || line != "failed\n" {
				return nil, errors.New("missing fixture error")
			}
			return nil, reported
		})
		if err != reported {
			t.Fatalf("executor error lost on process exit: %v", err)
		}
	}
}
