package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// USB uses the collector's selected transport. There is no adb forward
// rule to survive the worker and no implicit selection of another board.
func transportID(id string) bool {
	n, err := strconv.ParseUint(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == id
}

type pipe struct {
	io.ReadCloser
	stdin io.WriteCloser
	cmd   *exec.Cmd
	once  sync.Once
}

func adbPipe(argv []string, endpoint string) (*pipe, error) {
	if len(argv) != 6 || argv[0] == "" || argv[1] != "-t" || !transportID(argv[2]) ||
		(endpoint != "" && endpoint != argv[2]) || argv[3] != "shell" || argv[4] != "-T" || argv[5] == "" {
		return nil, errConfig
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	r, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	w, err := cmd.StdinPipe()
	if err != nil {
		r.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		r.Close()
		w.Close()
		return nil, err
	}
	return &pipe{ReadCloser: r, stdin: w, cmd: cmd}, nil
}

func (p *pipe) Write(b []byte) (int, error) { return p.stdin.Write(b) }
func (p *pipe) Close() error {
	p.once.Do(func() {
		p.stdin.Close()
		p.ReadCloser.Close()
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
	})
	return nil
}

type relay struct {
	listener net.Listener
	cancel   context.CancelFunc
	done     chan struct{}
	handover *pipe
}

func newRelay(endpoint string, port int, argv []string) (*relay, error) {
	if !transportID(endpoint) || port < 1 || port > 65535 {
		return nil, errConfig
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &relay{listener: listener, cancel: cancel, done: make(chan struct{})}
	if len(argv) != 0 {
		r.handover, err = adbPipe(argv, endpoint)
		if err != nil {
			listener.Close()
			cancel()
			return nil, err
		}
		go io.Copy(io.Discard, r.handover)
	}
	go r.serve(ctx, endpoint, port)
	return r, nil
}

func (r *relay) close() {
	r.cancel()
	r.listener.Close()
	if r.handover != nil {
		r.handover.Close()
	}
	<-r.done
}
func (r *relay) serve(ctx context.Context, endpoint string, port int) {
	defer close(r.done)
	var clients sync.WaitGroup
	defer clients.Wait()
	// GNOME can redirect before the first RDP connection finishes closing.
	limit := make(chan struct{}, 4)
	for {
		conn, err := r.listener.Accept()
		if err != nil {
			return
		}
		select {
		case limit <- struct{}{}:
			clients.Go(func() {
				defer func() { <-limit }()
				forward(ctx, conn, "127.0.0.1:5037", endpoint, port)
			})
		default:
			conn.Close()
		}
	}
}

func forward(ctx context.Context, client net.Conn, address, endpoint string, port int) {
	defer client.Close()
	dial := net.Dialer{Timeout: 3 * time.Second}
	adb, err := dial.DialContext(ctx, "tcp", address)
	if err != nil {
		return
	}
	defer adb.Close()
	stop := context.AfterFunc(ctx, func() { client.Close(); adb.Close() })
	defer stop()
	_ = adb.SetDeadline(time.Now().Add(3 * time.Second))
	for _, svc := range []string{"host:transport-id:" + endpoint, "tcp:" + strconv.Itoa(port)} {
		if write(adb, []byte(fmt.Sprintf("%04x%s", len(svc), svc))) != nil {
			return
		}
		reply, err := read(adb, 4)
		if err != nil || string(reply) != "OKAY" {
			return
		}
	}
	_ = adb.SetDeadline(time.Time{})
	var both sync.WaitGroup
	copyHalf := func(dst, src net.Conn) {
		if _, err := io.Copy(dst, src); err != nil {
			dst.Close()
			src.Close()
			return
		}
		if tcp, ok := dst.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	}
	both.Go(func() { copyHalf(client, adb) })
	copyHalf(adb, client)
	both.Wait()
}
