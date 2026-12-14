//go:build decklab_registry_slice

package stationartifact

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

const extraFlags = 0

func privateFile(f *os.File, _ os.FileInfo) bool {
	var info windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info) == nil && info.NumberOfLinks == 1
}

func archiveRevision(f *os.File, _ os.FileInfo) string {
	var info windows.ByHandleFileInformation
	handle := windows.Handle(f.Fd())
	if windows.GetFileInformationByHandle(handle, &info) != nil {
		return ""
	}
	// FILE_BASIC_INFO includes ChangeTime, unlike the last write timestamp
	// a program can restore after editing the archive.
	var basic struct {
		Created, Accessed, Written, Changed int64
		Attributes, Padding                 uint32
	}
	if windows.GetFileInformationByHandleEx(handle, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))) != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d:%d", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow, basic.Changed)
}
