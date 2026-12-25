//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/hostnetwork"
	"golang.org/x/net/idna"
)

type dedicatedTLS struct{}
type webTLS struct {
	local                        *localCertificate
	dedicated, localOnly, center bool
	loopback                     []string
}

// A first-run Windows station adds HTTPS after the local password is saved.
// Once published, both the listener policy and its status are immutable.
func (s *Server) tlsState() (*webTLS, object) {
	s.httpsMu.RLock()
	defer s.httpsMu.RUnlock()
	return s.https, s.cfg.HTTPS
}

func (s *Server) publicOrigin() string {
	if s.cfg.Fleet != nil {
		return s.cfg.Fleet.PublicOrigin()
	}
	return s.cfg.PublicOrigin
}
func (s *Server) managedOrigins() []string {
	if s.cfg.Fleet != nil {
		if origins := s.cfg.Fleet.ListenerOrigins(); origins != nil {
			return origins
		}
	}
	return s.cfg.ManagedOrigins
}

// An enrollment and its certificate can survive a restart into local setup.
// Only advertise their destinations when a network HTTPS listener is running.
func (s *Server) navigationOrigins() []string {
	policy, status := s.tlsState()
	if status["state"] != "active" || (policy != nil && policy.localOnly) {
		return nil
	}
	if policy != nil && policy.center {
		if s.cfg.Fleet != nil {
			return s.cfg.Fleet.ListenerOrigins()
		}
		return nil
	}
	return s.managedOrigins()
}

