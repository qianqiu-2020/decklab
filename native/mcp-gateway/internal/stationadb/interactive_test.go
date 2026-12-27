package stationadb

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestNativeADBInteractive(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprint(reject), func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			server.SetDeadline(time.Now().Add(4 * time.Second))
			done := make(chan error, 1)
			go func() {
				done <- func() error {
					if e := expectCommandService(server, "host:transport-id:8"); e != nil {
						return e
					}
					command, e := readService(server)
					if e != nil || !strings.Contains(command, "shell,v2,TERM=xterm-256color,pty:") || !strings.Contains(command, testBoot) || !strings.Contains(command, "BOARD-1") {
						return errors.New("missing target proof")
					}
					if _, e = io.WriteString(server, "OKAY"); e != nil {
						return e
					}
					if reject {
						return (frame{exitChannel, []byte{125}}).write(server)
					}
					proof := regexp.MustCompile(`printf '%s' ([0-9a-f]{32})`).FindStringSubmatch(command)
					if len(proof) != 2 {
						return errors.New("missing marker")
					}
					for _, data := range []string{proof[1][:3], proof[1][3:] + "# "} {
						if e = (frame{stdoutChannel, []byte(data)}).write(server); e != nil {
							return e
						}
					}
					if e = expectCommandFrame(server, resizeChannel, []byte("32x120,0x0\x00")); e != nil {
						return e
					}
					if e = expectCommandFrame(server, stdinChannel, []byte("test\n")); e != nil {
						return e
					}
					if e = expectCommandFrame(server, resizeChannel, []byte("30x100,0x0\x00")); e != nil {
						return e
					}
					if e = (frame{stderrChannel, []byte("reply")}).write(server); e != nil {
						return e
					}
					return (frame{exitChannel, []byte{0}}).write(server)
				}()
			}()
			d, window := testUSBTraffic(t, "8")
			ch, e := dialTerminal(t.Context(), d, 32, 120, func(ctx context.Context) (net.Conn, error) { return client, nil })
			if reject {
				if !errors.Is(e, ErrChanged) {
					t.Fatal("missing confirmation allowed")
				}
				if tx, rx, _ := window.Bytes(d.Port, d.Generation); tx != 0 || rx != 0 {
					t.Fatal("rejected connection counted")
				}
			} else {
				if e != nil {
					t.Fatal(e)
				}
				defer ch.Close()
				if b, e := ch.Receive(); e != nil || string(b) != "# " {
					t.Fatal("lost split prompt")
				}
				if ch.Send([]byte("test\n")) != nil || ch.Resize(30, 100) != nil {
					t.Fatal("input")
				}
				if b, e := ch.Receive(); e != nil || string(b) != "reply" {
					t.Fatal("reply")
				}
				if _, e := ch.Receive(); e != io.EOF {
					t.Fatal(e)
				}
				if tx, rx, ok := window.Bytes(d.Port, d.Generation); !ok || tx != 5 || rx != 7 {
					t.Fatal("expected only terminal payloads", tx, rx, ok)
				}
			}
			if e := <-done; e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestNativeSSHInteractive(t *testing.T) {
	t.Run("password", func(t *testing.T) { checkSSHInteractive(t, false) })
	t.Run("key", func(t *testing.T) { checkSSHInteractive(t, true) })
}

func checkSSHInteractive(t *testing.T, useKey bool) {
	_, p, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	key, e := ssh.NewSignerFromKey(p)
	if e != nil {
		t.Fatal(e)
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	addr := l.Addr().(*net.TCPAddr)
	config := &ssh.ServerConfig{PasswordCallback: func(m ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if m.User() == "fixture" && string(p) == "sample" {
			return nil, nil
		}
		return nil, errors.New("denied")
	}}
	options := SSHOptions{Address: addr.IP.String(), Port: addr.Port, User: "fixture", Password: "sample"}
	if useKey {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		client, err := ssh.NewSignerFromKey(private)
		if err != nil {
			t.Fatal(err)
		}
		options.Signer, options.LoginSource, options.Password = client, "key", ""
		if _, err = OpenSSHTerminal(t.Context(), options, 32, 120, func() error { return nil }); err != ErrSSHHost {
			t.Fatal("key login without pinned host", err)
		}
		options.HostKeys = string(ssh.MarshalAuthorizedKey(key.PublicKey()))
		config.PasswordCallback = nil
		config.PublicKeyCallback = func(m ssh.ConnMetadata, pub ssh.PublicKey) (*ssh.Permissions, error) {
			if m.User() != options.User || ssh.FingerprintSHA256(pub) != ssh.FingerprintSHA256(client.PublicKey()) {
				return nil, errors.New("unexpected user key")
			}
			return nil, nil
		}
	}
	config.AddHostKey(key)
	done := make(chan error, 1)
	go func() {
		done <- func() error {
			conn, e := l.Accept()
			if e != nil {
				return e
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(4 * time.Second))
			c, chs, requests, e := ssh.NewServerConn(conn, config)
			if e != nil {
				return e
			}
			defer c.Close()
			go ssh.DiscardRequests(requests)
			incoming := <-chs
			if incoming == nil {
				return errors.New("no session")
			}
			ch, r, e := incoming.Accept()
			if e != nil {
				return e
			}
			defer ch.Close()
			for _, kind := range []string{"pty-req", "shell", "window-change"} {
				q := <-r
				if q == nil || q.Type != kind {
					return errors.New("unexpected request")
				}
				if q.WantReply {
					q.Reply(true, nil)
				}
				if kind == "shell" {
					if _, e = io.WriteString(ch, "ready"); e != nil {
						return e
					}
				}
			}
			b := make([]byte, 4)
			if _, e = io.ReadFull(ch, b); e != nil || string(b) != "test" {
				return errors.New("missing input")
			}
			_, e = io.WriteString(ch.Stderr(), "notice")
			return e
		}()
	}()
	checked := false
	ch, e := OpenSSHTerminal(t.Context(), options, 32, 120, func() error { checked = true; return nil })
	if e != nil {
		t.Fatal(e)
	}
	defer ch.Close()
	if b, e := ch.Receive(); !checked || e != nil || string(b) != "ready" {
		t.Fatal("first reply", e)
	}
	if ch.Resize(30, 120) != nil || ch.Send([]byte("test")) != nil {
		t.Fatal("resize or send")
	}
	if b, e := ch.Receive(); e != nil || string(b) != "notice" {
		t.Fatal("stderr", e)
	}
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	if _, e = ch.Receive(); e == nil {
		t.Fatal("lost close")
	}
}
