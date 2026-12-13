//go:build decklab_registry_slice

package stationartifact

import (
	"golang.org/x/sys/windows"
	"os"
)

const extraFlags = 0

func privateFile(f *os.File, _ os.FileInfo) bool {
	var info windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info) == nil && info.NumberOfLinks == 1
}
