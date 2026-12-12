//go:build decklab_registry_slice

package stationcore

import "golang.org/x/sys/windows"

func disk(dir string) (uint64, uint64, bool) {
	name, e := windows.UTF16PtrFromString(dir)
	if e != nil {
		return 0, 0, false
	}
	var total, available uint64
	e = windows.GetDiskFreeSpaceEx(name, &available, &total, nil)
	return total, available, e == nil
}
