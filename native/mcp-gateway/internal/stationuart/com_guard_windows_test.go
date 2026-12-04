package stationuart

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func guardedCOMTestPipe(t *testing.T) (*comHandle, windows.Handle) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(fmt.Sprintf(`\\.\pipe\decklab-guard-%d-%s`, os.Getpid(), t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	server, err := windows.CreateNamedPipe(name, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	port, err := ownCOMHandle(server)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = port.Close() })
	client, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(client) })
	// CreateFile connects its peer before the server calls ConnectNamedPipe.
	// This exercises the same Windows overlapped primitives without a device.
	var connected windows.Overlapped
	if err := windows.ConnectNamedPipe(server, &connected); !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		t.Fatalf("named-pipe peer did not connect: %v", err)
	}
	return port, client
}

func TestGuardedCOMWriteOnAnExistingWindowsHandle(t *testing.T) {
	port, peer := guardedCOMTestPipe(t)
	var guards int
	n, err := port.WriteGuarded(t.Context(), []byte("hello"), func(_ context.Context, accepted int) error {
		guards++
		if accepted != 0 {
			t.Fatalf("unexpected prior bytes: %d", accepted)
		}
		return nil
	})
	if err != nil || n != 5 || guards != 1 {
		t.Fatalf("write %d, checks %d: %v", n, guards, err)
	}
	buf := make([]byte, 5)
	var count uint32
	if err := windows.ReadFile(peer, buf, &count, nil); err != nil || count != 5 || string(buf) != "hello" {
		t.Fatalf("peer read %d %q: %v", count, buf, err)
	}
}

func TestGuardedCOMCancelWaitingWriterLeavesHandleAvailable(t *testing.T) {
	port, _ := guardedCOMTestPipe(t)
	port.writer <- struct{}{}
	defer func() { <-port.writer }()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	n, err := port.WriteGuarded(ctx, []byte("blocked"), func(context.Context, int) error {
		t.Fatal("writer without the gate reached authorization")
		return nil
	})
	if n != 0 || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrCOMWriteOutcomeUnknown) {
		t.Fatalf("cancelled queue wait wrote %d: %v", n, err)
	}
}

func TestGuardedCOMTargetsOnlyItsPendingWrite(t *testing.T) {
	port, peer := guardedCOMTestPipe(t)

	// Leave an independent read pending on the same handle. A handle-wide
	// CancelIoEx would cancel it too. COM-specific configuration is excluded
	// here because the kernel object is a local named pipe.
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(event)
	op := windows.Overlapped{HEvent: event}
	read := []byte{0}
	var received uint32
	var pin runtime.Pinner
	pin.Pin(&op)
	pin.Pin(&read[0])
	pin.Pin(&received)
	defer pin.Unpin()
	if err := windows.ReadFile(port.handle, read, &received, &op); !errors.Is(err, windows.ERROR_IO_PENDING) {
		t.Fatalf("the independent read must remain pending: %v", err)
	}
	defer func() {
		_ = windows.CancelIoEx(port.handle, &op)
		_ = windows.GetOverlappedResult(port.handle, &op, &received, true)
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type result struct {
		count int
		err   error
	}
	done := make(chan result, 1)
	go func() {
		data := make([]byte, 512*1024)
		data[0] = 'x'
		n, err := port.WriteGuarded(ctx, data, func(context.Context, int) error { return nil })
		done <- result{n, err}
	}()
	prefix := []byte{0}
	var prefixLen uint32
	if err := windows.ReadFile(peer, prefix, &prefixLen, nil); err != nil || prefixLen != 1 || prefix[0] != 'x' {
		t.Fatalf("peer did not see the start of the pending write: %x %d %v", prefix, prefixLen, err)
	}
	cancel()
	got := <-done
	if got.count != 0 || !errors.Is(got.err, ErrCOMWriteOutcomeUnknown) ||
		!errors.Is(got.err, context.Canceled) || !errors.Is(got.err, windows.ERROR_OPERATION_ABORTED) {
		t.Fatalf("cancelled pending write reported %d bytes: %v", got.count, got.err)
	}

	var replied uint32
	if err := windows.WriteFile(peer, []byte("r"), &replied, nil); err != nil || replied != 1 {
		t.Fatalf("open peer could not send its reply: %d %v", replied, err)
	}
	if err := windows.GetOverlappedResult(port.handle, &op, &received, true); err != nil || received != 1 || string(read) != "r" {
		t.Fatalf("the independent read was interrupted: %d %q %v", received, read, err)
	}
}
