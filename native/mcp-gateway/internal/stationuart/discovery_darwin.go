package stationuart

import (
	"os"
	"path/filepath"
)

func localSnapshot(directory string, preferred []string) ([]Port, error) {
	// Resolve a link to /dev as the system directory too. An explicit
	// directory may contain user-selected links, never arbitrary terminals.
	root, err := filepath.EvalSymlinks(directory)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return unixSnapshot(directory, preferred, func(key, path string) (string, error) {
		if root == "/dev" && !macUSBSerial.MatchString(key) {
			return "", nil
		}
		device, err := filepath.EvalSymlinks(path)
		if err != nil || !macSerialDevice(root, key, device) {
			return "", err
		}
		return device, nil
	})
}

func localMatch(directory, key string, expected [3]uint64) (bool, error) {
	return unixMatch(directory, key, expected)
}
