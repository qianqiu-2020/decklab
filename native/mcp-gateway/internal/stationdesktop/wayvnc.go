package stationdesktop

import (
	"context"
	"io"
	"os"
	"os/exec"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationshell"
)

func wayVNCCommand() string {
	return "exec python3 -I -c " + stationshell.Quote(lxqt+"\nserve_lxqt()")
}

// Keep SSH authentication and the board identity guard inside the collector.
// Only the two VNC byte streams reach the worker, through inherited pipes.
// Neither end opens a listening TCP port.
type wayVNCStream struct {
	ctx       context.Context
	lifetime  context.Context
	cancel    context.CancelFunc
	channel   stationadb.Channel
	device    stationadb.Device
	done      chan struct{}
	cleanExit bool // set by Run, read only after done closes
}

// OpenWayVNC takes ownership of the already verified SSH channel. The open
// request has a short timeout; the stream belongs to the desktop session.
func OpenWayVNC(ctx, lifetime context.Context, path string, config Object, d stationadb.Device, channel stationadb.Channel) (*Worker, Object, error) {
	// The session cancels lifetime to stop input *before* asking the worker
	// to release held keys/buttons. Keep SSH alive for that bounded cleanup.
	run, cancel := context.WithCancel(context.WithoutCancel(lifetime))
	stream := &wayVNCStream{ctx: run, lifetime: lifetime, cancel: cancel, channel: channel, device: d}
	defer func() {
		if stream.done == nil {
			cancel()
			channel.Close()
		}
	}()
	if ctx.Err() != nil || lifetime.Err() != nil || d.Serial == "" || d.Transport != "" || !stationadb.ValidBoot(d.BootID) ||
		config["provider"] != "vnc" || config["secret_url"] != nil || config["usb_vnc_argv"] != nil || config["transport"] != nil {
		return nil, nil, invalidConfig
	}
	opening, stop := context.WithCancel(ctx)
	defer stop()
	detach := context.AfterFunc(lifetime, stop)
	defer detach()
	// During startup both the open request and session can abort the SSH
	// command. Once ready, only the worker owns its transport.
	detachOpening := context.AfterFunc(opening, cancel)
	defer detachOpening()
	return open(opening, path, config, stream)
}

func (s *wayVNCStream) start(cmd *exec.Cmd) ([]uintptr, error) {
	screen, output, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer screen.Close()
	input, actions, err := os.Pipe()
	if err != nil {
		output.Close()
		return nil, err
	}
	defer actions.Close()
	pipes, err := inheritVNC(cmd, screen, actions)
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		input.Close()
		output.Close()
		return nil, err
	}
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		defer s.channel.Close()
		defer input.Close()
		defer output.Close()
		if s.ctx.Err() != nil || s.lifetime.Err() != nil {
			return
		}
		// The RFB protocol owns stdin. Do not use sh -s here.
		code, err := s.channel.Run(s.ctx, guard(s.device)+wayVNCCommand(), input, output, io.Discard)
		s.cleanExit = code == 0 && err == nil && s.ctx.Err() == nil
	}()
	return pipes, nil
}

func (s *wayVNCStream) allows(command Object) bool {
	select {
	case <-s.done:
		return false
	default:
	}
	return s.lifetime.Err() == nil || command["action"] == "release_all" || command["action"] == "stop_live"
}

func (s *wayVNCStream) readWorker(w *Worker) {
	// Bound cleanup even if the controller stalls before Close. Allow one
	// in-flight operation and both four-second cleanup calls to finish.
	detach := context.AfterFunc(s.lifetime, func() {
		select {
		case <-w.done:
		case <-time.After(15 * time.Second):
			w.Close()
		}
	})
	defer detach()
	w.read()
	// A worker reply confirms a pipe write. On normal exit give SSH a
	// chance to forward the last releases and EOF before closing the socket.
	if w.cmd.ProcessState != nil && w.cmd.ProcessState.Success() {
		select {
		case <-s.done:
		case <-time.After(time.Second):
		}
	}
	s.cancel()
	<-s.done
}
