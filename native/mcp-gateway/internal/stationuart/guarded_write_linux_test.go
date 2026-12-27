package stationuart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func newTestPTY(t *testing.T) (int, CaptureRequest) {
	t.Helper()
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(master) })
	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	index, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/dev/pts/%d", index)
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		t.Fatal(err)
	}
	req := CaptureRequest{
		Path: path, Identity: [3]uint64{uint64(stat.Dev), stat.Ino, uint64(stat.Rdev)},
		Baud: 115200, DataBits: 8, StopBits: 1, Parity: "N", Flow: "none",
	}
	return master, req
}

func guardedWritePTY(t *testing.T) (int, *Capture, CaptureRequest) {
	t.Helper()
	master, req := newTestPTY(t)
	capture, err := OpenCapture(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(capture.Close)
	return master, capture, req
}

func guardedWriteFDs(t *testing.T, identity [3]uint64, readers, writers int) {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	var readCount, writeCount int
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || checkUARTIdentity(fd, identity) != nil {
			continue
		}
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
		if err != nil {
			t.Fatal(err)
		}
		switch flags & unix.O_ACCMODE {
		case unix.O_RDONLY:
			readCount++
		case unix.O_WRONLY:
			writeCount++
			fdFlags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
			if err != nil || fdFlags&unix.FD_CLOEXEC == 0 || flags&unix.O_NONBLOCK == 0 {
				t.Fatalf("writer fd flags not nonblocking/close-on-exec: %#x %#x, %v", flags, fdFlags, err)
			}
		default:
			t.Fatalf("unexpected read/write descriptor %d for captured PTY", fd)
		}
	}
	if readCount != readers || writeCount != writers {
		t.Fatalf("PTY descriptors: readers=%d writers=%d, want %d and %d", readCount, writeCount, readers, writers)
	}
}

func readGuardedWritePTY(t *testing.T, master int, count int) []byte {
	t.Helper()
	got := make([]byte, count)
	poll := []unix.PollFd{{Fd: int32(master), Events: unix.POLLIN}}
	for offset := 0; offset < len(got); {
		ready, err := unix.Poll(poll, 1000)
		if err != nil || ready != 1 || poll[0].Revents&unix.POLLIN == 0 {
			t.Fatalf("missing PTY input at offset %d: %v", offset, err)
		}
		n, err := unix.Read(master, got[offset:])
		if err != nil || n < 1 {
			t.Fatalf("PTY read at offset %d returned %d: %v", offset, n, err)
		}
		offset += n
	}
	return got
}

func TestWriteGuardedPTYUsesSeparateWriteOnlyDescriptor(t *testing.T) {
	master, capture, req := guardedWritePTY(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	before, err := unix.IoctlGetTermios(capture.fd, unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte{0, 'a', '\n', 0xff}
	var steps []string
	n, err := WriteGuarded(ctx, req.Path, req.Identity, data, WriteGuards{
		BeforeOpen: func(context.Context) error {
			steps = append(steps, "admit")
			guardedWriteFDs(t, req.Identity, 1, 0)
			return nil
		},
		BeforeWrite: func(_ context.Context, written int) error {
			steps = append(steps, "authorize")
			guardedWriteFDs(t, req.Identity, 1, 1)
			if written != 0 {
				t.Fatalf("unexpected prior input: %d", written)
			}
			return nil
		},
	})
	if err != nil || n != len(data) || !slices.Equal(steps, []string{"admit", "authorize"}) {
		t.Fatalf("input %d/%d, steps %v: %v", n, len(data), steps, err)
	}
	if got := readGuardedWritePTY(t, master, n); !bytes.Equal(got, data) {
		t.Fatalf("PTY input = %x, want %x", got, data)
	}
	guardedWriteFDs(t, req.Identity, 1, 0)
	after, err := unix.IoctlGetTermios(capture.fd, unix.TCGETS)
	if err != nil || *before != *after {
		t.Fatalf("guarded writer changed capture termios: %v", err)
	}
}

func TestWriteGuardedPTYDenialAndStaleIdentityDoNotSendInput(t *testing.T) {
	master, _, req := guardedWritePTY(t)
	denied := errors.New("denied")
	ctx := t.Context()
	wrong := req.Identity
	wrong[1]++
	for _, tc := range []struct {
		name, path       string
		identity         [3]uint64
		admitErr         error
		wantBeforeWrites int
		wantErr          error
	}{
		{"admission denied before open", req.Path + "/missing", req.Identity, denied, 0, denied},
		{"stale identity", req.Path, wrong, nil, 0, nil},
		{"final authorization denied", req.Path, req.Identity, nil, 1, denied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			final := 0
			n, err := WriteGuarded(ctx, tc.path, tc.identity, []byte("blocked"), WriteGuards{
				BeforeOpen: func(context.Context) error { return tc.admitErr },
				BeforeWrite: func(context.Context, int) error {
					final++
					return denied
				},
			})
			if err == nil || n != 0 || final != tc.wantBeforeWrites || tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("wrote %d bytes after %d final checks: %v", n, final, err)
			}
			guardedWriteFDs(t, req.Identity, 1, 0)
			if _, err := unix.Read(master, make([]byte, 16)); !errors.Is(err, unix.EAGAIN) {
				t.Fatalf("PTY should have no input: %v", err)
			}
		})
	}
}

