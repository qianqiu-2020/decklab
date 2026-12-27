//go:build !linux && !darwin

package stationowner

import (
	"context"
	"os/exec"
)

// Windows already assigns the suspended flashing executor to a kill-on-close job.
func WithTask(ctx context.Context, base, id string) (context.Context, func()) {
	return ctx, func() {}
}
func InheritTask(context.Context, *exec.Cmd) error { return nil }
func TaskStopped(base, id string) error            { return nil }
