//go:build decklab_registry_slice

// Package stationweb authenticates Web, API and MCP requests before they
// enter the hardware-owning station. Only the station opens serial devices.
package stationweb

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/strictjson"
)

type object = map[string]any

type Link struct {
	origin, token string
	transport     http.RoundTripper
}

func transport() *http.Transport {
	return &http.Transport{
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 64 << 10,
		TLSHandshakeTimeout: 10 * time.Second,
	}
}

func Unix(path string) (*Link, error) {
	if path == "" {
		return nil, errors.New("collector socket required")
	}
	t := transport()
	t.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
	return &Link{origin: "http://localhost", transport: t}, nil
}

func loopbackHTTPS(origin, token, ca string) (*Link, error) {
	u, e := hostnetwork.HTTPSOrigin(origin)
	addr, parseErr := url.Parse(u)
	if e != nil || parseErr != nil || addr.Port() == "" || !net.ParseIP(addr.Hostname()).IsLoopback() {
		return nil, errors.New("local HTTPS link requires a loopback IP and port")
	}
	if len(token) < 32 || len(token) > 4096 || strings.IndexFunc(token, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return nil, errors.New("local service token must contain 32 to 4096 printable ASCII characters")
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if ca != "" {
		pem, e := os.ReadFile(ca)
		cfg.RootCAs = x509.NewCertPool()
		if e != nil || !cfg.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("local service CA certificate cannot be loaded")
		}
	}
	t := transport()
	t.TLSClientConfig = cfg
	return &Link{origin: u, transport: t, token: token}, nil
}

var unavailable = errors.New("collector unavailable")
var backendAuthError = errors.New("本机服务认证失败，请重启工位服务")

// Only derived headers from the caller's access decision may cross the process
// boundary. Never forward a browser cookie, public bearer or proxy credentials.
// RoundTrip does not follow a redirect. The body cannot be replayed.
func (l *Link) send(ctx context.Context, method, path string, q url.Values, h http.Header, body []byte) (*http.Response, error) {
	if l == nil || !strings.HasPrefix(path, "/api/") || strings.ContainsAny(path, "?#\\") || strings.Contains(path, "..") {
		return nil, unavailable
	}
	r, e := http.NewRequestWithContext(ctx, method, l.origin+path, bytes.NewReader(body))
	if e != nil {
		return nil, unavailable
	}
	r.GetBody = nil
	r.URL.RawQuery = q.Encode()
	if h != nil {
		r.Header = h.Clone()
	}
	for _, k := range []string{"Authorization", "Cookie", "Proxy-Authorization", "Host", "Transfer-Encoding", "Connection"} {
		r.Header.Del(k)
	}
	if len(body) > 0 && r.Header.Get("Content-Type") == "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if l.token != "" {
		for _, suffix := range []string{"Actor", "Connection", "Grant-Generation", "Desktop-Origin"} {
			if v := r.Header.Get("X-DeckLab-" + suffix); v != "" {
				r.Header.Set("X-Seriald-"+suffix, v)
			}
		}
		r.Header.Set("Authorization", "Bearer "+l.token)
	}
	resp, e := l.transport.RoundTrip(r)
	if e != nil {
		return nil, e
	}
	if l.token != "" && resp.StatusCode == 401 {
		resp.Body.Close()
		return nil, backendAuthError
	}
	return resp, nil
}

func decode(b []byte) (object, error) {
	v, e := strictjson.Decode(b)
	data, ok := v.(object)
	if !ok || e != nil {
		return nil, errors.New("invalid JSON object")
	}
	return data, nil
}
func readObject(r io.Reader, limit int64) (object, error) {
	b, e := io.ReadAll(io.LimitReader(r, limit+1))
	if e != nil || int64(len(b)) > limit {
		return nil, unavailable
	}
	return decode(b)
}
func (l *Link) query(ctx context.Context, path string, q url.Values, h http.Header) (object, int, error) {
	resp, e := l.send(ctx, http.MethodGet, path, q, h, nil)
	if e != nil {
		return nil, 0, e
	}
	defer resp.Body.Close()
	data, e := readObject(resp.Body, 32<<20)
	return data, resp.StatusCode, e
}

func (l *Link) Stop(ctx context.Context, g stationaccess.Grant) (stationaccess.StopReceipt, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	body, _ := json.Marshal(object{"actor": g.Actor, "revocation_generation": g.Generation})
	r, e := l.send(ctx, http.MethodPost, "/api/agent-revoke", nil, nil, body)
	if e != nil {
		return stationaccess.StopReceipt{}, e
	}
	defer r.Body.Close()
	m, e := readObject(r.Body, 65536)
	if e != nil || r.StatusCode != 200 {
		return stationaccess.StopReceipt{}, unavailable
	}
	n, _ := m["revocation_generation"].(json.Number)
	gen, e := n.Int64()
	actor, _ := m["actor"].(string)
	return stationaccess.StopReceipt{Actor: actor, Generation: gen, Stopped: m["sessions_closed"] == true}, e
}