func TestWriteGuardedPTYReportsPartialPrefixOnCancellation(t *testing.T) {
	master, _, req := guardedWritePTY(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	data := bytes.Repeat([]byte{0, 1, 'Q', 0xff}, 256*1024)
	var offsets []int
	n, err := WriteGuarded(ctx, req.Path, req.Identity, data, WriteGuards{
		BeforeOpen: func(context.Context) error { return nil },
		BeforeWrite: func(_ context.Context, accepted int) error {
			offsets = append(offsets, accepted)
			if accepted > 0 {
				cancel()
			}
			return nil
		},
	})
	if !errors.Is(err, context.Canceled) || n <= 0 || n >= len(data) || !slices.Equal(offsets, []int{0, n}) {
		t.Fatalf("input = %d/%d, authorized offsets = %v: %v", n, len(data), offsets, err)
	}
	if got := readGuardedWritePTY(t, master, n); !bytes.Equal(got, data[:n]) {
		t.Fatalf("PTY prefix differs from first %d bytes", n)
	}
	guardedWriteFDs(t, req.Identity, 1, 0)
}

func TestWriteGuardedPTYBackpressureHonorsDeadline(t *testing.T) {
	master, _, req := guardedWritePTY(t)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	data := bytes.Repeat([]byte("bounded write"), 100*1024)
	n, err := WriteGuarded(ctx, req.Path, req.Identity, data, WriteGuards{
		BeforeOpen:  func(context.Context) error { return nil },
		BeforeWrite: func(context.Context, int) error { return nil },
	})
	if !errors.Is(err, context.DeadlineExceeded) || n <= 0 || n >= len(data) {
		t.Fatalf("input = %d/%d, expected a timed out partial write: %v", n, len(data), err)
	}
	if got := readGuardedWritePTY(t, master, n); !bytes.Equal(got, data[:n]) {
		t.Fatalf("PTY prefix differs from first %d bytes", n)
	}
	guardedWriteFDs(t, req.Identity, 1, 0)
}

func TestWriteGuardedDoesNotOpenAfterAdmissionCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n, err := WriteGuarded(ctx, "/nonexistent/fixture/tty", [3]uint64{}, []byte("test"), WriteGuards{
		BeforeOpen: func(context.Context) error {
			cancel()
			return nil
		},
		BeforeWrite: func(context.Context, int) error {
			t.Fatal("cancelled input must not reach the writer")
			return nil
		},
	})
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled admission returned %d bytes and %v", n, err)
	}
	n, err = WriteGuarded(ctx, "/nonexistent/fixture/tty", [3]uint64{}, []byte("test"), WriteGuards{})
	if n != 0 || !errors.Is(err, ErrWriteGuardsRequired) {
		t.Fatalf("missing guards returned %d bytes and %v", n, err)
	}
}

func TestGuardedWriteReauthorizesWithoutResendingAcceptedBytes(t *testing.T) {
	var authorizations []int
	var buffers []string
	var waits int
	results := []struct {
		count int
		err   error
	}{{0, unix.EINTR}, {2, nil}, {0, unix.EAGAIN}, {3, nil}}
	n, err := writeGuarded(t.Context(), []byte("abcde"),
		func(_ context.Context, written int) error {
			authorizations = append(authorizations, written)
			return nil
		},
		func(remaining []byte) (int, error) {
			step := results[len(buffers)]
			buffers = append(buffers, string(remaining))
			return step.count, step.err
		},
		func(context.Context) error {
			waits++
			return nil
		})
	if err != nil || n != 5 || waits != 1 ||
		!slices.Equal(authorizations, []int{0, 0, 2, 2}) ||
		!slices.Equal(buffers, []string{"abcde", "abcde", "cde", "cde"}) {
		t.Fatalf("wrote %d offsets %v attempts %v waits %d: %v", n, authorizations, buffers, waits, err)
	}
}