func (s *Server) httpsStatus() object {
	policy, status := s.tlsState()
	if policy != nil && policy.local != nil && s.cfg.Fleet != nil {
		c, message := s.cfg.Fleet.Active()
		if message != "" {
			status = maps.Clone(status)
			status["certificate_status"] = message
			if c != nil {
				status["certificate"], status["certificate_expires"] = "center-issued", c.Expires
			}
		}
	}
	return status
}
func (s *Server) serveCA(w http.ResponseWriter, r *http.Request) bool {
	policy, _ := s.tlsState()
	if policy != nil && policy.local != nil {
		root := policy.local.authority()
		if s.cfg.Fleet != nil {
			if active, _ := s.cfg.Fleet.Active(); active != nil {
				root = active.Root
			}
		}
		w.Header().Set("Content-Type", "application/pkix-cert")
		w.Header().Set("Content-Disposition", `attachment; filename="DeckLab-Root-CA.cer"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(root)))
		w.Write(root)
		return true
	}
	if s.cfg.CAPath != "" {
		http.ServeFile(w, r, s.cfg.CAPath)
		return true
	}
	return false
}

func lanHosts() []string {
	addresses, err := hostnetwork.Addresses()
	if err == nil {
		return addresses
	}
	// Windows does not have the Linux interface-addresses implementation.
	local, _ := net.InterfaceAddrs()
	for _, raw := range local {
		if a, ok := raw.(*net.IPNet); ok && a.IP.IsGlobalUnicast() {
			addresses = append(addresses, a.IP.String())
		}
	}
	slices.Sort(addresses)
	return slices.Compact(addresses)
}
func httpsAddresses(bind, dedicated, list string, password bool) ([]string, error) {
	invalid := errors.New("invalid HTTPS bind address")
	primary, e := netip.ParseAddr(bind)
	if e != nil {
		return nil, invalid
	}
	if dedicated != "" {
		ip, e := netip.ParseAddr(dedicated)
		if !password || !primary.IsLoopback() || list != "" || e != nil || ip.Zone() != "" {
			return nil, invalid
		}
		return []string{ip.String()}, nil
	}
	if list == "" {
		return []string{bind}, nil
	}
	if !primary.IsUnspecified() {
		return nil, invalid
	}
	var result []string
	for _, raw := range strings.Split(list, ",") {
		ip, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil || ip.Zone() != "" || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || len(result) >= 16 || slices.Contains(result, ip.String()) {
			return nil, invalid
		}
		result = append(result, ip.String())
	}
	return result, nil
}

func (s *Server) listenerTLS(ctx context.Context, base string, addresses []string, port int, env map[string]string, policy *webTLS) (*tls.Config, func(), error) {
	mode := env["HTTPS_CERT_MODE"]
	if mode == "" {
		mode = "auto"
	}
	cert, key := env["HTTPS_CERT"], env["HTTPS_KEY"]
	if one(mode, "self-signed", "center-issued") {
		cert, key = "", ""
	}
	if !one(mode, "auto", "provided", "self-signed", "center-issued") || (cert == "") != (key == "") || mode == "provided" && cert == "" {
		return nil, nil, errors.New("invalid HTTPS certificate settings")
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if cert != "" {
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return nil, nil, err
		}
		config.Certificates = []tls.Certificate{pair}
		return config, func() {}, nil
	}
	policy.center = s.cfg.Fleet.UsesCenterCertificate(mode)
	hosts := []string{"localhost", "127.0.0.1", "::1"}
	if name, err := os.Hostname(); err == nil {
		if ascii, err := idna.ToASCII(name); err == nil && ascii != "" {
			hosts = append(hosts, ascii)
		}
	}
	if public, err := url.Parse(s.cfg.PublicOrigin); !policy.center && err == nil && public.Hostname() != "" {
		hosts = append(hosts, public.Hostname())
	}
	wildcard := len(addresses) == 1 && net.ParseIP(addresses[0]).IsUnspecified()
	if wildcard {
		hosts = append(hosts, lanHosts()...)
	} else {
		hosts = append(hosts, addresses...)
	}
	local := &localCertificate{folder: filepath.Join(base, "web-tls")}
	if err := local.load(ctx, hosts); err != nil {
		return nil, nil, err
	}
	policy.local = local
	stop := func() {}
	if s.cfg.Fleet != nil {
		if policy.center {
			s.cfg.Fleet.SetHTTPSListeners(nil)
		}
		stop = s.cfg.Fleet.Manage(ctx, port, mode)
		if policy.center {
			// Also invoked for TLS session resumption, which can otherwise
			// skip GetCertificate on a connection to the old DNS name.
			config.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
				if s.cfg.Fleet.RetiredDomain(hello.ServerName) {
					return nil, errors.New("retired station domain")
				}
				return nil, nil
			}
		}
	}
	config.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if s.cfg.Fleet != nil {
			if active, _ := s.cfg.Fleet.Active(); active != nil {
				return &active.Pair, nil
			}
			if s.cfg.Fleet.RetiredDomain(hello.ServerName) {
				return nil, errors.New("retired station domain")
			}
		}
		address := ""
		if wildcard {
			if addr, ok := hello.Conn.LocalAddr().(*net.TCPAddr); ok {
				address = addr.IP.String()
			}
		}
		return local.get(hello.Context(), address)
	}
	return config, stop, nil
}

// StartHTTPSAfterSetup keeps even a retained certificate off the network
// until the loopback setup has committed. No collector or Web restart is
// needed, and a bind or certificate failure leaves HTTP available locally.
func (s *Server) StartHTTPSAfterSetup(ctx context.Context, base, bind string, env map[string]string) func() {
	if s.cfg.Fleet != nil {
		s.cfg.Fleet.SetTLSMode(env["HTTPS_CERT_MODE"], env["HTTPS_CERT"])
	}
	var stop func()
	s.afterSetup = func() {
		if ctx.Err() == nil {
			stop = s.StartHTTPS(ctx, base, bind, env)
		}
	}
	return func() {
		s.httpsMu.Lock()
		s.afterSetup = nil
		s.httpsMu.Unlock()
		if stop != nil {
			stop()
		}
	}
}

func (s *Server) activateSetupHTTPS() {
	s.httpsMu.Lock()
	defer s.httpsMu.Unlock()
	if s.afterSetup != nil {
		s.afterSetup()
		s.afterSetup = nil
	}
}

// StartHTTPS attaches the station's optional secondary HTTPS listeners to
// the same authenticated handler before the primary listener starts. Failure
// is reported via healthz and must leave the local management page usable.
func (s *Server) StartHTTPS(ctx context.Context, base, bind string, env map[string]string) func() {
	return s.startHTTPS(ctx, base, bind, env, 15*time.Second)
}

func (s *Server) startHTTPS(ctx context.Context, base, bind string, env map[string]string, retry time.Duration) func() {
	if s.cfg.Fleet != nil {
		s.cfg.Fleet.SetTLSMode(env["HTTPS_CERT_MODE"], env["HTTPS_CERT"])
	}
	noop := func() {}
	raw := env["HTTPS_PORT"]
	if raw == "" {
		raw = "8443"
	}
	port, err := strconv.Atoi(raw)
	if err == nil && port == 0 {
		s.cfg.HTTPS = object{"state": "disabled", "port": 0}
		return noop
	}
	status := object{"state": "failed", "phase": "configuration", "port": port}
	s.cfg.HTTPS = status
	if err != nil || port < 1 || port > 65535 || port == s.cfg.LocalPort {
		return noop
	}
	dedicated, ok := env["HTTPS_BIND"]
	if !ok {
		dedicated = os.Getenv("DECKLAB_HTTPS_BIND")
	}
	addresses, err := httpsAddresses(bind, dedicated, strings.TrimSpace(env["HTTPS_LISTEN_ADDRESSES"]), s.admin() != "")
	if err != nil {
		return noop
	}
	policy := webTLS{dedicated: dedicated != ""}
	status["phase"] = "certificate"
	config, stop, err := s.listenerTLS(ctx, base, addresses, port, env, &policy)
	if err != nil {
		return noop
	}

	// A center-managed station may start before DHCP. Do not tie renewals
	// to bind success or widen the configured list to a wildcard address.
	managed := policy.center && s.cfg.Fleet != nil
	ctx, cancel := context.WithCancel(ctx)
	srv := &http.Server{Handler: s, TLSConfig: config, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 60 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 65536, ErrorLog: log.New(io.Discard, "", 0), BaseContext: func(net.Listener) context.Context {
		if policy.dedicated {
			return context.WithValue(ctx, dedicatedTLS{}, true)
		}
		return ctx
	}}
	var workers sync.WaitGroup
	var bound []string
	pending := slices.Clone(addresses)
	bindPending := func() {
		var opened []net.Listener
		var failed []string
		for _, address := range pending {
			l, err := net.Listen("tcp", net.JoinHostPort(address, strconv.Itoa(port)))
			if err != nil {
				if !managed {
					for _, listener := range opened {
						listener.Close()
					}
					status["phase"] = "bind"
					return
				}
				failed = append(failed, address)
				continue
			}
			opened = append(opened, l)
			bound = append(bound, address)
		}
		pending = failed
		if managed && len(opened) != 0 {
			s.cfg.Fleet.SetHTTPSListeners(bound)
		}
		// Replace, never mutate, snapshots that HTTP handlers may still read.
		next := policy
		next.localOnly = !slices.ContainsFunc(bound, func(addr string) bool { return !net.ParseIP(addr).IsLoopback() })
		next.loopback = loopbackHTTPSOrigins(bound, port)
		info := object{"state": "active", "port": port, "certificate": "provided"}
		if next.local != nil {
			info["certificate"] = "decklab-local"
		}
		if len(pending) != 0 {
			info["phase"], info["pending_listeners"] = "bind", len(pending)
			if len(bound) == 0 {
				info["state"] = "failed"
			}
		}
		s.https, s.cfg.HTTPS = &next, info
		for _, l := range opened {
			workers.Add(1)
			// ServeTLS configures ALPN and keeps the certificate selection callback.
			go func() { defer workers.Done(); _ = srv.ServeTLS(l, "", "") }()
		}
	}
	// Before the primary HTTP listener starts, or under the setup lock.
	bindPending()
	var retries sync.WaitGroup
	if managed && len(pending) != 0 {
		retries.Add(1)
		go func() {
			defer retries.Done()
			ticker := time.NewTicker(retry)
			defer ticker.Stop()
			for len(pending) != 0 {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					s.httpsMu.Lock()
					if ctx.Err() == nil {
						bindPending()
					}
					s.httpsMu.Unlock()
				}
			}
		}()
	}
	return func() {
		cancel()
		retries.Wait()
		stop()
		if managed {
			s.cfg.Fleet.SetHTTPSListeners(nil)
		}
		wait, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if srv.Shutdown(wait) != nil {
			srv.Close()
		}
		workers.Wait()
	}
}
