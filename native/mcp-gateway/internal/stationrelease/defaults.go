package stationrelease

import (
	"bytes"
	"strings"
)

// StationDefaults reads only the two non-secret defaults shipped with an
// internal installation. Never search the working directory or user data.
func StationDefaults(root string) map[string]string {
	if root == "" {
		return nil
	}
	edition, err := readConfig(root, "release-edition.txt", 128)
	if err != nil || strings.TrimSpace(string(edition)) != "internal" {
		return nil
	}
	raw, err := readConfig(root, "station-defaults.json", 32<<10)
	if err != nil {
		return nil
	}
	values := decode(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
	if len(values) == 0 {
		return nil
	}
	defaults := make(map[string]string, len(values))
	for k, v := range values {
		str, ok := v.(string)
		if k != "DECKLAB_DEVICE_AGENT_URL" && k != "DECKLAB_IMAGE_INTERNAL_BROWSE" || !ok || str == "" || strings.ContainsRune(str, 0) {
			return nil
		}
		defaults[k] = str
	}
	return defaults
}
