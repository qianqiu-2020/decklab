// Package controllerhttp supplies direct, single-request HTTP for board controllers.
package controllerhttp

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/strictjson"
)

const (
	maxResponse   = 1 << 20
	socketTimeout = 5 * time.Second
)

type Client struct {
	origin string
	client *http.Client
}

type idleConn struct {
	net.Conn
	timeout time.Duration
}

func (conn idleConn) Read(data []byte) (int, error) {
	if err := conn.SetReadDeadline(time.Now().Add(conn.timeout)); err != nil {
		return 0, err
	}
	return conn.Conn.Read(data)
}

func (conn idleConn) Write(data []byte) (int, error) {
	if err := conn.SetWriteDeadline(time.Now().Add(conn.timeout)); err != nil {
		return 0, err
	}
	return conn.Conn.Write(data)
}

// ValidOrigin permits only the fixed controller address. Each provider checks
// its own board identifiers and limits the paths sent to this client.
func ValidOrigin(address string, allowHTTP bool) bool {
	origin, err := url.Parse(address)
	return err == nil && (origin.Scheme == "https" || allowHTTP && origin.Scheme == "http") &&
		origin.User == nil && origin.Hostname() != "" && origin.Port() != "0" &&
		origin.Path == "" && origin.RawPath == "" && !origin.ForceQuery && origin.RawQuery == "" &&
		!strings.ContainsAny(address, "\\#") && len(address) <= 2048
}

func New(origin, caFile string) (*Client, error) {
	return NewWithIdleTimeout(origin, caFile, socketTimeout)
}

func NewWithIdleTimeout(origin, caFile string, timeout time.Duration) (*Client, error) {
	configuration := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		certificates, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		configuration.RootCAs = x509.NewCertPool()
		if !configuration.RootCAs.AppendCertsFromPEM(certificates) {
			return nil, errors.New("invalid controller CA file")
		}
	}
	dialer := net.Dialer{Timeout: timeout}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dialer.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return idleConn{Conn: conn, timeout: timeout}, nil
	}
	return &Client{origin: origin, client: &http.Client{
		Transport: &http.Transport{
			// Fresh HTTP/1.1 connections and no proxy keep credentials and
			// non-idempotent actions scoped to the configured controller.
			DialContext: dial, TLSClientConfig: configuration, DisableKeepAlives: true,
			TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (client *Client) Request(ctx context.Context, method, path string, body []byte, authorization string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, client.origin+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil // No replayable body even when a write is reported as empty.
	}
	return client.client.Do(req)
}

func (client *Client) Object(ctx context.Context, method, path string, body []byte, authorization string) (map[string]any, error) {
	return client.object(ctx, method, path, body, authorization, jsonUTF8Only)
}

// LegacyObject accepts the UTF-16 and UTF-32 responses of older SpacemiT controllers.
func (client *Client) LegacyObject(ctx context.Context, method, path string, body []byte, authorization string) (map[string]any, error) {
	return client.object(ctx, method, path, body, authorization, legacyJSONUTF8)
}

func (client *Client) object(ctx context.Context, method, path string, body []byte, authorization string,
	decode func([]byte) ([]byte, error)) (map[string]any, error) {
	response, err := client.Request(ctx, method, path, body, authorization)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("invalid controller response status")
	}
	value, err := readJSON(response.Body, decode)
	if err != nil {
		return nil, err
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("invalid controller JSON object")
	}
	return object, nil
}

// ReadLegacyJSON bounds the body and accepts legacy JSON encodings. The
// caller owns the body and checks the value shape defined by its protocol.
func ReadLegacyJSON(body io.Reader) (any, error) {
	return readJSON(body, legacyJSONUTF8)
}

func readJSON(body io.Reader, decode func([]byte) ([]byte, error)) (any, error) {
	raw, err := io.ReadAll(io.LimitReader(body, maxResponse+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxResponse {
		return nil, errors.New("invalid controller response size")
	}
	raw, err = decode(raw)
	if err != nil {
		return nil, err
	}
	return strictjson.Decode(raw)
}
