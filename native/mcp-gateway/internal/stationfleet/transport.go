//go:build decklab_registry_slice

// Package stationfleet registers this Web node and executes its own center
// mailbox. Center input never supplies a collector route, actor or lease.
package stationfleet

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/stationrelease"
	"decklab/mcp-gateway/internal/strictjson"
)

type object = map[string]any

func obj(v any) object              { m, _ := v.(object); return m }
func str(m object, k string) string { s, _ := m[k].(string); return s }
func integer(value any) (int64, bool) {
	n, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}
func decode(raw []byte) (object, error) {
	data, err := strictjson.Decode(raw)
	if !utf8.Valid(raw) || err != nil || obj(data) == nil {
		return nil, errors.New("invalid JSON object")
	}
	return obj(data), nil
}

type Error struct {
	Status        int
	Message, Code string
}

func (e *Error) Error() string { return e.Message }
func issue(status int, message string, code ...string) *Error {
	e := &Error{Status: status, Message: message}
	if len(code) > 0 {
		e.Code = code[0]
	}
	return e
}
func failure(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return issue(503, "无法读取或保存工位注册信息")
}
func uncertain(err error) bool { s := failure(err).Status; return s >= 500 || s == 408 }

var invalidOrigin = issue(400, "请输入受信 HTTPS 中心地址，本机测试可以使用回环 HTTP")

func origin(raw string) (string, error) {
	// Canonicalize before comparing against the single additional CA binding.
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return "", invalidOrigin
	}
	if u.Scheme == "http" {
		addr, _ := netip.ParseAddr(u.Hostname())
		if !strings.EqualFold(u.Hostname(), "localhost") && !addr.IsLoopback() {
			return "", invalidOrigin
		}
		raw = "https" + raw[len("http"):]
	}
	normalized, e := hostnetwork.HTTPSOrigin(raw)
	if e != nil {
		return "", invalidOrigin
	}
	if u.Scheme == "http" {
		normalized = "http" + normalized[len("https"):]
		if u.Port() == "443" || strings.TrimLeft(u.Port(), "0") == "443" {
			normalized += ":443"
		}
		normalized = strings.TrimSuffix(normalized, ":80")
	}
	return normalized, nil
}

type deployment struct {
	internal     bool
	url, problem string
	roots        *x509.CertPool
}

func limitedFile(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if int64(len(b)) > max {
		return nil, errors.New("file too large")
	}
	return b, err
}
func deploymentCenter(root string) deployment {
	raw, explicit := os.LookupEnv("DECKLAB_FLEET_CENTER_URL")
	return readDeployment(root, raw, os.Getenv("DECKLAB_FLEET_CENTER_CA"), explicit)
}

// ValidPackagedCenter checks the staged package before a macOS installation
// swap. Host environment overrides must not mask a broken address or CA.
func ValidPackagedCenter(root string) bool {
	info, err := os.Lstat(filepath.Join(root, "fleet-center.json"))
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	d := readDeployment(root, "", "", false)
	return d.internal && d.url != "" && d.problem == ""
}

func readDeployment(root, raw, path string, explicit bool) deployment {
	marker, _ := limitedFile(filepath.Join(root, "release-edition.txt"), 128)
	d := deployment{internal: strings.TrimSpace(string(marker)) == "internal"}
	var ca []byte
	var err error
	if path != "" {
		ca, err = limitedFile(path, 128<<10)
	} else if !explicit && d.internal {
		if runtime.GOOS == "darwin" {
			if _, team, e := stationrelease.MacChannel(root, ""); e != nil || !team {
				return deployment{problem: "无法核实随包安装的中心配置"}
			}
		}
		data, e := limitedFile(filepath.Join(root, "fleet-center.json"), 256<<10)
		if errors.Is(e, os.ErrNotExist) {
			return d
		}
		m, parse := decode(data)
		raw = str(m, "url")
		_, extra := m["ca_pem"]
		if e != nil || parse != nil || raw == "" || len(m) > 2 || len(m) == 2 && !extra {
			d.problem = "无法读取随包安装的中心地址或 CA 证书"
			return d
		}
		if extra {
			ca = []byte(str(m, "ca_pem"))
		}
	}
	if raw == "" && ca == nil && err == nil {
		return d
	}
	var e error
	if d.url, e = origin(raw); e != nil {
		d.problem = e.Error()
		return d
	}
	if ca == nil && err == nil {
		return d
	}
	d.problem = "中心 CA 需为可读取的有效 PEM 证书，并配有 HTTPS 地址"
	if err != nil || !strings.HasPrefix(d.url, "https://") || len(ca) > 128<<10 || len(bytes.TrimSpace(ca)) == 0 {
		return d
	}
	pool, e := x509.SystemCertPool()
	if e != nil {
		pool = x509.NewCertPool()
	}
	for b := bytes.TrimSpace(ca); len(b) > 0; {
		if !bytes.HasPrefix(b, []byte("-----BEGIN CERTIFICATE-----")) {
			return d
		}
		block, rest := pem.Decode(b)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 || bytes.Count(b[:len(b)-len(rest)], []byte("-----BEGIN")) != 1 {
			return d
		}
		cert, e := x509.ParseCertificate(block.Bytes)
		if e != nil {
			return d
		}
		pool.AddCert(cert)
		b = bytes.TrimSpace(rest)
	}
	d.roots, d.problem = pool, ""
	return d
}

