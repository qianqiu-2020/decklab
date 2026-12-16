package stationtitanx

import (
	"encoding/hex"
	"os"
	"strings"
)

func machineIdentity() []byte {
	data, e := os.ReadFile("/etc/machine-id")
	if e != nil {
		return nil
	}
	id, e := hex.DecodeString(strings.TrimSpace(string(data)))
	if e != nil || len(id) != 16 {
		return nil
	}
	return id
}
