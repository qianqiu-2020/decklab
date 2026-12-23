//go:build decklab_registry_slice

package stationwindows

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWindowsUpdateReleasesCollectorOnBusyAgent(t *testing.T) {
	collector := httptest.NewUnstartedServer(nil)
	agent := httptest.NewUnstartedServer(nil)
	b, err := NewRun("127.0.0.1", 8898, collector.Listener.Addr().(*net.TCPAddr).Port, agent.Listener.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	if collector.TLS, err = b.Backend.TLS(); err != nil {
		t.Fatal(err)
	}
	if agent.TLS, err = b.Agent.TLS(); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{}, 1)
	collector.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/local-update-lease" || r.Header.Get("Authorization") != "Bearer "+b.Lease {
			t.Error("unexpected collector authentication")
			w.WriteHeader(403)
			return
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
		_, _ = buf.WriteString("HTTP/1.0 200 OK\r\nContent-Length: 11\r\n\r\n{\"ok\":true}")
		_ = buf.Flush()
		_, _ = buf.ReadByte()
		released <- struct{}{}
	})
	responses := make(chan string, 1)
	agent.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" || r.Method != "GET" || r.Header.Get("X-DeckLab-Runner-Token") != b.Agent.Token ||
			r.Header.Get("Authorization") != "" {
			t.Error("unexpected Agent authentication")
		}
		_, _ = io.WriteString(w, <-responses)
	})
	collector.StartTLS()
	defer collector.Close()
	agent.StartTLS()
	defer agent.Close()
	child := &stubChild{ReadyInfo: Ready{PID: 45}}
	const idle = `{"ok":true,"role":"agent","pid":45,"idle":true}`
	for _, answer := range []string{
		strings.Replace(idle, "45", "46", 1),
		strings.Replace(idle, `"idle":true`, `"idle":false`, 1),
		strings.Replace(idle, `,"idle":true`, "", 1),
		strings.Replace(idle, `"idle":true`, `"idle":false,"idle":true`, 1),
		idle,
	} {
		responses <- answer
		lease, err := b.stopLease(t.Context(), child)
		if answer == idle {
			if err != nil || lease == nil {
				t.Fatal("idle Agent denied", err)
			}
			select {
			case <-released:
				t.Fatal("lease released before supervisor shutdown")
			default:
			}
			lease.Close()
		} else if err == nil || lease != nil {
			t.Fatal("unsafe stop", answer)
		}
		select {
		case <-released:
		case <-time.After(time.Second):
			t.Fatal("collector remained locked after failed Agent check")
		}
	}
}
