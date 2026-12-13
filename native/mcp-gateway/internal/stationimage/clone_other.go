//go:build !linux

package stationimage

import "os"

func cloneFile(src, dst *os.File) bool { return false }
