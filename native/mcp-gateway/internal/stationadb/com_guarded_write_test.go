package stationadb

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationuart"
)

type guardedCOMFixturePort struct {
	*fakeCOMPort
	run func(context.Context, []byte, func(context.Context, int) error) (int, error)
}

func (p *guardedCOMFixturePort) WriteGuarded(ctx context.Context, data []byte, authorize func(context.Context, int) error) (int, error) {
	return p.run(ctx, data, authorize)
}

func openGuardedCOMFixture(t *testing.T, port stationuart.COMPort) (*comService, *net.TCPConn, string, <-chan error) {
	t.Helper()
	opened := false
	service := &comService{ports: make(map[string]comAttachment), open: func(name string) (stationuart.COMPort, error) {
		if name != "COM7" || opened {
			return nil, errors.New("unexpected COM open")
		}
		opened = true
		return port, nil
	}}
	reader, done := comClient(t, service, request{Operation: "open-com", UART: &stationuart.CaptureRequest{Path: "COM7"}})
	expectCOMFrame(t, reader, readyChannel)
	writeCOMFixtureFrame(t, reader, frame{channel: readyChannel})
	token := expectCOMFrame(t, reader, readyChannel)
	if !comSessionPattern.Match(token) {
		t.Fatal("capture did not issue a token")
	}
	return service, reader, string(token), done
}

func writeCOMFixtureFrame(t *testing.T, client io.Writer, f frame) {
	t.Helper()
	if err := f.write(client); err != nil {
		t.Fatal(err)
	}
}

func startGuardedCOMFixture(t *testing.T, service *comService, token string, data []byte) (*net.TCPConn, []byte, <-chan error) {
	t.Helper()
	conn, done := comClient(t, service, request{Operation: "write-com-guarded", COMSession: token})
	id := expectCOMFrame(t, conn, readyChannel)
	if len(id) != comOperationIDSize {
		t.Fatalf("operation ID size is %d", len(id))
	}
	if data != nil {
		writeCOMFixtureFrame(t, conn, frame{stdinChannel, data})
	}
	return conn, id, done
}

func expectGuardQuestion(t *testing.T, conn io.Reader, ordinal, accepted uint32) []byte {
	t.Helper()
	question := expectCOMFrame(t, conn, comWriteChallenge)
	if len(question) != comChallengeSize ||
		binary.LittleEndian.Uint32(question[16:20]) != ordinal ||
		binary.LittleEndian.Uint32(question[20:24]) != accepted {
		t.Fatalf("unexpected challenge ordinal or prefix: %x", question)
	}
	return question
}

func expectGuardedCOMResult(t *testing.T, conn io.Reader, id []byte, status comWriteStatus, count uint32, done <-chan error) {
	t.Helper()
	got := expectCOMFrame(t, conn, comWriteResult)
	if len(got) != comResultSize || !bytes.Equal(got[:comOperationIDSize], id) ||
		binary.LittleEndian.Uint32(got[16:20]) != count || got[20] != byte(status) {
		t.Fatalf("unexpected completion count/status: %x, want %d/%d", got, count, status)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestGuardedCOMLoopbackAuthorizesEachSuffixWithoutReopening(t *testing.T) {
	port := &guardedCOMFixturePort{fakeCOMPort: newFakeCOM(nil)}
	port.run = func(ctx context.Context, data []byte, authorize func(context.Context, int) error) (int, error) {
		if err := authorize(ctx, 0); err != nil {
			return 0, err
		}
		_, _ = port.Write(data[:2])
		if err := authorize(ctx, 2); err != nil {
			return 2, err
		}
		n, err := port.Write(data[2:])
		return 2 + n, err
	}
	service, reader, token, readerDone := openGuardedCOMFixture(t, port)
	client, id, done := startGuardedCOMFixture(t, service, token, []byte("input"))
	first := expectGuardQuestion(t, client, 1, 0)
	select {
	case <-port.wrote:
		t.Fatal("driver reached COM before authorization")
	default:
	}
	writeCOMFixtureFrame(t, client, frame{comWriteAnswer, append(first, 1)})
	if prefix := guardedCOMDriverWrite(t, port.wrote); string(prefix) != "in" {
		t.Fatalf("wrong initial prefix: %q", prefix)
	}
	second := expectGuardQuestion(t, client, 2, 2)
	if bytes.Equal(first[:comOperationIDSize], second[:comOperationIDSize]) {
		t.Fatal("two attempts shared a challenge nonce")
	}
	writeCOMFixtureFrame(t, client, frame{comWriteAnswer, append(second, 1)})
	if suffix := guardedCOMDriverWrite(t, port.wrote); string(suffix) != "put" {
		t.Fatalf("wrong write suffix: %q", suffix)
	}
	expectGuardedCOMResult(t, client, id, comWriteComplete, 5, done)
	port.read <- []byte("capture remains live")
	if got := expectCOMFrame(t, reader, stdoutChannel); string(got) != "capture remains live" {
		t.Fatalf("capture changed during write: %q", got)
	}
	if err := reader.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	expectCOMFrame(t, reader, exitChannel)
	if err := <-readerDone; err != nil {
		t.Fatal(err)
	}
}

func TestGuardedCOMLoopbackDenialAndStaleApprovalCannotWriteSuffix(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply func([]byte, []byte) []byte
		want  comWriteStatus
	}{
		{"denial", func(_ []byte, next []byte) []byte { return append(next, 0) }, comWriteDenied},
		{"stale approval", func(first, _ []byte) []byte { return append(first, 1) }, comWriteFailed},
		{"invalid decision", func(_ []byte, next []byte) []byte { return append(next, 2) }, comWriteFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := &guardedCOMFixturePort{fakeCOMPort: newFakeCOM(nil)}
			port.run = func(ctx context.Context, data []byte, authorize func(context.Context, int) error) (int, error) {
				if err := authorize(ctx, 0); err != nil {
					return 0, err
				}
				_, _ = port.Write(data[:2])
				if err := authorize(ctx, 2); err != nil {
					return 2, err
				}
				t.Error("the driver was allowed to write a rejected suffix")
				return len(data), nil
			}
			service, _, token, _ := openGuardedCOMFixture(t, port)
			client, id, done := startGuardedCOMFixture(t, service, token, []byte("command"))
			first := expectGuardQuestion(t, client, 1, 0)
			writeCOMFixtureFrame(t, client, frame{comWriteAnswer, append(first, 1)})
			guardedCOMDriverWrite(t, port.wrote)
			second := expectGuardQuestion(t, client, 2, 2)
			writeCOMFixtureFrame(t, client, frame{comWriteAnswer, tc.reply(first, second)})
			expectGuardedCOMResult(t, client, id, tc.want, 2, done)
		})
	}
}

