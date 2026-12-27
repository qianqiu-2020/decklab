package stationimage

import (
	"golang.org/x/sys/unix"
	"os"
)

func forkFile(src *os.File, dest *os.Root, name string) (*os.File, bool, error) {
	dst, _, err := createFork(dest, name)
	if err != nil {
		return nil, false, err
	}
	return dst, unix.IoctlFileClone(int(dst.Fd()), int(src.Fd())) == nil, nil
}
