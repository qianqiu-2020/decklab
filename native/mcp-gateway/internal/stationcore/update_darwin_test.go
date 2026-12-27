//go:build decklab_registry_slice

package stationcore

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestMacUpdatePeer(t *testing.T) {
	c, peer := net.Pipe()
	defer c.Close()
	defer peer.Close()
	if updatePeer(t.Context(), c).Value(updatePeerKey{}) != nil {
		t.Fatal("non-Unix peer")
	}
	tmp, err := os.MkdirTemp("", "peer")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmp)
	path := filepath.Join(tmp, "sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	remote, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	allowed, _ := updatePeer(t.Context(), remote).Value(updatePeerKey{}).(bool)
	if allowed != (os.Geteuid() != 0) {
		t.Fatal("unexpected local peer result", allowed)
	}
}
