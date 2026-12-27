//go:build decklab_registry_slice

package stationadmin

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationfleet"
	"decklab/mcp-gateway/internal/stationowner"
)

// MacDeparture previews only the managed installation. Its callback runs
// during uninstall under the existing Web and collector locks. Never follow
// a portable copy's environment or a redirected runtime directory here.
func MacDeparture(ctx context.Context, base, root string) (string, func() (bool, error)) {
	path := filepath.Join(base, "fleet-node.sqlite3")
	snapshot := func() (object, error) {
		for _, key := range []string{"BASE", "STATIC", "FLEET_CENTER_URL", "FLEET_CENTER_CA"} {
			if _, present := os.LookupEnv("DECKLAB_" + key); present {
				return nil, errDepartureSettings
			}
		}
		if !stationowner.OwnsSettings(path) || !stationowner.OwnsSettings(base) {
			return nil, errDepartureSettings
		}
		saved, err := stationconfig.Saved(stationconfig.Path(base))
		env := stationconfig.ObjectAt(saved, "environment")
		if value, ok := env["BASE"]; err != nil || ok && value != base {
			return nil, errDepartureSettings
		}
		return env, nil
	}
	env, err := snapshot()
	if err != nil {
		return "", nil
	}
	var target stationfleet.Departure
	https := departureHTTPS(env, nil)
	digest := stationconfig.Digest(env)
	preview, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	status, err := leaveIfIdle(preview, base, root, https, false, &target)
	name, _ := status["name"].(string)
	if err != nil || name == "" {
		return "", nil
	}
	return name, func() (bool, error) {
		current, err := snapshot()
		if err != nil || stationconfig.Digest(current) != digest {
			return false, errDepartureSettings
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		result, err := leaveIfIdle(ctx, base, root, https, true, &target)
		if err != nil {
			return false, err
		}
		if result["retired"] != true {
			return false, errDepartureSettings
		}
		return result["domain_released"] == true, nil
	}
}
