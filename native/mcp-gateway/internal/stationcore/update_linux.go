//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"net"

	"golang.org/x/sys/unix"
)

func updatePeer(ctx context.Context, c net.Conn) context.Context {
	u, ok := c.(*net.UnixConn)
	if !ok {
		return ctx
	}
	raw, e := u.SyscallConn()
	if e != nil {
		return ctx
	}
	root := false
	e = raw.Control(func(fd uintptr) {
		cred, e := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		root = e == nil && cred.Uid == 0
	})
	if e != nil || !root {
		return ctx
	}
	return context.WithValue(ctx, updatePeerKey{}, true)
}
