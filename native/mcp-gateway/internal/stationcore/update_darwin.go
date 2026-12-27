//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// The macOS installer runs as the same user as the LaunchAgent. Never grant
// the private update lease to a network peer or to a different local user.
func updatePeer(ctx context.Context, c net.Conn) context.Context {
	conn, ok := c.(*net.UnixConn)
	if !ok || os.Geteuid() == 0 {
		return ctx
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return ctx
	}
	sameUser := false
	err = raw.Control(func(fd uintptr) {
		cred, e := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		sameUser = e == nil && cred.Uid == uint32(os.Geteuid())
	})
	if err == nil && sameUser {
		return context.WithValue(ctx, updatePeerKey{}, true)
	}
	return ctx
}
