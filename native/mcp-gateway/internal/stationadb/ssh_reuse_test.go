package stationadb

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestCommandSessionSSHReuse(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var conns, commands atomic.Int32
	var wg sync.WaitGroup
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	opts := SSHOptions{User: "test", Password: "fixture", Address: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port}
	public := string(ssh.MarshalAuthorizedKey(signer.PublicKey()))
	config := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
		conns.Add(1)
		return nil, nil
	}}
	config.AddHostKey(signer)
	wg.Go(func() {
		for {
			conn, e := listener.Accept()
			if e != nil {
				return
			}
			wg.Go(func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				c, channels, reqs, e := ssh.NewServerConn(conn, config)
				if e != nil {
					return
				}
				defer c.Close()
				go ssh.DiscardRequests(reqs)
				for channel := range channels {
					ch, requests, e := channel.Accept()
					if e != nil {
						return
					}
					r := <-requests
					var cmd struct{ Script string }
					if r == nil || r.Type != "exec" || ssh.Unmarshal(r.Payload, &cmd) != nil || r.Reply(true, nil) != nil {
						ch.Close()
						return
					}
					commands.Add(1)
					io.WriteString(ch, cmd.Script)
					ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					ch.Close()
				}
			})
		}
	})
	var p SSHReuse
	defer func() { listener.Close(); p.Drop(""); wg.Wait() }()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	scope := SSHScope{Actor: "actor", Client: "client", Lease: "test-lease", Generation: 1, Connection: "c1",
		Device: Device{Serial: "example", BootID: "abcdabcd-0000-0000-0000-000000000001"}}
	expires := time.Now().Add(time.Minute)
	var total, auth int32
	run := func(reuse, keep bool) {
		t.Helper()
		ch, err := p.Open(ctx, scope, expires, opts, public, PrepareSSH)
		if err != nil {
			t.Fatal(err)
		}
		defer ch.Close()
		if ReusedSSH(ch) != reuse {
			t.Fatal("unexpected transport reuse at command", total+1)
		}
		total++
		if !reuse {
			auth++
		}
		var buf bytes.Buffer
		command := "command-" + string(rune('A'+total))
		code, err := ch.Run(ctx, command, nil, &buf, io.Discard)
		if err != nil || code != 0 || buf.String() != command || commands.Load() != total || conns.Load() != auth {
			t.Fatal(total, code, err, buf.String(), commands.Load(), conns.Load())
		}
		if keep {
			KeepSSH(ch)
		}
	}
	run(false, true)
	p.Drop("other")
	p.DropLease(scope.Generation + 1)
	run(true, true)
	p.DropLease(scope.Generation)
	run(false, true)
	scope.Generation++
	run(false, true)
	scope.Device.BootID = "abcdabcd-0000-0000-0000-000000000002"
	run(false, true)
	opts.Password += "-changed"
	run(false, true)
	scope.Connection = "c2"
	run(false, true)
	p.Drop(scope.Actor)
	run(false, true)
	run(true, false) // No durable marker, discard even after a transport exit.
	run(false, true)
	scope.Actor = "another"
	run(false, true)
	expires = time.Now().Add(25 * time.Millisecond)
	run(true, true)
	time.Sleep(50 * time.Millisecond)
	expires = time.Now().Add(time.Minute)
	run(false, true)
}
