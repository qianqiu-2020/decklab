//go:build decklab_registry_slice && !linux && !darwin

package stationtask

import (
	"io"
	"os"
)

func readKey(path string) ([32]byte, error) {
	var key [32]byte
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Size() != 32 {
		return key, keyUnavailable
	}
	f, e := os.Open(path)
	if e != nil {
		return key, keyUnavailable
	}
	defer f.Close()
	current, e := f.Stat()
	if e != nil || !os.SameFile(st, current) || current.Size() != 32 {
		return key, keyUnavailable
	}
	if _, e = io.ReadFull(f, key[:]); e != nil {
		return key, keyUnavailable
	}
	return key, nil
}
