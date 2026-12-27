//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/rpc"
	"net/rpc/jsonrpc"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationupdate"
	"decklab/mcp-gateway/internal/stationweb"
	"golang.org/x/sys/unix"
)

// Only the supervisor owns the collector, update transactions and the
// personal node. Web and Agent can each exit without closing the serial
// reader or the other's connections. No worker receives a station password
// or a grant in its command line or bootstrap message.
type MacWorkerOptions struct {
	Parent                                                   int
	Root, Data, Collector, Version, Language, PackageVersion string
	Paths                                                    stationsettings.MacServicePaths
	Previous                                                 *stationsettings.MacListenerSettings
	WebArgs                                                  []string
}

type MacListener struct {
	Bind     string
	Port     int
	Settings stationsettings.MacListenerSettings
}

type MacInstall struct {
	Version string
	Prepare bool
}

// A new server and an anonymous socket pair per child. These methods have
// no HTTP routes, shared socket names, or public tool equivalents.
type macControl struct {
	ctx     context.Context
	paths   context.Context
	role    string
	opts    MacWorkerOptions
	titan   *stationweb.TitanXWorker
	updates *stationupdate.Service
	notify  func(MacListener)
	started atomic.Bool
	last    atomic.Pointer[stationsettings.MacListenerSettings]
}

var errMacWorker = errors.New("invalid station worker")
var errMacPathsChanged = errors.New("station service paths changed")

func (p *macControl) Bootstrap(role string, out *MacWorkerOptions) error {
	if p.role != role || p.ctx.Err() != nil || p.paths.Err() != nil {
		return errMacWorker
	}
	*out = p.opts
	return nil
}

func (p *macControl) Ready(r MacListener, ok *bool) error {
	if p.ctx.Err() != nil || p.paths.Err() != nil {
		return errMacWorker
	}
	if p.role == "web" {
		if net.ParseIP(r.Bind) == nil || r.Port < 1 || r.Port > 65535 {
			return errMacWorker
		}
		p.last.Store(&r.Settings)
	} else if r != (MacListener{}) || p.started.Load() {
		return errMacWorker
	}
	p.started.Store(true)
	p.notify(r)
	*ok = true
	return nil
}

func (p *macControl) State(_ bool, state *string) error {
	if p.role != "web" || p.titan == nil {
		return errMacWorker
	}
	*state = p.titan.State(p.ctx)
	return nil
}

func (p *macControl) Install(req MacInstall, result *string) error {
	if p.role != "web" || !p.opts.Paths.Managed || !p.started.Load() || p.ctx.Err() != nil || p.paths.Err() != nil || p.updates == nil {
		return errMacWorker
	}
	var err error
	if req.Prepare {
		err = p.updates.Prepare(p.ctx, req.Version)
	} else {
		err = p.updates.Request(p.ctx, "", req.Version)
	}
	switch {
	case err == nil:
		*result = "accepted"
	case errors.Is(err, stationupdate.ErrBusy):
		*result = "busy"
	case errors.Is(err, stationupdate.ErrUnconfirmed):
		*result = "unconfirmed"
	default:
		*result = "unavailable"
	}
	return nil
}

func macChildSocket() (net.Conn, *os.File, error) {
	// Darwin has no SOCK_CLOEXEC. Do not let a concurrent terminal or
	// flash subprocess inherit either side of this lifetime signal.
	syscall.ForkLock.RLock()
	fd, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fd[0])
		unix.CloseOnExec(fd[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, err
	}
	parent := os.NewFile(uintptr(fd[0]), "supervisor")
	child := os.NewFile(uintptr(fd[1]), "worker")
	c, err := net.FileConn(parent)
	parent.Close()
	if err != nil {
		child.Close()
		return nil, nil, err
	}
	return c, child, nil
}

const (
	macRelocate    = 70
	macAddressBusy = 71
)

// Run one generation. A broken control connection also cancels its worker
// when the supervisor was killed, including foreground runs outside launchd.
func (p *macControl) run() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	server := rpc.NewServer()
	if err := server.RegisterName("Station", p); err != nil {
		return err
	}
	control, child, err := macChildSocket()
	if err != nil {
		return err
	}
	defer control.Close()
	cmd := exec.Command(exe, "station-child", p.role)
	cmd.ExtraFiles = []*os.File{child}
	if p.role == "edge" {
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + p.opts.Data}
		if tmp, e := filepath.EvalSymlinks(os.TempDir()); e == nil {
			cmd.Env = append(cmd.Env, "TMPDIR="+tmp)
		}
	}
	cmd.Stderr = os.Stderr
	err = cmd.Start()
	child.Close()
	if err != nil {
		return err
	}
	if p.role == "agent" {
		notify := p.notify
		p.notify = func(r MacListener) {
			stationupdate.MacAgentPID(cmd.Process.Pid)
			notify(r)
		}
		defer stationupdate.MacAgentPID(0)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.ServeCodec(jsonrpc.NewServerCodec(control))
	}()
	stop := context.AfterFunc(p.ctx, func() { control.Close() })
	defer stop()
	err = cmd.Wait()
	control.Close()
	<-done
	if p.ctx.Err() != nil {
		return nil
	}
	switch cmd.ProcessState.ExitCode() {
	case macRelocate:
		if p.role == "web" && p.started.Load() {
			return errMacPathsChanged
		}
	case macAddressBusy:
		return syscall.EADDRINUSE
	}
	if err == nil {
		return errors.New("unexpected station worker exit")
	}
	return err
}

