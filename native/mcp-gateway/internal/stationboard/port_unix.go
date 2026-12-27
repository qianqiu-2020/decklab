//go:build linux || darwin

package stationboard

import (
	"strconv"

	"decklab/mcp-gateway/internal/stationuart"
)

func PortIdentity(path string) ([3]uint64, bool) {
	return stationuart.PortIdentity(path)
}
func characterKey(port string) string {
	if id, ok := PortIdentity(port); ok {
		return "tty:" + strconv.FormatUint(id[2], 10)
	}
	return ""
}
