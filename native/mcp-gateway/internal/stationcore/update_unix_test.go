//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestUpdateLeaseGate(t *testing.T) {
	f := apiStation(t, false)
	svc := f.s.config.Settings
	for _, trusted := range []bool{false, true} {
		req := httptest.NewRequest("GET", "/api/local-update-lease", nil)
		req.Header.Set("X-DeckLab-Owner", "1")
		w := httptest.NewRecorder()
		status := 403
		if trusted {
			req = req.WithContext(context.WithValue(req.Context(), updatePeerKey{}, true))
			if !svc.BeginWrite() {
				t.Fatal("write refused")
			}
			status = 423
		}
		f.s.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("lease status %d", w.Code)
		}
		if trusted {
			svc.EndWrite()
		}
	}
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	req := httptest.NewRequest("GET", "/api/local-update-lease", nil)
	req = req.WithContext(context.WithValue(req.Context(), updatePeerKey{}, true))
	done := make(chan struct{})
	go func() { defer close(done); f.s.ServeHTTP(&leaseResponse{httptest.NewRecorder(), server}, req) }()
	client.SetDeadline(time.Now().Add(3 * time.Second))
	reply, e := http.ReadResponse(bufio.NewReader(client), nil)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := io.ReadAll(reply.Body)
	reply.Body.Close()
	if e != nil || reply.StatusCode != 200 || string(raw) != "{\"ok\":true}" || svc.BeginWrite() {
		t.Fatal("lease did not block write")
	}
	client.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("lease not released")
	}
	if !svc.BeginWrite() || f.s.jobs.closing {
		t.Fatal("gate stuck")
	}
	svc.EndWrite()
}

type leaseResponse struct {
	*httptest.ResponseRecorder
	socket net.Conn
}

func (w *leaseResponse) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.socket, bufio.NewReadWriter(bufio.NewReader(w.socket), bufio.NewWriter(w.socket)), nil
}
