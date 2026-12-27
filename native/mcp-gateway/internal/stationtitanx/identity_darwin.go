package stationtitanx

import (
	"bytes"
	"context"
	"encoding/hex"
	"os/exec"
	"time"
)

func machineIdentity() []byte {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice", "-k", "IOPlatformUUID").Output()
	if err != nil {
		return nil
	}
	return platformUUID(data)
}

// Only the site-specific personal ID is shared. If the property is missing,
// use the existing per-profile random ID rather than another device property.
func platformUUID(output []byte) []byte {
	for line := range bytes.Lines(output) {
		key, value, ok := bytes.Cut(line, []byte("="))
		if !ok || !bytes.Equal(bytes.TrimSpace(key), []byte(`"IOPlatformUUID"`)) {
			continue
		}
		raw := bytes.TrimSpace(value)
		if len(raw) != 38 || raw[0] != '"' || raw[37] != '"' ||
			raw[9] != '-' || raw[14] != '-' || raw[19] != '-' || raw[24] != '-' {
			return nil
		}
		id, err := hex.DecodeString(string(bytes.ReplaceAll(raw[1:37], []byte("-"), nil)))
		if err == nil && len(id) == 16 && !bytes.Equal(id, make([]byte, 16)) {
			return id
		}
		return nil
	}
	return nil
}
