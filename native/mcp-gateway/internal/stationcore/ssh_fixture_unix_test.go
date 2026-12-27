//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"io"
	"testing"

	"golang.org/x/crypto/ssh"
)

type remoteSample struct {
	run    func(string, io.Writer) error
	engine string
}

func (r remoteSample) Run(_ context.Context, script string, _ io.Reader, stdout, stderr io.Writer) (int, error) {
	return 0, r.run(script, stdout)
}
func (r remoteSample) Close() error   { return nil }
func (r remoteSample) Engine() string { return r.engine }

func (f *apiFixture) ip() {
	f.s.mu.Lock()
	f.a.board.info["ips"] = []any{"docker0 192.0.2.101/24", "eth0 192.0.2.12/24"}
	f.s.mu.Unlock()
}

func (f *apiFixture) seedFlashKey(t *testing.T, key *boardKey) {
	t.Helper()
	j := job{s: f.s, target: view{f.a, f.a.board}, r: request{actor: "web"}, ctx: t.Context()}
	if err := j.writeBoardKey(key); err != nil {
		t.Fatal(err)
	}
}

func testHostKey() string {
	return string(ssh.MarshalAuthorizedKey(newBoardKey("host", "lab").signer().PublicKey()))
}
