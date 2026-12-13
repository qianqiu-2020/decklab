package stationowner

import (
	"context"
	"os"
	"path/filepath"
	"time"
)

// ProcessReceipt is shared by the supervisor and its clients.
const ProcessReceipt = "station-processes.json"

// ReadProcessReceipt tolerates a brief Windows sharing conflict during
// publication. It never retries a command or substitutes an earlier read.
func ReadProcessReceipt(ctx context.Context, base string) ([]byte, error) {
	path := filepath.Join(base, ProcessReceipt)
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		b, err := ReadPrivate(path, 64<<10)
		if err == nil || attempt == 4 || !receiptBusy(err) {
			return b, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// ReplaceRecord publishes a snapshot while other processes may be reading it.
// The writer serializes updates. Only retry a rename blocked by a Windows
// reader, reusing the same synced file and checking the target after each wait.
func ReplaceRecord(ctx context.Context, path string, data []byte, stillCurrent func() bool) error {
	return stagePrivate(path, data, func(tmp string) error {
		for attempt := 0; ; attempt++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			err := os.Rename(tmp, path)
			if err == nil || attempt == 4 || !RecordBusy(path, err) {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
			if stillCurrent != nil && !stillCurrent() {
				return err
			}
		}
	})
}