func guardedCOMDriverWrite(t *testing.T, written <-chan []byte) []byte {
	t.Helper()
	select {
	case data := <-written:
		return data
	case <-time.After(time.Second):
		t.Fatal("authorized write did not reach the COM driver")
		return nil
	}
}

func waitGuardedCOMDriver(t *testing.T, event <-chan struct{}) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(time.Second):
		t.Fatal("COM driver did not reach the expected stage")
	}
}

func TestGuardedCOMLoopbackCancelsPendingDriverWithoutClosingCapture(t *testing.T) {
	for _, tc := range []struct {
		name          string
		completionErr error
		status        comWriteStatus
	}{
		{"known prefix", context.Canceled, comWriteCancelled},
		{"uncertain completion", stationuart.ErrCOMWriteOutcomeUnknown, comWriteUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := &guardedCOMFixturePort{fakeCOMPort: newFakeCOM(nil)}
			pending, cancelled := make(chan struct{}), make(chan struct{})
			port.run = func(ctx context.Context, data []byte, authorize func(context.Context, int) error) (int, error) {
				if err := authorize(ctx, 0); err != nil {
					return 0, err
				}
				_, _ = port.Write(data[:3])
				if err := authorize(ctx, 3); err != nil {
					return 3, err
				}
				close(pending)
				<-ctx.Done()
				close(cancelled)
				return 3, tc.completionErr
			}
			service, reader, token, _ := openGuardedCOMFixture(t, port)
			client, id, done := startGuardedCOMFixture(t, service, token, []byte("command"))
			first := expectGuardQuestion(t, client, 1, 0)
			writeCOMFixtureFrame(t, client, frame{comWriteAnswer, append(first, 1)})
			guardedCOMDriverWrite(t, port.wrote)
			second := expectGuardQuestion(t, client, 2, 3)
			writeCOMFixtureFrame(t, client, frame{comWriteAnswer, append(second, 1)})
			waitGuardedCOMDriver(t, pending)
			if err := client.CloseWrite(); err != nil {
				t.Fatal(err)
			}
			waitGuardedCOMDriver(t, cancelled)
			expectGuardedCOMResult(t, client, id, tc.status, 3, done)
			select {
			case <-port.closing:
				t.Fatal("write cancellation closed the capture handle")
			default:
			}
			port.read <- []byte("same COM reader")
			if got := expectCOMFrame(t, reader, stdoutChannel); string(got) != "same COM reader" {
				t.Fatalf("capture lost data during cancellation: %q", got)
			}
		})
	}
}

