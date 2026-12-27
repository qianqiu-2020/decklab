package stationuart

import "path/filepath"

func localSnapshot(directory string, preferred []string) ([]Port, error) {
	return unixSnapshot(directory, preferred, func(_, path string) (string, error) {
		return filepath.EvalSymlinks(path)
	})
}

func localMatch(directory, key string, expected [3]uint64) (bool, error) {
	return unixMatch(directory, key, expected)
}
