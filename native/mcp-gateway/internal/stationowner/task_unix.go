//go:build linux || darwin

package stationowner

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

type taskKey struct{}

// WithTask binds child processes to the task under the collector's registry
// directory. All invocations share one lazily acquired open file description.
// Call finish after every child has been joined, before unpublishing the job.
func WithTask(ctx context.Context, base, id string) (context.Context, func()) {
	var held *Lock
	acquire := sync.OnceValues(func() (*Lock, error) {
		lock, err := taskLock(base, id, os.O_CREATE)
		held = lock
		return lock, err
	})
	return context.WithValue(ctx, taskKey{}, acquire), func() {
		if held != nil {
			_ = held.Close()
			_ = TaskStopped(base, id)
		}
	}
}

// InheritTask keeps the lock alive across exec even if the collector dies.
// Do not pass it to independent or long-lived shared services.
func InheritTask(ctx context.Context, cmd *exec.Cmd) error {
	acquire, ok := ctx.Value(taskKey{}).(func() (*Lock, error))
	if !ok {
		return nil
	}
	lock, err := acquire()
	if err == nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, lock.file)
	}
	return err
}

func taskLock(base, id string, flags int) (*Lock, error) {
	if _, err := hex.DecodeString(id); len(id) != 24 || err != nil || !filepath.IsAbs(base) {
		return nil, os.ErrInvalid
	}
	file, err := os.OpenFile(filepath.Join(base, ".worker-"+id+".lock"), flags|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = os.ErrInvalid
	}
	if err == nil {
		err = acquireFile(file)
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return &Lock{file: file}, nil
}

// TaskStopped is called only after the job can no longer dispatch. IDs are
// never reused. Remove a stale file only while owning its exclusive lock.
func TaskStopped(base, id string) error {
	return CheckInterruptedTask(base, id, true)
}

// CheckInterruptedTask requires positive lock evidence for legacy attempts.
// For a tracked attempt every executor inherits a lock before starting. No
// file means either no child started or the last worker was already joined.
func CheckInterruptedTask(base, id string, tracked bool) error {
	lock, err := taskLock(base, id, 0)
	if tracked && errors.Is(err, os.ErrNotExist) {
		// A missing file is normal for older jobs, a missing registry is not.
		_, err = os.Stat(base)
		return err
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = os.Remove(lock.file.Name()); errors.Is(err, os.ErrNotExist) {
		return nil // another confirmation already removed this stale file
	}
	return err
}
