//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"slices"
	"sync"
	"time"
)

// Only projections that can safely observe the last committed state belong
// here. Admission, recovery, identity checks and original-request lookups
// still serialize with the pinned writer, including those named "status".
func readLocal[T any](ctx context.Context, r *LocalRegistry, op string, read func(context.Context, journalReader) (T, error)) (result T, err error) {
	if r.Lost() {
		return result, ErrRegistryLost
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	started, acquired := time.Now(), time.Time{}
	defer func() { r.timings.record(op, started, acquired, err) }()
	// Leave capacity for the current owners when multiple tabs look up logs.
	if op == "terminal-history" || op == "command-history" {
		select {
		case r.history <- struct{}{}:
			defer func() { <-r.history }()
		case <-ctx.Done():
			return result, ctx.Err()
		}
	}
	r.readMu.RLock()
	defer r.readMu.RUnlock()
	if r.Lost() {
		return result, ErrRegistryLost
	}
	tx, err := r.readers.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, err
	}
	acquired = time.Now()
	defer tx.Rollback()
	snapshot, err := read(ctx, tx)
	if err != nil {
		return result, err
	}
	if err := tx.Commit(); err != nil {
		return result, err
	}
	if r.Lost() {
		return result, ErrRegistryLost
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	return snapshot, nil
}

// Keep a short, process-local diagnostic history. Labels are fixed at the
// call sites. Never record SQL, arguments, input, actor IDs or error text.
type registryTiming struct {
	At        time.Time `json:"at"`
	Operation string    `json:"operation"`
	QueueMS   int64     `json:"queue_ms"`
	WorkMS    int64     `json:"work_ms"`
	Failed    bool      `json:"failed"`
}

type registryTimings struct {
	mu     sync.Mutex
	recent []registryTiming
}

func (d *registryTimings) record(op string, started, acquired time.Time, err error) {
	now := time.Now()
	if now.Sub(started) < 250*time.Millisecond {
		return
	}
	if acquired.IsZero() {
		acquired = now
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.recent) >= 32 {
		d.recent = slices.Delete(d.recent, 0, 1)
	}
	d.recent = append(d.recent, registryTiming{At: now.UTC(), Operation: op,
		QueueMS: acquired.Sub(started).Milliseconds(), WorkMS: now.Sub(acquired).Milliseconds(), Failed: err != nil})
}

func (r *LocalRegistry) SlowOperations() []registryTiming {
	r.timings.mu.Lock()
	defer r.timings.mu.Unlock()
	return append([]registryTiming{}, r.timings.recent...)
}
