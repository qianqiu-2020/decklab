//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtitanx"
)

// TitanXWorker belongs to the station supervisor. It holds the board grants
// and the Edge process across Web replacements at the same origin.
type TitanXWorker struct {
	// SupervisorState reads a personal node owned by a separate process.
	// A Web child must never start another node during a restart.
	SupervisorState func(context.Context) string
	mu              sync.Mutex
	origin          string
	component       func() string
	station         stationtitanx.Station
	cancel          context.CancelFunc
	done            chan struct{}
	state           atomic.Value
	retired         atomic.Bool

	// The Mac station keeps a private connection to a dedicated worker
	// so it can reap Edge even if the station itself crashes.
	GuardEdge func(context.Context, func())
}

func NewTitanXWorker(root, base, version string, link *Link) *TitanXWorker {
	return &TitanXWorker{station: titanXStation(base, link), component: func() string { return stationtitanx.WindowsWorker(root, version) }}
}

// NewMacTitanXWorker never starts a personal worker for serial or USB previews.
// A configured node outlives the Web loop, but not its station process.
func NewMacTitanXWorker(root, base, version string, link *Link) *TitanXWorker {
	component := func() string { return stationtitanx.MacWorker(root, version) }
	if component() == "" {
		return nil
	}
	station := titanXStation(base, link)
	station.Workbench = stationcases.LocalPaths(base)
	return &TitanXWorker{station: station, component: component}
}

func (w *TitanXWorker) State(ctx context.Context) string {
	if w.SupervisorState != nil {
		return w.SupervisorState(ctx)
	}
	if value, ok := w.state.Load().(string); ok {
		return value
	}
	return "inactive"
}
func (w *TitanXWorker) stop() {
	if w.cancel != nil {
		w.cancel()
		<-w.done
		w.cancel = nil
	}
}
func (w *TitanXWorker) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stop()
	w.state.Store("inactive")
}
func (w *TitanXWorker) Tick(origin string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancel != nil {
		select {
		case <-w.done:
			w.stop()
			if w.state.Load() == "inactive" {
				return "inactive"
			}
			w.state.Store("failed")
			return "failed"
		default:
		}
		if origin == w.origin {
			return w.state.Load().(string)
		}
		w.stop()
	}
	var path string
	if origin != "" {
		path = w.component()
	}
	if path == "" || !stationtitanx.SupportsPersonal(path) {
		// An origin change can stop an active worker without immediately
		// starting another. Do not expose the last process as still running.
		w.state.Store("inactive")
		// Retirement only needs the collector, even if no personal
		// component or usable loopback listener is available.
		if w.retired.Load() {
			return "inactive"
		}
		if _, err := os.Lstat(filepath.Join(w.station.Base, "titanx-worker.json")); os.IsNotExist(err) {
			w.retired.Store(true)
			return "inactive"
		}
		path = ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel, w.done, w.origin = cancel, make(chan struct{}), origin
	w.state.Store("activating")
	go w.run(ctx, path, origin)
	return "activating"
}

type edgeProcess struct {
	stop func() bool
	done chan struct{}
}

func (p *edgeProcess) close() {
	if p.stop != nil {
		p.stop()
		<-p.done
		p.stop = nil
	}
}

func (p *edgeProcess) launch(ctx context.Context, path, config string, guard func(context.Context, func())) error {
	if guard == nil {
		return p.start(path, config)
	}
	child, cancel := context.WithCancel(ctx)
	up, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		guard(child, func() { close(up) })
	}()
	p.stop = func() bool { cancel(); return true }
	p.done = done
	select {
	case <-up:
		return nil
	case <-done:
	case <-child.Done():
	}
	p.close()
	return errors.New("personal node failed to start")
}

