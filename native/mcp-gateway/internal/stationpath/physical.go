// Package stationpath validates local filesystem paths used by the station.
package stationpath

import "path/filepath"

// Physical requires a clean, absolute path without symbolic links or junctions.
func Physical(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	return physicalPath(path)
}
