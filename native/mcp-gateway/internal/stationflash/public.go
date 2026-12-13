package stationflash

import "strings"

// Public returns a detached tree for the API. Paths and device selectors are
// kept in private execution plans and must not be embedded in task events.
func Public(v any) any {
	switch x := v.(type) {
	case Document:
		out := make(Document, len(x))
		for k, b := range x {
			switch k {
			case "path", "workspace", "argv", "device", "profile", "profile_data", "prepare", "source_proofs", "files", "execution_profile", "execution_device", "initial_device", "previous_device", "final_device", "allowed_final_generation", "source_workspaces", "steps", "base_profile":
				continue
			}
			if !strings.HasSuffix(k, "_path") {
				out[k] = Public(b)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, b := range x {
			out[i] = Public(b)
		}
		return out
	}
	return v
}