// ServeMacEdge is called only by the station's private worker. Derive
// both paths locally. The parent cannot pass a command or arguments.
func ServeMacEdge(ctx context.Context, root, base, version string, ready func() error) error {
	path := stationtitanx.MacWorker(root, version)
	config := filepath.Join(stationcases.LocalPaths(base).GUI, "edge.yaml")
	if path == "" || !stationtitanx.SupportsPersonal(path) || !stationtitanx.PersonalConfig(config) || ctx.Err() != nil {
		return errors.New("personal node unavailable")
	}
	var edge edgeProcess
	if err := edge.start(path, config); err != nil {
		return err
	}
	defer edge.close()
	if err := ready(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
	case <-edge.done:
	}
	return nil
}

func (p *edgeProcess) start(path, config string) error {
	cmd := exec.Command(path, config)
	if runtime.GOOS == "darwin" {
		// The .app or extracted installation can be read-only. Do not pass
		// Web credentials, agent settings or the user's shell environment.
		cmd.Dir = filepath.Dir(config)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + cmd.Dir}
		if tmp, err := filepath.EvalSymlinks(os.TempDir()); err == nil {
			cmd.Env = append(cmd.Env, "TMPDIR="+tmp)
		}
	}
	stop, e := stationflash.StartBoardHelper(cmd)
	if e != nil {
		return e
	}
	done := make(chan struct{})
	p.stop, p.done = stop, done
	if runtime.GOOS == "darwin" {
		// Let Edge cancel its own task groups before reaping the worker.
		p.stop = func() bool {
			if cmd.Process.Signal(os.Interrupt) == nil {
				select {
				case <-done:
					// Edge may have exited while a helper in its own
					// process group is still alive.
				case <-time.After(3 * time.Second):
				}
			}
			return stop()
		}
	}
	go func() { _ = cmd.Wait(); close(done) }()
	return nil
}
func (w *TitanXWorker) run(ctx context.Context, path, origin string) {
	defer close(w.done)
	s := w.station
	if os.MkdirAll(s.GUI, 0700) != nil {
		return
	}
	grants, e := stationaccess.Open(ctx, filepath.Join(s.Base, "agent-grants.sqlite3"))
	if e != nil {
		return
	}
	defer grants.Close()
	var process edgeProcess
	defer process.close()
	config := filepath.Join(s.GUI, "edge.yaml")
	var applied object
	var enabled bool
	reconcile := func() string {
		if !w.retired.Load() {
			if s.RetireLab(ctx, grants) != nil {
				return "failed"
			}
			if err := os.Remove(config); err != nil && !os.IsNotExist(err) {
				return "failed"
			}
			w.retired.Store(true)
		}
		if path == "" {
			return "inactive"
		}
		cfg, e := s.Read()
		if e != nil {
			return "failed"
		}
		if cfg == nil {
			if applied != nil {
				process.close()
				if err := os.Remove(config); err != nil && !os.IsNotExist(err) {
					return "failed"
				}
				applied = nil
			}
			return "inactive"
		}
		if !reflect.DeepEqual(applied, cfg) {
			if applied != nil && s.Idle(ctx, cfg) != nil {
				if process.stop != nil {
					return "active"
				}
				return "failed"
			}
			process.close()
			applied = nil
			enabled, e = s.Prepare(ctx, cfg, origin, grants, config)
			if e != nil {
				return "failed"
			}
			applied = cfg
		}
		if !enabled {
			return "inactive"
		}
		if process.stop != nil {
			select {
			case <-process.done:
				process.close()
				return "failed"
			default:
			}
		}
		if ctx.Err() != nil {
			return "inactive"
		}
		if process.stop == nil {
			if !stationtitanx.PersonalConfig(config) || w.component() != path || process.launch(ctx, path, config, w.GuardEdge) != nil {
				return "failed"
			}
		}
		w.state.Store("active")
		return "active"
	}
	for ctx.Err() == nil {
		state := reconcile()
		w.state.Store(state)
		if path == "" && state == "inactive" {
			return
		}
		delay := 5 * time.Second
		if state == "failed" {
			delay = 20 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
