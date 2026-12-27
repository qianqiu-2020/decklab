//go:build !decklab_registry_slice

package stationfleet

import (
	"os"
	"path/filepath"
)

// A minimal binary without the fleet service cannot validate or install a
// package carrying a center. The full station uses the service's own reader.
func ValidPackagedCenter(root string) bool {
	_, err := os.Lstat(filepath.Join(root, "fleet-center.json"))
	return os.IsNotExist(err)
}
