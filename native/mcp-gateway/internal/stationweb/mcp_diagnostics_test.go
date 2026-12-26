//go:build decklab_registry_slice

package stationweb

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMCPRejectedClosingRequest(t *testing.T) {
	s := fixture(t, nil, func(c *Config) {
		c.MCP = func(http.ResponseWriter, *http.Request, Caller) { t.Error("unauthorized dispatch") }
	})
	for _, sendBody := range []bool{true, false} {
		remaining := make(chan int64, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body := &io.LimitedReader{R: r.Body, N: r.ContentLength}
			r.Body = io.NopCloser(body)
			s.ServeHTTP(w, r)
			remaining <- body.N
		}))
		defer server.Close()
		conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(2 * time.Second))
		// A client may send headers and the body in separate packets. The 401
		// must go out immediately, even if the body never arrives.
		if _, err := io.WriteString(conn, "POST /mcp HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\nContent-Length: 2\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		res, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != 401 || res.Header.Get("WWW-Authenticate") != "Bearer" || !bytes.Contains(data, []byte("unauthorized")) {
			t.Fatalf("missing rejection: %d %v", res.StatusCode, err)
		}
		if sendBody {
			if _, err := io.WriteString(conn, "{}"); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case left := <-remaining:
			if sendBody && left != 0 {
				t.Errorf("closing connection with %d bytes unread", left)
			}
		case <-time.After(time.Second):
			t.Fatal("missing body kept the handler open")
		}
	}
}

func TestMCPDiagnosticsOverloadAndRecovery(t *testing.T) {
	var output bytes.Buffer
	var clock atomic.Int64
	d := mcpDiagnostics{
		now:    func() time.Time { return time.Unix(100, clock.Load()) },
		logger: log.New(&output, "", 0),
	}
	entered := make(chan struct{}, 16)
	release := make(chan struct{})
	var count atomic.Int64
	s := fixture(t, nil, func(c *Config) {
		c.MCP = func(w http.ResponseWriter, r *http.Request, who Caller) {
			if count.Add(1) <= 16 {
				entered <- struct{}{}
				<-release
			}
			w.WriteHeader(204)
		}
	})
	if cap(s.mcpSlots) != 16 {
		t.Fatal("changed MCP capacity")
	}
	post := func(body, header string, status int) {
		r := bearer(request("/mcp", body), s.admin())
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("Mcp-Method", header)
		w := httptest.NewRecorder()
		s.handleMCP(w, r, &d)
		if w.Code != status {
			t.Errorf("got status %d, want %d", w.Code, status)
		}
	}
	var active sync.WaitGroup
	unblock := sync.OnceFunc(func() { close(release); active.Wait() })
	defer unblock()
	for range 16 {
		active.Go(func() { post("{}", "", 204) })
	}
	timeout := time.After(5 * time.Second)
	for range 16 {
		select {
		case <-entered:
		case <-timeout:
			t.Fatal("did not fill MCP slots")
		}
	}
	const body = `{"method":"tools/call","params":{"device":"private-board"}}`
	var burst sync.WaitGroup
	for range 64 {
		burst.Go(func() { post(body, "tools/list\nprivate-header", 429) })
	}
	burst.Wait()
	clock.Store(int64(10*time.Second - time.Nanosecond))
	post(body, "tools/list", 429)
	clock.Add(1)
	post(body, "ping", 429)
	unblock()
	post(body, "tools/call", 204)
	if len(s.mcpSlots) != 0 || count.Load() != 17 {
		t.Fatal("overload either dispatched a rejected call or leaked a slot")
	}
	want := "MCP proxy busy method=other caller=owner status=429 seconds=0.000 skipped=0\n" +
		"MCP proxy busy method=ping caller=owner status=429 seconds=0.000 skipped=64\n"
	if output.String() != want {
		t.Fatal("busy diagnostics leaked input, exceeded their limit or lost a suppression count")
	}
}

func TestMCPDiagnosticsRejections(t *testing.T) {
	var output bytes.Buffer
	now := time.Unix(100, 0)
	d := mcpDiagnostics{now: func() time.Time { return now }, logger: log.New(&output, "", 0)}
	s := fixture(t, nil, func(c *Config) {
		c.MCP = func(http.ResponseWriter, *http.Request, Caller) { t.Fatal("unexpected dispatch") }
	})
	grant := issue(t, s, "device", "maintainer")
	post := func(token, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := bearer(request("/mcp", body), token)
		r.Header.Set("Mcp-Method", "private-text")
		w := httptest.NewRecorder()
		s.handleMCP(w, r, &d)
		if w.Code != status || len(s.mcpSlots) != 0 {
			t.Fatalf("rejected request status %d or slot leak", w.Code)
		}
		return w
	}
	post("private-credential", "{}", 401)
	post("private-credential", "{}", 401)
	const listen = `{"method":"subscriptions/listen","id":"private-id"}`
	if !strings.Contains(post(grant, listen, 200).Body.String(), "subscriptions-unsupported") {
		t.Fatal("subscription response changed")
	}
	post(grant, listen, 200)
	now = now.Add(10 * time.Second)
	if post(grant, `{"method":"subscriptions/listen"}`, 202).Body.Len() != 0 {
		t.Fatal("expected an empty notification response")
	}
	post(grant, strings.Repeat("x", 65537), 413)
	want := "MCP proxy rejected method=other caller=unknown status=401 seconds=0.000 skipped=0\n" +
		"MCP proxy listen-rejected method=subscriptions/listen caller=grant status=200 seconds=0.000 skipped=0\n" +
		"MCP proxy listen-rejected method=subscriptions/listen caller=grant status=202 seconds=0.000 skipped=1\n" +
		"MCP proxy rejected method=other caller=grant status=413 seconds=0.000 skipped=1\n"
	if output.String() != want {
		t.Fatal("unexpected fields or frequency in MCP diagnostics")
	}
}

func TestMCPTaskDiagnostics(t *testing.T) {
	var output bytes.Buffer
	d := mcpDiagnostics{now: func() time.Time { return time.Unix(100, 0) }, logger: log.New(&output, "", 0)}
	s := fixture(t, nil, func(c *Config) {
		c.MCP = func(http.ResponseWriter, *http.Request, Caller) { t.Fatal("unexpected dispatch") }
	})
	grant := issue(t, s, "device", "maintainer")
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{"extensions":{"io.modelcontextprotocol/tasks":{}}}}`
	for _, tc := range []struct {
		method, param string
		status        int
	}{
		{"tasks/get", `"taskId":"private-handle"`, 400}, // missing Mcp-Name
		{"subscriptions/listen", `"notifications":{"taskIds":["private-handle"]}`, 404},
	} {
		body := `{"jsonrpc":"2.0","id":"private-id","method":"` + tc.method + `","params":{` + meta + "," + tc.param + "}}"
		r := bearer(request("/mcp", body), grant)
		r.Header.Set("Mcp-Protocol-Version", "2026-07-28")
		r.Header.Set("Mcp-Method", tc.method)
		w := httptest.NewRecorder()
		s.handleMCP(w, r, &d)
		if w.Code != tc.status || len(s.mcpSlots) != 0 {
			t.Fatalf("%s rejection = %d or slot leak", tc.method, w.Code)
		}
	}
	want := "MCP proxy rejected method=tasks/get caller=grant status=400 seconds=0.000 skipped=0\n" +
		"MCP proxy listen-rejected method=subscriptions/listen caller=grant status=404 seconds=0.000 skipped=0\n"
	if output.String() != want {
		t.Fatal("task diagnostics must report actual HTTP status without request data")
	}
}
