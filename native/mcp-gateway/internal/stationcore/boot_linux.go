//go:build decklab_registry_slice

package stationcore

import (
	"golang.org/x/sys/unix"
	"os"
	"strings"
)

func bootID() string {
	data, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(data))
}
func uptime() float64 {
	var ts unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts) != nil {
		return -1
	}
	return float64(ts.Nano()) / 1e9
}
