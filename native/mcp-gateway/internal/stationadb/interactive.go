package stationadb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

// Terminal has a single reader. The session owner serializes input and resize,
// retaining the same socket and transport ID for its entire lifetime.
type Terminal interface {
	Receive() ([]byte, error)
	Send([]byte) error
	Resize(int, int) error
	Close() error
}

type adbTerminal struct {
	net.Conn
	first []byte
	usb   usbEndpoint
}

func OpenADBTerminal(ctx context.Context, d Device, rows, cols int) (Terminal, error) {
	return dialTerminal(ctx, d, rows, cols, localDial)
}
func dialTerminal(ctx context.Context, d Device, rows, cols int, dial Dial) (Terminal, error) {
	if !validGrid(rows, cols) || !validTransportID(d.Transport) || !ValidBoot(d.BootID) || d.Serial == "" {
		return nil, ErrUnknown
	}
	conn, e := dial(ctx)
	if e != nil {
		return nil, ErrListing
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	f, e := open(conn, request{Rows: rows, Cols: cols, TransportID: d.Transport, Serial: d.Serial, BootID: d.BootID, IdentityScript: d.IdentityScript()})
	if e != nil || ctx.Err() != nil {
		conn.Close()
		return nil, ErrChanged
	}
	t := &adbTerminal{conn, f.data, usbEndpoint{d.Port, d.Generation}}
	t.usb.count(0, len(f.data))
	return t, nil
}
func (t *adbTerminal) Receive() ([]byte, error) {
	if len(t.first) > 0 {
		b := t.first
		t.first = nil
		return b, nil
	}
	for {
		f, e := readFrame(t.Conn)
		if e != nil {
			return nil, e
		}
		switch f.channel {
		case stdoutChannel, stderrChannel:
			if len(f.data) > 0 {
				t.usb.count(0, len(f.data))
				return f.data, nil
			}
		case exitChannel:
			return nil, io.EOF
		default:
			return nil, ErrDispatch
		}
	}
}
func (t *adbTerminal) write(f frame) error {
	if len(f.data) > frameLimit {
		return ErrDispatch
	}
	if e := t.SetWriteDeadline(time.Now().Add(setupTimeout)); e != nil {
		return e
	}
	return f.write(t.Conn)
}
func (t *adbTerminal) Send(b []byte) error {
	if err := t.write(frame{stdinChannel, b}); err != nil {
		return err
	}
	t.usb.count(len(b), 0)
	return nil
}
func (t *adbTerminal) Resize(rows, cols int) error {
	if !validGrid(rows, cols) {
		return ErrDispatch
	}
	return t.write(frame{resizeChannel, []byte(fmt.Sprintf("%dx%d,0x0\x00", rows, cols))})
}

type sshTerminal struct {
	*sshChannel
	in  io.WriteCloser
	out *io.PipeReader
}

func (t *sshTerminal) Close() error {
	t.out.Close()
	return t.sshChannel.Close()
}
func (t *sshTerminal) Receive() ([]byte, error) {
	raw := make([]byte, 32<<10)
	n, e := t.out.Read(raw)
	return raw[:n], e
}
func (t *sshTerminal) Send(b []byte) error {
	timer := time.AfterFunc(setupTimeout, func() { t.Close() })
	defer timer.Stop()
	n, e := t.in.Write(b)
	if e == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return e
}
func (t *sshTerminal) Resize(rows, cols int) error {
	if !validGrid(rows, cols) {
		return ErrDispatch
	}
	timer := time.AfterFunc(setupTimeout, func() { t.Close() })
	defer timer.Stop()
	return t.session.WindowChange(rows, cols)
}

// Password sessions retain the existing board-reflash behavior. A managed
// signing key is only offered to the host verified at enrollment.
func OpenSSHTerminal(ctx context.Context, o SSHOptions, rows, cols int, check func() error) (Terminal, error) {
	req := o.request()
	if !req.validLogin() || !validGrid(rows, cols) {
		return nil, ErrSSHConnect
	}
	cfg := interactiveConfig(req)
	if o.Signer != nil || o.LoginSource == "key" {
		var err error
		cfg, err = o.pinnedConfig(req, o.HostKeys)
		if err != nil {
			return nil, err
		}
	}
	ch, e := connectSSH(ctx, req, cfg)
	if e != nil {
		return nil, e
	}
	ready := false
	defer func() {
		if !ready {
			ch.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { ch.Close() })
	defer stop()
	if e = check(); e != nil {
		return nil, e
	}
	if ch.remote.SetDeadline(time.Now().Add(setupTimeout)) != nil || ch.session.RequestPty("xterm-256color", rows, cols, ssh.TerminalModes{}) != nil {
		return nil, ErrSSHConnect
	}
	in, e := ch.session.StdinPipe()
	if e != nil {
		return nil, ErrSSHConnect
	}
	out, w := io.Pipe()
	ch.session.Stdout, ch.session.Stderr = w, w
	if ch.session.Shell() != nil || ch.remote.SetDeadline(time.Time{}) != nil || ctx.Err() != nil {
		out.Close()
		w.Close()
		return nil, ErrSSHConnect
	}
	done := make(chan struct{})
	go keepSSHAlive(ch.client, ch.remote, done)
	go func() {
		defer close(done)
		err := ch.session.Wait()
		var exit *ssh.ExitError
		var missing *ssh.ExitMissingError
		if errors.As(err, &exit) || errors.As(err, &missing) {
			err = nil
		}
		_ = w.CloseWithError(err)
	}()
	ready = true
	return &sshTerminal{ch, in, out}, nil
}
