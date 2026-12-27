package stationuart

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// ControllerIdentity is the private, stable key for the ESP serial
// controller number. A USB descriptor never identifies the attached board.
func ControllerIdentity(serial string) string {
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("303a:1001:" + strings.ToLower(serial)))
	return hex.EncodeToString(sum[:])
}
