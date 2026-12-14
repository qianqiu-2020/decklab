package stationflash

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

func importMemoryAvailable() bool {
	// MEMORYSTATUSEX. Check available physical memory and system commit.
	var status struct {
		length, load                                                                         uint32
		total, available, totalPage, availablePage, totalVirtual, availableVirtual, extended uint64
	}
	status.length = uint32(unsafe.Sizeof(status))
	query := windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")
	ok, _, _ := query.Call(uintptr(unsafe.Pointer(&status)))
	return ok != 0 && status.available >= importHeadroom && status.availablePage >= importHeadroom
}
