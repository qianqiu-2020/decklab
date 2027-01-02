//go:build !linux && !darwin && !windows

package stationowner

import (
	"context"
	"os"
	"os/exec"
)

func WithTask(ctx context.Context, base, id string) (context.Context, func()) {
	return ctx, func() {}
}
func InheritTask(context.Context, *exec.Cmd) error { return nil }
func TaskStopped(base, id string) error            { return nil }

func CheckInterruptedTask(base, id string, tracked bool) error { return os.ErrInvalid }
