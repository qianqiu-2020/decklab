package stationimage

import (
	"golang.org/x/sys/unix"
	"os"
)

func cloneFile(src, dst *os.File) bool {
	return unix.IoctlFileClone(int(dst.Fd()), int(src.Fd())) == nil
}
