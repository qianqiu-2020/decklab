//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"time"

	"decklab/mcp-gateway/internal/stationusb"
)

func downloadCompanion(string) string { return "" }

func (s *Station) usbStatus(r request) (object, error) {
	if r.path == "usb-throughput" {
		return object{"available": false, "platform": "darwin", "reason": "macOS 暂不支持 USB 吞吐量采样。"}, nil
	}
	return s.macTopology(r.ctx, readMacUSB), nil
}

// Ask for controllers so a working bus with no accessories is distinguishable
// from a failed query. Only the owner-requested snapshot runs this command.
func readMacUSB(ctx context.Context) (*stationusb.MacTree, error) {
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
	return stationusb.MacTopology(bytes.NewReader(raw))
}