// Do not retry a rejected first launch, in particular an occupied HTTP
// listener. After readiness, retry only the failed worker. Never replay
// a client request, even if a worker died before returning its receipt.
func (p *macControl) supervise() error {
	var running bool
	for p.ctx.Err() == nil && p.paths.Err() == nil {
		run := &macControl{ctx: p.ctx, paths: p.paths, role: p.role, opts: p.opts, titan: p.titan, updates: p.updates, notify: p.notify}
		err := run.run()
		if p.role == "web" && run.started.Load() {
			p.opts.Previous = run.last.Load()
			p.notify(MacListener{})
		}
		if p.ctx.Err() != nil {
			return nil
		}
		if p.paths.Err() != nil {
			return errMacPathsChanged
		}
		running = running || run.started.Load()
		if !running || errors.Is(err, errMacPathsChanged) {
			return err
		}
		fmt.Fprintf(os.Stderr, "DeckLab: %s exited, restarting (%v)\n", p.role, err)
		delay := time.Second
		if !run.started.Load() {
			delay = 10 * time.Second
		}
		select {
		case <-time.After(delay):
		case <-p.ctx.Done():
		case <-p.paths.Done():
		}
	}
	return nil
}

// A dedicated control descriptor, not stdin or stdout. The RPC reader also
// monitors EOF while the HTTP/Agent server is idle.
type macParent struct {
	net.Conn
	cancel context.CancelFunc
}

func (p macParent) Read(b []byte) (int, error) {
	n, err := p.Conn.Read(b)
	if err != nil {
		p.cancel()
	}
	return n, err
}

func macWorkerMain(role string) int {
	unix.CloseOnExec(3)
	file := os.NewFile(3, "station-supervisor")
	if file == nil {
		return 1
	}
	conn, err := net.FileConn(file)
	file.Close()
	if err != nil {
		return 1
	}
	defer conn.Close()
	if _, ok := conn.(*net.UnixConn); !ok || (role != "web" && role != "agent" && role != "edge") {
		return 1
	}
	syscall.Umask(0077)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	client := jsonrpc.NewClient(macParent{conn, stop})
	defer client.Close()
	var opts MacWorkerOptions
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	err = client.Call("Station.Bootstrap", role, &opts)
	conn.SetDeadline(time.Time{})
	if err != nil || opts.Parent <= 1 || opts.Parent != os.Getppid() ||
		!filepath.IsAbs(opts.Root) || !filepath.IsAbs(opts.Paths.Base) ||
		!filepath.IsAbs(opts.Data) || !filepath.IsAbs(opts.Collector) {
		return 1
	}
	ready := func(listener MacListener) error {
		var ok bool
		if err := client.Call("Station.Ready", listener, &ok); err != nil || !ok {
			stop()
			return errMacWorker
		}
		return nil
	}
	if role == "edge" {
		err = opts.runMacEdge(ctx, func() error { return ready(MacListener{}) })
	} else if role == "agent" {
		var cfg stationweb.Config
		cfg.Backend, err = stationweb.Unix(opts.Collector)
		if err == nil {
			cfg.Version, cfg.PackageVersion, cfg.Language = opts.Version, opts.PackageVersion, opts.Language
			cfg.LocalAgent = new(stationweb.LocalAgent)
			stationweb.ConfigureUpdates(&cfg, opts.Root, opts.Data)
			o := stationweb.AgentOptions{Base: opts.Data, Root: opts.Root, Socket: opts.Paths.AgentSocket()}
			err = stationweb.ServeAgent(ctx, o, cfg, func() { _ = ready(MacListener{}) })
		}
	} else {
		err = opts.serveWeb(ctx, client, ready)
	}
	if ctx.Err() != nil || err == nil {
		return 0
	}
	if errors.Is(err, errMacPathsChanged) {
		return macRelocate
	}
	fmt.Fprintln(os.Stderr, role, err)
	if errors.Is(err, syscall.EADDRINUSE) {
		return macAddressBusy
	}
	return 1
}

// A replacement station can start as soon as its collector lock is
// released, before an orphaned Edge has finished graceful shutdown.
// Keep this lock until the old process has been reaped.
func (opts MacWorkerOptions) runMacEdge(ctx context.Context, ready func() error) error {
	exe, err := os.Executable()
	if err != nil || filepath.Dir(exe) != opts.Root {
		return errMacWorker
	}
	limit := time.NewTimer(5 * time.Second)
	defer limit.Stop()
	for ctx.Err() == nil {
		owner, err := stationowner.AcquireFile(filepath.Join(opts.Data, ".mac-edge.lock"))
		if err == nil {
			defer owner.Close()
			return stationweb.ServeMacEdge(ctx, filepath.Dir(exe), opts.Data, opts.Version, ready)
		}
		if !errors.Is(err, stationowner.ErrBusy) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-limit.C:
			return err
		case <-time.After(50 * time.Millisecond):
		}
	}
	return ctx.Err()
}

func macSubmit(client *rpc.Client) func(context.Context, string, bool) error {
	return func(ctx context.Context, version string, prepare bool) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var reply string
		call := client.Go("Station.Install", MacInstall{version, prepare}, &reply, nil)
		select {
		case <-ctx.Done():
		case result := <-call.Done:
			if result.Error == nil {
				switch reply {
				case "accepted":
					return nil
				case "busy":
					return stationupdate.ErrBusy
				case "unavailable":
					return stationupdate.ErrUnavailable
				}
			}
		}
		return stationupdate.ErrUnconfirmed
	}
}
