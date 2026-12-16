package stationadb

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestSSHChannelHandshakeAndDispatch(t *testing.T) {
	makeSigner := func() ssh.Signer {
		_, p, e := ed25519.GenerateKey(rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		s, e := ssh.NewSignerFromKey(p)
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	for _, mode := range []string{"pinned", "different-key", "login-denied", "cancel", "public-key", "key-denied"} {
		t.Run(mode, func(t *testing.T) {
			l, e := net.Listen("tcp", "127.0.0.1:0")
			if e != nil {
				t.Fatal(e)
			}
			defer l.Close()
			address := l.Addr().(*net.TCPAddr)
			signer := makeSigner()
			keys := string(ssh.MarshalAuthorizedKey(signer.PublicKey()))
			if mode == "different-key" {
				keys = string(ssh.MarshalAuthorizedKey(makeSigner().PublicKey()))
			}
			var offered atomic.Bool
			password := fmt.Sprintf("sample-%d", address.Port)
			server := &ssh.ServerConfig{PasswordCallback: func(meta ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
				offered.Store(true)
				if meta.User() != "fixture" || string(p) != password || mode == "login-denied" {
					return nil, fmt.Errorf("denied")
				}
				return nil, nil
			}}
			opts := SSHOptions{Address: address.IP.String(), Port: address.Port, User: "fixture", Password: password}
			if mode == "public-key" || mode == "key-denied" {
				opts.LoginSource, opts.Password, opts.Signer = "key", "", makeSigner()
				opts.HostKeys = HostKeyPins("serial=fixture\n" + keys + "not a host key\n")
				if opts.HostKeys != keys {
					t.Fatal("host pins not canonical")
				}
				server.PublicKeyCallback = func(meta ssh.ConnMetadata, pub ssh.PublicKey) (*ssh.Permissions, error) {
					if meta.User() != opts.User || !bytes.Equal(pub.Marshal(), opts.Signer.PublicKey().Marshal()) || mode == "key-denied" {
						return nil, fmt.Errorf("denied")
					}
					return nil, nil
				}
				if _, err := PrepareSSH(t.Context(), opts, string(ssh.MarshalAuthorizedKey(makeSigner().PublicKey()))); err != ErrSSHHost {
					t.Fatal("key sent to a replacement host", err)
				}
			}
			server.AddHostKey(signer)
			done := make(chan bool, 1)
			called := make(chan struct{})
			go func() {
				ok := false
				defer func() { done <- ok }()
				conn, e := l.Accept()
				if e != nil {
					return
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(4 * time.Second))
				remote, channels, requests, e := ssh.NewServerConn(conn, server)
				if e != nil {
					ok = mode == "different-key" || mode == "login-denied" || mode == "key-denied"
					return
				}
				defer remote.Close()
				go ssh.DiscardRequests(requests)
				item, alive := <-channels
				if !alive || item.ChannelType() != "session" {
					return
				}
				ch, req, e := item.Accept()
				if e != nil {
					return
				}
				defer ch.Close()
				command := <-req
				if command == nil || command.Type != "exec" {
					return
				}
				var payload struct{ Script string }
				if ssh.Unmarshal(command.Payload, &payload) != nil || payload.Script != "echo example" || command.Reply(true, nil) != nil {
					return
				}
				close(called)
				if mode == "cancel" {
					remote.Wait()
					ok = true
					return
				}
				data, e := io.ReadAll(ch)
				if e != nil || string(data) != "payload" {
					return
				}
				io.WriteString(ch, "stdout")
				io.WriteString(ch.Stderr(), "notice")
				_, e = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Exit uint32 }{11}))
				ok = e == nil
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			ch, e := PrepareSSH(ctx, opts, keys)
			if mode == "key-denied" {
				if e != ErrSSHLogin || offered.Load() || !<-done {
					t.Fatal("key refusal fell back to a different login", e)
				}
				return
			}
			if mode == "different-key" || mode == "login-denied" {
				if e == nil || mode == "login-denied" && e != ErrSSHLogin || mode == "different-key" && e != ErrSSHHost || offered.Load() != (mode == "login-denied") || !<-done {
					t.Fatal("wrong authentication boundary", e)
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			defer ch.Close()
			var out, errOut bytes.Buffer
			if mode == "cancel" {
				go func() {
					select {
					case <-called:
						cancel()
					case <-ctx.Done():
					}
				}()
			}
			code, e := ch.Run(ctx, "echo example", bytes.NewBufferString("payload"), &out, &errOut)
			if mode == "cancel" {
				if code != -1 || e == nil || ctx.Err() != context.Canceled {
					t.Fatal("cancel did not interrupt transport")
				}
			} else if e != nil || code != 11 || out.String() != "stdout" || errOut.String() != "notice" {
				t.Fatal("wrong channel output", code, e)
			}
			if _, e := ch.Run(ctx, "second", nil, io.Discard, io.Discard); e == nil || !<-done {
				t.Fatal("duplicate execution")
			}
		})
	}
}
