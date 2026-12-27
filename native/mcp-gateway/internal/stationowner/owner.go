// Package stationowner coordinates ownership with both the Python collector
// and offline tools that use the station's persistent runtime directory.
package stationowner

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const lockName = ".collector-owner.lock"

var ErrBusy = errors.New("another collector already owns this runtime data directory")

// Lock owns the station directory until the caller closes the OS handle.
type Lock struct {
	file *os.File
}

func Acquire(base string) (*Lock, error) {
	return acquireDirectoryFile(base, lockName)
}

func acquireDirectoryFile(base, name string) (*Lock, error) {
	if base == "" {
		return nil, errors.New("station runtime directory is required")
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, err
	}
	return AcquireFile(filepath.Join(base, name))
}

// AcquireWeb keeps the Web service and local password reset mutually exclusive.
// The Linux collector and Agent can continue to run while the listener is down.
func AcquireWeb(base string) (*Lock, error) {
	return acquireDirectoryFile(base, ".web-owner.lock")
}

// AcquireMac keeps one supervisor per launch directory, including while
// the configurable collector directory or the Web process is changing.
func AcquireMac(base string) (*Lock, error) {
	return acquireDirectoryFile(base, ".mac-station.lock")
}

// AcquireFile also serializes updates of a single persistent settings file.
func AcquireFile(path string) (*Lock, error) {
	file, err := openLock(path)
	if err != nil {
		return nil, err
	}
	if err := acquireFile(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return &Lock{file: file}, nil
}

func (lock *Lock) Close() error {
	return releaseFile(lock.file)
}

// Run reports readiness only while this process owns the lock. The command
// itself performs no registry or device operations and exits at stdin EOF.
func Run(input io.Reader, output io.Writer, base string) (err error) {
	owner, err := Acquire(base)
	status := "acquired"
	if errors.Is(err, ErrBusy) {
		status = "busy"
	} else if err != nil {
		return err
	} else {
		defer func() { err = errors.Join(err, owner.Close()) }()
	}
	ready := struct {
		Version int    `json:"version"`
		Status  string `json:"status"`
	}{1, status}
	if err := json.NewEncoder(output).Encode(ready); err != nil || owner == nil {
		return err
	}
	_, err = io.Copy(io.Discard, input)
	return err
}
