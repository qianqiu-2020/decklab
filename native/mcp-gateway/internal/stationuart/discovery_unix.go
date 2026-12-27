//go:build linux || darwin

package stationuart

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"syscall"
)

func characterIdentity(path string) ([3]uint64, bool, error) {
	var info syscall.Stat_t
	if err := syscall.Stat(path, &info); err != nil {
		return [3]uint64{}, false, err
	}
	return [3]uint64{uint64(info.Dev), info.Ino, uint64(info.Rdev)}, info.Mode&syscall.S_IFMT == syscall.S_IFCHR, nil
}

// PortIdentity identifies an existing character device before exclusive use.
func PortIdentity(path string) ([3]uint64, bool) {
	identity, ok, err := characterIdentity(path)
	if err != nil || !ok {
		return [3]uint64{}, false
	}
	return identity, true
}

func unixSnapshot(directory string, preferred []string, resolve func(key, path string) (string, error)) ([]Port, error) {
	ports := []Port{}
	if !filepath.IsAbs(directory) {
		return nil, errors.New("UART discovery requires an absolute directory")
	}
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return ports, nil
	}
	if err != nil {
		return nil, err
	}
	keep := make(map[string]bool, len(preferred))
	for _, key := range preferred {
		keep[key] = true
	}
	// ReadDir already sorts names. Keep a previously observed alias first for
	// each tty so new udev aliases cannot replace an active connection anchor.
	sort.SliceStable(entries, func(i, j int) bool {
		return keep[entries[i].Name()] && !keep[entries[j].Name()]
	})
	seen := make(map[uint64]bool, len(entries))
	for _, entry := range entries {
		key := entry.Name()
		path := filepath.Join(directory, key)
		device, err := resolve(key, path)
		if err != nil {
			if keep[key] && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			continue
		}
		if device == "" {
			continue
		}
		identity, character, err := characterIdentity(path)
		if err != nil && keep[key] && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err != nil || !character || seen[identity[2]] {
			continue
		}
		resolved, character, err := characterIdentity(device)
		if err != nil || !character || resolved != identity {
			continue
		}
		seen[identity[2]] = true
		ports = append(ports, Port{Key: key, Device: device, Identity: identity})
	}
	return ports, nil
}

func unixMatch(directory, key string, expected [3]uint64) (bool, error) {
	if !filepath.IsAbs(directory) || key == "" || filepath.Base(key) != key || key == "." || key == ".." {
		return false, errors.New("invalid UART attachment path")
	}
	actual, character, err := characterIdentity(filepath.Join(directory, key))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return err == nil && character && actual == expected, nil
}
