package stationowner

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"unicode/utf8"
)

var ErrSettings = errors.New("invalid private settings file")

// ReadPrivate limits size and rejects a substituted file between stat and open.
func ReadPrivate(path string, max int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 || info.Size() > max {
		return nil, ErrSettings
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, e := f.Stat()
	if e != nil || !os.SameFile(info, fi) {
		return nil, ErrSettings
	}
	raw, e := io.ReadAll(io.LimitReader(f, max+1))
	if e != nil || int64(len(raw)) > max || !utf8.Valid(raw) {
		return nil, ErrSettings
	}
	return raw, nil
}

// ReplacePrivate writes in the same directory. The caller holds the file lock
// and may check the state again immediately before the atomic rename.
func ReplacePrivate(path string, b []byte, current func() error) error {
	return stagePrivate(path, b, func(tmp string) error {
		if current != nil {
			if err := current(); err != nil {
				return err
			}
		}
		return os.Rename(tmp, path)
	})
}

func stagePrivate(path string, b []byte, publish func(string) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return publish(f.Name())
}
