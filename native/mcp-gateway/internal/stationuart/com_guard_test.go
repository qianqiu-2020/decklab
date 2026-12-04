package stationuart

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"
)

func TestGuardedCOMReauthorizesOnlyUnacceptedSuffix(t *testing.T) {
	var offsets []int
	var payloads []string
	n, err := writeCOMGuarded(t.Context(), []byte("abcdef"),
		func(_ context.Context, accepted int) error {
			offsets = append(offsets, accepted)
			return nil
		},
		func(data []byte) (int, error) {
			payloads = append(payloads, string(data))
			return min(len(data), 2), nil
		})
	if n != 6 || err != nil || !slices.Equal(offsets, []int{0, 2, 4}) ||
		!slices.Equal(payloads, []string{"abcdef", "cdef", "ef"}) {
		t.Fatalf("count %d, checks %v, writes %v: %v", n, offsets, payloads, err)
	}
}

func TestGuardedCOMKeepsOnlyConfirmedPrefixAfterFailedCompletion(t *testing.T) {
	denial := errors.New("authorization revoked")
	for _, tc := range []struct {
		name         string
		authorizeErr error
		count        int
		writeErr     error
		want         error
		wantWrites   int
	}{
		{"revoked after first write", denial, 0, nil, denial, 1},
		{"zero completion", nil, 0, nil, io.ErrShortWrite, 2},
		{"ambiguous completion", nil, 3, ErrCOMWriteOutcomeUnknown, ErrCOMWriteOutcomeUnknown, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			n, err := writeCOMGuarded(t.Context(), []byte("abcdef"),
				func(_ context.Context, accepted int) error {
					if accepted > 0 {
						return tc.authorizeErr
					}
					return nil
				},
				func(data []byte) (int, error) {
					calls++
					if calls == 1 {
						return 2, nil
					}
					if string(data) != "cdef" {
						t.Errorf("unexpected retry: %q", data)
					}
					return tc.count, tc.writeErr
				})
			if n != 2 || calls != tc.wantWrites || !errors.Is(err, tc.want) {
				t.Fatalf("count %d after %d writes: %v", n, calls, err)
			}
		})
	}
}

func TestGuardedCOMCancellationBeforeSubmitDoesNotWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n, err := writeCOMGuarded(ctx, []byte("x"),
		func(context.Context, int) error {
			cancel()
			return nil
		},
		func([]byte) (int, error) {
			t.Fatal("cancelled request reached COM submission")
			return 0, nil
		})
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled authorization returned %d: %v", n, err)
	}
}

func TestGuardedCOMWaitDrainsCancelCallbackButKeepsSuccessfulCompletion(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pending, callbackStarted, finishCancel := make(chan struct{}), make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- finishGuardedCOMWrite(ctx, func() error {
			close(pending)
			<-callbackStarted
			return nil // I/O can complete while the cancellation is being sent.
		}, func() {
			close(callbackStarted)
			<-finishCancel
		})
	}()
	<-pending
	cancel()
	<-callbackStarted
	select {
	case err := <-finished:
		close(finishCancel)
		t.Fatalf("write returned before cancellation stopped using the operation: %v", err)
	case <-time.After(10 * time.Millisecond):
	}
	close(finishCancel)
	if err := <-finished; err != nil {
		t.Fatalf("A confirmed completion must remain successful: %v", err)
	}
}
