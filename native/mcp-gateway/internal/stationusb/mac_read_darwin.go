package stationusb

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"time"
)

// ReadMacUSB returns one bounded snapshot. A controller with no devices is
// valid, while a failed query must never be taken as proof of disconnection.
func ReadMacUSB(ctx context.Context) (*MacTree, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-a", "-l", "-r", "-c", "AppleUSBHostController", "-w", "0")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	const limit = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(out, limit+1))
	out.Close()
	wait := cmd.Wait()
	if err != nil {
		return nil, err
	}
	if wait != nil {
		return nil, wait
	}
	if len(raw) > limit {
		return nil, io.ErrShortBuffer
	}
	return MacTopology(bytes.NewReader(raw))
}
