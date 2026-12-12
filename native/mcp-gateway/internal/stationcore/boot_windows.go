//go:build decklab_registry_slice

package stationcore

import (
	"golang.org/x/sys/windows"
	"strconv"
	"time"
)

func bootID() string {
	return "windows:" + strconv.FormatInt(time.Now().Add(-windows.DurationSinceBoot()).Unix(), 10)
}
func uptime() float64 { return windows.DurationSinceBoot().Seconds() }
