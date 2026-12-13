package stationflash

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"decklab/mcp-gateway/internal/strictjson"
)

var legacyCaseID = regexp.MustCompile(`^[A-Z0-9_-]{1,40}$`)

// Some older executors implemented stream v2 before declaring it. Only the
// installation's reviewed hashes can supply a missing capability.
func legacyStreamV2(bundleRoot, program string, info os.FileInfo) bool {
	if !filepath.IsAbs(bundleRoot) {
		return false
	}
	root, err := os.OpenRoot(bundleRoot)
	if err != nil {
		return false
	}
	defer root.Close()
	data, err := regular(root, "legacy-components.json", 512<<10)
	if err != nil {
		return false
	}
	value, err := strictjson.Decode(data)
	doc, _ := value.(Document)
	hashes, _ := doc["stream_v2_executors"].([]any)
	if err != nil || len(hashes) == 0 {
		return false
	}
	for key, value := range doc {
		if key == "stream_v2_executors" {
			continue
		}
		actions, ok := value.(Document)
		if key != "login_actions" || !ok {
			return false
		}
		for id, action := range actions {
			if !legacyCaseID.MatchString(id) {
				return false
			}
			switch action {
			case "reject-password", "sign-in", "lock-unlock", "logout-login":
			default:
				return false
			}
		}
	}
	for _, raw := range hashes {
		if digest, ok := raw.(string); !ok || !digestRE.MatchString(digest) {
			return false
		}
	}
	if !slices.Contains(hashes, any(executorDigest(program, info))) {
		return false
	}
	current, err := os.Stat(program)
	return err == nil && sameExecutor(info, current)
}
