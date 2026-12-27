//go:build !linux && !darwin && !windows

package stationowner

import (
	"errors"
	"os"
)

func OwnsSettings(string) bool { return false }

func openLock(_ string) (*os.File, error) {
	return nil, errors.New("station ownership is supported on Linux and Windows")
}

func acquireFile(_ *os.File) error {
	return errors.New("station ownership is supported on Linux and Windows")
}

func releaseFile(file *os.File) error {
	return file.Close()
}
