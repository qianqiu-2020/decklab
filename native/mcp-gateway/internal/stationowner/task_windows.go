package stationowner

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type imageWorkerKey struct{}

func WithTask(ctx context.Context, base, id string) (context.Context, func()) {
	return ctx, func() {}
}

func imageMarker(id string) (*uint16, error) {
	if _, err := hex.DecodeString(id); len(id) != 24 || err != nil {
		return nil, os.ErrInvalid
	}
	return windows.UTF16PtrFromString("Global\\DeckLab.ImagePreparation." + id)
}

// Job termination on parent exit is asynchronous. An event held by both
// processes remains present until the last handle closes, across sessions.
// The signal state is irrelevant; an existing object always means busy.
func TrackImageWorker(ctx context.Context, id string) (context.Context, func(), error) {
	name, err := imageMarker(id)
	if err != nil {
		return ctx, nil, err
	}
	var sa windows.SecurityAttributes
	sa.Length = uint32(unsafe.Sizeof(sa))
	sa.InheritHandle = 1
	marker, err := windows.CreateEvent(&sa, 1, 0, name)
	if err != nil {
		if marker != 0 {
			_ = windows.CloseHandle(marker)
		}
		return ctx, nil, err
	}
	return context.WithValue(ctx, imageWorkerKey{}, marker), sync.OnceFunc(func() { _ = windows.CloseHandle(marker) }), nil
}

func InheritTask(ctx context.Context, cmd *exec.Cmd) error {
	if marker, ok := ctx.Value(imageWorkerKey{}).(windows.Handle); ok {
		if cmd.SysProcAttr == nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{}
		}
		cmd.SysProcAttr.AdditionalInheritedHandles = append(cmd.SysProcAttr.AdditionalInheritedHandles, syscall.Handle(marker))
	}
	return nil
}

func TaskStopped(base, id string) error { return CheckInterruptedTask(base, id, true) }

func CheckInterruptedTask(base, id string, tracked bool) error {
	if !tracked {
		return os.ErrInvalid
	}
	name, err := imageMarker(id)
	if err != nil {
		return err
	}
	marker, err := windows.OpenEvent(windows.SYNCHRONIZE, false, name)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return err
	}
	_ = windows.CloseHandle(marker)
	return ErrBusy
}