var shortCode = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
var badResponse = issue(502, "无法确认中心响应，请检查网络、TLS 信任和中心地址")

// Some TUN clients terminate the socket on a synthetic benchmarking address
// and originate the real connection from the workstation's LAN interface.
// Keep the route-selected address for ordinary traffic, including VPNs. Never
// guess between adapters or replay enrollment to try a list of addresses.
var benchmarkNetwork = netip.MustParsePrefix("198.18.0.0/15")

func enrollmentSource(source netip.Addr, addresses func() ([]string, error)) netip.Addr {
	// As with TCPAddr.IP, the enrollment value never includes an interface zone.
	source = source.Unmap().WithZone("")
	if !benchmarkNetwork.Contains(source) {
		return source
	}
	local, err := addresses()
	if err != nil {
		return source
	}
	var candidate netip.Addr
	for _, raw := range local {
		ip, err := netip.ParseAddr(raw)
		ip = ip.Unmap()
		if err != nil || !ip.Is4() || !ip.IsPrivate() {
			continue
		}
		if candidate.IsValid() && candidate != ip {
			return source
		}
		candidate = ip
	}
	if candidate.IsValid() {
		return candidate
	}
	return source
}

// RoundTrip deliberately has no redirect, proxy, or automatic replay path.
func (n *Node) center(ctx context.Context, address, route, token string, body object) (object, error) {
	return n.centerRequest(ctx, address, route, token, body, false)
}

func (n *Node) centerRequest(ctx context.Context, address, route, token string, body object, domainWithdrawn bool) (object, error) {
	endpoint, err := origin(address)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if endpoint == n.defaults.url {
		if n.defaults.problem != "" {
			return nil, issue(503, n.defaults.problem)
		}
		cfg.RootCAs = n.defaults.roots
	}
	timeout := 12 * time.Second
	if route == "work" {
		timeout = 24 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	transport := &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 64 << 10, TLSHandshakeTimeout: 12 * time.Second}
	if route == "self-enroll" {
		u, _ := url.Parse(endpoint)
		if u.Scheme != "https" {
			return nil, invalidOrigin
		}
		port := u.Port()
		if port == "" {
			port = "443"
		}
		dialer := tls.Dialer{Config: cfg}
		conn, e := dialer.DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
		if e != nil {
			return nil, badResponse
		}
		defer conn.Close()
		// The center still requires an exact match with its observed peer.
		body = maps.Clone(body)
		source := conn.LocalAddr().(*net.TCPAddr).AddrPort().Addr()
		body["address"] = enrollmentSource(source, hostnetwork.Addresses).String()
		transport.DialTLSContext = func(context.Context, string, string) (net.Conn, error) { return conn, nil }
	}
	method := "GET"
	var payload io.Reader
	if body != nil {
		method = "POST"
		b, e := json.Marshal(body)
		if e != nil {
			return nil, badResponse
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint+"/api/fleet/"+route, payload)
	if err != nil {
		return nil, badResponse
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	// Older centers require the original JSON body without extra fields.
	// The header confirms local withdrawal only, never caller authority.
	if domainWithdrawn && (route == "self-rename" || route == "unenroll") && req.URL.Scheme == "https" {
		req.Header.Set("X-DeckLab-Release-Domain", "1")
	}
	if route == "sync" {
		req.Header.Set("X-DeckLab-Station-Version", n.version)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return nil, badResponse
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 201 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4097))
		data, _ := decode(b)
		code := str(data, "error")
		if len(b) > 4096 || !shortCode.MatchString(code) {
			code = ""
		}
		status := resp.StatusCode
		if status < 400 || status >= 600 {
			status = 502
		}
		return nil, issue(status, fmt.Sprintf("中心请求未获确认（HTTP %d）", resp.StatusCode), code)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil || len(b) > 1<<20 {
		return nil, badResponse
	}
	answer, err := decode(b)
	if err != nil || answer["ok"] == false {
		return nil, badResponse
	}
	return answer, nil
}
