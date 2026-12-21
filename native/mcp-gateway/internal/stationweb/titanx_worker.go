//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtitanx"
)

// TitanXWorker belongs to the Windows supervisor. It holds the board grants
// and the Edge process across Web child replacements at the same origin.
type TitanXWorker struct {
	mu                    sync.Mutex
	root, version, origin string
	station               stationtitanx.Station
	cancel                context.CancelFunc
	done                  chan struct{}
	state                 atomic.Value
	retired               atomic.Bool
}

func NewTitanXWorker(root, base, version string, link *Link) *TitanXWorker {
	return &TitanXWorker{root: root, version: version, station: titanXStation(base, link)}
}
func (w *TitanXWorker) stop() {
	if w.cancel != nil {
		w.cancel()
		<-w.done
		w.cancel = nil
	}
}
func (w *TitanXWorker) Close() { w.mu.Lock(); defer w.mu.Unlock(); w.stop() }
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
		path = stationtitanx.WindowsWorker(w.root, w.version)
	}
	if path == "" || !stationtitanx.SupportsPersonal(path) {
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
func (p *edgeProcess) start(path, config string) error {
	cmd := exec.Command(path, config)
	stop, e := stationflash.StartBoardHelper(cmd)
	if e != nil {
		return e
	}
	done := make(chan struct{})
	p.stop, p.done = stop, done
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
			if !stationtitanx.PersonalConfig(config) || process.start(path, config) != nil {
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
