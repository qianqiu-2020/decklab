package stationadb

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationexec"
)

// Channel prepares the transport before the caller durably records an issue.
// Run is single-use. A transport failure never starts a second process.
type Channel interface {
	Engine() string
	Run(context.Context, string, io.Reader, io.Writer, io.Writer) (int, error)
	Close() error
}

var ErrDispatch = errors.New("command dispatch not confirmed")

type Dial func(context.Context) (net.Conn, error)

func localDial(ctx context.Context) (net.Conn, error) {
	return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", "127.0.0.1:5037")
}

type adbChannel struct {
	conn     net.Conn
	usb      usbEndpoint
	path, id string
	used     atomic.Bool
}

func prepareADB(ctx context.Context, d Device, path string, dial Dial) (Channel, error) {
	if !validTransportID(d.Transport) {
		return nil, ErrUnknown
	}
	support, e := supportsRawCommand(func() (net.Conn, error) { return dial(ctx) }, d.Transport)
	if e != nil || ctx.Err() != nil {
		return nil, ErrListing
	}
	if !support || os.Getenv("DECKLAB_NATIVE_ADB_COMMAND") == "0" {
		if path == "" || os.Getenv("DECKLAB_NATIVE_ADB_COMMAND") == "1" {
			return nil, ErrListing
		}
		return &adbChannel{path: path, id: d.Transport}, nil
	}
	conn, e := dial(ctx)
	if e != nil {
		return nil, ErrListing
	}
	release := context.AfterFunc(ctx, func() { conn.Close() })
	defer release()
	if conn.SetDeadline(time.Now().Add(setupTimeout)) != nil || smartRequest(conn, "host:transport-id:"+d.Transport) != nil || ctx.Err() != nil {
		conn.Close()
		return nil, ErrListing
	}
	return &adbChannel{conn: conn, id: d.Transport, usb: usbEndpoint{d.Port, d.Generation}}, nil
}
func (a *adbChannel) Engine() string {
	if a.conn == nil {
		return "adb-shell-cli"
	}
	return "native-adb-shell-v2"
}
func (a *adbChannel) Close() error {
	if a.conn != nil {
		return a.conn.Close()
	}
	return nil
}
func (a *adbChannel) Run(ctx context.Context, script string, input io.Reader, out, stderr io.Writer) (int, error) {
	if a.used.Swap(true) || ctx.Err() != nil {
		return -1, ErrDispatch
	}
	if a.conn == nil {
		cmd := exec.CommandContext(ctx, a.path, "-t", a.id, "shell", script)
		stationexec.NoWindow(cmd)
		cmd.Env = append(os.Environ(), "ADB_SERVER_SOCKET=tcp:5037")
		cmd.WaitDelay = time.Second
		cmd.Stdout, cmd.Stderr, cmd.Stdin = out, stderr, input
		err := cmd.Run()
		if cmd.ProcessState == nil {
			return -1, ErrDispatch
		}
		return cmd.ProcessState.ExitCode(), err
	}
	conn := a.conn
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if conn.SetDeadline(time.Now().Add(setupTimeout)) != nil || smartRequest(conn, "shell,v2,raw:"+script) != nil || conn.SetDeadline(time.Time{}) != nil {
		return -1, ErrDispatch
	}
	// A request/response reader may be waiting for the next event from
	// stdout. Wake it before joining the pump on *every* transport exit.
	// Ordinary uploads have no callbacks or additional ownership here.
	dialogue, interactive := input.(interface{ StopInput() })
	var stopped atomic.Bool
	var failed atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		if input != nil {
			raw := make([]byte, 32<<10)
			for {
				n, err := input.Read(raw)
				if n > 0 {
					if (frame{channel: stdinChannel, data: raw[:n]}).write(conn) != nil {
						failed.Store(true)
						return
					}
					a.usb.count(n, 0)
				}
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					failed.Store(true)
					return
				}
			}
		}
		if (frame{channel: closeStdin}).write(conn) != nil && input != nil && !(interactive && stopped.Load()) {
			failed.Store(true)
		}
	}()
	finish := func() {
		if stopped.Swap(true) {
			return
		}
		if interactive {
			dialogue.StopInput()
		}
		conn.Close()
		<-done
	}
	defer finish()
	for {
		f, err := readFrame(conn)
		if err != nil {
			return -1, ErrDispatch
		}
		switch f.channel {
		case stdoutChannel, stderrChannel:
			a.usb.count(0, len(f.data))
			dest := out
			if f.channel == stderrChannel {
				dest = stderr
			}
			if _, e := dest.Write(f.data); e != nil {
				return -1, ErrDispatch
			}
		case closeStdin:
			continue
		case exitChannel:
			if len(f.data) != 1 {
				return -1, ErrDispatch
			}
			finish()
			if failed.Load() {
				return -1, ErrDispatch
			}
			return int(f.data[0]), nil
		default:
			return -1, ErrDispatch
		}
	}
}
