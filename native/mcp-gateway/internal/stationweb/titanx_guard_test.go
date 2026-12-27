//go:build decklab_registry_slice && (linux || darwin)

package stationweb

import (
	"context"
	"testing"
	"time"
)

func TestPersonalWorkerGuard(t *testing.T) {
	var p edgeProcess
	if err := p.launch(t.Context(), "", "", func(context.Context, func()) {}); err == nil || p.stop != nil {
		t.Fatal("reported ready despite losing the worker before startup")
	}
	stopped := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := p.launch(ctx, "", "", func(work context.Context, ready func()) {
		ready()
		<-work.Done()
		close(stopped)
	})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("guard did not respond to shutdown")
	}
	p.close()
	select {
	case <-stopped:
	default:
		t.Fatal("released this node before shutdown")
	}
}