func TestGuardedCOMLoopbackRetiringCaptureCancelsWriteAndRejectsOldToken(t *testing.T) {
	port := &guardedCOMFixturePort{fakeCOMPort: newFakeCOM(nil)}
	started, cancelled := make(chan struct{}), make(chan struct{})
	port.run = func(ctx context.Context, _ []byte, authorize func(context.Context, int) error) (int, error) {
		close(started)
		err := authorize(ctx, 0)
		if ctx.Err() != nil {
			close(cancelled)
		}
		return 0, err
	}
	service, reader, token, readerDone := openGuardedCOMFixture(t, port)
	client, id, done := startGuardedCOMFixture(t, service, token, []byte("command"))
	waitGuardedCOMDriver(t, started)
	expectGuardQuestion(t, client, 1, 0)
	if err := reader.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	waitGuardedCOMDriver(t, cancelled)
	expectGuardedCOMResult(t, client, id, comWriteCancelled, 0, done)
	expectCOMFrame(t, reader, exitChannel)
	if err := <-readerDone; err != nil {
		t.Fatal(err)
	}
	_, refused := comClient(t, service, request{Operation: "write-com-guarded", COMSession: token})
	if err := <-refused; err == nil {
		t.Fatal("retired capture token was accepted")
	}
}

func TestGuardedCOMLoopbackRejectsAlternateTargetAndHandlesCloseBeforeInput(t *testing.T) {
	port := &guardedCOMFixturePort{fakeCOMPort: newFakeCOM(nil)}
	port.run = func(context.Context, []byte, func(context.Context, int) error) (int, error) {
		t.Error("invalid request reached the COM writer")
		return 0, errors.New("unexpected driver call")
	}
	service, reader, token, readerDone := openGuardedCOMFixture(t, port)
	_, rejected := comClient(t, service, request{Operation: "write-com-guarded", COMSession: token,
		UART: &stationuart.CaptureRequest{Path: "COM8"}})
	if err := <-rejected; err == nil {
		t.Fatal("caller-supplied COM target was accepted")
	}
	client, id, done := startGuardedCOMFixture(t, service, token, nil)
	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	expectGuardedCOMResult(t, client, id, comWriteCancelled, 0, done)

	// Retirement also wakes a token-bound writer still waiting for its input.
	client, id, done = startGuardedCOMFixture(t, service, token, nil)
	if err := reader.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	expectGuardedCOMResult(t, client, id, comWriteCancelled, 0, done)
	expectCOMFrame(t, reader, exitChannel)
	if err := <-readerDone; err != nil {
		t.Fatal(err)
	}
}

func TestGuardedCOMLoopbackDeniesFirstAttemptWithZeroAcceptedBytes(t *testing.T) {
	port := &guardedCOMFixturePort{fakeCOMPort: newFakeCOM(nil)}
	port.run = func(ctx context.Context, data []byte, authorize func(context.Context, int) error) (int, error) {
		if err := authorize(ctx, 0); err != nil {
			return 0, err
		}
		t.Error("a denied first attempt reached the COM handle")
		return port.Write(data)
	}
	service, _, token, _ := openGuardedCOMFixture(t, port)
	client, id, done := startGuardedCOMFixture(t, service, token, []byte("command"))
	first := expectGuardQuestion(t, client, 1, 0)
	writeCOMFixtureFrame(t, client, frame{comWriteAnswer, append(first, 0)})
	expectGuardedCOMResult(t, client, id, comWriteDenied, 0, done)
}

func TestGuardedCOMLoopbackDoesNotDowngradeToUnguardedPort(t *testing.T) {
	port := newFakeCOM(nil)
	service, _, token, _ := openGuardedCOMFixture(t, port)
	_, done := comClient(t, service, request{Operation: "write-com-guarded", COMSession: token})
	if err := <-done; !errors.Is(err, stationuart.ErrCOMUnsupported) {
		t.Fatalf("port without guarded writes did not refuse the request: %v", err)
	}
	select {
	case <-port.wrote:
		t.Fatal("guarded write fell back to a plain write")
	default:
	}
}

func TestGuardedCOMLoopbackDoesNotConfirmUnapprovedReportedBytes(t *testing.T) {
	port := &guardedCOMFixturePort{fakeCOMPort: newFakeCOM(nil)}
	port.run = func(ctx context.Context, data []byte, authorize func(context.Context, int) error) (int, error) {
		if err := authorize(ctx, 0); err != nil {
			return 0, err
		}
		_, _ = port.Write(data[:2])
		_ = authorize(ctx, 2)
		return len(data), nil // A faulty driver must not turn the previous approval into a full receipt.
	}
	service, _, token, _ := openGuardedCOMFixture(t, port)
	client, id, done := startGuardedCOMFixture(t, service, token, []byte("command"))
	first := expectGuardQuestion(t, client, 1, 0)
	writeCOMFixtureFrame(t, client, frame{comWriteAnswer, append(first, 1)})
	guardedCOMDriverWrite(t, port.wrote)
	second := expectGuardQuestion(t, client, 2, 2)
	writeCOMFixtureFrame(t, client, frame{comWriteAnswer, append(second, 0)})
	expectGuardedCOMResult(t, client, id, comWriteUnknown, 2, done)
}
