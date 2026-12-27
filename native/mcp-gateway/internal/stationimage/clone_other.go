//go:build !linux && !darwin

package stationimage

import "os"

func forkFile(_ *os.File, dest *os.Root, name string) (*os.File, bool, error) {
	return createFork(dest, name)
}
