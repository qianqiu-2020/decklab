//go:build decklab_registry_slice && !linux && !darwin

package stationcore

import (
	"context"
	"net"
)

func updatePeer(ctx context.Context, c net.Conn) context.Context { return ctx }