func TestGuardedWriteReportsZeroProgressAndPartialErrors(t *testing.T) {
	for _, tc := range []struct {
		count int
		err   error
		want  error
	}{{0, nil, io.ErrShortWrite}, {2, unix.EIO, unix.EIO}} {
		n, err := writeGuarded(t.Context(), []byte("abc"),
			func(context.Context, int) error { return nil },
			func([]byte) (int, error) { return tc.count, tc.err },
			func(context.Context) error {
				t.Fatal("no backpressure retry expected")
				return nil
			})
		if n != tc.count || !errors.Is(err, tc.want) {
			t.Fatalf("wrote %d, want %d, error %v, want %v", n, tc.count, err, tc.want)
		}
	}
}

func TestGuardedBytewisePTYStopsBeforeFirstDeniedByte(t *testing.T) {
	master, capture, req := guardedWritePTY(t)
	before, err := unix.IoctlGetTermios(capture.fd, unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	denied := errors.New("lease changed")
	opens := 0
	var offsets []int
	n, err := WriteGuarded(t.Context(), req.Path, req.Identity, []byte("abc\r"), WriteGuards{
		Bytewise:   true,
		BeforeOpen: func(context.Context) error { opens++; return nil },
		BeforeWrite: func(_ context.Context, at int) error {
			guardedWriteFDs(t, req.Identity, 1, 1)
			offsets = append(offsets, at)
			if at == 2 {
				return denied
			}
			return nil
		},
	})
	if !errors.Is(err, denied) || n != 2 || opens != 1 || !slices.Equal(offsets, []int{0, 1, 2}) || string(readGuardedWritePTY(t, master, 2)) != "ab" {
		t.Fatalf("wrote %d bytes with %d opens and guards %v: %v", n, opens, offsets, err)
	}
	guardedWriteFDs(t, req.Identity, 1, 0)
	after, e := unix.IoctlGetTermios(capture.fd, unix.TCGETS)
	if e != nil || *before != *after {
		t.Fatal("writer changed host tty settings", e)
	}
}

// Exercise the retained descriptor strategy on a Linux PTY too. Only the
// ownership ioctl and baud setup need a real Darwin kernel.
func TestCaptureRetainedWriter(t *testing.T) {
	master, capture, req := guardedWritePTY(t)
	var err error
	capture.writer, err = openWriter(req)
	if err != nil {
		t.Fatal(err)
	}
	guardedWriteFDs(t, req.Identity, 1, 1)
	before, err := unix.IoctlGetTermios(capture.fd, tcGet)
	if err != nil {
		t.Fatal(err)
	}
	denied := errors.New("revoked")
	guards := WriteGuards{
		BeforeOpen: func(context.Context) error { return nil },
		BeforeWrite: func(_ context.Context, written int) error {
			if written != 0 {
				return denied
			}
			return nil
		},
		Bytewise: true,
	}
	if n, err := capture.write(t.Context(), req, []byte("ab"), guards); n != 1 || !errors.Is(err, denied) {
		t.Fatal(n, err)
	}
	if data := readGuardedWritePTY(t, master, 1); string(data) != "a" {
		t.Fatal(data)
	}
	_, replacement := newTestPTY(t)
	wrongPath := req
	wrongPath.Path = replacement.Path
	for _, stale := range []CaptureRequest{wrongPath, replacement} {
		if n, err := capture.write(t.Context(), stale, []byte("x"), guards); n != 0 || err == nil {
			t.Fatal("accepted stale descriptor or path", n, err)
		}
	}
	guards.BeforeOpen = func(context.Context) error { return denied }
	if n, err := capture.write(t.Context(), req, []byte("c"), guards); n != 0 || !errors.Is(err, denied) {
		t.Fatal(n, err)
	}
	guardedWriteFDs(t, req.Identity, 1, 1)
	if after, err := unix.IoctlGetTermios(capture.fd, tcGet); err != nil || *before != *after {
		t.Fatal("writing reconfigured the reader", err)
	}
}
