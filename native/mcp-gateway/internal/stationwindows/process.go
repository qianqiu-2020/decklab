//go:build decklab_registry_slice

package stationwindows

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
)

const Restart = 75

// The backend can wait for two databases in sequence before the first
// device scan. A slow launch still needs a deadline and a visible reason.
const startupLimit = time.Minute

var errStartupTimeout = fmt.Errorf("no readiness response within %s", startupLimit)

type Ready struct {
	PID  int
	Bind string
	Port int
	Root string
}

type Child interface {
	Ready() Ready
	Exit() (int, bool)
	Close() error
}

type process struct {
	cmd   *exec.Cmd
	input io.WriteCloser
	kill  func() bool
	done  chan struct{}
	ready Ready
}

func (p *process) Ready() Ready { return p.ready }
func (p *process) Exit() (int, bool) {
	select {
	case <-p.done:
		return p.cmd.ProcessState.ExitCode(), true
	default:
		return 0, false
	}
}
func (p *process) Close() error {
	_ = p.input.Close()
	var e error
	select {
	case <-p.done:
		if n, _ := p.Exit(); n != 0 && n != Restart {
			e = errors.New("station child exited unexpectedly")
		}
	case <-time.After(8 * time.Second):
		e = errors.New("station child did not acknowledge shutdown")
	}
	if !p.kill() {
		e = errors.New("station child cleanup failed")
	}
	<-p.done
	return e
}

// Installer detection depends on a direct child with precisely these two
// arguments. Each service has a separate kill-on-close job; retiring the Web
// service must never signal a hardware worker or transfer its open handles.
func (b Bootstrap) Start(ctx context.Context, role string) (Child, error) {
	exe, e := os.Executable()
	if e != nil {
		return nil, e
	}
	return b.start(ctx, role, exec.Command(exe, "station-child", role))
}

func (b Bootstrap) start(ctx context.Context, role string, cmd *exec.Cmd) (Child, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	child := b.For(role)
	if child.RunID == "" {
		return nil, errors.New("unknown station role")
	}
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), "DECKLAB_BIND="+b.Bind, fmt.Sprintf("DECKLAB_PORT=%d", b.Port))
	input, e := cmd.StdinPipe()
	if e != nil {
		return nil, e
	}
	output, writer, e := os.Pipe()
	if e != nil {
		input.Close()
		return nil, e
	}
	cmd.Stdout = writer
	start := stationflash.StartBoardHelper
	if role == "web" {
		start = stationflash.StartWebHost
	}
	kill, e := start(cmd)
	writer.Close()
	if e != nil {
		input.Close()
		output.Close()
		return nil, fmt.Errorf("cannot launch station %s: %w", role, e)
	}
	p := &process{cmd: cmd, input: input, kill: kill, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(p.done) }()
	// A console close has a hard OS deadline. Notify all children together
	// instead of waiting for the Web service to drain before releasing COM.
	go func() {
		select {
		case <-ctx.Done():
			_ = input.Close()
		case <-p.done:
		}
	}()
	ready := make(chan Ready, 1)
	go func() {
		defer output.Close()
		var row Ready
		if json.NewEncoder(input).Encode(child) == nil {
			line, e := bufio.NewReaderSize(output, 64<<10).ReadSlice('\n')
			if e == nil && json.Unmarshal(line, &row) == nil {
				ready <- row
				_, _ = io.Copy(io.Discard, output)
				return
			}
		}
		ready <- Ready{}
	}()
	notice, deadline := time.After(10*time.Second), time.After(startupLimit)
	for {
		var reason error
		select {
		case row := <-ready:
			if row.PID == cmd.Process.Pid {
				p.ready = row
				return p, nil
			}
		case <-ctx.Done():
			reason = ctx.Err()
		case <-p.done:
		case <-notice:
			fmt.Fprintf(os.Stderr, "Waiting for DeckLab %s to start (limit %s)...\n", role, startupLimit)
			continue
		case <-deadline:
			reason = errStartupTimeout
		}
		p.Close()
		if reason == nil {
			reason = fmt.Errorf("exited with code %d without a valid readiness response", cmd.ProcessState.ExitCode())
		}
		return nil, fmt.Errorf("station %s failed to start: %w", role, reason)
	}
}
