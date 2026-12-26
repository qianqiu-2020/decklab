//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

// Serve accepts a private listener only. Authentication and browser-facing
// timeouts belong to the independently restartable Web service. Do not bind
// this handler directly to a network port.
func (s *Station) Serve(ctx context.Context, l net.Listener, ready func()) error {
	return s.ServeHTTPWith(ctx, l, s, ready)
}
func (s *Station) ServeHTTPWith(ctx context.Context, l net.Listener, handler http.Handler, ready func()) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	server := &http.Server{Handler: handler, ConnContext: updatePeer, BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 65536}
	if err := s.Scan(ctx); s.registry.Lost() || errors.Is(err, errHandoff) {
		return errors.Join(err, s.registry.Failure())
	}
	result := make(chan error, 1)
	go func() {
		err := server.Serve(l)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		result <- err
		cancel()
	}()
	ready()
	var runErr error
	if s.config.simulated {
		<-ctx.Done()
	} else {
		runErr = s.Run(ctx)
	}
	cancel()
	wait, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := server.Shutdown(wait); err != nil {
		_ = server.Close()
	}
	if errors.Is(runErr, context.Canceled) {
		runErr = nil
	}
	return errors.Join(runErr, <-result)
}
