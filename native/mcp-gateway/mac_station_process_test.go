//go:build decklab_registry_slice && (linux || darwin)

package main

import (
	"context"
	"errors"
	"net"
	"net/rpc"
	"net/rpc/jsonrpc"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationupdate"
	"decklab/mcp-gateway/internal/stationweb"
)

func TestMacWorkerGeneration(t *testing.T) {
	var services macCollectors
	services.publish(t.Context(), "first", "link")
	first := services.current.Load()
	services.publish(t.Context(), "first", "link")
	if first != services.current.Load() || first.ctx.Err() != nil {
		t.Fatal("unchanged service paths displaced the running workers")
	}
	var notices int
	p := &macControl{
		role: "web", ctx: t.Context(), paths: first.ctx, notify: func(MacListener) { notices++ },
		opts:    MacWorkerOptions{Paths: stationsettings.MacServicePaths{Managed: true}},
		titan:   &stationweb.TitanXWorker{SupervisorState: func(context.Context) string { return "active" }},
		updates: &stationupdate.Service{},
	}
	var ok bool
	var state string
	var opts MacWorkerOptions
	listener := MacListener{Bind: "127.0.0.1", Port: 8898}
	if p.Bootstrap("agent", &opts) == nil || p.Ready(MacListener{}, &ok) == nil || notices != 0 ||
		p.Install(MacInstall{Version: "1.0.1"}, &state) == nil {
		t.Fatal("accepted an incorrect role, invalid URL or request before readiness")
	}
	if p.Bootstrap("web", &opts) != nil || !opts.Paths.Managed || p.Ready(listener, &ok) != nil || !ok ||
		p.State(true, &state) != nil || state != "active" {
		t.Fatal("Web did not hear the current supervisor")
	}
	// A failed Web can be starting a replacement while the collector
	// finally confirms a move. Neither generation may advertise old paths.
	services.publish(t.Context(), "first", "second-link")
	if first.ctx.Err() == nil || services.current.Load().ctx.Err() != nil ||
		p.Bootstrap("web", &opts) == nil || p.Ready(listener, &ok) == nil || notices != 1 ||
		p.Install(MacInstall{Version: "1.0.1"}, &state) == nil {
		t.Fatal("late worker reported ready with a retired collector")
	}
	next := services.current.Load()
	services.publish(t.Context(), "other", "second-link")
	if next.ctx.Err() == nil {
		t.Fatal("a data directory change did not retire the old generation")
	}
	p.paths = services.current.Load().ctx
	p.opts.Paths.Managed = false
	if p.Install(MacInstall{Version: "1.0.1"}, &state) == nil {
		t.Fatal("portable Web accepted an installation")
	}
	p.role = "agent"
	p.opts.Paths.Managed = true
	if p.Install(MacInstall{Version: "1.0.1"}, &state) == nil || p.State(true, &state) == nil {
		t.Fatal("Agent used the Web control interface")
	}
}

type macInstallFixture struct {
	received chan MacInstall
	reply    string
	drop     func()
	calls    atomic.Int32
}

func (f *macInstallFixture) Install(r MacInstall, out *string) error {
	f.calls.Add(1)
	f.received <- r
	if f.drop != nil {
		f.drop()
	}
	*out = f.reply
	return nil
}

func TestMacInstallReceipts(t *testing.T) {
	for _, tc := range []struct {
		reply string
		want  error
	}{
		{"accepted", nil}, {"busy", stationupdate.ErrBusy},
		{"unavailable", stationupdate.ErrUnavailable}, {"unknown", stationupdate.ErrUnconfirmed},
		{"unconfirmed", stationupdate.ErrUnconfirmed}, {"lost", stationupdate.ErrUnconfirmed},
		{"interrupted", stationupdate.ErrUnconfirmed},
	} {
		t.Run(tc.reply, func(t *testing.T) {
			server, web := net.Pipe()
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			stub := &macInstallFixture{received: make(chan MacInstall, 2), reply: tc.reply}
			switch tc.reply {
			case "lost":
				stub.drop = func() { server.Close() }
			case "interrupted":
				stub.drop = cancel
			}
			s := rpc.NewServer()
			if err := s.RegisterName("Station", stub); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { defer close(done); s.ServeCodec(jsonrpc.NewServerCodec(server)) }()
			client := jsonrpc.NewClient(web)
			defer client.Close()
			send := macSubmit(client)
			stopped, stop := context.WithCancel(ctx)
			stop()
			if err := send(stopped, "1.2.3", false); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if err := send(ctx, "1.2.4", true); !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
			client.Close()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("control channel remained open")
			}
			if stub.calls.Load() != 1 || <-stub.received != (MacInstall{Version: "1.2.4", Prepare: true}) {
				t.Fatal("request unexpectedly changed or replayed")
			}
		})
	}
}

func TestMacWorkerStopsOnParentLoss(t *testing.T) {
	parent, child := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := jsonrpc.NewClient(macParent{child, cancel})
	defer client.Close()
	parent.Close()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("worker survived losing its supervisor")
	}
}
