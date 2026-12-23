//go:build decklab_registry_slice

// Package stationwindows supervises the independently restartable Windows
// services. Only anonymous pipes carry their bootstrap secrets.
package stationwindows

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"time"
)

func random(n int) string   { b := make([]byte, n); rand.Read(b); return hex.EncodeToString(b) }
func validID(s string) bool { _, e := hex.DecodeString(s); return len(s) == 32 && e == nil }

// Endpoint is private to one supervisor run and never written to a receipt.
// Use separate keys for the agent and backend. Neither can impersonate the other.
type Endpoint struct {
	Port             int
	Token            string
	Certificate, Key []byte
}

func NewEndpoint(port int) (Endpoint, error) {
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		return Endpoint{}, e
	}
	now := time.Now()
	serial, e := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if e != nil {
		return Endpoint{}, e
	}
	tpl := &x509.Certificate{SerialNumber: serial, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(5, 0, 0),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	cert, e := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if e != nil {
		return Endpoint{}, e
	}
	raw, e := x509.MarshalECPrivateKey(key)
	if e != nil {
		return Endpoint{}, e
	}
	return Endpoint{Port: port, Token: random(48), Certificate: cert, Key: raw}, nil
}

func (p Endpoint) URL() string     { return "https://" + p.Address() }
func (p Endpoint) Address() string { return "127.0.0.1:" + strconv.Itoa(p.Port) }
func (p Endpoint) Roots() (*x509.CertPool, error) {
	cert, e := x509.ParseCertificate(p.Certificate)
	if e != nil || cert.VerifyHostname("127.0.0.1") != nil || p.Port < 1 || p.Port > 65535 {
		return nil, errors.New("invalid station endpoint")
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return pool, nil
}
func (p Endpoint) TLS() (*tls.Config, error) {
	if _, e := p.Roots(); e != nil {
		return nil, e
	}
	pair, e := tls.X509KeyPair(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.Certificate}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: p.Key}))
	if e != nil {
		return nil, errors.New("invalid station certificate")
	}
	return &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}, nil
}

type Bootstrap struct {
	RunID          string
	Bind           string
	SetupBind      string
	Port           int
	Backend, Agent Endpoint
	Lease          string
	Installation   string
}

func NewRun(bind string, port, backend, agent int) (Bootstrap, error) {
	b, e := NewEndpoint(backend)
	if e != nil {
		return Bootstrap{}, e
	}
	a, e := NewEndpoint(agent)
	if e != nil {
		return Bootstrap{}, e
	}
	return Bootstrap{RunID: random(16), Bind: bind, Port: port, Backend: b, Agent: a, Lease: random(48)}, nil
}
func (b Bootstrap) For(role string) Bootstrap {
	if role != "web" {
		b.SetupBind = ""
	}
	switch role {
	case "backend":
		b.Agent = Endpoint{}
	case "agent":
		b.Backend.Key = nil
		b.Lease = ""
	case "web":
		b.Backend.Key = nil
		b.Agent.Key = nil
		b.Lease = ""
	default:
		return Bootstrap{}
	}
	return b
}

func ReadBootstrap(r *bufio.Reader, role string) (Bootstrap, error) {
	var b Bootstrap
	line, e := r.ReadSlice('\n')
	if e == nil && json.Unmarshal(line, &b) == nil && validID(b.RunID) && net.ParseIP(b.Bind) != nil && b.Port > 0 && b.Port <= 65535 && len(b.Backend.Token) == 96 {
		if b.SetupBind != "" && (role != "web" || net.ParseIP(b.SetupBind) == nil || StartupBind(b.SetupBind, false) != b.Bind) {
			return Bootstrap{}, errors.New("invalid setup listener")
		}
		switch role {
		case "backend":
			if len(b.Lease) == 96 && b.Backend.Token != b.Lease && len(b.Backend.Key) != 0 && b.Agent.Token == "" {
				return b, nil
			}
		case "agent", "web":
			if b.Lease == "" && len(b.Backend.Key) == 0 && len(b.Agent.Token) == 96 && (len(b.Agent.Key) > 0) == (role == "agent") {
				return b, nil
			}
		}
	}
	return Bootstrap{}, errors.New("station child requires a private supervisor pipe")
}

// Lease is only requested by the supervisor after a matching shutdown record.
// A live TLS connection holds task admission closed until the collector stops.
func (b Bootstrap) AcquireLease(ctx context.Context) (io.Closer, error) {
	roots, e := b.Backend.Roots()
	if e != nil || len(b.Lease) != 96 {
		return nil, errors.New("invalid station lease")
	}
	dial := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	conn, e := dial.DialContext(ctx, "tcp4", b.Backend.Address())
	if e != nil {
		return nil, e
	}
	fail := errors.New("无法取得采集器的停止许可")
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		conn.Close()
		return nil, fail
	}
	req, _ := http.NewRequest(http.MethodGet, b.Backend.URL()+"/api/local-update-lease", nil)
	req.Header.Set("Authorization", "Bearer "+b.Lease)
	if req.Write(conn) != nil {
		conn.Close()
		return nil, fail
	}
	res, e := http.ReadResponse(bufio.NewReader(io.LimitReader(conn, 64<<10)), req)
	if e == nil {
		var answer struct{ OK bool }
		if res.StatusCode == 200 && json.NewDecoder(res.Body).Decode(&answer) == nil && answer.OK && conn.SetDeadline(time.Time{}) == nil {
			res.Body.Close()
			return conn, nil
		}
		if res.StatusCode == 423 {
			fail = errors.New("后台任务、设备占用或配置变更尚未完成，暂不能停止")
		}
	}
	conn.Close()
	return nil, fail
}
