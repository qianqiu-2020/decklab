package stationadb

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationuart"
)

type fakeCOMPort struct {
	configured      chan stationuart.CaptureRequest
	read, wrote     chan []byte
	closing, closed chan struct{}
	allowClose      <-chan struct{}
	configureError  error
}

func newFakeCOM(allowClose <-chan struct{}) *fakeCOMPort {
	return &fakeCOMPort{configured: make(chan stationuart.CaptureRequest, 1),
		read: make(chan []byte, 1), wrote: make(chan []byte, 1), closing: make(chan struct{}),
		closed: make(chan struct{}), allowClose: allowClose}
}

func (p *fakeCOMPort) Configure(req stationuart.CaptureRequest) error {
	p.configured <- req
	return p.configureError
}

func (p *fakeCOMPort) Read(dst []byte) (int, error) {
	select {
	case data := <-p.read:
		return copy(dst, data), nil
	case <-p.closed:
		return 0, net.ErrClosed
	}
}

func (p *fakeCOMPort) Write(src []byte) (int, error) {
	p.wrote <- append([]byte(nil), src...)
	return len(src), nil
}

func (p *fakeCOMPort) Close() error {
	close(p.closing)
	if p.allowClose != nil {
		<-p.allowClose
	}
	close(p.closed)
	return nil
}

func comClient(t *testing.T, service *comService, req request) (*net.TCPConn, <-chan error) {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	done := make(chan error, 1)
	go func() {
		local, err := listener.Accept()
		if err == nil {
			defer local.Close()
			err = serve(local, testKey, func() {}, func() (net.Conn, error) {
				return nil, errors.New("COM must not reach the ADB server")
			}, service, nil, nil)
		}
		done <- err
	}()
	client, err := net.DialTCP("tcp4", nil, listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	req.Key = testKey
	if err := json.NewEncoder(client).Encode(req); err != nil {
		t.Fatal(err)
	}
	return client, done
}

func expectCOMFrame(t *testing.T, reader io.Reader, channel byte) []byte {
	t.Helper()
	result, err := readFrame(reader)
	if err != nil || result.channel != channel {
		t.Fatalf("expected frame %d; got %+v, %v", channel, result, err)
	}
	return result.data
}

func TestCOMReadWriteAndReleaseUseOneOwner(t *testing.T) {
	allowClose := make(chan struct{}, 1)
	t.Cleanup(func() { close(allowClose) })
	port := newFakeCOM(allowClose)
	service := &comService{ports: make(map[string]stationuart.COMPort), open: func(name string) (stationuart.COMPort, error) {
		if name != "COM7" {
			return nil, errors.New("wrong COM attachment")
		}
		return port, nil
	}}
	reader, readerDone := comClient(t, service, request{Operation: "open-com", UART: &stationuart.CaptureRequest{Path: "COM7", Baud: 115200}})
	if ready := expectCOMFrame(t, reader, readyChannel); len(ready) != 0 || len(port.configured) != 0 {
		t.Fatal("handle configured before the collector confirmed its identity")
	}
	if err := (frame{channel: readyChannel}).write(reader); err != nil {
		t.Fatal(err)
	}
	token := expectCOMFrame(t, reader, readyChannel)
	if len(token) != 64 || (<-port.configured).Baud != 115200 {
		t.Fatal("configuration and session binding were not acknowledged")
	}

	// The single owner can write even while the reader has no more bytes.
	writer, writeDone := comClient(t, service, request{Operation: "write-com", COMSession: string(token)})
	expectCOMFrame(t, writer, readyChannel)
	if err := (frame{stdinChannel, []byte("input")}).write(writer); err != nil {
		t.Fatal(err)
	}
	if count := binary.LittleEndian.Uint32(expectCOMFrame(t, writer, comWritten)); count != 5 || string(<-port.wrote) != "input" {
		t.Fatal("write did not go to the handle of the live reader")
	}
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	port.read <- []byte("output")
	if data := expectCOMFrame(t, reader, stdoutChannel); string(data) != "output" {
		t.Fatal("wrong serial output")
	}
	if err := reader.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-port.closing:
	case <-time.After(time.Second):
		t.Fatal("no release after the owner disconnected")
	}
	_, refused := comClient(t, service, request{Operation: "write-com", COMSession: string(token)})
	if err := <-refused; err == nil {
		t.Fatal("a stale writer reached a closing COM handle")
	}
	if err := reader.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := readFrame(reader); err == nil {
		t.Fatal("release was acknowledged before the handle closed")
	}
	if err := reader.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	allowClose <- struct{}{}
	expectCOMFrame(t, reader, exitChannel)
	if err := <-readerDone; err != nil {
		t.Fatal(err)
	}
}

func TestCOMNoConfigurationWithoutProofAndFallbackRequiresClose(t *testing.T) {
	for _, confirm := range []bool{false, true} {
		port := newFakeCOM(nil)
		port.configureError = stationuart.ErrCOMUnsupported
		service := &comService{ports: make(map[string]stationuart.COMPort), open: func(string) (stationuart.COMPort, error) { return port, nil }}
		client, done := comClient(t, service, request{Operation: "open-com", UART: &stationuart.CaptureRequest{Path: "COM7"}})
		expectCOMFrame(t, client, readyChannel)
		if confirm {
			if err := (frame{channel: readyChannel}).write(client); err != nil {
				t.Fatal(err)
			}
			expectCOMFrame(t, client, comUnsupported)
			select {
			case <-port.closed:
			default:
				t.Fatal("fallback offered before closing the native handle")
			}
		} else if err := client.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if (len(port.configured) != 0) != confirm {
			t.Fatal("did not preserve collector-before-mutation ordering")
		}
	}
}
